package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestPrepareOpenAIStreamingUsageRequest_ClientPreferenceMatrix(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		streamOption json.RawMessage
		wantSuppress bool
	}{
		{name: "absent", body: `{"model":"gpt-4o","stream":true}`, wantSuppress: true},
		{name: "empty object", body: `{"model":"gpt-4o","stream":true,"stream_options":{}}`, streamOption: json.RawMessage(`{}`), wantSuppress: true},
		{name: "explicit false", body: `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":false,"vendor_flag":"keep"}}`, streamOption: json.RawMessage(`{"include_usage":false,"vendor_flag":"keep"}`), wantSuppress: true},
		{name: "explicit true", body: `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true}}`, streamOption: json.RawMessage(`{"include_usage":true}`), wantSuppress: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, "http://up.test/v1/chat/completions", strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			rc := &model.RequestContext{
				Stream:          true,
				InboundProtocol: "openai",
				RequestContract: "chat_completions",
				Std: &model.StandardRequest{
					Stream:        true,
					StreamOptions: tt.streamOption,
				},
			}
			plan := withOpenAIOutboundSpec(model.AttemptPlan{})
			plan.OutboundSpec.StreamingUsageSupport = model.StreamingUsageSupportSupported

			suppress, err := prepareOpenAIStreamingUsageRequest(req, plan, rc)
			if err != nil {
				t.Fatalf("prepareOpenAIStreamingUsageRequest: %v", err)
			}
			if suppress != tt.wantSuppress {
				t.Fatalf("suppress=%v, want %v", suppress, tt.wantSuppress)
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Fatalf("decode shaped body: %v body=%s", err, body)
			}
			var streamOptions map[string]any
			if err := json.Unmarshal(wire["stream_options"], &streamOptions); err != nil {
				t.Fatalf("decode stream_options: %v body=%s", err, body)
			}
			if streamOptions["include_usage"] != true {
				t.Fatalf("include_usage=%v, want true; body=%s", streamOptions["include_usage"], body)
			}
			if tt.name == "explicit false" && streamOptions["vendor_flag"] != "keep" {
				t.Fatalf("unrelated stream_options field dropped: %+v", streamOptions)
			}
		})
	}
}

func TestPrepareOpenAIStreamingUsageRequest_SkipsRewriteWhenAlreadyTrue(t *testing.T) {
	original := []byte(`{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true}}`)
	req, err := http.NewRequest(http.MethodPost, "http://up.test/v1/chat/completions", bytes.NewReader(original))
	if err != nil {
		t.Fatal(err)
	}
	rc := &model.RequestContext{
		Stream: true, InboundProtocol: "openai", RequestContract: "chat_completions",
		Std: &model.StandardRequest{Stream: true, StreamOptions: json.RawMessage(`{"include_usage":true}`)},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{})
	plan.OutboundSpec.StreamingUsageSupport = model.StreamingUsageSupportSupported
	if _, err := prepareOpenAIStreamingUsageRequest(req, plan, rc); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("already-true include_usage was rewritten: got %s", got)
	}
}

func TestLooksLikeStreamOptionsReject(t *testing.T) {
	if !looksLikeStreamOptionsReject(400, []byte(`{"error":"unknown field stream_options"}`)) {
		t.Fatal("expected stream_options 400 to match")
	}
	if !looksLikeStreamOptionsReject(400, []byte(`include_usage not supported`)) {
		t.Fatal("expected include_usage 400 to match")
	}
	if looksLikeStreamOptionsReject(400, []byte(`invalid model`)) {
		t.Fatal("generic 400 must not match")
	}
	if looksLikeStreamOptionsReject(500, []byte(`stream_options`)) {
		t.Fatal("5xx must not match")
	}
}

func TestPrepareOpenAIStreamingUsageRequest_UnsupportedAndUnknownDoNotInject(t *testing.T) {
	for _, support := range []string{model.StreamingUsageSupportUnsupported, model.StreamingUsageSupportUnknown} {
		t.Run(support, func(t *testing.T) {
			original := []byte(`{"model":"gpt-4o","stream":true}`)
			req, err := http.NewRequest(http.MethodPost, "http://up.test/v1/chat/completions", bytes.NewReader(original))
			if err != nil {
				t.Fatal(err)
			}
			rc := &model.RequestContext{Stream: true, InboundProtocol: "openai", RequestContract: "chat_completions", Std: &model.StandardRequest{Stream: true}}
			plan := withOpenAIOutboundSpec(model.AttemptPlan{})
			plan.OutboundSpec.StreamingUsageSupport = support

			_, err = prepareOpenAIStreamingUsageRequest(req, plan, rc)
			if err != nil {
				t.Fatalf("prepareOpenAIStreamingUsageRequest: %v", err)
			}
			got, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, original) {
				t.Fatalf("unsupported/unknown request mutated: got %s want %s", got, original)
			}
		})
	}
}

func TestShouldForceOpenAIStreamingUsage_OpenAIWireIgnoresPathTemplate(t *testing.T) {
	rc := &model.RequestContext{Stream: true}
	cases := []struct {
		name     string
		protocol string
		path     string
		support  string
		want     bool
	}{
		{name: "openai official", protocol: bindingspec.OutboundOpenAI, path: "/chat/completions", support: model.StreamingUsageSupportSupported, want: true},
		{name: "doubao ark v3", protocol: bindingspec.OutboundDoubaoArk, path: "/api/v3/chat/completions", support: model.StreamingUsageSupportSupported, want: true},
		{name: "glm paas v4", protocol: bindingspec.OutboundGLM, path: "/api/paas/v4/chat/completions", support: model.StreamingUsageSupportSupported, want: true},
		{name: "azure", protocol: bindingspec.OutboundAzureOpenAI, path: "/openai/deployments/{model}/chat/completions", support: model.StreamingUsageSupportSupported, want: true},
		{name: "responses native not openai wire", protocol: bindingspec.OutboundOpenAIResponses, path: "/responses", support: model.StreamingUsageSupportSupported, want: false},
		{name: "doubao unknown support", protocol: bindingspec.OutboundDoubaoArk, path: "/api/v3/chat/completions", support: model.StreamingUsageSupportUnknown, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := model.AttemptPlan{OutboundSpec: &model.OutboundSpec{
				OutboundProtocol:      tc.protocol,
				PathTemplate:          tc.path,
				StreamingUsageSupport: tc.support,
			}}
			if got := shouldForceOpenAIStreamingUsage(plan, rc); got != tc.want {
				t.Fatalf("shouldForce=%v want %v protocol=%s path=%s", got, tc.want, tc.protocol, tc.path)
			}
		})
	}
}

func TestPrepareOpenAIStreamingUsageRequest_InjectsOnDoubaoPath(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "http://ark.test/api/v3/chat/completions", strings.NewReader(`{"model":"doubao-pro","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	rc := &model.RequestContext{Stream: true, InboundProtocol: "openai", RequestContract: "chat_completions", Std: &model.StandardRequest{Stream: true}}
	plan := model.AttemptPlan{OutboundSpec: &model.OutboundSpec{
		OutboundProtocol:      bindingspec.OutboundDoubaoArk,
		PathTemplate:          "/api/v3/chat/completions",
		StreamingUsageSupport: model.StreamingUsageSupportSupported,
	}}
	if _, err := prepareOpenAIStreamingUsageRequest(req, plan, rc); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"include_usage":true`)) {
		t.Fatalf("doubao path must receive include_usage; body=%s", body)
	}
}

func TestFilterOpenAIUsageForClient(t *testing.T) {
	t.Run("usage only frame is consumed", func(t *testing.T) {
		event := []byte("data: {\"id\":\"x\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		got, consumed, err := filterOpenAIUsageForClient(event)
		if err != nil {
			t.Fatal(err)
		}
		if !consumed || len(got) != 0 {
			t.Fatalf("usage-only frame got=%q consumed=%v, want consumed empty frame", got, consumed)
		}
	})

	t.Run("mixed frame keeps choices and removes usage", func(t *testing.T) {
		event := []byte("data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		got, consumed, err := filterOpenAIUsageForClient(event)
		if err != nil {
			t.Fatal(err)
		}
		if consumed {
			t.Fatalf("mixed frame must be forwarded, got consumed")
		}
		if bytes.Contains(got, []byte(`"usage"`)) || !bytes.Contains(got, []byte(`"finish_reason":"stop"`)) {
			t.Fatalf("mixed frame filter got %s", got)
		}
	})

	t.Run("mixed frame removes explicit null usage", func(t *testing.T) {
		event := []byte("data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}],\"usage\":null}\n\n")
		got, consumed, err := filterOpenAIUsageForClient(event)
		if err != nil {
			t.Fatal(err)
		}
		if consumed || bytes.Contains(got, []byte(`"usage"`)) || !bytes.Contains(got, []byte(`"content":"ok"`)) {
			t.Fatalf("null usage filter got=%s consumed=%v", got, consumed)
		}
	})

	t.Run("done is unchanged", func(t *testing.T) {
		event := []byte("data: [DONE]\n\n")
		got, consumed, err := filterOpenAIUsageForClient(event)
		if err != nil {
			t.Fatal(err)
		}
		if consumed || !bytes.Equal(got, event) {
			t.Fatalf("[DONE] changed: got=%q consumed=%v", got, consumed)
		}
	})
}

func TestParseOpenAIStreamChunk_UsageValidity(t *testing.T) {
	t.Run("all-zero is authoritative provider usage", func(t *testing.T) {
		rc := &model.RequestContext{}
		parseOpenAIStreamChunk([]byte(`{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`), rc)
		if rc.TokenSource != "provider" || rc.ProviderUsage == nil || !rc.ProviderUsage.IsCompleteAndValid() {
			t.Fatalf("source=%q snapshot=%+v, want complete provider all-zero", rc.TokenSource, rc.ProviderUsage)
		}
		applyStreamedTokenFallback(rc)
		if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 || rc.TokenSource != "provider" {
			t.Fatalf("authoritative all-zero was estimated: tokens=%d/%d/%d source=%q",
				rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.TokenSource)
		}
	})

	t.Run("inconsistent total is not provider authority", func(t *testing.T) {
		rc := &model.RequestContext{BodySize: 80}
		parseOpenAIStreamChunk([]byte(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":1}}`), rc)
		if rc.TokenSource == "provider" {
			t.Fatalf("inconsistent usage marked provider: %+v", rc)
		}
		if rc.ProviderUsage == nil || rc.ProviderUsage.InvalidReason == "" {
			t.Fatalf("invalid provider snapshot missing: %+v", rc.ProviderUsage)
		}
		applyStreamedTokenFallback(rc)
		if rc.TokenSource != "estimated" {
			t.Fatalf("inconsistent usage source=%q, want estimated fallback", rc.TokenSource)
		}
	})

	for _, tt := range []struct {
		name string
		data string
	}{
		{name: "missing required dimension", data: `{"choices":[],"usage":{"completion_tokens":5,"total_tokens":5}}`},
		{name: "negative core dimension", data: `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":-1,"total_tokens":9}}`},
		{name: "unsafe aggregate overflow", data: `{"choices":[],"usage":{"prompt_tokens":9007199254740991,"completion_tokens":1,"total_tokens":9007199254740992}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rc := &model.RequestContext{BodySize: 80}
			parseOpenAIStreamChunk([]byte(tt.data), rc)
			if rc.TokenSource == "provider" || rc.ProviderUsage == nil || rc.ProviderUsage.ProviderUsageComplete {
				t.Fatalf("unsafe/partial usage accepted: source=%q snapshot=%+v", rc.TokenSource, rc.ProviderUsage)
			}
			if rc.ProviderUsage.InvalidReason == "" {
				t.Fatalf("invalid provider evidence has no reason: %+v", rc.ProviderUsage)
			}
			applyStreamedTokenFallback(rc)
			if rc.TokenSource != "estimated" {
				t.Fatalf("unsafe/partial usage source=%q, want estimated", rc.TokenSource)
			}
		})
	}

	t.Run("missing total remains partial and falls back", func(t *testing.T) {
		rc := &model.RequestContext{BodySize: 80}
		parseOpenAIStreamChunk([]byte(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`), rc)
		if rc.TokenSource == "provider" || rc.TotalTokens != 0 || rc.ProviderUsage == nil ||
			rc.ProviderUsage.ProviderUsageComplete || rc.ProviderUsage.TotalTokensReported ||
			rc.ProviderUsage.InvalidReason != "required_usage_dimension_missing" {
			t.Fatalf("source=%q total=%d snapshot=%+v, want partial terminal usage", rc.TokenSource, rc.TotalTokens, rc.ProviderUsage)
		}
		applyStreamedTokenFallback(rc)
		if rc.TokenSource != "estimated" || rc.TotalTokens == 0 {
			t.Fatalf("partial usage did not fall back: source=%q total=%d", rc.TokenSource, rc.TotalTokens)
		}
	})

	t.Run("null usage is absence, not an explicit zero snapshot", func(t *testing.T) {
		rc := &model.RequestContext{}
		parseOpenAIStreamChunk([]byte(`{"choices":[],"usage":null}`), rc)
		if rc.ProviderUsage != nil || rc.SSETerminalUsage != nil || rc.TokenSource != "" {
			t.Fatalf("null usage created provider evidence: source=%q provider=%+v terminal=%+v",
				rc.TokenSource, rc.ProviderUsage, rc.SSETerminalUsage)
		}
	})

	t.Run("frames after done cannot rewrite sealed usage", func(t *testing.T) {
		rc := &model.RequestContext{}
		parseOpenAIStreamChunk([]byte(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`), rc)
		rc.SSETerminalFrameSeen = true
		parseOpenAIStreamChunk([]byte(`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`), rc)
		if rc.InputTokens != 10 || rc.OutputTokens != 5 || rc.TotalTokens != 15 {
			t.Fatalf("sealed usage was rewritten after [DONE]: %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
		}
	})
}

func TestParseOpenAIStreamChunk_CacheReadPresenceReachesUsageEvent(t *testing.T) {
	tests := []struct {
		name         string
		usage        string
		wantCache    int
		wantReported bool
		wantInvalid  bool
		wantExtraKey string
		wantExtra    int64
	}{
		{name: "nested non-zero", usage: `"prompt_tokens_details":{"cached_tokens":40}`, wantCache: 40, wantReported: true, wantExtraKey: "cached_tokens", wantExtra: 40},
		{name: "nested explicit zero", usage: `"prompt_tokens_details":{"cached_tokens":0}`, wantReported: true},
		{name: "top-level non-zero", usage: `"cached_tokens":30`, wantCache: 30, wantReported: true, wantExtraKey: "cached_tokens", wantExtra: 30},
		{name: "top-level explicit zero", usage: `"cached_tokens":0`, wantReported: true},
		{name: "DeepSeek non-zero", usage: `"prompt_cache_hit_tokens":20`, wantCache: 20, wantReported: true, wantExtraKey: "prompt_cache_hit_tokens", wantExtra: 20},
		{name: "DeepSeek explicit zero", usage: `"prompt_cache_hit_tokens":0`, wantReported: true},
		{name: "omitted", usage: `"service_tier":"default"`},
		{name: "aliases agree", usage: `"cached_tokens":10,"prompt_cache_hit_tokens":10,"prompt_tokens_details":{"cached_tokens":10}`, wantCache: 10, wantReported: true, wantExtraKey: "prompt_cache_hit_tokens", wantExtra: 10},
		{name: "aliases conflict", usage: `"prompt_cache_hit_tokens":10,"prompt_tokens_details":{"cached_tokens":11}`, wantCache: 11, wantReported: true, wantInvalid: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := &model.RequestContext{
				ExecutedOutboundProtocol: bindingspec.OutboundOpenAI,
				StreamEndReason:          model.StreamEndNormal,
			}
			data := fmt.Sprintf(`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,%s}}`, tt.usage)
			parseOpenAIStreamChunk([]byte(data), rc)
			rc.SSETerminalFrameSeen = true

			if rc.ProviderUsage == nil ||
				rc.ProviderUsage.CacheReadInputTokensReported != tt.wantReported ||
				rc.ProviderUsage.CacheReadInputTokens != tt.wantCache {
				t.Fatalf("snapshot=%+v, want cache=%d reported=%v", rc.ProviderUsage, tt.wantCache, tt.wantReported)
			}
			if !strings.HasPrefix(rc.ProviderUsage.CanonicalUsagePayloadHash, "sha256:") {
				t.Fatalf("canonical raw usage hash missing: %+v", rc.ProviderUsage)
			}
			if gotInvalid := rc.ProviderUsage.InvalidReason != ""; gotInvalid != tt.wantInvalid {
				t.Fatalf("InvalidReason=%q, want invalid=%v", rc.ProviderUsage.InvalidReason, tt.wantInvalid)
			}
			if tt.wantExtraKey != "" && rc.TokenExtra(tt.wantExtraKey) != tt.wantExtra {
				t.Fatalf("TokenExtras[%q]=%d, want %d", tt.wantExtraKey, rc.TokenExtra(tt.wantExtraKey), tt.wantExtra)
			}
			if !tt.wantInvalid {
				observe.ReconcileSSETerminalUsageForSettlement(rc)
				if rc.InputTokens != 100 || rc.OutputTokens != 20 || rc.TotalTokens != 120 {
					t.Fatalf("reconciled tokens=%d/%d/%d, want OpenAI gross 100/20/120",
						rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
				}
			}

			event := observe.BuildUsageEvent(rc)
			if !tt.wantInvalid && (event.PromptTokens != 100 || event.CompletionTokens != 20 || event.TotalTokens != 120) {
				t.Fatalf("UsageEvent tokens=%d/%d/%d, want 100/20/120",
					event.PromptTokens, event.CompletionTokens, event.TotalTokens)
			}
			wantDimensions := []string{"input_tokens", "output_tokens"}
			if tt.wantReported {
				wantDimensions = append(wantDimensions, "cache_read_input_tokens")
			}
			if got := strings.Join(event.UsageEvidence.DimensionsPresent, ","); got != strings.Join(wantDimensions, ",") {
				t.Fatalf("dimensions_present=%v, want %v", event.UsageEvidence.DimensionsPresent, wantDimensions)
			}
			wantStatus := model.UsageEvidenceStatusComplete
			if tt.wantInvalid {
				wantStatus = model.UsageEvidenceStatusInvalid
			}
			if event.UsageEvidence.Status != wantStatus {
				t.Fatalf("usage evidence=%+v, want status=%q", event.UsageEvidence, wantStatus)
			}
		})
	}
}

func TestParseOpenAIStreamChunk_LaterSnapshotClearsAllOwnedExtras(t *testing.T) {
	ownedExtraKeys := []string{
		"cached_tokens",
		"prompt_cache_hit_tokens",
		"prompt_cache_miss_tokens",
		"cache_read_input_tokens",
		"prompt_audio_tokens",
		"reasoning_tokens",
		"completion_audio_tokens",
		"openai_accepted_prediction_tokens",
		"openai_rejected_prediction_tokens",
	}
	tests := []struct {
		name               string
		finalUsageExtras   string
		wantCacheReported  bool
		wantCacheDimension bool
	}{
		{
			name: "explicit zero",
			finalUsageExtras: `
				"cached_tokens":0,
				"prompt_cache_hit_tokens":0,
				"prompt_cache_miss_tokens":0,
				"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},
				"completion_tokens_details":{
					"reasoning_tokens":0,
					"audio_tokens":0,
					"accepted_prediction_tokens":0,
					"rejected_prediction_tokens":0
				}`,
			wantCacheReported:  true,
			wantCacheDimension: true,
		},
		{
			name:              "omitted",
			finalUsageExtras:  `"service_tier":"default"`,
			wantCacheReported: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := &model.RequestContext{
				ExecutedOutboundProtocol: bindingspec.OutboundOpenAI,
				StreamEndReason:          model.StreamEndNormal,
			}
			parseOpenAIStreamChunk([]byte(`{
				"choices":[],
				"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,
					"prompt_cache_hit_tokens":40}
			}`), rc)
			if rc.TokenExtra("prompt_cache_hit_tokens") != 40 {
				t.Fatalf("initial cache projection missing: %+v", rc.TokenExtras)
			}
			// Model every extra owned by the OpenAI stream parser. The next
			// cumulative usage snapshot must replace all of them atomically.
			for _, key := range ownedExtraKeys {
				rc.SetTokenExtra(key, 40)
			}

			finalFrame := fmt.Sprintf(`{
				"choices":[],
				"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,%s}
			}`, tt.finalUsageExtras)
			parseOpenAIStreamChunk([]byte(finalFrame), rc)
			rc.SSETerminalFrameSeen = true
			observe.ReconcileSSETerminalUsageForSettlement(rc)

			if rc.InputTokens != 100 || rc.OutputTokens != 20 || rc.TotalTokens != 120 {
				t.Fatalf("reconciled tokens=%d/%d/%d, want 100/20/120",
					rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
			}
			if rc.ProviderUsage == nil ||
				rc.ProviderUsage.CacheReadInputTokensReported != tt.wantCacheReported ||
				rc.ProviderUsage.CacheReadInputTokens != 0 {
				t.Fatalf("final provider cache evidence=%+v, want value=0 reported=%v",
					rc.ProviderUsage, tt.wantCacheReported)
			}
			for _, key := range ownedExtraKeys {
				if rc.TokenExtra(key) != 0 {
					t.Fatalf("stale usage extra %q=%d extras=%+v", key, rc.TokenExtra(key), rc.TokenExtras)
				}
			}

			event := observe.BuildUsageEvent(rc)
			if event.PromptTokens != 100 || event.CompletionTokens != 20 || event.TotalTokens != 120 {
				t.Fatalf("UsageEvent tokens=%d/%d/%d, want 100/20/120",
					event.PromptTokens, event.CompletionTokens, event.TotalTokens)
			}
			hasCacheDimension := false
			for _, dimension := range event.UsageEvidence.DimensionsPresent {
				if dimension == model.UsageDimensionCacheReadInputTokens {
					hasCacheDimension = true
				}
			}
			if hasCacheDimension != tt.wantCacheDimension {
				t.Fatalf("dimensions_present=%v, want cache dimension=%v",
					event.UsageEvidence.DimensionsPresent, tt.wantCacheDimension)
			}
			for _, key := range ownedExtraKeys {
				if _, present := event.TokenExtras[key]; present {
					t.Fatalf("UsageEvent retained stale usage extra %q: %+v", key, event.TokenExtras)
				}
			}
		})
	}
}

func TestParseOpenAIStreamChunk_ProjectsValidWireAliasIndependently(t *testing.T) {
	rc := &model.RequestContext{
		ExecutedOutboundProtocol: bindingspec.OutboundOpenAI,
		StreamEndReason:          model.StreamEndNormal,
	}
	parseOpenAIStreamChunk([]byte(`{
		"choices":[],
		"usage":{
			"prompt_tokens":100,
			"completion_tokens":20,
			"total_tokens":120,
			"prompt_tokens_details":{"cached_tokens":40,"audio_tokens":"invalid"}
		}
	}`), rc)
	rc.SSETerminalFrameSeen = true
	observe.ReconcileSSETerminalUsageForSettlement(rc)

	if rc.ProviderUsage == nil || !rc.ProviderUsage.IsCompleteAndValid() ||
		rc.ProviderUsage.CacheReadInputTokens != 40 {
		t.Fatalf("provider snapshot=%+v, want valid cache-read 40", rc.ProviderUsage)
	}
	if rc.TokenExtra("cached_tokens") != 40 {
		t.Fatalf("actual cache alias was lost after unrelated malformed extra: %+v", rc.TokenExtras)
	}
	if _, invented := rc.TokenExtras["cache_read_input_tokens"]; invented {
		t.Fatalf("canonical cache alias was invented: %+v", rc.TokenExtras)
	}
	if _, invalid := rc.TokenExtras["prompt_audio_tokens"]; invalid {
		t.Fatalf("malformed prompt audio value was projected: %+v", rc.TokenExtras)
	}
}

// Clean upstream EOF after a complete OpenAI usage frame (no [DONE]) seals
// metering authority — OpenAI-compatible proxies often omit the terminator
// and just close. Mid-stream disconnect without a complete accept()able
// snapshot still falls through finalize → estimate.
func TestStream_OpenAIUsageWithoutDone_CleanEOFKeepsProvider(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("upstream response writer does not implement http.Flusher")
			return
		}
		if _, err := fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"); err != nil {
			t.Errorf("write partial stream frame: %v", err)
			return
		}
		flusher.Flush()
		if _, err := fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n"); err != nil {
			t.Errorf("write usage stream frame: %v", err)
			return
		}
		flusher.Flush()
		// Clean EOF without [DONE].
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.InboundProtocol = "openai"
	rc.RequestContract = "chat_completions"
	rc.Std = &model.StandardRequest{Model: "gpt-4o", Stream: true, Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}}}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})
	plan.OutboundSpec.StreamingUsageSupport = model.StreamingUsageSupportSupported

	result := transport.Stream(context.Background(), plan, rc, httptest.NewRecorder())
	if !result.Success {
		t.Fatalf("lenient EOF policy should return success, got %v", result.Error)
	}
	if rc.TokenSource != "provider" || rc.TotalTokens != 15 {
		t.Fatalf("clean EOF after complete usage: source=%q total=%d, want provider/15 (terminal=%v)",
			rc.TokenSource, rc.TotalTokens, rc.SSETerminalFrameSeen)
	}
	if !rc.SSETerminalFrameSeen {
		t.Fatal("bodyExhausted must seal SSETerminalFrameSeen for complete OpenAI usage")
	}
}

// H2: [DONE] recovered during drain (SSETerminalFrameSeen) must keep provider
// even when StreamEndReason stays idle/hard/parked.
func TestFinalizeOpenAIStreamUsageAuthority_TerminalSeenKeepsProvider(t *testing.T) {
	rc := &model.RequestContext{
		TokenSource:          "provider",
		InputTokens:          10,
		OutputTokens:         5,
		TotalTokens:          15,
		StreamEndReason:      model.StreamEndIdleTimeout,
		SSETerminalFrameSeen: true,
		SSEOutputText:        []byte("hello"),
		ProviderUsage: &model.ProviderUsageSnapshot{
			ProviderUsageComplete: true,
			InputTokensReported:   true,
			OutputTokensReported:  true,
			InputTokens:           10,
			OutputTokens:          5,
			TotalTokens:           15,
			PromptTokens:          10,
		},
	}
	finalizeOpenAIStreamUsageAuthority(rc, bindingspec.OutboundOpenAI)
	if rc.TokenSource != "provider" || rc.TotalTokens != 15 {
		t.Fatalf("terminal-seen idle stream stripped provider: source=%q total=%d", rc.TokenSource, rc.TotalTokens)
	}
}

func TestFinalizeOpenAIStreamUsageAuthority_MissingTerminalStrips(t *testing.T) {
	rc := &model.RequestContext{
		TokenSource:     "provider",
		InputTokens:     10,
		OutputTokens:    5,
		TotalTokens:     15,
		StreamEndReason: model.StreamEndIdleTimeout,
		SSEOutputText:   []byte("hello world from truncated"),
		BodySize:        40,
		ProviderUsage: &model.ProviderUsageSnapshot{
			ProviderUsageComplete: true,
			InputTokensReported:   true,
			OutputTokensReported:  true,
			InputTokens:           10,
			OutputTokens:          5,
			TotalTokens:           15,
			PromptTokens:          10,
		},
	}
	finalizeOpenAIStreamUsageAuthority(rc, bindingspec.OutboundOpenAI)
	if rc.TokenSource == "provider" {
		t.Fatal("missing terminal must strip provider authority")
	}
	if rc.ProviderUsage != nil && rc.ProviderUsage.IsCompleteAndValid() {
		t.Fatal("snapshot must be invalidated when terminal missing")
	}
	if rc.InputTokens != 10 || rc.InputTokenSource != "provider" {
		t.Fatalf("provider input must survive missing terminal: tokens=%d source=%q",
			rc.InputTokens, rc.InputTokenSource)
	}
	if rc.OutputTokenSource != "estimated" {
		t.Fatalf("output source=%q, want estimated after strip+fallback", rc.OutputTokenSource)
	}
}
