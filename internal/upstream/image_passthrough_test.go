package upstream

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

// T4 (ADR-0013): prove an OpenAI Images request rides the same-wire zero-copy
// passthrough and that its JSON response comes back byte-for-byte — never
// parsed as SSE, never field-stripped, never converted. T1 added the
// image_generation capability + image_generations contract to bindingspec;
// these tests lock the dispatch behavior on top of it.
//
// The whole point of image_generation on the OpenAI wire is that inbound and
// upstream are the same protocol (openai→openai), the body is the raw OpenAI
// Images JSON, and the response is a plain JSON object
// ({"created":...,"data":[{"b64_json":"..."}]}). There is nothing for the
// gateway to translate, so it must forward the bytes unchanged and hand the
// response back unchanged.

const openAIImageRequestBody = `{"model":"gpt-image-1","prompt":"a red cube","n":1,"size":"1024x1024","response_format":"b64_json"}`

const openAIImageResponseBody = `{"created":1700000000,"data":[{"b64_json":"aGVsbG8td29ybGQtZmFrZS1iYXNlNjQ="}]}`

// imagePathTemplate is the data-driven endpoint path the bindingspec runtime
// maps the (openai, image_generation, image_generations) tuple to. The
// production planner stamps this onto plan.OutboundSpec.PathTemplate; we read
// it from the same source of truth so the test can't drift from the table.
func imagePathTemplate(t *testing.T) string {
	t.Helper()
	tpl, ok := bindingspec.PathTemplate(
		bindingspec.OutboundOpenAI,
		bindingspec.CapabilityImageGeneration,
		bindingspec.ContractImageGenerations,
	)
	if !ok {
		t.Fatalf("bindingspec has no path template for openai/image_generation/image_generations (T1 regression?)")
	}
	return tpl
}

// withImageOutboundSpec builds the plan an image_generation request would carry
// after planning: OpenAI outbound wire, image_generations contract, and the
// runtime endpoint path resolved from the bindingspec table.
func withImageOutboundSpec(t *testing.T, plan model.AttemptPlan) model.AttemptPlan {
	t.Helper()
	if plan.ProviderID == "" {
		plan.ProviderID = "openai"
	}
	plan.OutboundSpec = &model.OutboundSpec{
		BindingName:      "openai-image-test",
		OutboundProtocol: "openai",
		PathPrefix:       "/v1",
		Method:           "POST",
		PathTemplate:     imagePathTemplate(t),
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
	}
	return plan
}

// imageRC constructs the RequestContext an image_generation request looks like
// at dispatch time: openai inbound, image_generation capability, raw OpenAI
// Images JSON as the body, model matching the upstream model, NOT a stream,
// and explicitly NOT an embedding/rerank/count_tokens request.
func imageRC(upstreamModel string) *model.RequestContext {
	rc := model.NewRequestContext(5000)
	rc.InboundProtocol = "openai"
	rc.Capability = model.CapabilityImageGeneration
	rc.RawBody = []byte(openAIImageRequestBody)
	rc.Hints = model.RoutingHints{Model: upstreamModel}
	rc.Stream = false
	return rc
}

// --- Part 1: zero-copy eligibility ---------------------------------------

// TestImage_ZeroCopyEligible_SameWire proves the fast-path gate admits an
// image request for byte-for-byte forwarding. Same wire (openai→openai), model
// matches, no embedding body, no rewrite-trigger keys → CanFastPath and
// CanZeroCopyPassthrough must both be true.
func TestImage_ZeroCopyEligible_SameWire(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	p := DefaultFastPathPolicy()
	rc := imageRC("gpt-image-1")
	plan := withImageOutboundSpec(t, model.AttemptPlan{ProviderID: "openai", UpstreamModel: "gpt-image-1"})

	if !p.CanFastPath(rc, "openai") {
		t.Fatal("image request must pass CanFastPath (same wire, non-empty body, not embedding)")
	}
	if !p.CanZeroCopyPassthrough(rc, plan, "openai") {
		t.Fatal("image request must qualify for zero-copy passthrough (same wire + model match + no rewrite)")
	}
}

// TestImage_EmbeddingBodyDisqualifies is the contrast case called for in the
// task: setting EmbeddingBody flips CanFastPath to false even with an image
// body present, confirming the embedding gate still fires (regression guard).
func TestImage_EmbeddingBodyDisqualifies(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := imageRC("gpt-image-1")
	rc.EmbeddingBody = []byte(`{"input":"hi"}`)
	if p.CanFastPath(rc, "openai") {
		t.Fatal("an image request that also carries EmbeddingBody must NOT be fast-path eligible")
	}
}

// --- Part 2: response passthrough through the real transport -------------

// TestImage_Do_PassthroughJSONVerbatim is the end-to-end proof. A mock upstream
// stands in for /v1/images/generations and returns the OpenAI Images JSON.
// We assert:
//
//	① the request reaches the upstream at the /images/generations suffix
//	   (bindingspec runtime endpoint mapping, stamped on OutboundSpec);
//	② the request body forwarded upstream is the raw inbound body, unchanged
//	   (zero-copy — no convert/strip);
//	③ the response body returned by transport is byte-for-byte identical to
//	   what the upstream sent (not parsed as SSE, not re-serialized);
//	④ Content-Type is application/json and was preserved.
func TestImage_Do_PassthroughJSONVerbatim(t *testing.T) {
	var (
		receivedPath        string
		receivedBody        []byte
		receivedContentType string
	)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		receivedContentType = r.Header.Get("Content-Type")
		receivedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(openAIImageResponseBody))
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := imageRC("gpt-image-1")
	plan := withImageOutboundSpec(t, model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "sk-test",
		UpstreamModel: "gpt-image-1",
	})

	result := tr.Do(context.Background(), plan, rc)

	// ① endpoint suffix from bindingspec runtime mapping
	wantSuffix := "/v1" + imagePathTemplate(t) // PathPrefix + PathTemplate
	if receivedPath != wantSuffix {
		t.Errorf("① upstream path: got %q, want %q (images/generations endpoint)", receivedPath, wantSuffix)
	}
	if !strings.HasSuffix(receivedPath, "/images/generations") {
		t.Errorf("① upstream path must end with /images/generations, got %q", receivedPath)
	}

	// ② request body forwarded verbatim (zero-copy, no convert/strip)
	if string(receivedBody) != openAIImageRequestBody {
		t.Errorf("② request body was rewritten on the way to upstream.\n got: %s\nwant: %s", receivedBody, openAIImageRequestBody)
	}

	// transport-level success
	if !result.Success || result.StatusCode != http.StatusOK {
		t.Fatalf("expected success 200, got success=%v status=%d err=%v", result.Success, result.StatusCode, result.Error)
	}

	// ③ response body returned byte-for-byte (NOT parsed as SSE / re-serialized)
	if string(result.Body) != openAIImageResponseBody {
		t.Errorf("③ response body was not passed through verbatim.\n got: %s\nwant: %s", result.Body, openAIImageResponseBody)
	}

	// ④ Content-Type preserved as application/json, and the upstream saw json too
	if got := result.Headers["Content-Type"]; got != "application/json" {
		t.Errorf("④ response Content-Type: got %q, want application/json", got)
	}
	if receivedContentType != "application/json" {
		t.Errorf("④ request Content-Type to upstream: got %q, want application/json", receivedContentType)
	}
}

// TestImage_NotStream_NoSSEEntryPoint documents the structural reason image
// responses are never SSE-parsed: rc.Stream is false, so the executor invokes
// the non-streaming Do() path (which returns UpstreamResult.Body verbatim),
// not Stream() (the only path that runs the SSE converter). The image JSON has
// no `data:` framing, so even a stray SSE parse would find nothing — but the
// dispatch never reaches that code at all.
func TestImage_NotStream_NoSSEEntryPoint(t *testing.T) {
	rc := imageRC("gpt-image-1")
	if rc.Stream {
		t.Fatal("image request must not be marked as a stream (would route to SSE Stream() path)")
	}
}
