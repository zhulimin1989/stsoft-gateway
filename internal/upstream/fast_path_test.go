package upstream

import (
	"io"
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// Fast path is no longer globally disable-able (GATEWAY_DISPATCH_FAST_PATH
// retired). Eligibility is purely per-request via CanFastPath/
// CanZeroCopyPassthrough — see TestFastPathPolicy_SameProtocolMatch and the
// CanZeroCopyPassthrough tests below.

func TestFastPathPolicy_SameProtocolMatch(t *testing.T) {
	p := DefaultFastPathPolicy()
	tests := []struct {
		inbound  string
		upstream string
		want     bool
	}{
		{"openai", "openai", true},
		{"anthropic", "anthropic", true},
		{"glm", "glm", true},
		{"openai", "anthropic", false}, // cross-protocol
		{"anthropic", "openai", false},
		{"openai", "glm", true}, // glm currently reuses openai-family wire shape
		{"glm", "openai", true}, // identity stays distinct; wire profile matches
		{"responses", "openai", false},
		{"gemini", "gemini", true},
		{"openai", "", false},
		{"", "openai", false},
	}
	for _, tt := range tests {
		t.Run(tt.inbound+"_to_"+tt.upstream, func(t *testing.T) {
			rc := &model.RequestContext{
				InboundProtocol: tt.inbound,
				RawBody:         []byte(`{}`),
			}
			got := p.CanFastPath(rc, tt.upstream)
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFastPathPolicy_RejectsEmbeddings(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"x"}`),
		EmbeddingBody:   []byte(`{"input":"hi"}`),
	}
	if p.CanFastPath(rc, "openai") {
		t.Error("fast path must not apply to embedding requests")
	}
}

func TestFastPathPolicy_RejectsEmptyRawBody(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         nil,
	}
	if p.CanFastPath(rc, "openai") {
		t.Error("fast path requires non-empty raw body")
	}
}

// TestCanZeroCopyPassthrough exercises the additional content-level checks
// applied on top of CanFastPath: model match and the explicit
// rc.RequiresUpstreamBodyRewrite flag set by the ingress decoder.
// These two together gate the actual zero-copy forward.
func TestCanZeroCopyPassthrough(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	p := DefaultFastPathPolicy()
	tests := []struct {
		name                string
		hintsModel          string
		upstreamMdl         string
		body                string
		requiresBodyRewrite bool
		want                bool
	}{
		{
			name:        "model matches and no internal fields",
			hintsModel:  "gpt-4o",
			upstreamMdl: "gpt-4o",
			body:        `{"model":"gpt-4o","messages":[]}`,
			want:        true,
		},
		{
			name:        "model rename needed - bail out",
			hintsModel:  "gpt-4o-logical",
			upstreamMdl: "gpt-4o-2024-08-06",
			body:        `{"model":"gpt-4o-logical","messages":[]}`,
			want:        false,
		},
		{
			name:                "RequiresUpstreamBodyRewrite=true (metadata present) - bail out",
			hintsModel:          "gpt-4o",
			upstreamMdl:         "gpt-4o",
			body:                `{"model":"gpt-4o","metadata":{"x":"y"},"messages":[]}`,
			requiresBodyRewrite: true,
			want:                false,
		},
		{
			name:                "RequiresUpstreamBodyRewrite=true (tags present) - bail out",
			hintsModel:          "gpt-4o",
			upstreamMdl:         "gpt-4o",
			body:                `{"model":"gpt-4o","tags":["a"],"messages":[]}`,
			requiresBodyRewrite: true,
			want:                false,
		},
		{
			name:                "responses native passthrough ignores rewrite flag",
			hintsModel:          "gpt-4o",
			upstreamMdl:         "gpt-4o",
			body:                `{"model":"gpt-4o","input":"hi","reasoning":{"effort":"high"}}`,
			requiresBodyRewrite: true,
			want:                true,
		},
		{
			name:        "empty hints model - bail out",
			hintsModel:  "",
			upstreamMdl: "gpt-4o",
			body:        `{"model":"gpt-4o","messages":[]}`,
			want:        false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := &model.RequestContext{
				InboundProtocol:             "openai",
				RawBody:                     []byte(tt.body),
				Hints:                       model.RoutingHints{Model: tt.hintsModel},
				RequiresUpstreamBodyRewrite: tt.requiresBodyRewrite,
			}
			upstreamProto := "openai"
			if tt.name == "responses native passthrough ignores rewrite flag" {
				rc.InboundProtocol = "responses"
				upstreamProto = "openai_responses"
			}
			plan := withOpenAIOutboundSpec(model.AttemptPlan{UpstreamModel: tt.upstreamMdl})
			got := p.CanZeroCopyPassthrough(rc, plan, upstreamProto)
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

// TestFastPath_OpenAIToOpenAI_MaxTokensForcesConvert pins BUG-1
// (2026-05-20): an OpenAI→OpenAI fast path must not zero-copy a body that
// still contains the legacy `max_tokens` field. The convert layer rewrites
// it to `max_completion_tokens`, but the fast path skips convert; modern
// OpenAI-series upstreams silently ignore `max_tokens` and truncation
// fails. See docs/2026-05-20-fast-path-max-tokens-bug.md.
func TestFastPath_OpenAIToOpenAI_MaxTokensForcesConvert(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"max_tokens":20}`),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", UpstreamModel: "gpt-4o"})
	if p.CanZeroCopyPassthrough(rc, plan, "openai") {
		t.Error("OpenAI→OpenAI fast path must disable zero-copy when body still has max_tokens (needs rewrite to max_completion_tokens)")
	}
}

// TestFastPath_OpenAIToOpenAI_NoMaxTokens_StillEligible guards against the
// max_tokens rewrite gate being too greedy — bodies without that field must
// still take the zero-copy fast path.
func TestFastPath_OpenAIToOpenAI_NoMaxTokens_StillEligible(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", UpstreamModel: "gpt-4o"})
	if !p.CanZeroCopyPassthrough(rc, plan, "openai") {
		t.Error("OpenAI→OpenAI without max_tokens must remain fast-path eligible")
	}
}

// TestFastPath_AnthropicToAnthropic_MaxTokens_StillEligible: Anthropic's
// wire schema keeps `max_tokens` as the native field, so an
// anthropic→anthropic same-protocol fast path with max_tokens must still
// zero-copy. The BUG-1 gate is scoped to the OpenAI family.
func TestFastPath_AnthropicToAnthropic_MaxTokens_StillEligible(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "anthropic",
		RawBody:         []byte(`{"model":"claude-3-5-sonnet","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`),
		Hints:           model.RoutingHints{Model: "claude-3-5-sonnet"},
	}
	// G4 P1: the plan's OutboundSpec must be coherent with the upstream
	// protocol argument (in production the argument IS derived from the
	// spec). The old fixture stapled an openai spec onto an "anthropic"
	// protocol string; once the max_tokens trigger keys off the
	// spec-derived vendor behavior key, that incoherent pair would
	// spuriously trip the OpenAI-family gate.
	plan := withAnthropicOutboundSpec(model.AttemptPlan{ProviderID: "anthropic", UpstreamModel: "claude-3-5-sonnet"})
	if !p.CanZeroCopyPassthrough(rc, plan, "anthropic") {
		t.Error("Anthropic→Anthropic with max_tokens must remain fast-path eligible (max_tokens is the native field)")
	}
}

// Protocol is now strict planner output: transport reads OutboundSpec, not
// providerID/providerprofile fallbacks.
func TestUpstreamProtocolFromPlan(t *testing.T) {
	tests := []struct {
		name string
		plan model.AttemptPlan
		want string
	}{
		{"openai", withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai"}), "openai"},
		{"anthropic", withAnthropicOutboundSpec(model.AttemptPlan{ProviderID: "anthropic"}), "anthropic"},
		{"missing_outbound_spec", model.AttemptPlan{ProviderID: "openai"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := upstreamProtocolFromPlan(tt.plan); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRawRequestAdapter_Implementations confirms which adapters implement
// the optional RawRequestAdapter interface so the fast path can dispatch
// through them. Gemini qualifies via a transport-level special path because
// its stream flag lives in the URL action, not the body.
func TestRawRequestAdapter_Implementations(t *testing.T) {
	cases := []struct {
		name    string
		adapter RequestAdapter
		want    bool
	}{
		{"openai", chat.NewOpenAI(), true},
		{"anthropic", chat.NewAnthropic(), true},
		{"doubao", chat.NewDoubao(), true},
		{"zhipu", chat.NewZhipu(), true},
		{"azure", chat.NewAzure(), true},
		{"gemini", chat.NewGemini(), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := tc.adapter.(RawRequestAdapter)
			if ok != tc.want {
				t.Errorf("%s implements RawRequestAdapter: got %v, want %v", tc.name, ok, tc.want)
			}
		})
	}
}

func TestOpenAIRawRequestProducesSameURL(t *testing.T) {
	a := chat.NewOpenAI()
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.example.com",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-test",
		AuthType:      "bearer",
	})
	body := []byte(`{"model":"gpt-4o","messages":[]}`)

	req, err := a.BuildRequestRaw(plan, body)
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != "https://api.example.com/v1/chat/completions" {
		t.Errorf("unexpected URL: %s", req.URL.String())
	}
	if req.Header.Get("Authorization") != "Bearer sk-test" {
		t.Errorf("unexpected auth header: %s", req.Header.Get("Authorization"))
	}
}

func TestAnthropicRawRequestProducesSameURL(t *testing.T) {
	a := chat.NewAnthropic()
	plan := withAnthropicOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-ant-test",
	})
	body := []byte(`{"model":"claude","max_tokens":1024,"messages":[]}`)

	req, err := a.BuildRequestRaw(plan, body)
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != "https://api.anthropic.com/v1/messages" {
		t.Errorf("unexpected URL: %s", req.URL.String())
	}
	if req.Header.Get("x-api-key") != "sk-ant-test" {
		t.Errorf("missing x-api-key header")
	}
	if req.Header.Get("anthropic-version") != "2023-06-01" {
		t.Errorf("missing anthropic-version header")
	}
}

func TestBuildUpstreamRequest_ResponsesNativePassthroughUsesRawBody(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := chat.NewOpenAIResponses()
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-test",
	})
	rc := &model.RequestContext{
		InboundProtocol: "responses",
		ResponsesMode:   model.ResponsesModeNativePassthrough,
		RawBody:         []byte(`{"model":"gpt-4o","input":"hi","reasoning":{"effort":"high"}}`),
		Std: &model.StandardRequest{
			Model:     "gpt-4o",
			Reasoning: &model.Reasoning{Effort: "high"},
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	body, _ := io.ReadAll(req.Body)
	if string(body) != string(rc.RawBody) {
		t.Fatalf("responses native path must preserve raw body.\n got: %s\nwant: %s", body, rc.RawBody)
	}
}

func TestBuildUpstreamRequest_GeminiRawPassthroughUsesRawBodyAndUpstreamModel(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := chat.NewGemini()
	plan := withGeminiOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "gemini-upstream",
		APIKey:        "gemini-secret",
	})
	rc := &model.RequestContext{
		InboundProtocol: "gemini",
		RawBody:         []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"weather"}}}]}]}`),
		Stream:          true,
		Hints:           model.RoutingHints{Model: "gemini-logical"},
		Std:             &model.StandardRequest{Model: "gemini-logical", Stream: true},
		GeminiNativeParts: model.GeminiNativeParts{
			RequiresPassthrough: true,
			Types:               []string{"functionCall"},
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	if req.URL.String() != "https://generativelanguage.googleapis.com/v1beta/models/gemini-upstream:streamGenerateContent" {
		t.Fatalf("URL=%q", req.URL.String())
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(body) != string(rc.RawBody) {
		t.Fatalf("Gemini raw path must preserve raw body.\n got: %s\nwant: %s", body, rc.RawBody)
	}
}

func TestBuildUpstreamRequest_GeminiNativePartsRejectConvertPath(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := chat.NewGemini()
	plan := withGeminiOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "gemini-upstream",
		APIKey:        "gemini-secret",
	})
	rc := &model.RequestContext{
		InboundProtocol:             "gemini",
		RawBody:                     []byte(`{"contents":[{"role":"model","parts":[{"functionResponse":{"name":"lookup","response":{"ok":true}}}]}]}`),
		RequiresUpstreamBodyRewrite: true,
		Hints:                       model.RoutingHints{Model: "gemini-logical"},
		Std:                         &model.StandardRequest{Model: "gemini-logical"},
		GeminiNativeParts: model.GeminiNativeParts{
			RequiresPassthrough: true,
			Types:               []string{"functionResponse"},
		},
	}

	_, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err == nil {
		t.Fatal("expected Gemini native parts convert-path reject")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("err type=%T, want *model.APIError", err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest || apiErr.Code != "gemini_native_parts_require_passthrough" {
		t.Fatalf("unexpected error: %+v", apiErr)
	}
	if len(rc.FieldDispositions) == 0 {
		t.Fatal("reject should record field disposition evidence")
	}
	got := rc.FieldDispositions[len(rc.FieldDispositions)-1]
	if got.Reason != "gemini_native_parts_require_passthrough" || got.ProtocolTo != bindingspec.OutboundGemini {
		t.Fatalf("unexpected disposition: %+v", got)
	}
}
