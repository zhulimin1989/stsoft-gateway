package refunddrain

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type evalCall struct {
	script string
	keys   []string
	args   []any
}

type redisStub struct {
	result any
	err    error
	calls  []evalCall
}

func (r *redisStub) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	r.calls = append(r.calls, evalCall{
		script: script,
		keys:   append([]string(nil), keys...),
		args:   append([]any(nil), args...),
	})
	return r.result, r.err
}

func TestGateBeginUsesSameSlotKeysAndRecordsAdmission(t *testing.T) {
	redis := &redisStub{result: int64(1)}
	gate := New(redis)

	blocked, err := gate.Begin(context.Background(), "abc123")
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	if blocked {
		t.Fatal("Begin() blocked an unclaimed key")
	}
	if len(redis.calls) != 1 {
		t.Fatalf("Eval calls = %d, want 1", len(redis.calls))
	}
	wantKeys := []string{
		"gw:refund_drain:{abc123}:state",
		"gw:refund_drain:{abc123}:inflight",
		"gw:refund_drain:{abc123}:request_seen",
	}
	if !reflect.DeepEqual(redis.calls[0].keys, wantKeys) {
		t.Fatalf("Eval keys = %v, want %v", redis.calls[0].keys, wantKeys)
	}
	if len(redis.calls[0].args) != 2 || redis.calls[0].args[0] != inflightTTLSeconds {
		t.Fatalf("Eval args = %v", redis.calls[0].args)
	}
}

func TestGateBeginBlocksAClaimedKey(t *testing.T) {
	gate := New(&redisStub{result: int64(0)})

	blocked, err := gate.Begin(context.Background(), "abc123")
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	if !blocked {
		t.Fatal("Begin() admitted a claimed key")
	}
}

func TestGateBeginFailsClosedOnRedisErrorOrInvalidReply(t *testing.T) {
	for _, test := range []struct {
		name   string
		result any
		err    error
	}{
		{name: "redis error", err: errors.New("redis unavailable")},
		{name: "invalid reply type", result: "1"},
		{name: "unexpected integer reply", result: int64(2)},
	} {
		t.Run(test.name, func(t *testing.T) {
			gate := New(&redisStub{result: test.result, err: test.err})
			if _, err := gate.Begin(context.Background(), "abc123"); err == nil {
				t.Fatal("Begin() error = nil")
			}
		})
	}
}

func TestGateEndUsesOnlyTheSameSlotInflightKey(t *testing.T) {
	redis := &redisStub{result: int64(0)}
	gate := New(redis)

	if err := gate.End(context.Background(), "abc123"); err != nil {
		t.Fatalf("End() error = %v", err)
	}
	want := []string{"gw:refund_drain:{abc123}:inflight"}
	if len(redis.calls) != 1 || !reflect.DeepEqual(redis.calls[0].keys, want) {
		t.Fatalf("Eval calls = %+v, want keys %v", redis.calls, want)
	}
}
