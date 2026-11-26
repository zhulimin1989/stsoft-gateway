package configsync

import (
	"errors"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// PR-22AD: KMS decrypt failures emit ErrorEvent.
//
// Each test names the production bug it prevents. The motivation: today a
// failed KMS decrypt only surfaces via slog.Warn + prom counter — neither
// reaches the central event stream the control-server consumes, so ops
// dashboards have a blind spot on this failure mode.
// --------------------------------------------------------------------------

// recordingEmitter captures OpsEvents for tests. Audit Phase 7A
// (2026-05-24): configsync KMS / keypool failures now emit OpsEvent
// (platform-scoped), not ErrorEvent (request-scoped retired in 7B).
type recordingEmitter struct {
	mu     sync.Mutex
	events []*model.OpsEvent
}

func (r *recordingEmitter) EmitOps(event *model.OpsEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *recordingEmitter) snapshot() []*model.OpsEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*model.OpsEvent, len(r.events))
	copy(out, r.events)
	return out
}

// Bug it prevents: KMS decrypt fails in production for a single key and
// nothing surfaces to the central event stream. Control-server / on-call
// alerts depend on ErrorEvent — without this emission, the failure is
// invisible outside the gateway node's local logs.
func TestKMSRetryTracker_FirstSubmit_EmitsOpsEvent(t *testing.T) {
	tracker := NewKMSRetryTracker(nil)
	emitter := &recordingEmitter{}
	tracker.SetEmitter(emitter)

	tracker.Submit("key-1", "openai", "Sub2api-claude", "encrypted-blob", errors.New("InvalidCiphertextException"))

	events := emitter.snapshot()
	if len(events) != 1 {
		t.Fatalf("want exactly 1 OpsEvent, got %d", len(events))
	}
	e := events[0]
	if e.Attributes["key_id"] != "key-1" {
		t.Errorf("Attributes[key_id]: want key-1, got %v", e.Attributes["key_id"])
	}
	if e.Source != "config_sync" {
		t.Errorf("Source: want config_sync, got %q", e.Source)
	}
	if e.Operation != model.OpsOperationKMSDecryptFailed {
		t.Errorf("Operation: want %q, got %q", model.OpsOperationKMSDecryptFailed, e.Operation)
	}
	if e.Message != "InvalidCiphertextException" {
		t.Errorf("Message: want InvalidCiphertextException, got %q", e.Message)
	}
	if e.ProviderID != "openai" {
		t.Errorf("ProviderID: want openai, got %q", e.ProviderID)
	}
	if e.EventID == "" {
		t.Error("EventID must be populated")
	}
	if e.OccurredAt.IsZero() {
		t.Error("OccurredAt must be populated")
	}
	// Q4 review: KMS decrypt failure is error-level (operator must act
	// before traffic stalls on this key); pin the wire value.
	if e.Severity != model.OpsSeverityError {
		t.Errorf("Severity: got %q want %q", e.Severity, model.OpsSeverityError)
	}
}

// Bug it prevents: retry tick re-emits ErrorEvent every 30s for the same
// stuck key. With ~50 broken keys × 2 emits/min × 24h = 144k duplicate
// events/day flooding the consumer. We emit once on first failure, then
// the retry-queue size gauge carries ongoing signal.
func TestKMSRetryTracker_ResubmitSameKey_NoDuplicateEvent(t *testing.T) {
	tracker := NewKMSRetryTracker(nil)
	emitter := &recordingEmitter{}
	tracker.SetEmitter(emitter)

	tracker.Submit("key-1", "openai", "", "blob-v1", errors.New("err v1"))
	tracker.Submit("key-1", "openai", "", "blob-v2", errors.New("err v2"))
	tracker.Submit("key-1", "openai", "", "blob-v3", errors.New("err v3"))

	events := emitter.snapshot()
	if len(events) != 1 {
		t.Errorf("re-submit same key must not duplicate events; got %d", len(events))
	}
}

// Bug it prevents: tracker constructed without an emitter (plaintext-mode
// dev, or test fixtures) panics on Submit because emit code missed a nil
// check.
func TestKMSRetryTracker_NilEmitter_DoesNotPanic(t *testing.T) {
	tracker := NewKMSRetryTracker(nil) // no SetEmitter
	tracker.Submit("key-1", "openai", "", "blob", errors.New("boom"))
	if tracker.Size() != 1 {
		t.Errorf("Submit must still enqueue when emitter nil; got Size=%d", tracker.Size())
	}
}

// Bug it prevents: EmitDecryptFailure (used by the strict startup path,
// where Submit is NOT called — error bubbles to main + fatal) silently
// drops the failure because emitter is nil and there's no guard.
func TestEmitDecryptFailure_NilEmitter_NoPanic(t *testing.T) {
	EmitDecryptFailure(nil, DecryptFailureMeta{KeyID: "key-1", ProviderID: "openai"}, errors.New("boom")) // must not panic
}

// Bug it prevents: strict-path emission missing required fields. Mirrors
// the soft-path event shape so dashboards / alerting can group across
// both code paths uniformly.
func TestEmitDecryptFailure_PopulatesEvent(t *testing.T) {
	emitter := &recordingEmitter{}
	EmitDecryptFailure(emitter, DecryptFailureMeta{KeyID: "key-99", ProviderID: "anthropic"}, errors.New("revoked grant"))

	events := emitter.snapshot()
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d", len(events))
	}
	e := events[0]
	if e.Attributes["key_id"] != "key-99" || e.Source != "config_sync" ||
		e.Operation != model.OpsOperationKMSDecryptFailed || e.Message != "revoked grant" {
		t.Errorf("event shape wrong: %+v", e)
	}
	if e.ProviderID != "anthropic" {
		t.Errorf("ProviderID: %v", e.ProviderID)
	}
}
