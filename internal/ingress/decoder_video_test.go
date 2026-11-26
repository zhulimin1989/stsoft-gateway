package ingress

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// ADR-0017: Ark video task-create is same-wire zero-copy passthrough on the
// native Ark wire protocol. The decoder parses `model` for routing, rejects
// callback_url (managed job mode is polling-only, §8), and stores the raw
// body verbatim for the fast path.

func TestDecodeVideoTaskCreateRequest_HappyPath(t *testing.T) {
	body := `{
		"model":"doubao-seedance-1-0-pro-250528",
		"content":[
			{"type":"text","text":"a red fox running through a snowy forest at dawn"},
			{"type":"image_url","image_url":{"url":"https://example.com/first-frame.png"}}
		],
		"duration":5,
		"resolution":"1080p",
		"ratio":"16:9",
		"generate_audio":true
	}`
	r := httptest.NewRequest("POST", "/api/v3/contents/generations/tasks", strings.NewReader(body))
	rc, raw, err := DecodeVideoTaskCreateRequest(r)
	if err != nil {
		t.Fatalf("DecodeVideoTaskCreateRequest: %v", err)
	}

	// Same-wire zero-copy passthrough — raw body returned verbatim and
	// stored on RawBody (NOT EmbeddingBody, which the fast-path excludes).
	if string(raw) != body {
		t.Errorf("raw body should be returned verbatim for downstream forwarding")
	}
	if string(rc.RawBody) != body {
		t.Errorf("rc.RawBody must hold the verbatim body for zero-copy passthrough")
	}
	if rc.EmbeddingBody != nil {
		t.Errorf("rc.EmbeddingBody must stay nil (would exclude the request from the fast path)")
	}

	if rc.Model != "doubao-seedance-1-0-pro-250528" || rc.Hints.Model != "doubao-seedance-1-0-pro-250528" {
		t.Errorf("Model/Hints.Model wrong: %q / %q", rc.Model, rc.Hints.Model)
	}
	if rc.CallType != "video_generation" {
		t.Errorf("CallType = %q, want video_generation", rc.CallType)
	}
	if rc.InboundProtocol != "ark" {
		t.Errorf("InboundProtocol = %q, want ark", rc.InboundProtocol)
	}
	if rc.ResponseContract != model.ResponseContractVideoTask {
		t.Errorf("ResponseContract = %q, want video_task", rc.ResponseContract)
	}
	if rc.Stream {
		t.Errorf("Stream must be false — the Ark video task API has no streaming variant")
	}
	if rc.BodySize != len(body) {
		t.Errorf("BodySize = %d, want %d", rc.BodySize, len(body))
	}
}

func TestDecodeVideoTaskCreateRequest_MissingModel(t *testing.T) {
	body := `{"content":[{"type":"text","text":"a cat"}]}`
	r := httptest.NewRequest("POST", "/api/v3/contents/generations/tasks", strings.NewReader(body))
	_, _, err := DecodeVideoTaskCreateRequest(r)
	if err != model.ErrMissingModel {
		t.Errorf("err = %v, want ErrMissingModel", err)
	}
	if apiErr, ok := err.(*model.APIError); ok && apiErr.HTTPStatus != 400 {
		t.Errorf("ErrMissingModel status = %d, want 400", apiErr.HTTPStatus)
	}
}

func TestDecodeVideoTaskCreateRequest_InvalidJSON(t *testing.T) {
	r := httptest.NewRequest("POST", "/api/v3/contents/generations/tasks", strings.NewReader("not-json"))
	_, _, err := DecodeVideoTaskCreateRequest(r)
	if err != model.ErrInvalidJSON {
		t.Errorf("err = %v, want ErrInvalidJSON", err)
	}
}

// ADR-0017 §8: the gateway runs Ark video in managed job mode — clients poll;
// upstream callbacks would bypass the gateway's job-id indirection and leak
// upstream task ids. A non-empty callback_url is rejected with a 400.
func TestDecodeVideoTaskCreateRequest_CallbackURLRejected(t *testing.T) {
	body := `{"model":"doubao-seedance-1-0-pro-250528","content":[{"type":"text","text":"a cat"}],"callback_url":"https://client.example.com/hook"}`
	r := httptest.NewRequest("POST", "/api/v3/contents/generations/tasks", strings.NewReader(body))
	_, _, err := DecodeVideoTaskCreateRequest(r)
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("err = %v (%T), want *model.APIError", err, err)
	}
	if apiErr.HTTPStatus != 400 {
		t.Errorf("status = %d, want 400", apiErr.HTTPStatus)
	}
	if !strings.Contains(apiErr.Message, "callback_url") {
		t.Errorf("message %q must mention callback_url so the client knows what to remove", apiErr.Message)
	}
}

// An explicitly empty callback_url carries no callback semantics — do not
// reject; forward verbatim (upstream treats empty as absent).
func TestDecodeVideoTaskCreateRequest_EmptyCallbackURLAllowed(t *testing.T) {
	body := `{"model":"doubao-seedance-1-0-pro-250528","content":[{"type":"text","text":"a cat"}],"callback_url":""}`
	r := httptest.NewRequest("POST", "/api/v3/contents/generations/tasks", strings.NewReader(body))
	_, _, err := DecodeVideoTaskCreateRequest(r)
	if err != nil {
		t.Fatalf("empty callback_url must be allowed, got %v", err)
	}
}

// TestVideoTaskCreateDecoder_RegistryWiring pins the decoder's static facts
// and asserts DefaultDecoderRegistry mounts it on the expected pattern.
func TestVideoTaskCreateDecoder_RegistryWiring(t *testing.T) {
	var d InboundDecoder = videoTaskCreateDecoder{}
	if got := d.Pattern(); got != "POST /api/v3/contents/generations/tasks" {
		t.Errorf("Pattern() = %q", got)
	}
	if got := d.InboundProtocol(); got != "ark" {
		t.Errorf("InboundProtocol() = %q, want ark", got)
	}
	if got := d.EndpointApiType(); got != "ark" {
		t.Errorf("EndpointApiType() = %q, want ark", got)
	}
	if got := d.Capability(); got != bindingspec.CapabilityVideoGeneration {
		t.Errorf("Capability() = %q, want %q", got, bindingspec.CapabilityVideoGeneration)
	}
	if got := d.RequestContract(); got != bindingspec.ContractArkVideoTaskCreate {
		t.Errorf("RequestContract() = %q, want %q", got, bindingspec.ContractArkVideoTaskCreate)
	}

	reg := DefaultDecoderRegistry()
	var found InboundDecoder
	reg.Each(func(dec InboundDecoder) {
		if dec.Pattern() == "POST /api/v3/contents/generations/tasks" {
			found = dec
		}
	})
	if found == nil {
		t.Fatal("DefaultDecoderRegistry() must register POST /api/v3/contents/generations/tasks")
	}
	if _, ok := found.(videoTaskCreateDecoder); !ok {
		t.Fatalf("POST /api/v3/contents/generations/tasks mapped to %T, want videoTaskCreateDecoder", found)
	}
}

// TestServer_VideoTaskCreateRouteRegistered verifies the route is mounted on
// the mux (not 404). Mirrors TestServer_ImageGenerationRouteRegistered.
func TestServer_VideoTaskCreateRouteRegistered(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	body := `{"model":"doubao-seedance-1-0-pro-250528","content":[{"type":"text","text":"a cat"}]}`
	req := httptest.NewRequest("POST", "/api/v3/contents/generations/tasks", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Mux().ServeHTTP(w, req)
	if w.Code == 404 {
		t.Fatalf("POST /api/v3/contents/generations/tasks route missing — got 404")
	}
}
