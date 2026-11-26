package ingress

import (
	"sync"
	"sync/atomic"
	"testing"
)

// T96 (2026-05-21): global SSE in-flight semaphore — caps the number of
// concurrent streaming requests the server will admit. Goal is fd /
// goroutine / 64KB-bufio sprawl防护: per the scalability assessment, each
// active SSE costs 2 fd + 3 goroutines + 64KB bufio; 500 simultaneous
// streams = 1000 fd + 1500 goroutines + 32MB buffer. Without a global cap,
// hostile or runaway clients can drain fd until accept() starts failing.
//
// Semantics:
//   max <= 0  ⇒  unlimited (legacy / dev default)
//   max  > 0  ⇒  TryAcquireStream returns false once the count would exceed
//                max; caller is expected to respond 429 with Retry-After
//                and skip dispatch entirely (don't pay transport pool slot).
//
// Counter MUST be race-safe under concurrent acquire/release — production
// will hit it from every goroutine handling /v1/chat/completions etc.

func TestServer_StreamSemaphore_AcquireReleaseRoundTrip(t *testing.T) {
	s := &Server{}
	s.SetSSEMaxConcurrent(3)

	if !s.TryAcquireStream() {
		t.Fatal("acquire 1 must succeed (slots=3, current=0)")
	}
	if !s.TryAcquireStream() {
		t.Fatal("acquire 2 must succeed")
	}
	if !s.TryAcquireStream() {
		t.Fatal("acquire 3 must succeed (at cap)")
	}
	if s.TryAcquireStream() {
		t.Fatal("acquire 4 must be rejected (over cap)")
	}

	// Release one, next acquire should succeed.
	s.ReleaseStream()
	if !s.TryAcquireStream() {
		t.Fatal("after one release, slot free → acquire must succeed")
	}
}

func TestServer_StreamSemaphore_ZeroMeansUnlimited(t *testing.T) {
	s := &Server{}
	// SetSSEMaxConcurrent NOT called → default 0 → unlimited (legacy
	// back-compat: existing deployments without this knob set must not
	// suddenly start 429'ing).
	for i := 0; i < 100; i++ {
		if !s.TryAcquireStream() {
			t.Fatalf("max=0 must be unlimited, acquire %d rejected", i+1)
		}
	}
}

func TestServer_StreamSemaphore_ConcurrentRaceRespectsLimit(t *testing.T) {
	s := &Server{}
	const limit = 50
	s.SetSSEMaxConcurrent(limit)

	const N = 500
	var granted atomic.Int64
	var wg sync.WaitGroup
	wg.Add(N)
	start := make(chan struct{})
	for i := 0; i < N; i++ {
		go func() {
			defer wg.Done()
			<-start
			if s.TryAcquireStream() {
				granted.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := granted.Load(); got != int64(limit) {
		t.Errorf("under race, want exactly %d grants, got %d — atomic CAS broke or off-by-one", limit, got)
	}
}

// SetSSEMaxConcurrent updates atomically — runtime knob (platform config
// applier path will call this on Pub/Sub reload, similar to other
// runtime-mutable settings like idempotency TTL).
func TestServer_StreamSemaphore_RuntimeUpdateTakesEffect(t *testing.T) {
	s := &Server{}
	s.SetSSEMaxConcurrent(2)

	if !s.TryAcquireStream() || !s.TryAcquireStream() {
		t.Fatal("first two acquires must succeed at limit=2")
	}
	if s.TryAcquireStream() {
		t.Fatal("third acquire must fail at limit=2")
	}

	// Operator bumps limit. Subsequent acquires should succeed up to the
	// new limit (current=2, new limit=5 ⇒ 3 more slots).
	s.SetSSEMaxConcurrent(5)
	for i := 0; i < 3; i++ {
		if !s.TryAcquireStream() {
			t.Errorf("after limit bump to 5, acquire %d (cum %d) must succeed", i+1, 3+i)
		}
	}
	if s.TryAcquireStream() {
		t.Error("acquire past new limit (5) must still fail")
	}
}
