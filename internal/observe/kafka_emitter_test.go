package observe

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/segmentio/kafka-go"
	"github.com/tokenplatform/gateway/internal/model"
)

// mockWriter captures messages written to it.
type mockWriter struct {
	mu       sync.Mutex
	messages []kafka.Message
	writeErr error
	closed   bool
	attempts int // F3/F4 (audit): every WriteMessages call counted, including failed ones
}

func (m *mockWriter) WriteMessages(_ context.Context, msgs ...kafka.Message) error {
	m.mu.Lock()
	m.attempts++
	m.mu.Unlock()
	if m.writeErr != nil {
		return m.writeErr
	}
	m.mu.Lock()
	m.messages = append(m.messages, msgs...)
	m.mu.Unlock()
	return nil
}

func (m *mockWriter) attemptCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.attempts
}

func (m *mockWriter) Close() error {
	m.closed = true
	return nil
}

func (m *mockWriter) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.messages)
}

func (m *mockWriter) last() kafka.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.messages[len(m.messages)-1]
}

func TestKafkaEmitter_EmitUsage_WritesMessage(t *testing.T) {
	usageW := &mockWriter{}
	e := newKafkaEmitterWithWriters(usageW, false)

	event := &model.UsageEvent{
		EventID:   "ev-1",
		RequestID: "req-1",
		Labels:    map[string]string{"tenant_id": "tenant-abc"},
		KeyID:     "key-1",
	}
	e.EmitUsage(event)

	if usageW.count() != 1 {
		t.Fatalf("expected 1 message, got %d", usageW.count())
	}
	msg := usageW.last()
	if string(msg.Key) != "tenant-abc" {
		t.Errorf("expected partition key tenant-abc, got %s", msg.Key)
	}
	var decoded model.UsageEvent
	if err := json.Unmarshal(msg.Value, &decoded); err != nil {
		t.Fatalf("message value not valid JSON: %v", err)
	}
	if decoded.RequestID != "req-1" {
		t.Errorf("expected request_id=req-1, got %s", decoded.RequestID)
	}
}

// EmitOps falls back to event.EventID when the configured partition label
// is absent. EmitUsage MUST follow the same contract — kafka_replayer.go:34
// documents request_id as the universal substitute, and an empty key on
// the live path would route the same event to a different partition than
// its replay (per-tenant ordering broken).
func TestKafkaEmitter_EmitUsage_FallsBackToRequestIDWhenNoTenant(t *testing.T) {
	usageW := &mockWriter{}
	e := newKafkaEmitterWithWriters(usageW, false)

	event := &model.UsageEvent{
		EventID:   "ev-no-tenant",
		RequestID: "req-empty-label",
		// Labels intentionally missing tenant_id (or whole map nil).
		KeyID: "key-1",
	}
	e.EmitUsage(event)

	if usageW.count() != 1 {
		t.Fatalf("expected 1 usage message, got %d", usageW.count())
	}
	if got := string(usageW.last().Key); got != "req-empty-label" {
		t.Errorf("expected fallback key req-empty-label, got %q", got)
	}
}

func TestKafkaEmitter_EmitRawBody_WritesDedicatedRawBodyTopic(t *testing.T) {
	usageW := &mockWriter{}
	rawW := &mockWriter{}
	e := &KafkaEmitter{
		usageWriter:   usageW,
		rawBodyWriter: rawW,
		usageTopic:    "gateway.usage_events",
		rawBodyTopic:  "gw.raw_body",
	}

	e.EmitRawBody(&model.RawBodyEvent{EventID: "raw-1", RequestID: "req-raw", EventType: model.RawBodyEventType, Version: model.RawBodyEventVersion})

	if rawW.count() != 1 {
		t.Fatalf("expected one raw body kafka message, got %d", rawW.count())
	}
	if usageW.count() != 0 {
		t.Fatalf("raw body must not be sent to usage topic, got %d usage messages", usageW.count())
	}
	if string(rawW.last().Key) != "req-raw" {
		t.Fatalf("unexpected raw body partition key: %q", rawW.last().Key)
	}
}

// F4 (audit): previously only verified non-panic. Now asserts the write
// was attempted (so the failure path is exercised).
func TestKafkaEmitter_WriteError_DoesNotPanic(t *testing.T) {
	usageW := &mockWriter{writeErr: errKafkaDown}
	e := newKafkaEmitterWithWriters(usageW, false)

	e.EmitUsage(&model.UsageEvent{RequestID: "req-4", Labels: map[string]string{"tenant_id": "t1"}})

	if usageW.attemptCount() != 1 {
		t.Fatalf("expected exactly 1 usage write attempt (failed via writeErr), got %d", usageW.attemptCount())
	}
}

func TestKafkaEmitter_Close_ClosesWriters(t *testing.T) {
	usageW := &mockWriter{}
	requestW := &mockWriter{}
	e := &KafkaEmitter{usageWriter: usageW, requestWriter: requestW, async: false}

	if err := e.Close(); err != nil {
		t.Errorf("unexpected Close error: %v", err)
	}
	if !usageW.closed {
		t.Error("expected usage writer to be closed")
	}
	if !requestW.closed {
		t.Error("expected request writer to be closed")
	}
}

func TestKafkaEmitter_ImplementsEventEmitter(t *testing.T) {
	var _ EventEmitter = &KafkaEmitter{}
}

// Covers the 2026-05-16 跨 VPC mode switch matrix. Each row asserts what
// buildKafkaTransport returns so a future refactor can't silently demote
// "secure" to plaintext on the wire.
func TestBuildKafkaTransport_ModeMatrix(t *testing.T) {
	cases := []struct {
		name    string
		cfg     KafkaConfig
		wantNil bool
		wantErr bool
	}{
		{name: "empty mode is plaintext (back-compat)", cfg: KafkaConfig{}, wantNil: true},
		{name: "explicit plaintext", cfg: KafkaConfig{Mode: "plaintext"}, wantNil: true},
		{name: "secure with credentials", cfg: KafkaConfig{Mode: "secure", Username: "u", Password: "p"}},
		{name: "secure missing user — refuse to start", cfg: KafkaConfig{Mode: "secure", Password: "p"}, wantErr: true},
		{name: "secure missing password — refuse to start", cfg: KafkaConfig{Mode: "secure", Username: "u"}, wantErr: true},
		{name: "unknown mode — refuse to start", cfg: KafkaConfig{Mode: "ssl"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transport, err := buildKafkaTransport(tc.cfg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (transport=%v)", transport)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantNil {
				if transport != nil {
					t.Fatalf("expected nil transport for plaintext, got %v", transport)
				}
				return
			}
			if transport == nil {
				t.Fatal("expected non-nil transport for secure mode")
			}
			if transport.TLS == nil {
				t.Fatal("secure mode must carry TLS config")
			}
			if transport.SASL == nil {
				t.Fatal("secure mode must carry SASL mechanism")
			}
		})
	}
}

func TestValidateUsageTopicMetadata_RequiresTopicAndLeader(t *testing.T) {
	valid := &kafka.MetadataResponse{Topics: []kafka.Topic{{
		Name: "gateway.usage_events",
		Partitions: []kafka.Partition{{
			Topic:  "gateway.usage_events",
			ID:     0,
			Leader: kafka.Broker{ID: 1, Host: "broker-1", Port: 9092},
		}},
	}}}
	if err := validateUsageTopicMetadata(valid, "gateway.usage_events"); err != nil {
		t.Fatalf("valid metadata: %v", err)
	}

	for _, tc := range []struct {
		name string
		resp *kafka.MetadataResponse
	}{
		{"missing topic", &kafka.MetadataResponse{}},
		{"topic error", &kafka.MetadataResponse{Topics: []kafka.Topic{{Name: "gateway.usage_events", Error: errors.New("not authorized")}}}},
		{"no partitions", &kafka.MetadataResponse{Topics: []kafka.Topic{{Name: "gateway.usage_events"}}}},
		{"no leader", &kafka.MetadataResponse{Topics: []kafka.Topic{{Name: "gateway.usage_events", Partitions: []kafka.Partition{{ID: 0}}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateUsageTopicMetadata(tc.resp, "gateway.usage_events"); err == nil {
				t.Fatal("expected metadata validation error")
			}
		})
	}
}

var errKafkaDown = simpleKafkaErr("kafka: connection refused")

type simpleKafkaErr string

func (e simpleKafkaErr) Error() string { return string(e) }

// TestKafkaEmitter_AllEmits_IncludeMinSupportedVersionHeader verifies that every
// emit path attaches the gateway-event-min-supported-version Kafka header so
// downstream consumers can decide whether to decode or skip a message *before*
// trying to deserialise the body. Without this header, a v3 producer + v2 decoder
// crash silently instead of degrading gracefully.
//
// Header name and per-event-type minimum versions are declared in
// internal/model/events.go and internal/model/request_events.go.
//
// Audit Phase 7B (2026-05-24): error / process cases removed alongside the
// ErrorEvent / ProcessEvent retirement.
func TestKafkaEmitter_AllEmits_IncludeMinSupportedVersionHeader(t *testing.T) {
	cases := []struct {
		name    string
		run     func() kafka.Message
		wantMin string
	}{
		{
			"usage",
			func() kafka.Message {
				w := &mockWriter{}
				e := &KafkaEmitter{usageWriter: w}
				e.EmitUsage(&model.UsageEvent{RequestID: "req-u"})
				return w.last()
			},
			model.UsageEventMinSupportedVersion,
		},
		{
			"request",
			func() kafka.Message {
				w := &mockWriter{}
				e := &KafkaEmitter{requestWriter: w}
				e.EmitRequest(&model.RequestEvent{RequestID: "req-r"})
				return w.last()
			},
			model.RequestEventMinSupportedVersion,
		},
		{
			"ops",
			func() kafka.Message {
				w := &mockWriter{}
				e := &KafkaEmitter{opsWriter: w}
				// Phase 6: OpsEvent has no RequestID field; correlation
				// runs off EventID. Set EventID so the Kafka key picker
				// has a non-empty fallback.
				e.EmitOps(&model.OpsEvent{EventID: "ev-o"})
				return w.last()
			},
			model.OpsEventMinSupportedVersion,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := tc.run()
			var got string
			found := false
			for _, h := range msg.Headers {
				if h.Key == model.EventMinSupportedVersionHeader {
					found = true
					got = string(h.Value)
					break
				}
			}
			if !found {
				t.Fatalf("Kafka message missing required header %q; got headers: %+v",
					model.EventMinSupportedVersionHeader, msg.Headers)
			}
			if got != tc.wantMin {
				t.Errorf("min_supported_version header = %q, want %q", got, tc.wantMin)
			}
		})
	}
}

// F2 (review): OpsEvent partition key MUST fall back through ProviderID and
// then Attributes["pool_key_id"] before defaulting to EventID. Without this,
// the degraded + recovered OpsEvents for the same PoolKey can land on
// different Kafka partitions (each has its own EventID), breaking per-key
// ordering for the state-transition cycle.
func TestKafkaEmitter_EmitOps_PartitionFallback(t *testing.T) {
	cases := []struct {
		name    string
		event   *model.OpsEvent
		wantKey string
	}{
		{
			"labels_partition_attr_wins",
			&model.OpsEvent{
				EventID:    "ev-1",
				ProviderID: "openai",
				Labels:     map[string]string{"tenant_id": "tenant-9"},
				Attributes: map[string]any{"pool_key_id": "pk-1"},
			},
			"tenant-9",
		},
		{
			"provider_id_fallback_when_no_label",
			&model.OpsEvent{
				EventID:    "ev-2",
				ProviderID: "openai",
				Attributes: map[string]any{"pool_key_id": "pk-2"},
			},
			"openai",
		},
		{
			"pool_key_id_fallback_when_no_provider",
			&model.OpsEvent{
				EventID:    "ev-3",
				Attributes: map[string]any{"pool_key_id": "pk-3"},
			},
			"pk-3",
		},
		{
			"event_id_last_resort",
			&model.OpsEvent{EventID: "ev-4"},
			"ev-4",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &mockWriter{}
			e := &KafkaEmitter{opsWriter: w}
			e.EmitOps(tc.event)
			got := string(w.last().Key)
			if got != tc.wantKey {
				t.Errorf("partition key = %q, want %q", got, tc.wantKey)
			}
		})
	}
}
