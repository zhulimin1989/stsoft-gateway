package upstream

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// TestFastPath_ZeroCopyForwardsRawBodyUnchanged sends a clean request that
// satisfies all zero-copy preconditions (matching model, no metadata/tags)
// and asserts the upstream sees the EXACT bytes the client sent. The fast
// path should fire and forward without any JSON manipulation.
func TestFastPath_ZeroCopyForwardsRawBodyUnchanged(t *testing.T) {
	var receivedBody []byte
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"x","choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer up.Close()

	reg := NewAdapterRegistry()
	reg.RegisterRequest("openai", chat.NewOpenAI())
	reg.RegisterResponse("openai", chat.NewOpenAI())
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 5000}, reg)

	originalBody := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"future_field":42}`)
	rc := model.NewRequestContext(5000)
	rc.InboundProtocol = "openai"
	rc.RawBody = originalBody
	rc.Hints = model.RoutingHints{Model: "gpt-4o"}
	rc.Std = &model.StandardRequest{Model: "gpt-4o"}

	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	})

	result := tr.Do(context.Background(), plan, rc)
	if !result.Success {
		t.Fatalf("request failed: %v", result.Error)
	}

	if string(receivedBody) != string(originalBody) {
		t.Errorf("zero-copy fast path should forward bytes unchanged.\n  got: %s\n want: %s", receivedBody, originalBody)
	}
}

// TestFastPath_ModelMismatchFallsBackToStandardPath proves that when the
// inbound model differs from the upstream model, the request takes the
// standard path (which performs the rename via convert).
func TestFastPath_ModelMismatchFallsBackToStandardPath(t *testing.T) {
	var receivedBody []byte
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"id":"x","choices":[],"usage":{"total_tokens":0}}`))
	}))
	defer up.Close()

	reg := NewAdapterRegistry()
	reg.RegisterRequest("openai", chat.NewOpenAI())
	reg.RegisterResponse("openai", chat.NewOpenAI())
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 5000}, reg)

	rc := testRC()
	rc.Std.Model = "gpt-4o-logical"
	rc.RawBody = []byte(`{"model":"gpt-4o-logical","messages":[]}`)
	rc.InboundProtocol = "openai"
	rc.Hints = model.RoutingHints{Model: "gpt-4o-logical"}

	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o-2024-08-06", // different from inbound — disqualifies fast path
	}), rc)

	if !result.Success {
		t.Fatalf("request failed: %v", result.Error)
	}
	// Standard path uses convert.StandardToOpenAI, which writes the upstream
	// model into the wire body. Confirm the rename happened.
	if !strings.Contains(string(receivedBody), `"model":"gpt-4o-2024-08-06"`) {
		t.Errorf("expected standard-path rename to gpt-4o-2024-08-06, got %s", receivedBody)
	}
}

// TestFastPath_MetadataPresentFallsBackToStandardPath confirms that bodies
// carrying platform-internal fields are not forwarded zero-copy. The
// standard path strips them via convert.StandardToOpenAI.
func TestFastPath_MetadataPresentFallsBackToStandardPath(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	var receivedBody []byte
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"id":"x","choices":[],"usage":{"total_tokens":0}}`))
	}))
	defer up.Close()

	reg := NewAdapterRegistry()
	reg.RegisterRequest("openai", chat.NewOpenAI())
	reg.RegisterResponse("openai", chat.NewOpenAI())
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 5000}, reg)

	rc := testRC()
	rc.Std.Model = "gpt-4o"
	rc.Std.Metadata = map[string]string{"customer": "x"}
	rc.RawBody = []byte(`{"model":"gpt-4o","metadata":{"customer":"x"},"messages":[]}`)
	rc.InboundProtocol = "openai"
	rc.Hints = model.RoutingHints{Model: "gpt-4o"}
	// Production ingress decoder sets this flag when Metadata is present;
	// this test constructs RC manually so we must mimic the decoder here
	// to exercise the bail-out path.
	rc.RequiresUpstreamBodyRewrite = true

	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	}), rc)

	if !result.Success {
		t.Fatalf("request failed: %v", result.Error)
	}
	// Standard path strips metadata via the convert package.
	if strings.Contains(string(receivedBody), "metadata") {
		t.Errorf("standard path should strip metadata, got %s", receivedBody)
	}
}

// TestFastPath_CrossProtocolStillUsesStandardPath proves cross-protocol
// requests are not eligible for the fast path.
func TestFastPath_CrossProtocolStillUsesStandardPath(t *testing.T) {
	var receivedBody []byte
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"id":"x","choices":[],"usage":{"total_tokens":0}}`))
	}))
	defer up.Close()

	reg := NewAdapterRegistry()
	reg.RegisterRequest("openai", chat.NewOpenAI())
	reg.RegisterResponse("openai", chat.NewOpenAI())
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 5000}, reg)

	rc := testRC()
	rc.Std.Model = "claude-3-5-sonnet"
	rc.RawBody = []byte(`{"model":"claude","messages":[]}`)
	rc.InboundProtocol = "anthropic" // cross to openai upstream — disqualifies fast path
	rc.Hints = model.RoutingHints{Model: "claude"}

	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	}), rc)

	if !result.Success {
		t.Fatalf("request failed: %v", result.Error)
	}
	if !strings.Contains(string(receivedBody), `"model":"gpt-4o"`) {
		t.Errorf("expected standard path output, got %s", receivedBody)
	}
}
