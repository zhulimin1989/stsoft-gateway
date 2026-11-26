package engine

import "testing"

// 2026-05-26 #44 fix: pin the wire format of concurrency-counter Redis
// keys so the writer (internal/dispatch/executor.go) and the reader
// (internal/routing/least_busy_selector.go) cannot drift again. Before
// this fix, ProviderConcurrencyCountKey wrapped the providerID in a
// Redis Cluster hash tag `{provider:openai}` while the writer used a
// plain `gw2:cc:provider:openai:cc:count`, so the LeastBusy selector
// silently degraded to routes[0] for every request.
//
// Any change to these strings WILL break the live counter in Redis —
// migration requires aligning writer + reader + janitor scan pattern
// in the same deploy. This test is the canary.

func TestProviderConcurrencyCountKey_WriterFormat(t *testing.T) {
	got := ProviderConcurrencyCountKey("openai")
	want := "gw2:cc:provider:openai:cc:count"
	if got != want {
		t.Fatalf("ProviderConcurrencyCountKey: got %q, want %q (writer-side format in executor.go)", got, want)
	}
}

func TestProviderKeyConcurrencyCountKey_WriterFormat(t *testing.T) {
	got := ProviderKeyConcurrencyCountKey("openai", "pk-abc")
	want := "gw2:cc:provider_key:openai:pk-abc:cc:count"
	if got != want {
		t.Fatalf("ProviderKeyConcurrencyCountKey: got %q, want %q (writer-side format in executor.go)", got, want)
	}
}

func TestPlatformConcurrencyCountKey_WriterFormat(t *testing.T) {
	got := PlatformConcurrencyCountKey()
	want := "gw2:cc:platform:global:cc:count"
	if got != want {
		t.Fatalf("PlatformConcurrencyCountKey: got %q, want %q (writer-side format in platform_limiter.go)", got, want)
	}
}

// Key / SSE per-key counters currently have NO writer (documented in the
// helper doc); these tests pin the FORMAT so when a writer is added it
// uses the same string the selector already reads. Without these, a new
// per-key concurrency writer would silently re-introduce the #44 bug
// shape.
func TestKeyConcurrencyCountKey_StableFormat(t *testing.T) {
	got := KeyConcurrencyCountKey("pk-abc")
	want := "gw2:cc:key:pk-abc:cc:count"
	if got != want {
		t.Fatalf("KeyConcurrencyCountKey: got %q, want %q", got, want)
	}
}

func TestStreamConcurrencyCountKey_StableFormat(t *testing.T) {
	got := StreamConcurrencyCountKey("pk-abc")
	want := "gw2:cc:sse:key:pk-abc:cc:count"
	if got != want {
		t.Fatalf("StreamConcurrencyCountKey: got %q, want %q", got, want)
	}
}

// Rate-limit window counters (TPM / RPM) still use the hash-tag form
// because they have a single Lua script as the writer that wraps the
// id itself. Pin the format so they don't accidentally lose the hash
// tag during a future cleanup.
func TestKeyRPMWindowCounterKey_HashTagPreserved(t *testing.T) {
	got := KeyRPMWindowCounterKey("pk-abc", "2026-05-26T15:30")
	want := "gw2:rl:key:{key:pk-abc}:rpm:1m:2026-05-26T15:30"
	if got != want {
		t.Fatalf("KeyRPMWindowCounterKey: got %q, want %q (hash tag is intentional here)", got, want)
	}
}

func TestKeyTPMWindowCounterKey_HashTagPreserved(t *testing.T) {
	got := KeyTPMWindowCounterKey("pk-abc", "2026-05-26T15:30")
	want := "gw2:rl:key:{key:pk-abc}:tpm:1m:2026-05-26T15:30"
	if got != want {
		t.Fatalf("KeyTPMWindowCounterKey: got %q, want %q", got, want)
	}
}
