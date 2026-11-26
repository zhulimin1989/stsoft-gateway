package ingress

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/response"
)

func TestDecodeImageGenerationRequest_HappyPath(t *testing.T) {
	body := `{
		"model":"gpt-image-1",
		"prompt":"a watercolor fox in a snowy forest",
		"n":3,
		"size":"1024x1024",
		"quality":"high",
		"response_format":"b64_json"
	}`
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
	rc, raw, err := DecodeImageGenerationRequest(r)
	if err != nil {
		t.Fatalf("DecodeImageGenerationRequest: %v", err)
	}

	// ADR-0013: same-wire zero-copy passthrough — raw body returned verbatim
	// and stored on RawBody (NOT EmbeddingBody, which the fast-path excludes).
	if string(raw) != body {
		t.Errorf("raw body should be returned verbatim for downstream forwarding")
	}
	if string(rc.RawBody) != body {
		t.Errorf("rc.RawBody must hold the verbatim body for zero-copy passthrough")
	}
	if rc.EmbeddingBody != nil {
		t.Errorf("rc.EmbeddingBody must stay nil (would exclude the request from the fast path)")
	}

	if rc.Model != "gpt-image-1" || rc.Hints.Model != "gpt-image-1" {
		t.Errorf("Model/Hints.Model wrong: %q / %q", rc.Model, rc.Hints.Model)
	}
	if rc.CallType != "image_generation" {
		t.Errorf("CallType = %q, want image_generation", rc.CallType)
	}
	if rc.InboundProtocol != "openai" {
		t.Errorf("InboundProtocol = %q, want openai", rc.InboundProtocol)
	}
	if rc.ResponseContract != model.ResponseContractImageGeneration {
		t.Errorf("ResponseContract = %q, want image_generation", rc.ResponseContract)
	}
	if rc.BodySize != len(body) {
		t.Errorf("BodySize = %d, want %d", rc.BodySize, len(body))
	}
	if rc.MessageCount != 3 {
		t.Errorf("MessageCount = %d, want 3 (from n)", rc.MessageCount)
	}
	if rc.RequestedImageCount != 3 {
		t.Errorf("RequestedImageCount = %d, want 3", rc.RequestedImageCount)
	}
	if rc.RequestedImageSize != "1024x1024" {
		t.Errorf("RequestedImageSize = %q, want 1024x1024", rc.RequestedImageSize)
	}
	if rc.RequestedImageQuality != "high" {
		t.Errorf("RequestedImageQuality = %q, want high", rc.RequestedImageQuality)
	}

	// Exercise the narrow real pipeline from the decoded request context
	// through response metering to the serialized UsageEvent payload.
	rc.Capability = model.CapabilityImageGeneration
	rc.StatusCode = 200
	response.ExtractUsage([]byte(`{
		"created":1700000000,
		"data":[
			{"b64_json":"first","size":"1024x1024"},
			{"b64_json":"second","size":"1024x1024"},
			{"b64_json":"third","size":"1024x1024"}
		]
	}`), rc)
	wire, err := json.Marshal(observe.BuildUsageEvent(rc))
	if err != nil {
		t.Fatalf("marshal UsageEvent: %v", err)
	}
	var event struct {
		CallType         string            `json:"call_type"`
		PromptTokens     int               `json:"prompt_tokens"`
		CompletionTokens int               `json:"completion_tokens"`
		TotalTokens      int               `json:"total_tokens"`
		TokenSource      string            `json:"token_source"`
		TokenExtras      map[string]int64  `json:"token_extras"`
		VendorExtras     map[string]string `json:"vendor_extras"`
	}
	if err := json.Unmarshal(wire, &event); err != nil {
		t.Fatalf("unmarshal UsageEvent wire payload: %v", err)
	}
	if event.CallType != "image_generation" || event.TokenSource != "image_count" {
		t.Errorf("event identity = call_type %q token_source %q, want image_generation/image_count",
			event.CallType, event.TokenSource)
	}
	if event.TokenExtras["image_count"] != 3 {
		t.Errorf("token_extras.image_count = %d, want 3", event.TokenExtras["image_count"])
	}
	if event.VendorExtras["requested_size"] != "1024x1024" ||
		event.VendorExtras["requested_quality"] != "high" ||
		event.VendorExtras["effective_size"] != "1024x1024" {
		t.Errorf("image dimensions missing from UsageEvent: %#v", event.VendorExtras)
	}
	if event.PromptTokens != 0 || event.CompletionTokens != 0 || event.TotalTokens != 0 {
		t.Errorf("image token counters = %d/%d/%d, want all zero",
			event.PromptTokens, event.CompletionTokens, event.TotalTokens)
	}
	t.Logf("UsageEvent=%s", wire)
}

func TestDecodeImageGenerationRequest_NDefaultsToOne(t *testing.T) {
	body := `{"model":"gpt-image-1","prompt":"a cat"}`
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
	rc, _, err := DecodeImageGenerationRequest(r)
	if err != nil {
		t.Fatalf("DecodeImageGenerationRequest: %v", err)
	}
	if rc.MessageCount != 1 {
		t.Errorf("MessageCount = %d, want 1 (n absent → default)", rc.MessageCount)
	}
	if rc.RequestedImageCount != 1 {
		t.Errorf("RequestedImageCount = %d, want 1 (n absent → default)", rc.RequestedImageCount)
	}
	if rc.RequestedImageSize != "" || rc.RequestedImageQuality != "" {
		t.Errorf("omitted dimensions must stay empty, got size=%q quality=%q",
			rc.RequestedImageSize, rc.RequestedImageQuality)
	}
}

func TestDecodeImageGenerationRequest_MissingModel(t *testing.T) {
	body := `{"prompt":"a cat","n":1}`
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
	_, _, err := DecodeImageGenerationRequest(r)
	if err != model.ErrMissingModel {
		t.Errorf("err = %v, want ErrMissingModel", err)
	}
	if apiErr, ok := err.(*model.APIError); ok && apiErr.HTTPStatus != 400 {
		t.Errorf("ErrMissingModel status = %d, want 400", apiErr.HTTPStatus)
	}
}

func TestDecodeImageGenerationRequest_InvalidJSON(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader("not-json"))
	_, _, err := DecodeImageGenerationRequest(r)
	if err != model.ErrInvalidJSON {
		t.Errorf("err = %v, want ErrInvalidJSON", err)
	}
}

// TestImageGenerationDecoder_RegistryWiring pins the decoder's static facts
// and asserts DefaultDecoderRegistry mounts it on the expected pattern.
func TestImageGenerationDecoder_RegistryWiring(t *testing.T) {
	var d InboundDecoder = imageGenerationDecoder{}
	if got := d.Pattern(); got != "POST /v1/images/generations" {
		t.Errorf("Pattern() = %q", got)
	}
	if got := d.InboundProtocol(); got != "openai" {
		t.Errorf("InboundProtocol() = %q, want openai", got)
	}
	if got := d.EndpointApiType(); got != "openai" {
		t.Errorf("EndpointApiType() = %q, want openai", got)
	}
	if got := d.Capability(); got != bindingspec.CapabilityImageGeneration {
		t.Errorf("Capability() = %q, want %q", got, bindingspec.CapabilityImageGeneration)
	}
	if got := d.RequestContract(); got != bindingspec.ContractImageGenerations {
		t.Errorf("RequestContract() = %q, want %q", got, bindingspec.ContractImageGenerations)
	}

	reg := DefaultDecoderRegistry()
	var found InboundDecoder
	reg.Each(func(dec InboundDecoder) {
		if dec.Pattern() == "POST /v1/images/generations" {
			found = dec
		}
	})
	if found == nil {
		t.Fatal("DefaultDecoderRegistry() must register POST /v1/images/generations")
	}
	if _, ok := found.(imageGenerationDecoder); !ok {
		t.Fatalf("POST /v1/images/generations mapped to %T, want imageGenerationDecoder", found)
	}
}

// TestServer_ImageGenerationRouteRegistered verifies the route is mounted on
// the mux (not 404). Mirrors TestServer_RerankRouteRegistered.
func TestServer_ImageGenerationRouteRegistered(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	body := `{"model":"gpt-image-1","prompt":"a cat"}`
	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Mux().ServeHTTP(w, req)
	if w.Code == 404 {
		t.Fatalf("POST /v1/images/generations route missing — got 404")
	}
}
