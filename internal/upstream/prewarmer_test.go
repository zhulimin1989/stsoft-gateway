package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newPrewarmTestTransport(_ *testing.T) *HTTPTransport {
	adapters := NewAdapterRegistry()
	return NewHTTPTransport(TransportOptions{
		TimeoutMs:           5_000,
		StreamTimeoutMs:     5_000,
		FirstTokenTimeoutMs: 1_000,
	}, adapters)
}

func TestPrewarmer_AllReachable(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	pw := NewPrewarmer(newPrewarmTestTransport(t), 2*time.Second)
	res := pw.Warm(context.Background(), []PrewarmTarget{
		{ProviderID: "p1", BaseURL: srv.URL},
		{ProviderID: "p2", BaseURL: srv.URL + "/v1"}, // same host, different path
	})
	if res.Total != 2 || res.OK != 2 || res.Failed != 0 {
		t.Fatalf("expected 2 OK, got %+v", res)
	}
	if hits.Load() < 1 {
		t.Errorf("expected at least 1 hit on the server, got %d", hits.Load())
	}
}

func TestPrewarmer_4xx_StillCountsAsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 404 is a "connection established" success from the prewarm POV —
		// the goal is to set up TCP+TLS+HTTP/2 idle conn, not to validate
		// that the endpoint route exists.
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	pw := NewPrewarmer(newPrewarmTestTransport(t), 2*time.Second)
	res := pw.Warm(context.Background(), []PrewarmTarget{
		{ProviderID: "p1", BaseURL: srv.URL},
	})
	if res.OK != 1 || res.Failed != 0 {
		t.Fatalf("4xx should count as warm-up success, got %+v", res)
	}
}

func TestPrewarmer_UnreachableHost(t *testing.T) {
	// 127.0.0.1:1 is reserved and almost universally closed.
	pw := NewPrewarmer(newPrewarmTestTransport(t), 200*time.Millisecond)
	res := pw.Warm(context.Background(), []PrewarmTarget{
		{ProviderID: "broken", BaseURL: "http://127.0.0.1:1"},
	})
	if res.Failed != 1 || res.OK != 0 {
		t.Fatalf("unreachable host should fail, got %+v", res)
	}
	if len(res.Errors) != 1 {
		t.Errorf("expected one error in result, got %v", res.Errors)
	}
}

func TestPrewarmer_DedupesSameBucket(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	pw := NewPrewarmer(newPrewarmTestTransport(t), 2*time.Second)
	res := pw.Warm(context.Background(), []PrewarmTarget{
		{ProviderID: "p", BaseURL: srv.URL},
		{ProviderID: "p", BaseURL: srv.URL + "/x"}, // same provider|host bucket
		{ProviderID: "p", BaseURL: srv.URL + "/y"}, // same provider|host bucket
	})
	if res.Total != 1 || res.OK != 1 {
		t.Fatalf("dedup by bucket key: expected 1 warmup, got %+v", res)
	}
	if hits.Load() != 1 {
		t.Errorf("expected exactly 1 hit, got %d", hits.Load())
	}
}

func TestPrewarmer_DistinctBucketsRunSeparately(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	pw := NewPrewarmer(newPrewarmTestTransport(t), 2*time.Second)
	res := pw.Warm(context.Background(), []PrewarmTarget{
		{ProviderID: "p1", BaseURL: srv.URL},
		{ProviderID: "p2", BaseURL: srv.URL}, // distinct provider → distinct bucket
	})
	if res.Total != 2 || res.OK != 2 {
		t.Fatalf("distinct providers should run separately, got %+v", res)
	}
	if got := hits.Load(); got != 2 {
		t.Errorf("expected 2 server hits, got %d", got)
	}
}

func TestPrewarmer_ContextCancel(t *testing.T) {
	blocking := make(chan struct{})
	defer close(blocking)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-blocking // hold the handler open until test cleanup
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before we start

	pw := NewPrewarmer(newPrewarmTestTransport(t), 5*time.Second)
	start := time.Now()
	res := pw.Warm(ctx, []PrewarmTarget{
		{ProviderID: "p", BaseURL: srv.URL},
	})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("cancelled ctx should short-circuit, took %v", elapsed)
	}
	if res.Failed != 1 {
		t.Errorf("cancelled warmup should be Failed, got %+v", res)
	}
}

func TestPrewarmer_EmptyTargets(t *testing.T) {
	pw := NewPrewarmer(newPrewarmTestTransport(t), 2*time.Second)
	res := pw.Warm(context.Background(), nil)
	if res.Total != 0 || res.OK != 0 || res.Failed != 0 {
		t.Errorf("empty targets should yield zero result, got %+v", res)
	}
}

func TestPrewarmer_SkipsEmptyBaseURL(t *testing.T) {
	pw := NewPrewarmer(newPrewarmTestTransport(t), 2*time.Second)
	res := pw.Warm(context.Background(), []PrewarmTarget{
		{ProviderID: "broken", BaseURL: ""},
		{ProviderID: "alsobroken", BaseURL: "   "},
	})
	if res.Total != 0 {
		t.Errorf("entries without BaseURL should be skipped, got %+v", res)
	}
}

func TestPrewarmer_ErrorBucketKeyIncludesProvider(t *testing.T) {
	pw := NewPrewarmer(newPrewarmTestTransport(t), 200*time.Millisecond)
	res := pw.Warm(context.Background(), []PrewarmTarget{
		{ProviderID: "neverhost", BaseURL: "http://127.0.0.1:1"},
	})
	if res.Failed != 1 {
		t.Fatalf("expected failure, got %+v", res)
	}
	var foundKey string
	for k := range res.Errors {
		foundKey = k
	}
	if !strings.Contains(foundKey, "neverhost") {
		t.Errorf("error key should include provider id for diagnostics, got %q", foundKey)
	}
}
