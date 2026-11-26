package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/buildinfo"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func TestE2E_OpenAI_CacheUsageFieldsPreserved(t *testing.T) {
	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-cache",
			"object":  "chat.completion",
			"model":   "gpt-5.4-upstream",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage": map[string]any{
				"prompt_tokens":     1200,
				"completion_tokens": 10,
				"total_tokens":      1210,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 1024,
				},
				"completion_tokens_details": map[string]any{
					"reasoning_tokens": 0,
				},
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGatewayWithEmitter(
		"gpt-5.4",
		model.ModelRoute{ProviderID: "openai-cache", UpstreamName: "gpt-5.4-upstream", BaseURL: up.URL, AuthType: "bearer", Priority: 1, Capabilities: []string{"chat"}},
		[]model.PoolKey{{ID: "k-openai-cache", ProviderID: "openai-cache", Plaintext: "openai-secret", Status: "enabled", Priority: 1}},
		events,
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	details, ok := usage["prompt_tokens_details"].(map[string]any)
	if !ok {
		t.Fatalf("client response lost prompt_tokens_details: %+v", usage)
	}
	if details["cached_tokens"] != float64(1024) {
		t.Fatalf("client response cached_tokens=%v, want 1024; usage=%+v", details["cached_tokens"], usage)
	}

	usageEvent := waitForUsageEvent(t, events)
	if got := usageEvent.TokenExtras["cached_tokens"]; got != 1024 {
		t.Fatalf("UsageEvent.TokenExtras[cached_tokens]=%d, want 1024; all=%+v", got, usageEvent.TokenExtras)
	}
	wantDimensions := []string{"input_tokens", "output_tokens", "cache_read_input_tokens"}
	if usageEvent.UsageEvidence == nil || usageEvent.UsageEvidence.Status != model.UsageEvidenceStatusComplete ||
		usageEvent.UsageEvidence.Source != model.UsageEvidenceSourceProviderResponse ||
		!sameStringSliceE2E(usageEvent.UsageEvidence.DimensionsPresent, wantDimensions) ||
		!strings.HasPrefix(usageEvent.ProviderUsageHash, "sha256:") {
		t.Fatalf("UsageEvent provider evidence=%+v hash=%q, want complete nested-cache evidence",
			usageEvent.UsageEvidence, usageEvent.ProviderUsageHash)
	}
}

func TestE2E_KimiNonStreamFastPath_TopLevelCacheHasProviderEvidence(t *testing.T) {
	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-kimi-evidence",
			"object":  "chat.completion",
			"model":   "kimi-k2.6",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage": map[string]any{
				"prompt_tokens":     8,
				"completion_tokens": 2,
				"total_tokens":      10,
				"cached_tokens":     8,
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIChatFastPathGateway(
		"kimi-k2.6",
		model.ModelRoute{ProviderID: "kimi", UpstreamName: "kimi-k2.6", BaseURL: up.URL, AuthType: "bearer", Priority: 1, Capabilities: []string{"chat"}},
		[]model.PoolKey{{ID: "k-kimi-evidence", ProviderID: "kimi", Plaintext: "kimi-secret", Status: "enabled", Priority: 1}},
		events,
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"kimi-k2.6","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}

	usageEvent := waitForUsageEvent(t, events)
	if usageEvent.PromptTokens != 8 || usageEvent.CompletionTokens != 2 || usageEvent.TotalTokens != 10 ||
		usageEvent.TokenExtras["cached_tokens"] != 8 {
		t.Fatalf("Kimi UsageEvent projection is wrong: %+v", usageEvent)
	}
	wantDimensions := []string{"input_tokens", "output_tokens", "cache_read_input_tokens"}
	if usageEvent.UsageEvidence == nil || usageEvent.UsageEvidence.Status != model.UsageEvidenceStatusComplete ||
		usageEvent.UsageEvidence.Source != model.UsageEvidenceSourceProviderResponse ||
		usageEvent.UsageEvidence.Protocol != "openai" ||
		!sameStringSliceE2E(usageEvent.UsageEvidence.DimensionsPresent, wantDimensions) ||
		!strings.HasPrefix(usageEvent.ProviderUsageHash, "sha256:") {
		t.Fatalf("Kimi UsageEvent evidence=%+v hash=%q", usageEvent.UsageEvidence, usageEvent.ProviderUsageHash)
	}
	if usageEvent.ProviderReconciliationRequired == nil || *usageEvent.ProviderReconciliationRequired {
		t.Fatalf("ProviderReconciliationRequired=%v, want false", usageEvent.ProviderReconciliationRequired)
	}
}

func TestE2E_Anthropic_CacheUsageFieldsPreserved(t *testing.T) {
	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Anthropic-Request-Id", "req_anthropic_nonstream")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_cache",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "text", "text": "ok"}},
			"stop_reason": "end_turn",
			"usage": map[string]any{
				"input_tokens":                200,
				"output_tokens":               10,
				"cache_creation_input_tokens": 1000,
				"cache_read_input_tokens":     900,
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGatewayWithEmitter(up.URL, []model.PoolKey{
		{ID: "k-anthropic-cache", ProviderID: "anthropic", ProviderAccountRef: "provider-account-anthropic-main-1", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}, events))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	if usage["cache_creation_input_tokens"] != float64(1000) {
		t.Fatalf("client response cache_creation_input_tokens=%v, want 1000; usage=%+v", usage["cache_creation_input_tokens"], usage)
	}
	if usage["cache_read_input_tokens"] != float64(900) {
		t.Fatalf("client response cache_read_input_tokens=%v, want 900; usage=%+v", usage["cache_read_input_tokens"], usage)
	}

	usageEvent := waitForUsageEvent(t, events)
	if got := usageEvent.TokenExtras["cache_creation_input_tokens"]; got != 1000 {
		t.Fatalf("UsageEvent cache_creation_input_tokens=%d, want 1000; all=%+v", got, usageEvent.TokenExtras)
	}
	if got := usageEvent.TokenExtras["cache_read_input_tokens"]; got != 900 {
		t.Fatalf("UsageEvent cache_read_input_tokens=%d, want 900; all=%+v", got, usageEvent.TokenExtras)
	}
	if usageEvent.UsageEvidence == nil || usageEvent.UsageEvidence.Status != model.UsageEvidenceStatusComplete ||
		!sameStringSliceE2E(usageEvent.UsageEvidence.DimensionsPresent, []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}) {
		t.Fatalf("non-streaming UsageEvidence=%+v, want presence-aware complete", usageEvent.UsageEvidence)
	}
	if usageEvent.UpstreamRequestID != "req_anthropic_nonstream" ||
		usageEvent.ProviderAccountRef != "provider-account-anthropic-main-1" ||
		!strings.HasPrefix(usageEvent.ProviderUsageHash, "sha256:") {
		t.Fatalf("non-streaming evidence request/account/hash=%q/%q/%q",
			usageEvent.UpstreamRequestID, usageEvent.ProviderAccountRef, usageEvent.ProviderUsageHash)
	}
}

type glm52UsageE2EResult struct {
	usageEvent   *model.UsageEvent
	requestEvent *model.RequestEvent
	wireJSON     []byte
	wire         map[string]any
	wireEvidence map[string]any
}

type glm52UsageE2EExpectation struct {
	promptTokens     int
	completionTokens int
	totalTokens      int
	cacheReadTokens  int64
	regularInput     int
}

func runGLM52AnthropicStreamingUsageE2E(
	t *testing.T,
	terminalUsageJSON string,
	want glm52UsageE2EExpectation,
) glm52UsageE2EResult {
	t.Helper()
	oldSHA := buildinfo.CommitSHA
	buildinfo.CommitSHA = "0123456789abcdef0123456789abcdef01234567"
	t.Cleanup(func() { buildinfo.CommitSHA = oldSHA })
	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Anthropic-Request-Id", "req_glm52_upstream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("upstream response writer does not implement http.Flusher")
			return
		}
		frames := []string{
			"event: message_start\n" +
				`data: {"type":"message_start","message":{"id":"msg_glm52_usage","model":"glm-5.2","usage":{"input_tokens":0,"output_tokens":0}}}` + "\n\n",
			"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}` + "\n\n",
			"event: message_delta\n" +
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":` + terminalUsageJSON + `}` + "\n\n",
			"event: message_stop\n" +
				`data: {"type":"message_stop"}` + "\n\n",
		}
		for _, frame := range frames {
			_, _ = io.WriteString(w, frame)
			flusher.Flush()
		}
	}))
	defer up.Close()

	const providerID = "zhipu-anthropic-line"
	gateway := newIPv4TestServer(t, newAnthropicModelGatewayWithEmitter(
		"glm-5.2",
		providerID,
		up.URL,
		[]model.PoolKey{{ID: "k-glm52", ProviderID: providerID, ProviderAccountRef: "provider-account-zhipu-overseas-1", Plaintext: "zhipu-secret", Status: "enabled", Priority: 1}},
		events,
	))
	defer gateway.Close()

	body := `{"model":"glm-5.2","stream":true,"max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close gateway response body: %v", err)
		}
	}()
	responseBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, responseBody)
	}

	usageEvent := waitForUsageEvent(t, events)
	if usageEvent.PromptTokens != want.promptTokens || usageEvent.CompletionTokens != want.completionTokens ||
		usageEvent.TotalTokens != want.totalTokens {
		t.Fatalf("UsageEvent tokens=%d/%d/%d, want %d/%d/%d; event=%+v",
			usageEvent.PromptTokens, usageEvent.CompletionTokens, usageEvent.TotalTokens,
			want.promptTokens, want.completionTokens, want.totalTokens, usageEvent)
	}
	if usageEvent.ResolvedApiType != "anthropic" {
		t.Fatalf("UsageEvent resolved_api_type=%q, want actual outbound protocol anthropic", usageEvent.ResolvedApiType)
	}
	if got := usageEvent.TokenExtras["cache_read_input_tokens"]; got != want.cacheReadTokens {
		t.Fatalf("UsageEvent cache_read_input_tokens=%d, want %d; all=%+v", got, want.cacheReadTokens, usageEvent.TokenExtras)
	}
	if usageEvent.Provider != providerID {
		t.Fatalf("UsageEvent.Provider=%q, want runtime provider id %q", usageEvent.Provider, providerID)
	}
	if usageEvent.UpstreamResponseID != "msg_glm52_usage" {
		t.Fatalf("UsageEvent.UpstreamResponseID=%q, want msg_glm52_usage", usageEvent.UpstreamResponseID)
	}
	if usageEvent.ProviderCredentialRef != "k-glm52" {
		t.Fatalf("UsageEvent.ProviderCredentialRef=%q, want k-glm52", usageEvent.ProviderCredentialRef)
	}
	if usageEvent.UpstreamRequestID != "req_glm52_upstream" {
		t.Fatalf("UsageEvent.UpstreamRequestID=%q, want req_glm52_upstream", usageEvent.UpstreamRequestID)
	}
	if usageEvent.ProviderAccountRef != "provider-account-zhipu-overseas-1" {
		t.Fatalf("UsageEvent.ProviderAccountRef=%q, want stable opaque provider account id", usageEvent.ProviderAccountRef)
	}
	if usageEvent.ProducerBuildSHA != buildinfo.CommitSHA || usageEvent.StreamEndReason != model.StreamEndNormal || !strings.HasPrefix(usageEvent.ProviderUsageHash, "sha256:") {
		t.Fatalf("UsageEvent contract build/hash/end=%q/%q/%q", usageEvent.ProducerBuildSHA, usageEvent.ProviderUsageHash, usageEvent.StreamEndReason)
	}
	if regularInput := usageEvent.PromptTokens -
		int(usageEvent.TokenExtras["cache_read_input_tokens"]) -
		int(usageEvent.TokenExtras["cache_creation_input_tokens"]); regularInput != want.regularInput {
		t.Fatalf("UsageEvent regular input=%d, want %d", regularInput, want.regularInput)
	}

	wireJSON, err := json.Marshal(usageEvent)
	if err != nil {
		t.Fatalf("marshal UsageEvent: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(wireJSON, &wire); err != nil {
		t.Fatalf("decode UsageEvent wire JSON: %v", err)
	}
	wireExtras, _ := wire["token_extras"].(map[string]any)
	wireCacheRead := float64(0)
	if wireExtras != nil {
		if value, ok := wireExtras["cache_read_input_tokens"].(float64); ok {
			wireCacheRead = value
		}
	}
	if wire["prompt_tokens"] != float64(want.promptTokens) || wire["completion_tokens"] != float64(want.completionTokens) ||
		wire["total_tokens"] != float64(want.totalTokens) || wireCacheRead != float64(want.cacheReadTokens) ||
		wire["resolved_api_type"] != "anthropic" {
		t.Fatalf("UsageEvent wire token fields are wrong: %s", wireJSON)
	}
	wireEvidence, ok := wire["usage_evidence"].(map[string]any)
	if !ok || wireEvidence["source"] != model.UsageEvidenceSourceProviderTerminal ||
		wireEvidence["protocol"] != "anthropic" || wireEvidence["terminal_frame_seen"] != true ||
		wire["upstream_request_id"] != "req_glm52_upstream" || wire["upstream_response_id"] != "msg_glm52_usage" ||
		wire["provider_credential_ref"] != "k-glm52" || wire["provider_account_ref"] != "provider-account-zhipu-overseas-1" ||
		wire["producer_build_sha"] != buildinfo.CommitSHA || wire["stream_end_reason"] != model.StreamEndNormal {
		t.Fatalf("UsageEvent wire lost mandatory reconciliation evidence: %s", wireJSON)
	}
	_, dimensionsOK := wireEvidence["dimensions_present"].([]any)
	wireHash, hashOK := wire["provider_usage_hash"].(string)
	if !dimensionsOK || !hashOK || !strings.HasPrefix(wireHash, "sha256:") {
		t.Fatalf("UsageEvent wire lost dimensions/hash evidence: %s", wireJSON)
	}
	requestEvent := waitForRequestEvent(t, events)
	return glm52UsageE2EResult{
		usageEvent:   usageEvent,
		requestEvent: requestEvent,
		wireJSON:     wireJSON,
		wire:         wire,
		wireEvidence: wireEvidence,
	}
}

func TestE2E_GLM52AnthropicStreaming_OmittedCacheCreationPreservesMeteringAndAuditPartial(t *testing.T) {
	// This is the production-observed GLM fixture. Do not manufacture an
	// explicit cache_creation_input_tokens=0: omission remains an internal
	// evidence-quality fact. The three reported dimensions still form the
	// numeric metering projection consumed by Billing; evidence status must not
	// erase or quarantine those counters.
	result := runGLM52AnthropicStreamingUsageE2E(t,
		`{"input_tokens":250,"cache_read_input_tokens":140352,"output_tokens":165}`,
		glm52UsageE2EExpectation{promptTokens: 140602, completionTokens: 165, totalTokens: 140767, cacheReadTokens: 140352, regularInput: 250})
	wantDimensions := []string{"input_tokens", "output_tokens", "cache_read_input_tokens"}
	if result.usageEvent.TokenSource != "provider" || result.usageEvent.UsageEvidence == nil ||
		result.usageEvent.UsageEvidence.Status != model.UsageEvidenceStatusPartial ||
		!sameStringSliceE2E(result.usageEvent.UsageEvidence.DimensionsPresent, wantDimensions) {
		t.Fatalf("omitted cache_creation evidence=%+v token_source=%q, want partial three-dimension evidence",
			result.usageEvent.UsageEvidence, result.usageEvent.TokenSource)
	}
	if result.usageEvent.ProviderReconciliationRequired == nil || !*result.usageEvent.ProviderReconciliationRequired {
		t.Fatalf("ProviderReconciliationRequired=%v, want explicit true", result.usageEvent.ProviderReconciliationRequired)
	}
	if _, invented := result.usageEvent.TokenExtras["cache_creation_input_tokens"]; invented {
		t.Fatalf("omitted cache_creation_input_tokens was invented: %+v", result.usageEvent.TokenExtras)
	}
	wireDimensions, dimensionsOK := result.wireEvidence["dimensions_present"].([]any)
	if !dimensionsOK || result.wireEvidence["status"] != model.UsageEvidenceStatusPartial ||
		result.wire["provider_reconciliation_required"] != true ||
		len(wireDimensions) != 3 {
		t.Fatalf("partial UsageEvent wire contract is wrong: %s", result.wireJSON)
	}
	t.Logf("actual omitted-dimension UsageEvent wire: %s", result.wireJSON)
}

func TestE2E_GLM52AnthropicStreaming_ExplicitZeroCacheCreationIsComplete(t *testing.T) {
	result := runGLM52AnthropicStreamingUsageE2E(t,
		`{"input_tokens":250,"cache_read_input_tokens":140352,"cache_creation_input_tokens":0,"output_tokens":165}`,
		glm52UsageE2EExpectation{promptTokens: 140602, completionTokens: 165, totalTokens: 140767, cacheReadTokens: 140352, regularInput: 250})
	wantDimensions := []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}
	if result.usageEvent.TokenSource != "provider" || result.usageEvent.UsageEvidence == nil ||
		result.usageEvent.UsageEvidence.Status != model.UsageEvidenceStatusComplete ||
		!sameStringSliceE2E(result.usageEvent.UsageEvidence.DimensionsPresent, wantDimensions) {
		t.Fatalf("explicit-zero evidence=%+v token_source=%q, want complete four-dimension evidence",
			result.usageEvent.UsageEvidence, result.usageEvent.TokenSource)
	}
	if result.usageEvent.ProviderReconciliationRequired == nil || *result.usageEvent.ProviderReconciliationRequired {
		t.Fatalf("ProviderReconciliationRequired=%v, want explicit false", result.usageEvent.ProviderReconciliationRequired)
	}
	wireDimensions, dimensionsOK := result.wireEvidence["dimensions_present"].([]any)
	if !dimensionsOK || result.wireEvidence["status"] != model.UsageEvidenceStatusComplete ||
		result.wire["provider_reconciliation_required"] != false ||
		len(wireDimensions) != 4 {
		t.Fatalf("complete UsageEvent wire contract is wrong: %s", result.wireJSON)
	}
	for _, alert := range result.requestEvent.Alerts {
		if alert.Type == "usage_merge" {
			t.Fatalf("correct terminal snapshot emitted a false usage_merge alert: %+v", alert)
		}
	}
	t.Logf("actual explicit-zero UsageEvent wire: %s", result.wireJSON)
}

func TestE2E_GLM52AnthropicStreaming_ExplicitAllZeroEmitsProviderNoCharge(t *testing.T) {
	result := runGLM52AnthropicStreamingUsageE2E(t,
		`{"input_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}`,
		glm52UsageE2EExpectation{})
	wantDimensions := []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}
	if result.usageEvent.TokenSource != "provider" || result.usageEvent.UsageEvidence == nil ||
		result.usageEvent.UsageEvidence.Status != model.UsageEvidenceStatusComplete ||
		!sameStringSliceE2E(result.usageEvent.UsageEvidence.DimensionsPresent, wantDimensions) {
		t.Fatalf("all-zero evidence=%+v token_source=%q, want complete provider NO_CHARGE",
			result.usageEvent.UsageEvidence, result.usageEvent.TokenSource)
	}
	if result.usageEvent.ProviderReconciliationRequired == nil || *result.usageEvent.ProviderReconciliationRequired {
		t.Fatalf("ProviderReconciliationRequired=%v, want false for authoritative all-zero",
			result.usageEvent.ProviderReconciliationRequired)
	}
	if _, present := result.wire["token_extras"]; present {
		t.Fatalf("all-zero wire must preserve Gateway's zero-filtered vendor-raw extras contract: %s", result.wireJSON)
	}
	t.Logf("actual all-zero NO_CHARGE UsageEvent wire: %s", result.wireJSON)
}

func sameStringSliceE2E(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestE2E_Anthropic_CacheControlForwardedToUpstream(t *testing.T) {
	var gotBody map[string]any
	var gotBeta string
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBeta = r.Header.Get("anthropic-beta")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode upstream request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_cache_control",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "text", "text": "ok"}},
			"stop_reason": "end_turn",
			"usage":       map[string]any{"input_tokens": 10, "output_tokens": 2},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k-anthropic-cache-control", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":128,
		"system":[{"type":"text","text":"stable cached prefix","cache_control":{"type":"ephemeral"}}],
		"messages":[{"role":"user","content":"hi"}]
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-beta", "prompt-caching-2024-07-31")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}

	systemBlocks, ok := gotBody["system"].([]any)
	if !ok || len(systemBlocks) != 1 {
		t.Fatalf("upstream request lost system blocks: %+v", gotBody)
	}
	block, _ := systemBlocks[0].(map[string]any)
	cacheControl, _ := block["cache_control"].(map[string]any)
	if cacheControl["type"] != "ephemeral" {
		t.Fatalf("upstream request lost cache_control: system=%+v body=%+v", systemBlocks, gotBody)
	}
	if !strings.Contains(gotBeta, "prompt-caching-2024-07-31") {
		t.Fatalf("anthropic-beta not forwarded: got %q", gotBeta)
	}
}

func newAnthropicGatewayWithEmitter(upstreamURL string, keys []model.PoolKey, emitter observe.EventEmitter) http.Handler {
	return newAnthropicModelGatewayWithEmitter("claude-3-5-sonnet", "anthropic", upstreamURL, keys, emitter)
}

func newAnthropicModelGatewayWithEmitter(modelName, providerID, upstreamURL string, keys []model.PoolKey, emitter observe.EventEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel(modelName, []model.ModelRoute{{
		ProviderID: providerID, UpstreamName: modelName, BaseURL: upstreamURL, AuthType: "x-api-key", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys(providerID, keys)
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		providerID: {
			ID:               providerID,
			BaseURL:          upstreamURL,
			Status:           "active",
			ProtocolBindings: e2eProtocolBindings([]string{"anthropic"}),
		},
	})
	adapters := streamingAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, emitter, nil, adapters, streamingFormatterRegistry())
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: emitter}).Handler()
}

func TestE2E_OpenAI_FastPathDoesNotSynthesizeMissingCacheUsageFields(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-no-cache-details",
			"object":  "chat.completion",
			"model":   "gpt-5.4-upstream",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1200, "completion_tokens": 10, "total_tokens": 1210},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIFastPathGateway(up.URL))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	if _, ok := usage["prompt_tokens_details"]; ok {
		t.Fatalf("fast_path must not synthesize prompt_tokens_details when upstream omitted it: %+v", usage)
	}
}

func TestE2E_Anthropic_FastPathDoesNotSynthesizeMissingCacheUsageFields(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_no_cache_details",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "text", "text": "ok"}},
			"stop_reason": "end_turn",
			"usage":       map[string]any{"input_tokens": 1200, "output_tokens": 10},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicFastPathGateway(up.URL))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	if _, ok := usage["cache_creation_input_tokens"]; ok {
		t.Fatalf("fast_path must not synthesize cache_creation_input_tokens when upstream omitted it: %+v", usage)
	}
	if _, ok := usage["cache_read_input_tokens"]; ok {
		t.Fatalf("fast_path must not synthesize cache_read_input_tokens when upstream omitted it: %+v", usage)
	}
}

func newOpenAIFastPathGateway(upstreamURL string) http.Handler {
	events := &reliabilityEventCapture{}
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-5.4", []model.ModelRoute{{ProviderID: "openai-fastpath", UpstreamName: "gpt-5.4-upstream", BaseURL: upstreamURL, AuthType: "bearer", Priority: 1, Capabilities: []string{"chat"}}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai-fastpath", []model.PoolKey{{ID: "k-openai-fastpath", ProviderID: "openai-fastpath", Plaintext: "openai-secret", Status: "enabled", Priority: 1}})
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile("openai-fastpath"))
	adapters := upstream.NewDefaultAdapterRegistry(profiles)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, nil, adapters, nil)
	dispatcher.SetResponseFastPath(true)
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: events}).Handler()
}

func newAnthropicFastPathGateway(upstreamURL string) http.Handler {
	events := &reliabilityEventCapture{}
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet", BaseURL: upstreamURL, AuthType: "x-api-key", Priority: 1}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("anthropic", []model.PoolKey{{ID: "k-anthropic-fastpath", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}})
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	adapters := streamingAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, nil, adapters, streamingFormatterRegistry())
	dispatcher.SetResponseFastPath(true)
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: events}).Handler()
}
