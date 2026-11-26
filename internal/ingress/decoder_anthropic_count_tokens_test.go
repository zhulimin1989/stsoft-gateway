package ingress

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecodeAnthropicCountTokensRequest_HappyPath(t *testing.T) {
	body := `{
		"model":"claude-3-5-sonnet-20241022",
		"messages":[
			{"role":"user","content":"Hello world"}
		]
	}`
	r := httptest.NewRequest("POST", "/v1/messages/count_tokens", strings.NewReader(body))
	rc, raw, err := DecodeAnthropicCountTokensRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != body {
		t.Errorf("raw body must round-trip verbatim for upstream passthrough")
	}
	if len(rc.CountTokensBody) == 0 {
		t.Fatal("CountTokensBody must be populated")
	}
	if string(rc.CountTokensBody) != body {
		t.Errorf("CountTokensBody mismatch")
	}
	if rc.InboundProtocol != "anthropic" {
		t.Errorf("InboundProtocol = %q, want anthropic", rc.InboundProtocol)
	}
	if rc.ResponseContract != model.ResponseContractCountTokens {
		t.Errorf("ResponseContract = %q, want count_tokens", rc.ResponseContract)
	}
	if rc.CallType != "count_tokens" {
		t.Errorf("CallType = %q, want count_tokens", rc.CallType)
	}
	if rc.Model != "claude-3-5-sonnet-20241022" || rc.Hints.Model != "claude-3-5-sonnet-20241022" {
		t.Errorf("model/hints wrong")
	}
}

func TestDecodeAnthropicCountTokensRequest_WithToolsAndSystem(t *testing.T) {
	body := `{
		"model":"claude-opus-4-6",
		"system":"You are a helpful assistant.",
		"messages":[{"role":"user","content":"hi"}],
		"tools":[{"name":"get_weather","input_schema":{}}]
	}`
	r := httptest.NewRequest("POST", "/v1/messages/count_tokens", strings.NewReader(body))
	rc, _, err := DecodeAnthropicCountTokensRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	// Body should be preserved verbatim including system + tools fields
	// — these affect the token count and must reach the upstream intact.
	if !strings.Contains(string(rc.CountTokensBody), `"tools":[`) {
		t.Errorf("tools array dropped from forwarded body")
	}
	if !strings.Contains(string(rc.CountTokensBody), `"system":"You are a helpful assistant."`) {
		t.Errorf("system field dropped from forwarded body")
	}
}

func TestDecodeAnthropicCountTokensRequest_MissingModel(t *testing.T) {
	body := `{"messages":[{"role":"user","content":"hi"}]}`
	r := httptest.NewRequest("POST", "/v1/messages/count_tokens", strings.NewReader(body))
	_, _, err := DecodeAnthropicCountTokensRequest(r)
	if err != model.ErrMissingModel {
		t.Errorf("err = %v, want ErrMissingModel", err)
	}
}

func TestDecodeAnthropicCountTokensRequest_MissingMessages(t *testing.T) {
	for _, body := range []string{
		`{"model":"claude-3-5-sonnet"}`,                  // absent
		`{"model":"claude-3-5-sonnet","messages":[]}`,    // empty
	} {
		r := httptest.NewRequest("POST", "/v1/messages/count_tokens", strings.NewReader(body))
		_, _, err := DecodeAnthropicCountTokensRequest(r)
		apiErr, ok := err.(*model.APIError)
		if !ok {
			t.Fatalf("err type = %T for body %s", err, body)
		}
		if apiErr.Code != "missing_messages" {
			t.Errorf("code = %q for body %s", apiErr.Code, body)
		}
	}
}

func TestDecodeAnthropicCountTokensRequest_InvalidJSON(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/messages/count_tokens", strings.NewReader("not-json"))
	_, _, err := DecodeAnthropicCountTokensRequest(r)
	if err != model.ErrInvalidJSON {
		t.Errorf("err = %v, want ErrInvalidJSON", err)
	}
}

// Route registration sanity — POST /v1/messages/count_tokens must not 404
// after DefaultDecoderRegistry registers anthropicCountTokensDecoder.
func TestServer_AnthropicCountTokensRouteRegistered(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	body := `{"model":"claude-3-5-sonnet","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/messages/count_tokens", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Mux().ServeHTTP(w, req)

	if w.Code == 404 {
		t.Fatalf("POST /v1/messages/count_tokens route missing — got 404")
	}
}
