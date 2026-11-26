package configsync

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// stubDecryptor lets tests drive success / failure deterministically.
// It implements infra.KMSDecryptor (single Decrypt method).
type stubDecryptor struct {
	// shouldFail toggles behaviour. Tests flip it to simulate KMS
	// recovery — the same ciphertext fails on first call then succeeds.
	shouldFail atomic.Bool
	calls      atomic.Int32
}

func (s *stubDecryptor) Decrypt(_ context.Context, ciphertext string) (string, error) {
	s.calls.Add(1)
	if s.shouldFail.Load() {
		return "", errors.New("kms unavailable")
	}
	return "plain-" + ciphertext, nil
}

func TestKMSRetryTracker_SubmitDeduplicates(t *testing.T) {
	tr := NewKMSRetryTracker(&stubDecryptor{})

	tr.Submit("k1", "openai", "alias-1", "ct1", errors.New("first"))
	tr.Submit("k1", "openai", "alias-1", "ct1", errors.New("second"))

	if got := tr.Size(); got != 1 {
		t.Fatalf("expected 1 unique key, got %d", got)
	}
	snap := tr.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot len: got %d, want 1", len(snap))
	}
	if snap[0].AttemptCount != 2 {
		t.Errorf("AttemptCount: got %d, want 2", snap[0].AttemptCount)
	}
}

func TestKMSRetryTracker_RemoveAfterSuccess(t *testing.T) {
	tr := NewKMSRetryTracker(&stubDecryptor{})

	tr.Submit("k1", "openai", "", "ct1", errors.New("fail"))
	tr.Submit("k2", "anthropic", "", "ct2", errors.New("fail"))
	if tr.Size() != 2 {
		t.Fatalf("setup failed: size %d", tr.Size())
	}

	tr.Remove("k1")
	if tr.Size() != 1 {
		t.Errorf("after remove k1: size %d, want 1", tr.Size())
	}

	tr.Remove("nonexistent") // should be safe
	if tr.Size() != 1 {
		t.Errorf("remove of unknown key changed size: %d", tr.Size())
	}
}

func TestKMSRetryTracker_RunRecoversWhenKMSReturns(t *testing.T) {
	stub := &stubDecryptor{}
	stub.shouldFail.Store(true)

	tr := NewKMSRetryTracker(stub)
	var recovered atomic.Int32
	tr.OnRecover = func(KMSRetryEntry) {
		recovered.Add(1)
	}

	// Ciphertext must start with "enc:" so DecryptKeyValue routes through
	// the stub Decrypt method (plain values bypass decryption entirely
	// per infra.DecryptKeyValue convention).
	tr.Submit("k1", "openai", "", "enc:ct1", errors.New("initial"))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	go tr.Run(ctx, 20*time.Millisecond)

	// Let one or two retries fail.
	time.Sleep(50 * time.Millisecond)
	if tr.Size() != 1 {
		t.Fatalf("expected entry to stay queued while KMS is down, got size %d", tr.Size())
	}

	// Simulate KMS recovery.
	stub.shouldFail.Store(false)

	// Wait for the next tick to pick it up.
	deadline := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(deadline) {
		if tr.Size() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if tr.Size() != 0 {
		t.Fatalf("expected entry to recover after KMS came back, got size %d", tr.Size())
	}
	if recovered.Load() != 1 {
		t.Errorf("expected OnRecover called once, got %d", recovered.Load())
	}
}

func TestKMSRetryTracker_NilSafeForPlaintextMode(t *testing.T) {
	// In dev/plaintext mode the decryptor is nil and ConfigLoader does
	// not allocate a tracker. All methods must be safe on a nil
	// pointer so existing call sites don't need nil checks.
	var tr *KMSRetryTracker
	tr.Submit("k1", "p", "", "ct", errors.New("x")) // no panic
	tr.Remove("k1")
	if got := tr.Size(); got != 0 {
		t.Errorf("nil tracker Size: %d", got)
	}
	if got := tr.Snapshot(); got != nil {
		t.Errorf("nil tracker Snapshot: %v", got)
	}
}
