package runtime

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

type recordingAdmissionInvalidator struct {
	mu       sync.Mutex
	keys     []string
	allCount int
}

type reconnectAwareMockRedis struct {
	*mockSubRedis
	updates chan infra.AdmissionSubscriptionEvent
}

func (m *reconnectAwareMockRedis) SubscribeAdmission(
	_ context.Context,
	_ string,
) (<-chan infra.AdmissionSubscriptionEvent, error) {
	return m.updates, nil
}

func (r *recordingAdmissionInvalidator) Invalidate(keyID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, keyID)
}

func (r *recordingAdmissionInvalidator) InvalidateAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.allCount++
}

func (r *recordingAdmissionInvalidator) snapshot() ([]string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.keys...), r.allCount
}

func TestAdmissionSubscriber_PubSubInvalidatesBalanceGateCache(t *testing.T) {
	mockRedis := newMockSubRedis()
	invalidator := &recordingAdmissionInvalidator{}
	sub := NewAdmissionSubscriber(mockRedis, invalidator)

	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); mockRedis.closeAll(); sub.Wait() }()
	sub.Start(ctx)
	if err := mockRedis.waitForSubscriber(ChannelAdmissionUpdate, time.Second); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, time.Second, func() bool {
		_, all := invalidator.snapshot()
		return all == 1
	}, "expected initial subscribe to purge cache after any missed pub/sub messages")

	mockRedis.publish(ChannelAdmissionUpdate, `{"type":"key_admission_update","key_id":"key-123","decision_version":42,"allowed":false}`)
	waitForCondition(t, time.Second, func() bool {
		keys, _ := invalidator.snapshot()
		return reflect.DeepEqual(keys, []string{"key-123"})
	}, "expected single-key admission invalidation")

	mockRedis.publish(ChannelAdmissionUpdate, `{"type":"admission_snapshot_replaced","decision_version":43}`)
	waitForCondition(t, time.Second, func() bool {
		_, all := invalidator.snapshot()
		return all == 2
	}, "expected full admission cache invalidation")
}

func TestAdmissionSubscriber_InvalidPayloadDoesNotInvalidate(t *testing.T) {
	invalidator := &recordingAdmissionInvalidator{}
	sub := NewAdmissionSubscriber(nil, invalidator)

	for _, payload := range []string{
		`not-json`,
		`{"type":"key_admission_update"}`,
		`{"type":"unknown","key_id":"key-123","decision_version":1}`,
	} {
		sub.handle(payload)
	}

	keys, all := invalidator.snapshot()
	if len(keys) != 0 || all != 0 {
		t.Fatalf("invalid payloads mutated cache: keys=%v all=%d", keys, all)
	}
}

func TestAdmissionSubscriber_LegacyZeroVersionStillInvalidates(t *testing.T) {
	invalidator := &recordingAdmissionInvalidator{}
	sub := NewAdmissionSubscriber(nil, invalidator)

	// Legacy Publisher notifications had no revision and therefore decode as
	// decision_version=0. Notifications are only invalidation hints, so it is
	// safe and necessary to invalidate rather than wait for cache TTL expiry.
	sub.handle(`{"type":"key_admission_update","key_id":"legacy-key","decision_version":0,"allowed":false}`)
	sub.handle(`{"type":"admission_snapshot_replaced"}`)

	keys, all := invalidator.snapshot()
	if !reflect.DeepEqual(keys, []string{"legacy-key"}) || all != 1 {
		t.Fatalf("legacy notifications did not invalidate: keys=%v all=%d", keys, all)
	}
}

func TestAdmissionSubscriber_KeyUpdateDoesNotTrustAllowedPayload(t *testing.T) {
	invalidator := &recordingAdmissionInvalidator{}
	sub := NewAdmissionSubscriber(nil, invalidator)

	// The pub/sub payload is only an invalidation hint. Gateway must re-read
	// the publisher-owned Redis hash rather than treating allowed as truth.
	sub.handle(`{"type":"key_admission_update","key_id":"key-123","decision_version":7,"allowed":true}`)

	keys, _ := invalidator.snapshot()
	if !reflect.DeepEqual(keys, []string{"key-123"}) {
		t.Fatalf("keys=%v, want key invalidated regardless of allowed value", keys)
	}
}

func TestAdmissionSubscriber_GoRedisReconnectPurgesCache(t *testing.T) {
	redis := &reconnectAwareMockRedis{
		mockSubRedis: newMockSubRedis(),
		updates:      make(chan infra.AdmissionSubscriptionEvent, 1),
	}
	invalidator := &recordingAdmissionInvalidator{}
	sub := NewAdmissionSubscriber(redis, invalidator)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); close(redis.updates); sub.Wait() }()

	sub.Start(ctx)
	waitForCondition(t, time.Second, func() bool {
		_, all := invalidator.snapshot()
		return all == 1
	}, "expected initial subscribe cache purge")

	redis.updates <- infra.AdmissionSubscriptionEvent{Reconnected: true}
	waitForCondition(t, time.Second, func() bool {
		_, all := invalidator.snapshot()
		return all == 2
	}, "expected automatic go-redis reconnect cache purge")
}
