package infra

import (
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
)

// T91 (2026-05-21): Lua scripts switch from EVAL to EVALSHA on a per-call
// basis to drop ~30-40% Redis CPU (server stops re-parsing source on every
// call) and ~100 bytes per request on the wire. The mechanism is:
//
//   1. GoRedisClient.Eval caches *redis.Script keyed by the source text
//   2. *redis.Script.Run does EvalSha first, falls back to Eval+SCRIPT LOAD
//      on NOSCRIPT (handles Redis restart / multi-node cluster cold start)
//
// These tests pin the in-memory cache invariant — same script text MUST
// return the same *redis.Script pointer (otherwise the SHA cache is
// useless and we pay LOAD on every call), and concurrent callers must not
// race-build duplicate Scripts.

func TestGoRedisClient_ScriptCache_ReusesSameInstance(t *testing.T) {
	t.Parallel()
	c := &GoRedisClient{}
	script := `return redis.call("SET", KEYS[1], ARGV[1])`

	s1 := c.scriptFor(script)
	s2 := c.scriptFor(script)

	if s1 == nil || s2 == nil {
		t.Fatalf("scriptFor returned nil: s1=%p s2=%p", s1, s2)
	}
	if s1 != s2 {
		t.Errorf("same script text must return the same *redis.Script pointer (cache miss = SHA re-load); got s1=%p s2=%p", s1, s2)
	}
}

func TestGoRedisClient_ScriptCache_DifferentTextDifferentInstance(t *testing.T) {
	t.Parallel()
	c := &GoRedisClient{}
	s1 := c.scriptFor(`return redis.call("SET", KEYS[1], ARGV[1])`)
	s2 := c.scriptFor(`return redis.call("GET", KEYS[1])`)

	if s1 == s2 {
		t.Error("different script text MUST yield different *redis.Script instances; got identical pointer (cache key collision)")
	}
}

// Concurrency: 100 goroutines calling scriptFor with the same text MUST all
// receive the same *redis.Script (sync.Map LoadOrStore semantics).
func TestGoRedisClient_ScriptCache_ConcurrentSameTextRacesToOne(t *testing.T) {
	c := &GoRedisClient{}
	script := `return 1`

	const N = 100
	got := make([]*redis.Script, N)
	var wg sync.WaitGroup
	wg.Add(N)
	start := make(chan struct{})
	for i := 0; i < N; i++ {
		go func(i int) {
			defer wg.Done()
			<-start
			got[i] = c.scriptFor(script)
		}(i)
	}
	close(start)
	wg.Wait()

	first := got[0]
	if first == nil {
		t.Fatal("first scriptFor returned nil")
	}
	for i, p := range got {
		if p != first {
			t.Errorf("goroutine %d got %p, expected %p — sync.Map LoadOrStore failed atomicity (duplicate Script created)", i, p, first)
		}
	}
}

// SHA1 of well-known scripts must be stable across go-redis versions —
// otherwise our preload assumption breaks. NewScript computes sha at
// construction time and exposes it via Hash().
func TestGoRedisClient_ScriptCache_HashIsStable(t *testing.T) {
	t.Parallel()
	c := &GoRedisClient{}
	s := c.scriptFor(`return 1`)
	// SHA1("return 1") via go-redis NewScript hashing.
	const want = "e0e1f9fabfc9d4800c877a703b823ac0578ff8db"
	if got := s.Hash(); got != want {
		t.Errorf("Script.Hash() = %q, want %q (go-redis version drift?)", got, want)
	}
}
