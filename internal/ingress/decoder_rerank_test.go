package ingress

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecodeRerankRequest_HappyPath(t *testing.T) {
	body := `{
		"model":"rerank-v3.5",
		"query":"What is the capital of the United States?",
		"documents":[
			"Carson City is the capital of Nevada.",
			"Washington D.C. is the capital of the US."
		],
		"top_n":2,
		"max_tokens_per_doc":512,
		"return_documents":true
	}`
	r := httptest.NewRequest("POST", "/v1/rerank", strings.NewReader(body))
	rc, raw, err := DecodeRerankRequest(r)
	if err != nil {
		t.Fatalf("DecodeRerankRequest: %v", err)
	}
	if string(raw) != body {
		t.Errorf("raw body should be returned verbatim for downstream forwarding")
	}
	if rc.RerankRequest == nil {
		t.Fatal("RerankRequest must be populated")
	}
	if rc.RerankRequest.Model != "rerank-v3.5" {
		t.Errorf("model = %q", rc.RerankRequest.Model)
	}
	if rc.RerankRequest.Query != "What is the capital of the United States?" {
		t.Errorf("query lost: %q", rc.RerankRequest.Query)
	}
	if len(rc.RerankRequest.Documents) != 2 {
		t.Errorf("documents = %d", len(rc.RerankRequest.Documents))
	}
	if rc.RerankRequest.TopN == nil || *rc.RerankRequest.TopN != 2 {
		t.Errorf("top_n = %+v", rc.RerankRequest.TopN)
	}
	if rc.RerankRequest.MaxTokensPerDoc == nil || *rc.RerankRequest.MaxTokensPerDoc != 512 {
		t.Errorf("max_tokens_per_doc lost")
	}
	if rc.RerankRequest.ReturnDocuments == nil || !*rc.RerankRequest.ReturnDocuments {
		t.Errorf("return_documents lost")
	}
	// Sanity: rc capability markers
	if rc.ResponseContract != model.ResponseContractRerank {
		t.Errorf("ResponseContract = %q, want rerank", rc.ResponseContract)
	}
	if rc.CallType != "rerank" {
		t.Errorf("CallType = %q, want rerank", rc.CallType)
	}
	if rc.Model != "rerank-v3.5" || rc.Hints.Model != "rerank-v3.5" {
		t.Errorf("Model/Hints.Model wrong")
	}
}

func TestDecodeRerankRequest_MissingModel(t *testing.T) {
	body := `{"query":"q","documents":["a"]}`
	r := httptest.NewRequest("POST", "/v1/rerank", strings.NewReader(body))
	_, _, err := DecodeRerankRequest(r)
	if err != model.ErrMissingModel {
		t.Errorf("err = %v, want ErrMissingModel", err)
	}
}

func TestDecodeRerankRequest_MissingQuery(t *testing.T) {
	body := `{"model":"rerank-v3.5","documents":["a"]}`
	r := httptest.NewRequest("POST", "/v1/rerank", strings.NewReader(body))
	_, _, err := DecodeRerankRequest(r)
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("err type = %T, want *APIError", err)
	}
	if apiErr.Code != "missing_query" {
		t.Errorf("code = %q, want missing_query", apiErr.Code)
	}
	if apiErr.HTTPStatus != 400 {
		t.Errorf("status = %d", apiErr.HTTPStatus)
	}
}

func TestDecodeRerankRequest_MissingDocuments(t *testing.T) {
	for _, body := range []string{
		`{"model":"rerank-v3.5","query":"q"}`,        // documents absent
		`{"model":"rerank-v3.5","query":"q","documents":[]}`, // documents empty
	} {
		r := httptest.NewRequest("POST", "/v1/rerank", strings.NewReader(body))
		_, _, err := DecodeRerankRequest(r)
		apiErr, ok := err.(*model.APIError)
		if !ok {
			t.Fatalf("err type = %T for body %s", err, body)
		}
		if apiErr.Code != "missing_documents" {
			t.Errorf("code = %q for body %s", apiErr.Code, body)
		}
	}
}

func TestDecodeRerankRequest_InvalidJSON(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/rerank", strings.NewReader("not-json"))
	_, _, err := DecodeRerankRequest(r)
	if err != model.ErrInvalidJSON {
		t.Errorf("err = %v, want ErrInvalidJSON", err)
	}
}

// Verify the route is registered + decoder runs (returns 501 today since
// dispatch isn't wired). This pins the "/v1/rerank exists" invariant.
func TestServer_RerankRouteRegistered(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	body := `{"model":"rerank-v3.5","query":"q","documents":["a"]}`
	req := httptest.NewRequest("POST", "/v1/rerank", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Mux().ServeHTTP(w, req)

	// Without auth chain + dispatcher this hits the 501 not_implemented
	// path that PR-18 added (dispatch wire-up is pending). What matters
	// here is the route was found (not 404).
	if w.Code == 404 {
		t.Fatalf("POST /v1/rerank route missing — got 404")
	}
}
