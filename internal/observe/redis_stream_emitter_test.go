package observe

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// recordingRedisXAdd captures XAdd calls so tests can assert wire shape
// without a live Redis. Implements only the methods the emitter needs;
// the rest of infra.RedisClient methods panic if accidentally called,
// matching the recordingRedis pattern used elsewhere in the gateway.
type recordingRedisXAdd struct {
	mu    sync.Mutex
	calls []xaddCall
	err   error
}

type xaddCall struct {
	stream string
	maxLen int64
	fields map[string]string
}

func (r *recordingRedisXAdd) XAdd(_ context.Context, stream string, maxLen int64, fields map[string]string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return "", r.err
	}
	cp := make(map[string]string, len(fields))
	for k, v := range fields {
		cp[k] = v
	}
	r.calls = append(r.calls, xaddCall{stream: stream, maxLen: maxLen, fields: cp})
	return "fake-id-0", nil
}

func (r *recordingRedisXAdd) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *recordingRedisXAdd) last() xaddCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		return xaddCall{}
	}
	return r.calls[len(r.calls)-1]
}

var _ RedisStreamXAdder = (*recordingRedisXAdd)(nil)

// PR-RS-1: emit + XADD wire-shape contract. The consumer-side
// redisstream Source probes the `body` field first (see
// rawbody-consumer/internal/rawbody/source/redisstream/source.go:70);
// gateway emitter MUST use `body` to keep the cross-repo contract.
func TestRedisStreamEmitter_EmitUsage_PublishesToStream(t *testing.T) {
	rdb := &recordingRedisXAdd{}
	e := NewRedisStreamEmitter(RedisStreamEmitterConfig{
		Client:        rdb,
		StreamsMaxLen: 10000,
		XAddTimeout:   time.Second,
	})

	e.EmitUsage(&model.UsageEvent{
		Version:   model.UsageEventVersion,
		EventType: model.UsageEventType,
		RequestID: "req-usage-1",
		KeyID:     "k1",
		Labels:    map[string]string{"tenant_id": "t-a"},
	})

	if rdb.count() != 1 {
		t.Fatalf("expected 1 XAdd, got %d", rdb.count())
	}
	got := rdb.last()
	if got.stream != "gateway.usage_events" {
		t.Fatalf("stream = %q, want gateway.usage_events", got.stream)
	}
	if got.maxLen != 10000 {
		t.Fatalf("maxLen = %d, want 10000 (MAXLEN ~ approximate trim)", got.maxLen)
	}
	body, ok := got.fields["body"]
	if !ok {
		t.Fatalf("XAdd fields missing `body` key (consumer probes body first) — got %+v", got.fields)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("body must be valid JSON: %v (body=%s)", err, body)
	}
	if decoded["request_id"] != "req-usage-1" {
		t.Fatalf("round-trip request_id = %v, want req-usage-1", decoded["request_id"])
	}
}

// Each event kind routes to its own stream name. Pin the mapping so
// future stream renames trip a test rather than silently break the
// consumer's XReadGroup loop.
func TestRedisStreamEmitter_PerKindStreamRouting(t *testing.T) {
	rdb := &recordingRedisXAdd{}
	e := NewRedisStreamEmitter(RedisStreamEmitterConfig{
		Client:        rdb,
		UsageStream:   "u",
		RequestStream: "r",
		OpsStream:     "o",
		RawBodyStream: "rb",
		XAddTimeout:   time.Second,
	})

	e.EmitUsage(&model.UsageEvent{RequestID: "1"})
	e.EmitRequest(&model.RequestEvent{RequestID: "2"})
	e.EmitOps(&model.OpsEvent{EventID: "3"})
	e.EmitRawBody(&model.RawBodyEvent{EventID: "4", RequestID: "r4"})

	if rdb.count() != 4 {
		t.Fatalf("expected 4 XAdds, got %d", rdb.count())
	}
	wantStreams := []string{"u", "r", "o", "rb"}
	for i, call := range rdb.calls {
		if call.stream != wantStreams[i] {
			t.Fatalf("call[%d].stream = %q, want %q", i, call.stream, wantStreams[i])
		}
	}
}

// Nil event → emitter drops silently, no panic, no XAdd. Production
// callsites guard but defensively pin the behaviour.
func TestRedisStreamEmitter_NilEvents_NoOps(t *testing.T) {
	rdb := &recordingRedisXAdd{}
	e := NewRedisStreamEmitter(RedisStreamEmitterConfig{Client: rdb})
	e.EmitUsage(nil)
	e.EmitRequest(nil)
	e.EmitOps(nil)
	e.EmitRawBody(nil)
	if rdb.count() != 0 {
		t.Fatalf("nil events must not trigger XAdd, got %d calls", rdb.count())
	}
}

// XAdd error is logged + swallowed — emitter does NOT propagate to the
// caller (BufferedEmitter drain goroutine doesn't have a retry path
// for stream errors). Pin so future changes don't accidentally make
// XAdd block the drain.
func TestRedisStreamEmitter_XAddError_SwallowedNotPanicking(t *testing.T) {
	rdb := &recordingRedisXAdd{err: errors.New("redis: down")}
	e := NewRedisStreamEmitter(RedisStreamEmitterConfig{Client: rdb})
	// Must not panic.
	e.EmitUsage(&model.UsageEvent{RequestID: "x"})
}

// MAXLEN ~ 0 (or negative) → no trim flag passed; infra.RedisClient.XAdd
// must see maxLen=0. Operators who explicitly want unbounded streams
// (typically short-lived dev) set events.streams_max_len: 0.
func TestRedisStreamEmitter_ZeroMaxLen_DisablesTrim(t *testing.T) {
	rdb := &recordingRedisXAdd{}
	e := NewRedisStreamEmitter(RedisStreamEmitterConfig{Client: rdb, StreamsMaxLen: 0})
	e.EmitUsage(&model.UsageEvent{RequestID: "x"})
	if got := rdb.last().maxLen; got != 0 {
		t.Fatalf("maxLen = %d, want 0 (no trim)", got)
	}
}
