// Command local-metering-e2e drives the running local gateway + mockllm
// through the metering / include_usage / drain / settlement matrix.
//
// Prerequisites: redis, mockllm :18080, gateway :8082 with
// GATEWAY_EVENT_BACKEND=redis_streams and gateway.local.yaml mock overrides.
//
//	go run ./cmd/local-metering-e2e
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

const (
	apiKey     = "tk-test-001"
	hmacSecret = "your-hmac-secret-change-me"
	gatewayURL = "http://127.0.0.1:8082"
	mockURL    = "http://127.0.0.1:18080"
	redisAddr  = "127.0.0.1:6379"
	usageStream = "gateway.usage_events"
)

func main() {
	ctx := context.Background()
	if err := run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	if err := waitHTTP(ctx, gatewayURL+"/health", 10*time.Second); err != nil {
		return fmt.Errorf("gateway not up: %w", err)
	}
	if err := waitHTTP(ctx, mockURL+"/admin/state", 5*time.Second); err != nil {
		return fmt.Errorf("mockllm not up: %w", err)
	}

	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	defer rdb.Close()
	if err := rdb.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis: %w", err)
	}

	if err := seed(ctx, rdb); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	if err := putScenarios(); err != nil {
		return fmt.Errorf("scenarios: %w", err)
	}
	if err := waitCatalog(ctx, []string{
		"gpt-4o", "doubao-pro", "glm-4", "deepseek-chat", "kimi-k2",
		"no-usage", "eof-seal", "drop-mid", "parked", "minimax-chat",
		"claude-sonnet", "gemini-2.5-flash", "idle-stall", "hard-drip",
		"abort-tail-usage", "abort-no-usage",
	}); err != nil {
		return err
	}
	if err := applyPlatform(ctx, rdb, platformTimeouts{IdleMs: 45000, StreamMs: 300000, DrainMs: 5000, FirstTokenMs: 30000}); err != nil {
		return fmt.Errorf("set drain budget: %w", err)
	}

	cases := []probeCase{
		{
			Name: "openai_stream_provider",
			Call: openaiChat("gpt-4o", true, nil),
			Want: expect{
				Status: 200, TokenSource: "provider", Semantic: "openai_chat",
				Settlement: "final_usage_present", Prompt: 10, Completion: 20, Total: 30,
				IncludeUsage: boolPtr(true), UpstreamPath: "/openai/v1/chat/completions",
			},
		},
		{
			Name: "openai_nonstream_provider",
			Call: openaiChat("gpt-4o", false, nil),
			Want: expect{
				Status: 200, TokenSource: "provider", Semantic: "openai_chat",
				Settlement: "final_usage_present", Prompt: 10, Completion: 20, Total: 30,
			},
		},
		{
			Name: "openai_client_wants_usage",
			Call: openaiChat("gpt-4o", true, map[string]any{"include_usage": true}),
			Want: expect{
				Status: 200, TokenSource: "provider", Settlement: "final_usage_present",
				ClientSSEHasUsage: boolPtr(true), IncludeUsage: boolPtr(true),
			},
		},
		{
			Name: "openai_client_hides_usage",
			Call: openaiChat("gpt-4o", true, nil),
			Want: expect{
				Status: 200, TokenSource: "provider", Settlement: "final_usage_present",
				ClientSSEHasUsage: boolPtr(false), IncludeUsage: boolPtr(true),
			},
		},
		{
			Name: "doubao_include_usage",
			Call: openaiChat("doubao-pro", true, nil),
			Want: expect{
				Status: 200, TokenSource: "provider", Semantic: "openai_chat",
				Settlement: "final_usage_present", IncludeUsage: boolPtr(true),
				UpstreamPath: "/api/v3/chat/completions",
			},
		},
		{
			Name: "glm_include_usage",
			Call: openaiChat("glm-4", true, nil),
			Want: expect{
				Status: 200, TokenSource: "provider", Semantic: "openai_chat",
				Settlement: "final_usage_present", IncludeUsage: boolPtr(true),
				UpstreamPath: "/api/paas/v4/chat/completions",
			},
		},
		{
			Name: "deepseek_cache_extras",
			Call: openaiChat("deepseek-chat", true, nil),
			Want: expect{
				Status: 200, TokenSource: "provider", Settlement: "final_usage_present",
				CachedTokens: 40, IncludeUsage: boolPtr(true),
			},
		},
		{
			Name: "kimi_cache_top_level",
			Call: openaiChat("kimi-k2", true, nil),
			Want: expect{
				Status: 200, TokenSource: "provider", Settlement: "final_usage_present",
				CachedTokens: 40, IncludeUsage: boolPtr(true),
			},
		},
		{
			Name: "no_usage_estimated",
			Call: openaiChat("no-usage", true, nil),
			Want: expect{
				Status: 200, TokenSource: "estimated",
				Settlement: "upstream_eof_missing_usage", Semantic: "openai_chat",
			},
		},
		{
			Name: "eof_usage_no_done",
			Call: openaiChat("eof-seal", true, nil),
			Want: expect{
				Status: 200, TokenSource: "provider", Settlement: "final_usage_present",
				Prompt: 11, Completion: 22, Total: 33,
			},
		},
		{
			Name: "mid_disconnect_estimated",
			Call: openaiChat("drop-mid", true, nil),
			Want: expect{
				TokenSource: "estimated", Settlement: "upstream_eof_missing_usage",
			},
		},
		{
			Name: "parked_after_finish",
			Call: openaiChat("parked", true, nil),
			Want: expect{
				Status: 200, TokenSource: "estimated",
				Settlement: "upstream_eof_missing_usage",
				StreamEnd:  "parked_after_finish",
			},
		},
		{
			Name: "minimax_no_include_usage_inject",
			Call: openaiChat("minimax-chat", true, nil),
			Want: expect{
				Status: 200, IncludeUsage: boolPtr(false),
			},
		},
		{
			Name: "anthropic_stream_provider",
			Call: anthropicMsg("claude-sonnet", true),
			Want: expect{
				Status: 200, TokenSource: "provider", Semantic: "anthropic",
				Settlement: "final_usage_present",
			},
		},
		{
			Name: "gemini_stream_provider",
			Call: geminiStream("gemini-2.5-flash"),
			Want: expect{
				Status: 200, TokenSource: "provider", Semantic: "gemini",
				Settlement: "final_usage_present",
			},
		},
		{
			Name: "client_abort_after_chunks",
			Call: openaiChatAbort("abort-no-usage"),
			Want: expect{
				TokenSource: "estimated", Settlement: "client_gone_after_chunks",
				StreamEnd:   "client_disconnect",
			},
		},
		{
			Name: "client_abort_trailing_usage",
			Call: openaiChatAbort("abort-tail-usage"),
			Want: expect{
				TokenSource: "provider", Settlement: "final_usage_present",
				StreamEnd:   "client_disconnect",
				Prompt:      11, Completion: 22, Total: 33,
			},
		},
	}

	slow := []probeCase{
		{
			Name: "idle_timeout_after_first_token",
			Call: openaiChat("idle-stall", true, nil),
			Want: expect{
				TokenSource: "estimated", Settlement: "upstream_eof_missing_usage",
				StreamEnd: "idle_timeout",
			},
		},
		{
			Name: "hard_stream_timeout",
			Call: openaiChat("hard-drip", true, nil),
			Want: expect{
				TokenSource: "estimated", Settlement: "upstream_eof_missing_usage",
				StreamEnd: "stream_timeout",
			},
		},
	}

	total := len(cases) + len(slow)
	failed := 0
	offset := 0
	runBatch := func(batch []probeCase) {
		for _, c := range batch {
			offset++
			if err := resetMockRequests(); err != nil {
				fmt.Printf("  RESET ERROR: %v\n", err)
				failed++
				continue
			}
			fmt.Printf("\n── %d/%d %s ──\n", offset, total, c.Name)
			res, err := c.Call()
			if err != nil {
				fmt.Printf("  CALL ERROR: %v\n", err)
				failed++
				continue
			}
			ev, evErr := waitUsageEvent(ctx, rdb, res.RequestID, 8*time.Second)
			if evErr != nil {
				fmt.Printf("  EVENT ERROR: %v (http=%d body=%s)\n", evErr, res.Status, clip(res.Body, 180))
				failed++
				continue
			}
			up, _ := lastMockRequest()
			problems := check(c.Want, res, ev, up)
			if len(problems) == 0 {
				fmt.Printf("  PASS  http=%d src=%s sem=%s settle=%s end=%s tokens=%d/%d/%d include=%v path=%s\n",
					res.Status, ev.TokenSource, ev.UsageSemantic, ev.SettlementReason, ev.StreamEndReason,
					ev.PromptTokens, ev.CompletionTokens, ev.TotalTokens, capturedIncludeUsage(up), capturedPath(up))
				continue
			}
			failed++
			fmt.Printf("  FAIL  http=%d src=%s sem=%s settle=%s end=%s tokens=%d/%d/%d extras=%v\n",
				res.Status, ev.TokenSource, ev.UsageSemantic, ev.SettlementReason, ev.StreamEndReason,
				ev.PromptTokens, ev.CompletionTokens, ev.TotalTokens, ev.TokenExtras)
			for _, p := range problems {
				fmt.Printf("    - %s\n", p)
			}
		}
	}
	runBatch(cases)
	if err := applyPlatform(ctx, rdb, platformTimeouts{IdleMs: 800, StreamMs: 300000, DrainMs: 150, FirstTokenMs: 30000}); err != nil {
		return fmt.Errorf("set idle timeout: %w", err)
	}
	runBatch(slow[:1])
	if err := applyPlatform(ctx, rdb, platformTimeouts{IdleMs: 20000, StreamMs: 6000, DrainMs: 150, FirstTokenMs: 4000}); err != nil {
		return fmt.Errorf("set hard stream timeout: %w", err)
	}
	runBatch(slow[1:])
	if err := applyPlatform(ctx, rdb, platformTimeouts{IdleMs: 45000, StreamMs: 300000, DrainMs: 5000, FirstTokenMs: 30000}); err != nil {
		fmt.Printf("WARN: restore stream timeouts: %v\n", err)
	}
	fmt.Printf("\n======== %d cases, %d failed ========\n", total, failed)
	if failed > 0 {
		return fmt.Errorf("%d case(s) failed", failed)
	}
	return nil
}

type expect struct {
	Status            int
	TokenSource       string
	Semantic          string
	Settlement        string
	StreamEnd         string
	Prompt            int
	Completion        int
	Total             int
	CachedTokens      int64
	IncludeUsage      *bool
	UpstreamPath      string
	ClientSSEHasUsage *bool
}

type probeCase struct {
	Name string
	Call func() (callResult, error)
	Want expect
}

type callResult struct {
	Status    int
	RequestID string
	Body      string
}

type usageEvent struct {
	RequestID        string           `json:"request_id"`
	TokenSource      string           `json:"token_source"`
	UsageSemantic    string           `json:"usage_semantic"`
	SettlementReason string           `json:"settlement_reason"`
	StreamEndReason  string           `json:"stream_end_reason"`
	PromptTokens     int              `json:"prompt_tokens"`
	CompletionTokens int              `json:"completion_tokens"`
	TotalTokens      int              `json:"total_tokens"`
	TokenExtras      map[string]int64 `json:"token_extras"`
	StatusCode       int              `json:"status_code"`
	QuotaSettlement  string           `json:"quota_settlement"`
}

type mockReq struct {
	Path string `json:"path"`
	Body string `json:"body"`
}

func check(want expect, res callResult, ev usageEvent, up *mockReq) []string {
	var problems []string
	if want.Status != 0 && res.Status != want.Status {
		problems = append(problems, fmt.Sprintf("http status %d want %d", res.Status, want.Status))
	}
	if want.TokenSource != "" && ev.TokenSource != want.TokenSource {
		problems = append(problems, fmt.Sprintf("token_source %q want %q", ev.TokenSource, want.TokenSource))
	}
	if want.Semantic != "" && ev.UsageSemantic != want.Semantic {
		problems = append(problems, fmt.Sprintf("usage_semantic %q want %q", ev.UsageSemantic, want.Semantic))
	}
	if want.Settlement != "" && ev.SettlementReason != want.Settlement {
		problems = append(problems, fmt.Sprintf("settlement_reason %q want %q", ev.SettlementReason, want.Settlement))
	}
	if want.StreamEnd != "" && ev.StreamEndReason != want.StreamEnd {
		problems = append(problems, fmt.Sprintf("stream_end_reason %q want %q", ev.StreamEndReason, want.StreamEnd))
	}
	if want.Prompt != 0 && ev.PromptTokens != want.Prompt {
		problems = append(problems, fmt.Sprintf("prompt_tokens %d want %d", ev.PromptTokens, want.Prompt))
	}
	if want.Completion != 0 && ev.CompletionTokens != want.Completion {
		problems = append(problems, fmt.Sprintf("completion_tokens %d want %d", ev.CompletionTokens, want.Completion))
	}
	if want.Total != 0 && ev.TotalTokens != want.Total {
		problems = append(problems, fmt.Sprintf("total_tokens %d want %d", ev.TotalTokens, want.Total))
	}
	if want.CachedTokens != 0 && ev.TokenExtras["cached_tokens"] != want.CachedTokens {
		problems = append(problems, fmt.Sprintf("token_extras.cached_tokens %d want %d extras=%v", ev.TokenExtras["cached_tokens"], want.CachedTokens, ev.TokenExtras))
	}
	if want.IncludeUsage != nil {
		got := capturedIncludeUsage(up)
		if got != *want.IncludeUsage {
			problems = append(problems, fmt.Sprintf("upstream include_usage=%v want %v body=%s", got, *want.IncludeUsage, clip(capturedBody(up), 200)))
		}
	}
	if want.UpstreamPath != "" && capturedPath(up) != want.UpstreamPath {
		problems = append(problems, fmt.Sprintf("upstream path %q want %q", capturedPath(up), want.UpstreamPath))
	}
	if want.ClientSSEHasUsage != nil {
		has := strings.Contains(res.Body, `"usage"`)
		if has != *want.ClientSSEHasUsage {
			problems = append(problems, fmt.Sprintf("client SSE usage present=%v want %v", has, *want.ClientSSEHasUsage))
		}
	}
	return problems
}

func openaiChat(modelName string, stream bool, streamOptions map[string]any) func() (callResult, error) {
	return func() (callResult, error) {
		body := map[string]any{
			"model":    modelName,
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
			"stream":   stream,
		}
		if streamOptions != nil {
			body["stream_options"] = streamOptions
		}
		return doJSON(http.MethodPost, gatewayURL+"/v1/chat/completions", body, 0)
	}
}

func openaiChatAbort(modelName string) func() (callResult, error) {
	return func() (callResult, error) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		raw, _ := json.Marshal(map[string]any{
			"model":    modelName,
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
			"stream":   true,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, gatewayURL+"/v1/chat/completions", bytes.NewReader(raw))
		if err != nil {
			return callResult{}, err
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return callResult{}, err
		}
		rid := resp.Header.Get("X-Request-ID")
		buf := make([]byte, 64)
		_, _ = resp.Body.Read(buf)
		cancel()
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return callResult{Status: resp.StatusCode, RequestID: rid, Body: string(buf)}, nil
	}
}

func anthropicMsg(modelName string, stream bool) func() (callResult, error) {
	return func() (callResult, error) {
		body := map[string]any{
			"model":      modelName,
			"max_tokens": 64,
			"stream":     stream,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		}
		return doJSONHeaders(http.MethodPost, gatewayURL+"/v1/messages", body, map[string]string{
			"anthropic-version": "2023-06-01",
		}, 0)
	}
}

func geminiStream(modelName string) func() (callResult, error) {
	return func() (callResult, error) {
		body := map[string]any{
			"contents": []map[string]any{{
				"role":  "user",
				"parts": []map[string]string{{"text": "hi"}},
			}},
		}
		path := gatewayURL + "/v1beta/models/" + modelName + ":streamGenerateContent"
		return doJSON(http.MethodPost, path, body, 0)
	}
}

func doJSON(method, url string, body any, timeout time.Duration) (callResult, error) {
	return doJSONHeaders(method, url, body, nil, timeout)
}

func doJSONHeaders(method, url string, body any, extra map[string]string, timeout time.Duration) (callResult, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return callResult{}, err
	}
	if timeout == 0 {
		timeout = 25 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(raw))
	if err != nil {
		return callResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return callResult{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return callResult{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-ID"), Body: string(b)}, nil
}

func waitUsageEvent(ctx context.Context, rdb *redis.Client, requestID string, d time.Duration) (usageEvent, error) {
	deadline := time.Now().Add(d)
	if requestID == "" {
		return usageEvent{}, fmt.Errorf("empty X-Request-ID")
	}
	for time.Now().Before(deadline) {
		vals, err := rdb.XRevRangeN(ctx, usageStream, "+", "-", 30).Result()
		if err != nil {
			return usageEvent{}, err
		}
		for _, m := range vals {
			body, _ := m.Values["body"].(string)
			var ev usageEvent
			if json.Unmarshal([]byte(body), &ev) == nil && ev.RequestID == requestID {
				return ev, nil
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return usageEvent{}, fmt.Errorf("no UsageEvent for %s within %s", requestID, d)
}

func seed(ctx context.Context, rdb *redis.Client) error {
	upstream := "http://127.0.0.1:18080"
	providers := []configsync.ProviderInfo{
		openaiCompatProvider("openai", "OpenAI mock", "/v1", []string{"openai.chat_completions.full"}),
		{
			ID:      "doubao",
			Code:    "doubao",
			Name:    "Doubao mock",
			BaseURL: upstream,
			Status:  "active",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:               "doubao-chat",
				OutboundProtocol:   bindingspec.OutboundDoubaoArk,
				PathPrefix:         "/api/v3",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: []string{"openai.chat_completions.full"},
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}},
			}},
		},
		{
			ID:      "glm",
			Code:    "glm",
			Name:    "GLM mock",
			BaseURL: upstream,
			Status:  "active",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:               "glm-chat",
				OutboundProtocol:   bindingspec.OutboundGLM,
				PathPrefix:         "/api/paas/v4",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: []string{"openai.chat_completions.full"},
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}},
			}},
		},
		{
			ID:      "minimax",
			Code:    "minimax",
			Name:    "MiniMax mock",
			BaseURL: upstream + "/openai",
			Status:  "active",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:               "minimax-chat",
				OutboundProtocol:   bindingspec.OutboundOpenAI,
				PathPrefix:         "/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: []string{"openai.chat_completions.base"},
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}},
			}},
		},
		{
			ID:      "anthropic",
			Code:    "anthropic",
			Name:    "Anthropic mock",
			BaseURL: upstream,
			Status:  "active",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:               "anthropic-messages",
				OutboundProtocol:   bindingspec.OutboundAnthropic,
				PathPrefix:         "/v1",
				AuthScheme:         "x-api-key",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: []string{"openai.chat_completions.base"},
				Accepts: []configsync.BindingAccept{{
					Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages",
				}},
			}},
		},
		{
			ID:      "gemini",
			Code:    "gemini",
			Name:    "Gemini mock",
			BaseURL: upstream,
			Status:  "active",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:               "gemini-generate",
				OutboundProtocol:   bindingspec.OutboundGemini,
				PathPrefix:         "/v1beta",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: []string{"openai.chat_completions.base"},
				Accepts: []configsync.BindingAccept{{
					Protocol: "gemini", Capabilities: []string{"chat"}, RequestContract: "gemini_generate",
				}},
			}},
		},
	}
	for _, p := range providers {
		if err := rdb.HSet(ctx, configsync.KeyProviders, p.ID, mustJSON(p)).Err(); err != nil {
			return err
		}
		entry := configsync.KeyPoolEntry{
			KeyID: p.ID + "-key", Alias: p.ID, Ciphertext: "{plaintext:dev-mockllm-key}",
			Priority: 1, Status: "enabled",
		}
		if err := rdb.HSet(ctx, configsync.KeyPoolKey(p.ID), entry.KeyID, mustJSON(entry)).Err(); err != nil {
			return err
		}
		meta := configsync.KeyPoolMeta{ProviderID: p.ID, Strategy: "priority"}
		if err := rdb.HSet(ctx, configsync.KeyKeyPoolMeta, p.ID, mustJSON(meta)).Err(); err != nil {
			return err
		}
	}

	type pair struct {
		model, provider, upstream string
	}
	pairs := []pair{
		{"gpt-4o", "openai", "gpt-4o"},
		{"deepseek-chat", "openai", "deepseek-chat"},
		{"kimi-k2", "openai", "kimi-k2"},
		{"no-usage", "openai", "no-usage"},
		{"eof-seal", "openai", "eof-seal"},
		{"drop-mid", "openai", "drop-mid"},
		{"parked", "openai", "parked"},
		{"idle-stall", "openai", "idle-stall"},
		{"hard-drip", "openai", "hard-drip"},
		{"abort-tail-usage", "openai", "abort-tail-usage"},
		{"abort-no-usage", "openai", "abort-no-usage"},
		{"doubao-pro", "doubao", "doubao-pro"},
		{"glm-4", "glm", "glm-4"},
		{"minimax-chat", "minimax", "minimax-chat"},
		{"claude-sonnet", "anthropic", "claude-sonnet"},
		{"gemini-2.5-flash", "gemini", "gemini-2.5-flash"},
	}
	for _, p := range pairs {
		cat := configsync.ModelCatalogEntry{
			ModelID: p.model, DisplayName: p.model, Capabilities: []string{"chat"},
			ContextWindow: 128000, MaxOutput: 4096, OwnedBy: p.provider,
		}
		if err := rdb.HSet(ctx, configsync.KeyModelCatalog, p.model, mustJSON(cat)).Err(); err != nil {
			return err
		}
		route := configsync.RouteConfig{
			ModelID: p.model, ProviderStrategy: "priority",
			Providers: []configsync.RouteEntry{{
				ProviderID: p.provider, UpstreamModel: p.upstream, Priority: 1, Weight: 1, Status: "active",
			}},
		}
		if err := rdb.HSet(ctx, configsync.KeyRoutes, p.model, mustJSON(route)).Err(); err != nil {
			return err
		}
	}

	h := hmac.New(sha256.New, []byte(hmacSecret))
	h.Write([]byte(apiKey))
	keyHash := hex.EncodeToString(h.Sum(nil))
	keymeta := model.KeyMeta{
		KeyID:         "key-test-001",
		Status:        "active",
		SchemaVersion: model.PolicySchemaVersion,
		ScopeAttrs:    map[string]string{"tenant_id": "tenant-test-001"},
	}
	if err := rdb.HSet(ctx, configsync.KeyKeymeta, keyHash, mustJSON(keymeta)).Err(); err != nil {
		return err
	}

	rev := fmt.Sprintf("%d", time.Now().UnixNano())
	if err := rdb.Set(ctx, configsync.KeyTopologyRevision, rev, 0).Err(); err != nil {
		return err
	}
	if err := rdb.Set(ctx, configsync.KeyCredentialRevision, rev, 0).Err(); err != nil {
		return err
	}
	msg, _ := json.Marshal(configsync.UpdateMessage{Type: "full_reload"})
	return rdb.Publish(ctx, configsync.ChannelConfigUpdate, msg).Err()
}

func openaiCompatProvider(id, name, prefix string, profiles []string) configsync.ProviderInfo {
	return configsync.ProviderInfo{
		ID: id, Code: id, Name: name, BaseURL: "http://127.0.0.1:18080", Status: "active",
		ProtocolBindings: []configsync.ProtocolBinding{{
			Name: id + "-chat", OutboundProtocol: bindingspec.OutboundOpenAI,
			PathPrefix: prefix, AuthScheme: "bearer", TranslatorKey: "passthrough",
			CapabilityProfiles: profiles,
			Accepts: []configsync.BindingAccept{{
				Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
			}},
		}},
	}
}

func putScenarios() error {
	if err := httpDo("POST", mockURL+"/admin/reset", nil); err != nil {
		return err
	}
	type sc struct {
		path string
		body any
	}
	disconnectAt := 1
	items := []sc{
		{"/admin/scenarios/openai/gpt-4o", map[string]any{
			"provider": "openai", "model": "gpt-4o", "mode": "stream", "status_code": 200,
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30},
		}},
		{"/admin/scenarios/openai/gpt-4o", map[string]any{
			"provider": "openai", "model": "gpt-4o", "mode": "chat", "status_code": 200,
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30},
		}},
		{"/admin/scenarios/openai/deepseek-chat", map[string]any{
			"provider": "openai", "model": "deepseek-chat", "mode": "stream", "status_code": 200,
			"usage": map[string]any{
				"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120,
				"raw": json.RawMessage(`{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":40}}`),
			},
		}},
		{"/admin/scenarios/openai/kimi-k2", map[string]any{
			"provider": "openai", "model": "kimi-k2", "mode": "stream", "status_code": 200,
			"usage": map[string]any{
				"prompt_tokens": 80, "completion_tokens": 10, "total_tokens": 90,
				"raw": json.RawMessage(`{"prompt_tokens":80,"completion_tokens":10,"total_tokens":90,"cached_tokens":40}`),
			},
		}},
		{"/admin/scenarios/openai/no-usage", map[string]any{
			"provider": "openai", "model": "no-usage", "mode": "stream", "status_code": 200,
			"stream": map[string]any{"chunk_interval_ms": 5, "chunks": []map[string]any{
				{"type": "delta", "content": "hello"},
				{"type": "done"},
			}},
		}},
		{"/admin/scenarios/openai/eof-seal", map[string]any{
			"provider": "openai", "model": "eof-seal", "mode": "stream", "status_code": 200,
			"usage": map[string]any{"prompt_tokens": 11, "completion_tokens": 22, "total_tokens": 33},
			"stream": map[string]any{"chunk_interval_ms": 5, "chunks": []map[string]any{
				{"type": "delta", "content": "hello"},
				{"type": "usage"},
			}},
		}},
		{"/admin/scenarios/openai/drop-mid", map[string]any{
			"provider": "openai", "model": "drop-mid", "mode": "stream", "status_code": 200,
			"stream": map[string]any{
				"chunk_interval_ms": 20, "disconnect_at_chunk": disconnectAt,
				"chunks": []map[string]any{
					{"type": "delta", "content": "hello"},
					{"type": "delta", "content": " world"},
					{"type": "usage"},
					{"type": "done"},
				},
			},
		}},
		{"/admin/scenarios/openai/parked", map[string]any{
			"provider": "openai", "model": "parked", "mode": "stream", "status_code": 200,
			"stream": map[string]any{"chunk_interval_ms": 10, "chunks": []map[string]any{
				{"type": "delta", "content": "hello"},
				{"type": "finish"},
				{"type": "comment", "content": "keepalive"},
				{"type": "comment", "content": "keepalive"},
			}},
		}},
		{"/admin/scenarios/openai/idle-stall", map[string]any{
			"provider": "openai", "model": "idle-stall", "mode": "stream", "status_code": 200,
			"stream": map[string]any{
				"chunk_interval_ms": 5, "hang_after_chunk": 0, "hang_for_ms": 8000,
				"chunks": []map[string]any{{"type": "delta", "content": "hello"}},
			},
		}},
		{"/admin/scenarios/openai/abort-no-usage", map[string]any{
			"provider": "openai", "model": "abort-no-usage", "mode": "stream", "status_code": 200,
			"stream": map[string]any{
				"chunk_interval_ms": 5, "hang_after_chunk": 0, "hang_for_ms": 3000,
				"chunks": []map[string]any{{"type": "delta", "content": "hello"}},
			},
		}},
		{"/admin/scenarios/openai/abort-tail-usage", map[string]any{
			"provider": "openai", "model": "abort-tail-usage", "mode": "stream", "status_code": 200,
			"usage": map[string]any{"prompt_tokens": 11, "completion_tokens": 22, "total_tokens": 33},
			"stream": map[string]any{
				"chunk_interval_ms": 400,
				"chunks": []map[string]any{
					{"type": "delta", "content": "hello"},
					{"type": "usage"},
					{"type": "done"},
				},
			},
		}},
		{"/admin/scenarios/openai/hard-drip", map[string]any{
			"provider": "openai", "model": "hard-drip", "mode": "stream", "status_code": 200,
			"stream": map[string]any{
				"chunk_interval_ms": 80,
				"chunks":            hardDripChunks(90),
			},
		}},
		{"/admin/scenarios/openai/doubao-pro", map[string]any{
			"provider": "openai", "model": "doubao-pro", "mode": "stream", "status_code": 200,
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30},
		}},
		{"/admin/scenarios/openai/glm-4", map[string]any{
			"provider": "openai", "model": "glm-4", "mode": "stream", "status_code": 200,
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30},
		}},
		{"/admin/scenarios/openai/minimax-chat", map[string]any{
			"provider": "openai", "model": "minimax-chat", "mode": "stream", "status_code": 200,
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30},
		}},
		{"/admin/scenarios/anthropic/claude-sonnet", map[string]any{
			"provider": "anthropic", "model": "claude-sonnet", "mode": "stream", "status_code": 200,
			"usage": map[string]any{"prompt_tokens": 8, "completion_tokens": 12, "total_tokens": 20},
		}},
	}
	for _, item := range items {
		raw, _ := json.Marshal(item.body)
		req, err := http.NewRequest(http.MethodPut, mockURL+item.path, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("PUT %s → %d", item.path, resp.StatusCode)
		}
	}
	return nil
}

func resetMockRequests() error {
	return httpDo("DELETE", mockURL+"/admin/requests", nil)
}

func lastMockRequest() (*mockReq, error) {
	resp, err := http.Get(mockURL + "/admin/requests")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var recs []mockReq
	if err := json.NewDecoder(resp.Body).Decode(&recs); err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return nil, nil
	}
	return &recs[len(recs)-1], nil
}

func capturedIncludeUsage(up *mockReq) bool {
	if up == nil {
		return false
	}
	var body map[string]any
	if json.Unmarshal([]byte(up.Body), &body) != nil {
		return false
	}
	so, _ := body["stream_options"].(map[string]any)
	if so == nil {
		return false
	}
	switch v := so["include_usage"].(type) {
	case bool:
		return v
	case string:
		return v == "true"
	default:
		return false
	}
}

func capturedPath(up *mockReq) string {
	if up == nil {
		return ""
	}
	return up.Path
}

func capturedBody(up *mockReq) string {
	if up == nil {
		return ""
	}
	return up.Body
}

func waitCatalog(ctx context.Context, models []string) error {
	deadline := time.Now().Add(15 * time.Second)
	lastStatus := 0
	lastBody := ""
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, gatewayURL+"/v1/models", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		resp, err := http.DefaultClient.Do(req)
		var res callResult
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			res = callResult{Status: resp.StatusCode, Body: string(b)}
			lastStatus = res.Status
			lastBody = res.Body
		}
		if err == nil && res.Status == 200 {
			ok := true
			for _, m := range models {
				if !strings.Contains(res.Body, m) {
					ok = false
					break
				}
			}
			if ok {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	return fmt.Errorf("catalog not ready after seed (models=%v last_http=%d body=%s)", models, lastStatus, clip(lastBody, 240))
}

func waitHTTP(ctx context.Context, url string, d time.Duration) error {
	deadline := time.Now().Add(d)
	var last error
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				return nil
			}
			last = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			last = err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return last
}

type platformTimeouts struct {
	IdleMs       int
	StreamMs     int
	DrainMs      int
	FirstTokenMs int
}

func applyPlatform(ctx context.Context, rdb *redis.Client, t platformTimeouts) error {
	payload := map[string]int{
		"stream_idle_timeout_ms":  t.IdleMs,
		"stream_timeout_ms":       t.StreamMs,
		"stream_usage_drain_ms":   t.DrainMs,
		"first_token_timeout_ms":  t.FirstTokenMs,
	}
	if err := rdb.Set(ctx, configsync.KeyPlatformConfig, mustJSON(payload), 0).Err(); err != nil {
		return err
	}
	rev := time.Now().UnixNano()
	if err := rdb.Set(ctx, configsync.KeyPlatformRevision, fmt.Sprintf("%d", rev), 0).Err(); err != nil {
		return err
	}
	msg, err := json.Marshal(configsync.UpdateMessage{Type: "platform_update", Revision: rev})
	if err != nil {
		return err
	}
	if err := rdb.Publish(ctx, configsync.ChannelConfigUpdate, msg).Err(); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)
	return nil
}

func hardDripChunks(n int) []map[string]any {
	out := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, map[string]any{"type": "delta", "content": "x"})
	}
	return out
}

func httpDo(method, url string, body any) error {
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s → %d", method, url, resp.StatusCode)
	}
	return nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func boolPtr(v bool) *bool { return &v }

func clip(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
