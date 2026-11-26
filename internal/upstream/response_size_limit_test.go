package upstream

import (
	"context"
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// BUG-10 (2026-05-22 probe): upstream non-streaming response body must be
// capped so a malicious / misbehaving upstream cannot blow up gateway memory
// with multi-GiB JSON. probe-064 reproduced ~104 MB amplification with
// n=999999. These tests pin the cap on both the fast-path and standard
// adapter dispatch routes.

// Helper: build a transport with the requested cap. cap=0 leaves the
// normalized default in place (50 MiB).
func newCappedTransport(t *testing.T, cap int) *HTTPTransport {
	t.Helper()
	reg := NewAdapterRegistry()
	oa := chat.NewOpenAI()
	reg.RegisterRequest("openai", oa)
	reg.RegisterResponse("openai", oa)
	opts := TransportOptions{TimeoutMs: 5000, MaxResponseBytes: cap}
	return NewHTTPTransport(opts, reg)
}

func writeBlob(w http.ResponseWriter, n int) {
	w.Header().Set("Content-Type", "application/json")
	// Manufacture a valid-ish JSON shell whose total length is exactly n.
	// The shell `{"x":"…"}` overhead is 8 bytes; pad inner with 'a' to hit n.
	if n < 9 {
		w.Write([]byte("{}"))
		return
	}
	overhead := 8
	pad := n - overhead
	buf := make([]byte, 0, n)
	buf = append(buf, []byte(`{"x":"`)...)
	for i := 0; i < pad; i++ {
		buf = append(buf, 'a')
	}
	buf = append(buf, []byte(`"}`)...)
	w.Write(buf)
}

func makeRC() *model.RequestContext {
	rc := model.NewRequestContext(5000)
	rc.InboundProtocol = "openai"
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	rc.Hints = model.RoutingHints{Model: "gpt-4o"}
	rc.Std = &model.StandardRequest{Model: "gpt-4o"}
	return rc
}

// TestUpstreamResponseSize_UnderLimit: 1 MiB body, default cap (50 MiB) →
// gateway forwards full body and reports 2xx.
func TestUpstreamResponseSize_UnderLimit(t *testing.T) {
	const sz = 1 << 20 // 1 MiB
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeBlob(w, sz)
	}))
	defer up.Close()

	tr := newCappedTransport(t, 0)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	})
	result := tr.Do(context.Background(), plan, makeRC())
	if result.StatusCode != 200 {
		t.Fatalf("expected 200, got %d (err=%v)", result.StatusCode, result.Error)
	}
	if len(result.Body) != sz {
		t.Errorf("expected body len %d, got %d", sz, len(result.Body))
	}
}

// TestUpstreamResponseSize_OverLimit_50MB: 60 MiB body, default 50 MiB cap
// → gateway returns 502 upstream_response_too_large.
func TestUpstreamResponseSize_OverLimit_50MB(t *testing.T) {
	const sz = 60 << 20 // 60 MiB
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeBlob(w, sz)
	}))
	defer up.Close()

	tr := newCappedTransport(t, 0)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	})
	result := tr.Do(context.Background(), plan, makeRC())
	if result.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d (err=%v body_len=%d)", result.StatusCode, result.Error, len(result.Body))
	}
	apiErr, ok := result.Error.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T: %v", result.Error, result.Error)
	}
	if apiErr.Code != "upstream_response_too_large" {
		t.Errorf("expected code upstream_response_too_large, got %q", apiErr.Code)
	}
}

// TestUpstreamResponseSize_ExactlyAtLimit: body length equals cap → 200 OK.
// (LimitReader semantics: N=cap reads exactly cap bytes without EOF surprise;
//
//	we use a 1 MiB cap to keep test cost low.)
func TestUpstreamResponseSize_ExactlyAtLimit(t *testing.T) {
	const cap = 1 << 20 // 1 MiB cap, 1 MiB body
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeBlob(w, cap)
	}))
	defer up.Close()

	tr := newCappedTransport(t, cap)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	})
	result := tr.Do(context.Background(), plan, makeRC())
	if result.StatusCode != 200 {
		t.Fatalf("expected 200 when body == cap, got %d (err=%v)", result.StatusCode, result.Error)
	}
	if len(result.Body) != cap {
		t.Errorf("expected body len %d, got %d", cap, len(result.Body))
	}
}

// TestUpstreamResponseSize_YamlOverride: configure 5 MiB cap explicitly,
// upstream returns 10 MiB → 502.
func TestUpstreamResponseSize_YamlOverride(t *testing.T) {
	const cap = 5 << 20
	const sz = 10 << 20
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeBlob(w, sz)
	}))
	defer up.Close()

	tr := newCappedTransport(t, cap)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	})
	result := tr.Do(context.Background(), plan, makeRC())
	if result.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 with 5MiB cap and 10MiB body, got %d (err=%v body_len=%d)", result.StatusCode, result.Error, len(result.Body))
	}
	apiErr, ok := result.Error.(*model.APIError)
	if !ok || apiErr.Code != "upstream_response_too_large" {
		t.Fatalf("expected upstream_response_too_large, got err=%v", result.Error)
	}
}
