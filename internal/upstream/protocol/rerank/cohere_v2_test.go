package rerank

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestCohereV2_URL_Auth_BodyShape(t *testing.T) {
	a := NewCohereV2()
	topN := 3
	maxTok := 512
	rt := true
	req := &model.RerankRequest{
		Model:           "rerank-v3.5",
		Query:           "What is the capital of the United States?",
		Documents:       []string{"Carson City is the capital of Nevada.", "Washington D.C. is the capital of the US."},
		TopN:            &topN,
		MaxTokensPerDoc: &maxTok,
		ReturnDocuments: &rt,
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://api.cohere.com",
		UpstreamModel: "rerank-v4.0-fast",
		APIKey:        "co-test",
	}
	httpReq, err := a.BuildRerankRequest(plan, req)
	if err != nil {
		t.Fatalf("BuildRerankRequest: %v", err)
	}
	if want := "https://api.cohere.com/v2/rerank"; httpReq.URL.String() != want {
		t.Errorf("url = %q, want %q", httpReq.URL.String(), want)
	}
	if got := httpReq.Header.Get("Authorization"); got != "Bearer co-test" {
		t.Errorf("auth = %q", got)
	}

	body, _ := io.ReadAll(httpReq.Body)
	var sent map[string]any
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent["model"] != "rerank-v4.0-fast" {
		t.Errorf("plan.UpstreamModel must win, got body.model = %v", sent["model"])
	}
	if sent["query"] != req.Query {
		t.Errorf("query lost: %v", sent["query"])
	}
	docs, _ := sent["documents"].([]any)
	if len(docs) != 2 {
		t.Errorf("documents wrong: %v", docs)
	}
	if sent["top_n"].(float64) != 3 {
		t.Errorf("top_n = %v, want 3", sent["top_n"])
	}
	if sent["max_tokens_per_doc"].(float64) != 512 {
		t.Errorf("max_tokens_per_doc = %v, want 512", sent["max_tokens_per_doc"])
	}
	if sent["return_documents"].(bool) != true {
		t.Errorf("return_documents lost")
	}
}

// Omitting optional fields produces a clean wire (no zero values that
// Cohere might misinterpret — top_n: 0 would mean "return 0 results").
func TestCohereV2_OmitsUnsetOptionalFields(t *testing.T) {
	a := NewCohereV2()
	req := &model.RerankRequest{
		Model:     "rerank-v3.5",
		Query:     "q",
		Documents: []string{"a", "b"},
	}
	plan := model.AttemptPlan{
		BaseURL: "https://api.cohere.com", UpstreamModel: "rerank-v3.5", APIKey: "k",
	}
	httpReq, err := a.BuildRerankRequest(plan, req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(httpReq.Body)
	var sent map[string]any
	_ = json.Unmarshal(body, &sent)
	for _, key := range []string{"top_n", "max_tokens_per_doc", "return_documents"} {
		if _, has := sent[key]; has {
			t.Errorf("%q must NOT be in wire body when unset, got %v", key, sent[key])
		}
	}
}

func TestCohereV2_UsesOutboundSpec(t *testing.T) {
	a := NewCohereV2()
	req := &model.RerankRequest{
		Model:     "rerank-v3.5",
		Query:     "q",
		Documents: []string{"a", "b"},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://api.cohere.com",
		UpstreamModel: "rerank-v3.5",
		APIKey:        "co-test",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/v2",
			PathTemplate: "/rerank",
			AuthScheme:   "bearer",
		},
	}
	httpReq, err := a.BuildRerankRequest(plan, req)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://api.cohere.com/v2/rerank"; httpReq.URL.String() != want {
		t.Fatalf("url=%q, want %q", httpReq.URL.String(), want)
	}
	if got := httpReq.Header.Get("Authorization"); got != "Bearer co-test" {
		t.Fatalf("Authorization=%q, want Bearer co-test", got)
	}
}

func TestCohereV2_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewCohereV2()
	req := &model.RerankRequest{
		Model:     "rerank-v3.5",
		Query:     "q",
		Documents: []string{"a", "b"},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://api.cohere.com",
		UpstreamModel: "rerank-v3.5",
		APIKey:        "co-test",
	}
	httpReq, err := a.BuildRerankRequest(plan, req)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://api.cohere.com/v2/rerank"; httpReq.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", httpReq.URL.String(), want)
	}
}

func TestCohereV2_OutboundSpecSlashNormalization(t *testing.T) {
	a := NewCohereV2()
	req := &model.RerankRequest{
		Model:     "rerank-v3.5",
		Query:     "q",
		Documents: []string{"a", "b"},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://api.cohere.com/v2/",
		UpstreamModel: "rerank-v3.5",
		APIKey:        "co-test",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/v2/",
			PathTemplate: "/rerank",
		},
	}
	httpReq, err := a.BuildRerankRequest(plan, req)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://api.cohere.com/v2/rerank"; httpReq.URL.String() != want {
		t.Fatalf("url=%q, want normalized %q", httpReq.URL.String(), want)
	}
}

func TestCohereV2_ParseResponse(t *testing.T) {
	a := NewCohereV2()
	body := []byte(`{
		"id":"8f734bd2-2473-4f07-94e1-0d9f0e68ebfa",
		"results":[
			{"index":1,"relevance_score":0.918472,"document":{"text":"Washington D.C. is the capital of the US."}},
			{"index":0,"relevance_score":0.423156,"document":{"text":"Carson City is the capital of Nevada."}}
		],
		"meta":{"api_version":{"version":"2"},"billed_units":{"search_units":1}}
	}`)
	resp, err := a.ParseRerankResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ID != "8f734bd2-2473-4f07-94e1-0d9f0e68ebfa" {
		t.Errorf("id wrong: %q", resp.ID)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("results = %d", len(resp.Results))
	}
	// Cohere returns sorted DESC; we don't re-sort, just preserve.
	if resp.Results[0].Index != 1 || resp.Results[0].RelevanceScore != 0.918472 {
		t.Errorf("result[0] = %+v", resp.Results[0])
	}
	if resp.Results[0].Document != "Washington D.C. is the capital of the US." {
		t.Errorf("document text lost: %q", resp.Results[0].Document)
	}
	if resp.Usage.SearchUnits != 1 {
		t.Errorf("search_units = %d", resp.Usage.SearchUnits)
	}
}

func TestCohereV2_ParseResponse_WithoutDocuments(t *testing.T) {
	a := NewCohereV2()
	body := []byte(`{"id":"x","results":[{"index":0,"relevance_score":0.9}],"meta":{"api_version":{"version":"2"},"billed_units":{"search_units":1}}}`)
	resp, err := a.ParseRerankResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Results[0].Document != "" {
		t.Errorf("when return_documents=false, response should omit document text, got %q", resp.Results[0].Document)
	}
}

func TestCohereV2_Name(t *testing.T) {
	if got, want := NewCohereV2().Name(), "cohere_v2_rerank"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}
