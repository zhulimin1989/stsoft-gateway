package streamtrack

import (
	"context"
	"testing"
)

// Drain must cancel exactly the streams bound to the target upstream key
// and leave others untouched; Register/Unregister must keep Count accurate.
func TestRegistry_DrainCancelsOnlyMatchingKey(t *testing.T) {
	r := NewRegistry()

	_, c1 := context.WithCancel(context.Background())
	_, c2 := context.WithCancel(context.Background())
	_, c3 := context.WithCancel(context.Background())
	canceled := map[string]bool{}
	reg := func(id, provider, key string, c context.CancelFunc) {
		r.Register(id, provider, key, func() { canceled[id] = true; c() })
	}
	reg("req-1", "openai", "key-A", c1)
	reg("req-2", "openai", "key-A", c2)
	reg("req-3", "anthropic", "key-B", c3)

	if r.Count() != 3 {
		t.Fatalf("want 3 in-flight, got %d", r.Count())
	}

	if n := r.Drain("key-A"); n != 2 {
		t.Fatalf("drain key-A should signal 2 streams, got %d", n)
	}
	if !canceled["req-1"] || !canceled["req-2"] {
		t.Errorf("both key-A streams must be cancelled: %+v", canceled)
	}
	if canceled["req-3"] {
		t.Errorf("key-B stream must NOT be cancelled by draining key-A")
	}

	// Drain does not delete entries (each stream's own Unregister does on
	// exit). Simulate the streams exiting.
	r.Unregister("req-1")
	r.Unregister("req-2")
	if r.Count() != 1 {
		t.Fatalf("after the two drained streams exit, want 1 left, got %d", r.Count())
	}

	// Draining an unknown key is a no-op.
	if n := r.Drain("key-unknown"); n != 0 {
		t.Errorf("draining unknown key should signal 0, got %d", n)
	}
}

// Nil receiver and empty ids must be safe no-ops (test harnesses).
func TestRegistry_NilAndEmptySafe(t *testing.T) {
	var r *Registry
	r.Register("x", "p", "k", func() {})
	r.Unregister("x")
	if r.Drain("k") != 0 || r.Count() != 0 {
		t.Error("nil registry must be a safe no-op")
	}

	r2 := NewRegistry()
	r2.Register("", "p", "k", func() {}) // empty id ignored
	if r2.Count() != 0 {
		t.Errorf("empty request id must not register, got count %d", r2.Count())
	}
}
