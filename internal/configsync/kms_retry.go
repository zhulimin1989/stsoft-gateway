package configsync

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// kmsDecryptTotal records every KMS decryption attempt by outcome.
// Labels:
//
//	result — "ok" / "fail"
//
// Drives "KMS healthy?" alert: fail rate > 10% / 5min → page.
var kmsDecryptTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_kms_decrypt_total",
	Help: "KMS decryption attempts grouped by outcome. Combined with gw_kms_skipped_keys this is the operational picture for upstream-key encryption health.",
}, []string{"result"})

// kmsRecoveredTotal counts keys that recovered from a prior failure
// (i.e. a retry succeeded). Useful to confirm "yes the retry queue
// is actually doing work" without inspecting individual KeyIDs.
var kmsRecoveredTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "gw_kms_recovered_keys_total",
	Help: "Cumulative number of keys that recovered after a prior KMS decrypt failure.",
})

// kmsRetryQueueSize exposes the live count of entries waiting for a
// successful retry. Persistent non-zero = KMS is unreachable or the
// affected keys have stale ciphertext / wrong key id.
var kmsRetryQueueSize = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "gw_kms_retry_queue_size",
	Help: "Current number of upstream-key entries waiting on KMS decrypt retry. Persistent non-zero means new provider/key writes from the control plane are NOT taking effect.",
})

// KMSRetryEntry is one upstream-key ciphertext that previously failed
// to decrypt. The tracker keeps it until a retry succeeds — see Run().
type KMSRetryEntry struct {
	KeyID        string
	ProviderID   string
	Ciphertext   string
	FirstFailed  time.Time
	LastAttempt  time.Time
	LastError    string
	AttemptCount int
}

// KMSRetryTracker accumulates upstream-key entries whose KMS decrypt
// failed during a config load. A background goroutine retries them on
// a fixed interval; recovered keys fire OnRecover callback so the
// runtime layer can trigger a config rebuild.
//
// Lifecycle:
//
//   - configsync.ConfigLoader.BuildKeyPool calls Submit() when an
//     entry's Decrypt fails. The PoolKey is omitted from the live
//     KeyPool until recovery.
//   - Run() iterates the queue every interval, re-attempting decrypt.
//     Success → Remove + emit metric + call OnRecover.
//   - Pub/Sub reloads (config_subscriber) also call BuildKeyPool which
//     touches Submit; if a previously-stuck key is suddenly OK on the
//     fresh attempt, the corresponding queue entry should be removed
//     (handled in BuildKeyPool by calling Remove after a successful
//     decrypt).
//
// Spec:
//
//	docs/2026-05-14-gateway-event-reliability-and-dr-design.md §3
//	docs/2026-05-14-gateway-enterprise-readiness-assessment.md §3⑥
//
// OpsEventEmitter is the minimal surface the tracker needs from the
// observability layer to emit an OpsEvent on KMS decrypt failure or
// provider keypool degradation. observe.BufferedEmitter implements this;
// tests pass a recording stub. Keeping the interface local avoids a hard
// configsync → observe import cycle.
//
// Audit Phase 7A (2026-05-24): platform-level config_sync events emit as
// OpsEvent (master design §8). The legacy ErrorEvent path retires with
// Phase 7B.
type OpsEventEmitter interface {
	EmitOps(event *model.OpsEvent)
}

type KMSRetryTracker struct {
	decryptor infra.KMSDecryptor
	emitter   OpsEventEmitter // optional — nil = no events emitted

	mu    sync.RWMutex
	queue map[string]*KMSRetryEntry // KeyID -> entry

	// OnRecover (optional) is invoked from the retry loop when a queued
	// entry decrypts successfully. The runtime layer wires this to
	// trigger a partial config reload so the newly-recovered key starts
	// serving traffic without waiting for the next Pub/Sub event.
	OnRecover func(KMSRetryEntry)
}

// NewKMSRetryTracker constructs a tracker. If decryptor is nil the
// tracker becomes a no-op (used when KMS is intentionally disabled in
// dev mode — the catalog_loader path that uses plaintext doesn't go
// through Submit anyway).
func NewKMSRetryTracker(decryptor infra.KMSDecryptor) *KMSRetryTracker {
	return &KMSRetryTracker{
		decryptor: decryptor,
		queue:     make(map[string]*KMSRetryEntry),
	}
}

// SetEmitter wires the ErrorEvent emitter. Called once during startup
// after the observability stack is built. nil emitter is allowed —
// behaves the same as a tracker constructed without one.
func (t *KMSRetryTracker) SetEmitter(e OpsEventEmitter) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.emitter = e
}

// DecryptFailureMeta carries the enriched identity / forensic fields
// that surface alongside a KMS decrypt failure event. Alias makes ops
// dashboards readable without UUID lookup; CiphertextPrefix + length
// distinguish "same key id but rotated ciphertext" from "exact same
// blob still failing", which is the difference between a control-plane
// data refresh and a stuck KMS grant.
type DecryptFailureMeta struct {
	KeyID      string
	ProviderID string
	Alias      string
	Ciphertext string // raw; builder derives prefix + len before emit
	Attempts   int    // 0 = first failure; >0 = retry-tracker resubmit count
}

// kmsCiphertextPrefixLen bounds the prefix snippet logged/emitted for a
// failed key. 12 chars is enough to distinguish rotated ciphertexts
// (random base64) without leaking enough plaintext-equivalent material
// to matter even if logs leak.
const kmsCiphertextPrefixLen = 12

func ciphertextPrefix(ct string) string {
	if len(ct) <= kmsCiphertextPrefixLen {
		return ct
	}
	return ct[:kmsCiphertextPrefixLen]
}

// Submit records a failed entry. Increments the queue gauge unless the
// KeyID is already tracked; in that case we update LastAttempt and
// AttemptCount in place. Safe for concurrent use.
//
// PR-22AD: on the FIRST submission for a given KeyID, emit one
// ErrorEvent so control-server / alert pipelines can react. Subsequent
// retries for the same key don't re-emit (debounced by queue presence)
// — that would flood the event stream without adding signal.
func (t *KMSRetryTracker) Submit(keyID, providerID, alias, ciphertext string, err error) {
	if t == nil {
		return
	}
	now := time.Now().UTC()
	t.mu.Lock()
	if existing, ok := t.queue[keyID]; ok {
		existing.LastAttempt = now
		existing.LastError = errString(err)
		existing.AttemptCount++
		t.mu.Unlock()
		return
	}
	t.queue[keyID] = &KMSRetryEntry{
		KeyID:        keyID,
		ProviderID:   providerID,
		Ciphertext:   ciphertext,
		FirstFailed:  now,
		LastAttempt:  now,
		LastError:    errString(err),
		AttemptCount: 1,
	}
	kmsRetryQueueSize.Set(float64(len(t.queue)))
	emitter := t.emitter
	t.mu.Unlock()
	if emitter != nil {
		emitter.EmitOps(buildKMSDecryptOpsEvent(DecryptFailureMeta{
			KeyID:      keyID,
			ProviderID: providerID,
			Alias:      alias,
			Ciphertext: ciphertext,
			Attempts:   1,
		}, err))
	}
}

// EmitDecryptFailure emits a one-off ErrorEvent for the strict startup
// path AND the runtime path when KMSRetry is disabled / nil. Caller
// passes the emitter directly because the strict-path call site has no
// tracker (KMSRetry is nil during fatal bootstrap to avoid dangling
// queue entries — see comment on BuildKeyPoolStrict).
func EmitDecryptFailure(emitter OpsEventEmitter, meta DecryptFailureMeta, err error) {
	if emitter == nil {
		return
	}
	emitter.EmitOps(buildKMSDecryptOpsEvent(meta, err))
}

// buildKMSDecryptOpsEvent shapes a KMS decrypt failure as an OpsEvent.
// Audit Phase 7A (2026-05-24): was ErrorEvent before retirement — the
// failure has no request subject, so it belongs on the platform stream.
// Field mapping: FailStage="config_sync" → Source; ErrorCode → Operation;
// KeyID / additional context → Attributes.
func buildKMSDecryptOpsEvent(meta DecryptFailureMeta, err error) *model.OpsEvent {
	attrs := map[string]any{
		"provider_id":    meta.ProviderID,
		"alias":          meta.Alias,
		"ciphertext_len": len(meta.Ciphertext),
	}
	if prefix := ciphertextPrefix(meta.Ciphertext); prefix != "" {
		attrs["ciphertext_prefix"] = prefix
	}
	if meta.Attempts > 0 {
		attrs["attempts"] = meta.Attempts
	}
	if meta.KeyID != "" {
		attrs["key_id"] = meta.KeyID
	}
	return &model.OpsEvent{
		Version:    model.OpsEventVersion,
		EventType:  "ops",
		EventID:    uuid.New().String(),
		OccurredAt: time.Now().UTC(),
		Source:     "config_sync",
		Operation:  model.OpsOperationKMSDecryptFailed,
		Severity:   model.OpsSeverityError,
		Message:    errString(err),
		ProviderID: meta.ProviderID,
		Attributes: attrs,
	}
}

// ProviderKeypoolDegradation summarises the per-provider outcome of one
// buildKeyPool pass. failed_count == total_count AND total_count > 0
// means every enabled key for this provider failed KMS decrypt — the
// provider is effectively down on this gateway node. EmitProviderKeypoolDegraded
// only fires in that case; partial failures stay at per-key granularity.
type ProviderKeypoolDegradation struct {
	ProviderID    string
	FailedCount   int
	TotalCount    int
	FailedKeyIDs  []string
	FailedAliases []string
}

// EmitProviderKeypoolDegraded emits an aggregate ErrorEvent when every
// enabled key in a provider's pool failed KMS decrypt. Distinct from
// the per-key kms_decrypt_failed stream so alerting can page on
// "provider is unavailable" without false positives from single-key
// hiccups.
func EmitProviderKeypoolDegraded(emitter OpsEventEmitter, d ProviderKeypoolDegradation) {
	if emitter == nil {
		return
	}
	emitter.EmitOps(&model.OpsEvent{
		Version:    model.OpsEventVersion,
		EventType:  "ops",
		EventID:    uuid.New().String(),
		OccurredAt: time.Now().UTC(),
		Source:     "config_sync",
		Operation:  model.OpsOperationProviderKeypoolDegraded,
		Severity:   model.OpsSeverityCritical,
		Message:    "all enabled keys for provider failed KMS decrypt",
		ProviderID: d.ProviderID,
		Attributes: map[string]any{
			"failed_count":   d.FailedCount,
			"total_count":    d.TotalCount,
			"failed_key_ids": d.FailedKeyIDs,
			"failed_aliases": d.FailedAliases,
		},
	})
}

// Remove evicts an entry — call from BuildKeyPool when an entry that
// was previously tracked decrypts successfully on a fresh load. Safe
// to call for unknown KeyIDs (no-op).
func (t *KMSRetryTracker) Remove(keyID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.queue[keyID]; !ok {
		return
	}
	delete(t.queue, keyID)
	kmsRetryQueueSize.Set(float64(len(t.queue)))
}

// Size returns the current queue length. Safe for concurrent use.
func (t *KMSRetryTracker) Size() int {
	if t == nil {
		return 0
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.queue)
}

// Snapshot returns a copy of all queued entries for inspection / admin
// API. Order is unspecified. Safe for concurrent use.
func (t *KMSRetryTracker) Snapshot() []KMSRetryEntry {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]KMSRetryEntry, 0, len(t.queue))
	for _, e := range t.queue {
		out = append(out, *e)
	}
	return out
}

// Run drives the background retry loop until ctx is cancelled. Tries
// each queued entry once per interval. Default interval is 30s; pass 0
// to use it.
func (t *KMSRetryTracker) Run(ctx context.Context, interval time.Duration) {
	if t == nil || t.decryptor == nil {
		return
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.runOnce(ctx)
		}
	}
}

func (t *KMSRetryTracker) runOnce(ctx context.Context) {
	entries := t.Snapshot()
	if len(entries) == 0 {
		return
	}
	for _, entry := range entries {
		// Retry uses DecryptKeyValue (it understands the enc: prefix
		// convention and passes through plaintext values) — same path
		// the catalog loader uses, so behaviour stays consistent.
		_, err := infra.DecryptKeyValue(ctx, t.decryptor, entry.Ciphertext)
		if err != nil {
			kmsDecryptTotal.WithLabelValues("fail").Inc()
			observe.RecordRedisFailOpen("kms_retry", observe.ClassifyRedisError(err))
			t.mu.Lock()
			attempts := 1
			if existing, ok := t.queue[entry.KeyID]; ok {
				existing.LastAttempt = time.Now().UTC()
				existing.LastError = errString(err)
				existing.AttemptCount++
				attempts = existing.AttemptCount
			}
			emitter := t.emitter
			t.mu.Unlock()
			// 2026-05-25: 每次重试失败都要可见。原先静默 continue,operator
			// 只能看到首次 Submit 那一条 OpsEvent,后续 KMS 持续挂没人知道。
			// 用户明确要求 "遇到解密失败就发送 OpsEvent 并打印错误日志"。
			// 'attempts' 字段让下游消费方做去重 / 频率阈值判断。
			slog.Error("KMS decrypt retry still failing",
				"key_id", entry.KeyID,
				"provider_id", entry.ProviderID,
				"attempts", attempts,
				"first_failed", entry.FirstFailed.Format(time.RFC3339Nano),
				"ciphertext_len", len(entry.Ciphertext),
				"ciphertext_prefix", ciphertextPrefix(entry.Ciphertext),
				"error", err,
			)
			if emitter != nil {
				emitter.EmitOps(buildKMSDecryptOpsEvent(DecryptFailureMeta{
					KeyID:      entry.KeyID,
					ProviderID: entry.ProviderID,
					Ciphertext: entry.Ciphertext,
					Attempts:   attempts,
				}, err))
			}
			continue
		}
		// Recovered. Fire OnRecover BEFORE Remove so that Size() dropping to 0
		// is a strict happens-after of all recovery callbacks for this batch —
		// otherwise a caller polling Size() (or a test) can observe the queue
		// drained while OnRecover is still pending, racing the post-recovery
		// reload trigger.
		kmsDecryptTotal.WithLabelValues("ok").Inc()
		kmsRecoveredTotal.Inc()
		if t.OnRecover != nil {
			t.OnRecover(entry)
		}
		t.Remove(entry.KeyID)
		slog.Info("KMS key recovered after retry",
			"key_id", entry.KeyID,
			"provider_id", entry.ProviderID,
			"attempts", entry.AttemptCount,
			"first_failed", entry.FirstFailed.Format(time.RFC3339Nano),
		)
	}
}

// RecordDecryptResult lets the BuildKeyPool path also feed the
// gw_kms_decrypt_total counter for first-attempt decryptions (not
// just retries). Keeps the metric consistent — every decryption
// attempt anywhere in the system goes through one of these counters.
func RecordDecryptResult(success bool) {
	if success {
		kmsDecryptTotal.WithLabelValues("ok").Inc()
	} else {
		kmsDecryptTotal.WithLabelValues("fail").Inc()
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
