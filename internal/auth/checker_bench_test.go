package auth

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

var installAuthBenchLoggerOnce sync.Once

type benchChecker struct {
	name string
	err  error
}

func (c benchChecker) Check(_ *http.Request, _ *model.RequestContext) error {
	return c.err
}

func (c benchChecker) Name() string { return c.name }

func installAuthBenchLogger() {
	installAuthBenchLoggerOnce.Do(func() {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	})
}

func makeBenchChain(size int, failAt int) *Chain {
	chain := NewChain()
	for i := 0; i < size; i++ {
		checker := benchChecker{name: "checker"}
		if i == failAt {
			checker.err = model.ErrRateLimited
		}
		chain.Register(checker)
	}
	return chain
}

func makeBenchRequestContext() *model.RequestContext {
	rc := model.NewRequestContext(60_000)
	rc.RequestID = "bench-request"
	rc.APIPath = "/v1/chat/completions"
	rc.RequestMethod = http.MethodPost
	rc.InboundProtocol = "openai"
	rc.Model = "gpt-4o"
	return rc
}

func BenchmarkAuthChain_AllPass16(b *testing.B) {
	installAuthBenchLogger()
	chain := makeBenchChain(16, -1)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := chain.Check(req, makeBenchRequestContext()); err != nil {
			b.Fatalf("unexpected error: %v", err)
		}
	}
}

func BenchmarkAuthChain_EarlyReject16(b *testing.B) {
	installAuthBenchLogger()
	chain := makeBenchChain(16, 0)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := chain.Check(req, makeBenchRequestContext()); err == nil {
			b.Fatal("expected reject")
		}
	}
}

func BenchmarkAuthChain_LateReject16(b *testing.B) {
	installAuthBenchLogger()
	chain := makeBenchChain(16, 15)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := chain.Check(req, makeBenchRequestContext()); err == nil {
			b.Fatal("expected reject")
		}
	}
}
