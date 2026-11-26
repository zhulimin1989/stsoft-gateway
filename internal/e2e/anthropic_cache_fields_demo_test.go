package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 这个 demo 不做严格断言,只把"上游发了什么 + 客户端收到什么"完整打印出来,
// 用来回答"网关有没有剥离 Anthropic cache 字段"的实际问题。
//
// 三个对照场景:
//  1. 上游发完整 cache 字段(input + output + cache_creation_input_tokens +
//     cache_read_input_tokens + cache_creation 嵌套 + server_tool_use +
//     service_tier),走 fast_path → 客户端看到啥
//  2. 上游漏发 cache 字段(只有 input + output)走 fast_path → 客户端看到啥
//  3. 上游发完整 cache 字段,走 adapter path(跨协议)→ 客户端看到啥
func TestDEMO_AnthropicCacheFields_Empirical(t *testing.T) {
	type scenario struct {
		name         string
		upstreamBody map[string]any
		gatewayPath  string // "fast_path" or "adapter"
	}

	fullUpstream := map[string]any{
		"id":          "msg_full",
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
			"cache_creation": map[string]any{
				"ephemeral_5m_input_tokens": 148,
				"ephemeral_1h_input_tokens": 100,
			},
			"server_tool_use": map[string]any{
				"web_search_requests": 3,
			},
			"service_tier": "priority",
		},
	}

	minimalUpstream := map[string]any{
		"id":          "msg_minimal",
		"type":        "message",
		"role":        "assistant",
		"model":       "claude-sonnet-4-6",
		"content":     []any{map[string]any{"type": "text", "text": "ok"}},
		"stop_reason": "end_turn",
		"usage": map[string]any{
			"input_tokens":  1200,
			"output_tokens": 10,
		},
	}

	scenarios := []scenario{
		{name: "S1_FastPath_UpstreamFullFields", upstreamBody: fullUpstream, gatewayPath: "fast_path"},
		{name: "S2_FastPath_UpstreamMinimalFields", upstreamBody: minimalUpstream, gatewayPath: "fast_path"},
		{name: "S3_AdapterPath_UpstreamFullFields", upstreamBody: fullUpstream, gatewayPath: "adapter"},
		{name: "S4_AdapterPath_UpstreamMinimalFields", upstreamBody: minimalUpstream, gatewayPath: "adapter"},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(sc.upstreamBody)
			}))
			defer up.Close()

			var gateway *gatewayHandle
			if sc.gatewayPath == "fast_path" {
				gateway = newIPv4TestServerHandle(t, newAnthropicFastPathGateway(up.URL))
			} else {
				gateway = newIPv4TestServerHandle(t, newAnthropicGateway(up.URL, []model.PoolKey{
					{ID: "k-anthropic", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
				}))
			}
			defer gateway.Close()

			body := `{"model":"claude-3-5-sonnet","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`
			resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)

			var clientPayload map[string]any
			if err := json.Unmarshal(raw, &clientPayload); err != nil {
				t.Fatalf("decode response: %v\nbody=%s", err, raw)
			}

			upstreamUsage, _ := sc.upstreamBody["usage"].(map[string]any)
			clientUsage, _ := clientPayload["usage"].(map[string]any)

			t.Logf("=== %s (%s) ===", sc.name, sc.gatewayPath)
			t.Logf("UPSTREAM TOP-LEVEL fields: %v", sortedKeys(sc.upstreamBody))
			t.Logf("UPSTREAM FULL payload: %s", mustJSON(sc.upstreamBody))
			t.Logf("CLIENT   TOP-LEVEL fields: %v", sortedKeys(clientPayload))
			t.Logf("CLIENT   FULL payload: %s", mustJSON(clientPayload))
			t.Logf("TOP-LEVEL DIFF (upstream had / client lost):    %v", diffKeys(sc.upstreamBody, clientPayload))
			t.Logf("TOP-LEVEL DIFF (client got but upstream didn't): %v", diffKeys(clientPayload, sc.upstreamBody))
			t.Logf("USAGE DIFF (upstream had / client lost):    %v", diffKeys(upstreamUsage, clientUsage))
			t.Logf("USAGE DIFF (client got but upstream didn't): %v", diffKeys(clientUsage, upstreamUsage))
		})
	}
}

type gatewayHandle struct {
	URL   string
	close func()
}

func (g *gatewayHandle) Close() { g.close() }

func newIPv4TestServerHandle(t *testing.T, handler http.Handler) *gatewayHandle {
	srv := newIPv4TestServer(t, handler)
	return &gatewayHandle{URL: srv.URL, close: srv.Close}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func diffKeys(a, b map[string]any) []string {
	out := []string{}
	for k := range a {
		if _, ok := b[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func mustJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}
