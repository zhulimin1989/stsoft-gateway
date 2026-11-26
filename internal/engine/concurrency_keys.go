package engine

import "fmt"

// keyHashTag wraps an id in Redis Cluster hash tag braces. Currently only
// used by the per-key rate-limit window counters (RPM / TPM) — concurrency
// counters intentionally do NOT use hash tags as of 2026-05-26 because
// the production writer format never adopted them; see
// ProviderConcurrencyCountKey doc for the rationale.
func keyHashTag(scope, id string) string {
	return fmt.Sprintf("{%s:%s}", scope, id)
}

func KeyRPMWindowCounterKey(keyID, windowKey string) string {
	return fmt.Sprintf("gw2:rl:key:%s:rpm:1m:%s", keyHashTag("key", keyID), windowKey)
}

func KeyTPMWindowCounterKey(keyID, windowKey string) string {
	return fmt.Sprintf("gw2:rl:key:%s:tpm:1m:%s", keyHashTag("key", keyID), windowKey)
}

// ProviderConcurrencyCountKey returns the Redis key used by the dispatch
// executor's provider-level concurrency counter. The format MUST match
// the writes performed by acquireAttemptConcurrency in
// internal/dispatch/executor.go — the LeastBusyModelSelector reads
// through this helper, and any divergence between reader and writer
// formats means the selector reads 0 for every candidate and silently
// degrades to routes[0] with no observability signal. (This was the
// pre-2026-05-26 state — the helper wrapped providerID in a hash tag
// `{provider:...}` while the writer didn't, so the selector was
// effectively a no-op.)
//
// 2026-05-26 fix: helper aligned with the writer format
// `gw2:cc:provider:%s:cc:count`. The hash-tag form was speculative
// future Redis Cluster prep that was never wired in on the writer side;
// restoring it requires updating BOTH halves at once and migrating any
// existing data, which is a separate change.
//
// Migrating BOTH back to hash-tag form (cluster-ready) is captured as a
// future task — the lease janitor's gw2:cc:*:count scan pattern still
// works for either format so the migration is mainly atomic-with-deploy.
func ProviderConcurrencyCountKey(providerID string) string {
	return fmt.Sprintf("gw2:cc:provider:%s:cc:count", providerID)
}

// ProviderKeyConcurrencyCountKey returns the Redis key used by the
// executor's per-provider-per-key concurrency fair-share counter
// (PR-22AT). Same writer alignment rationale as
// ProviderConcurrencyCountKey.
func ProviderKeyConcurrencyCountKey(providerID, keyID string) string {
	return fmt.Sprintf("gw2:cc:provider_key:%s:%s:cc:count", providerID, keyID)
}

// KeyConcurrencyCountKey returns the Redis key the LeastBusyKeySelector
// reads to rank PoolKeys by active load.
//
// 2026-05-26: this counter currently has NO production writer. The
// selector reading it always returns 0 and falls through to keys[0].
// Documenting here rather than removing because the selector still
// gives a deterministic stable choice; if/when a per-key concurrency
// writer is added, this helper is the single point both sides should
// share.
func KeyConcurrencyCountKey(keyID string) string {
	return fmt.Sprintf("gw2:cc:key:%s:cc:count", keyID)
}

// StreamConcurrencyCountKey is the SSE-stream variant of
// KeyConcurrencyCountKey. Same "no current writer" status — pinned for
// future use only.
func StreamConcurrencyCountKey(keyID string) string {
	return fmt.Sprintf("gw2:cc:sse:key:%s:cc:count", keyID)
}

// PlatformConcurrencyCountKey is the platform-global concurrency
// counter. Written by internal/auth/platform_limiter.go (currently a
// no-op — see known-issues #45). Format aligned with the reference in
// that file's commented-out code so re-enabling doesn't immediately
// trip a key-format mismatch.
func PlatformConcurrencyCountKey() string {
	return "gw2:cc:platform:global:cc:count"
}
