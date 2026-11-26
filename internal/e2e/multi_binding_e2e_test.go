package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type e2eCaptureEmitter struct {
	request []*model.RequestEvent
	usage   []*model.UsageEvent
}

func (e *e2eCaptureEmitter) EmitUsage(event *model.UsageEvent) { e.usage = append(e.usage, event) }
func (e *e2eCaptureEmitter) EmitOps(_ *model.OpsEvent)         {}
func (e *e2eCaptureEmitter) EmitRequest(event *model.RequestEvent) {
	e.request = append(e.request, event)
}

// ============================================================
// Multi-binding e2e (binding-based routing redesign)
//
// Covers the scenarios spec'd in the binding-based-routing design:
//
//  1. Same provider + same upstream key serves multiple inbound paths
//     (std GLM / GLM Coding / Anthropic-compat). The BindingResolver picks
//     the right binding via (inbound_protocol, capability, request_contract)
//     against the provider's protocol_bindings in the snapshot.
//  2. /v1/responses Native vs Compatible behavior (Native binding flips
//     rc.ResponsesMode to native_passthrough; Compatible stays compatible),
//     and stateful requests prefer Native over Compatible.
//  3. Provider binding misconfig is rejected at provider-precheck time
//     (cmd/gateway/provider_validate_test.go).
//  4. The catalog-derived default openai binding routes a plain chat
//     request (no per-test snapshot needed).
// ============================================================

// multiBindingAdapters registers the union of chat adapters the
// multi-binding scenarios need on the upstream side: glm (Zhipu) +
// anthropic. Single provider id "zhipu" gets both adapters keyed by
// bundle so the binding selection happens via plan.ResolvedApiType.
func multiBindingAdapters() *upstream.AdapterRegistry {
	reg := upstream.NewDefaultAdapterRegistry(nil)
	// zhipu adapter for glm + glm_coding bindings (same chat.Zhipu impl).
	zhipu := chat.NewZhipu()
	reg.RegisterRequest("zhipu", zhipu)
	reg.RegisterResponse("zhipu", zhipu)
	return reg
}

func multiBindingFormatters() *respkg.FormatterRegistry {
	// All built-ins keyed by ResponseContract — covers Chat completions,
	// Responses, Anthropic and Gemini in one call.
	return respkg.NewDefaultFormatterRegistry()
}

func e2eProtocolBindings(names []string) []configsync.ProtocolBinding {
	bindings := make([]configsync.ProtocolBinding, 0, len(names)+1)
	openaiFull := []string{"openai.chat_completions.full"}
	anthropicFull := []string{"anthropic.messages.base", "anthropic.messages.tools", "openai.chat_completions.full"}
	geminiFull := []string{"gemini.generate_content.base", "gemini.generate_content.tools", "openai.chat_completions.full"}
	for _, name := range names {
		switch name {
		case "openai":
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:               "openai-chat",
				OutboundProtocol:   "openai",
				PathPrefix:         "/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: openaiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}, {
					Protocol: "openai", Capabilities: []string{"embeddings"}, RequestContract: "embeddings",
				}},
			}, configsync.ProtocolBinding{
				Name:               "responses-to-openai-chat",
				OutboundProtocol:   "openai",
				PathPrefix:         "/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      bindingspec.TranslatorResponsesToChat,
				Bridge:             bindingspec.BridgeResponsesToChat,
				CapabilityProfiles: openaiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "responses", Capabilities: []string{"chat"}, RequestContract: "responses",
				}},
			}, configsync.ProtocolBinding{
				Name:               "anthropic-to-openai-chat",
				OutboundProtocol:   "openai",
				PathPrefix:         "/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      bindingspec.TranslatorStandardToOpenAI,
				Bridge:             bindingspec.BridgeAnthropicToOpenAIChat,
				CapabilityProfiles: openaiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages",
				}},
			}, configsync.ProtocolBinding{
				Name:               "gemini-to-openai-chat",
				OutboundProtocol:   "openai",
				PathPrefix:         "/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      "standard_to_openai",
				CapabilityProfiles: openaiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "gemini", Capabilities: []string{"chat"}, RequestContract: "gemini_generate",
				}},
			})
		case "openai_responses":
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:               "openai-responses-native",
				OutboundProtocol:   "openai_responses",
				PathPrefix:         "/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: []string{"openai.responses.base"},
				Accepts: []configsync.BindingAccept{{
					Protocol: "responses", Capabilities: []string{"chat"}, RequestContract: "responses",
				}},
			})
		case "glm":
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:               "glm-chat",
				OutboundProtocol:   "glm",
				PathPrefix:         "/api/paas/v4",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: openaiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "glm", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}, {
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}, {
					Protocol: "openai", Capabilities: []string{"embeddings"}, RequestContract: "embeddings",
				}},
			})
		case "glm_coding":
			// Live GLM coding shape (2026-06-30 prod redis): the binding
			// accepts BOTH the vendor row and openai×chat_completions. G4 P1
			// stamps the coding URL's inbound protocol as openai, so the
			// openai row is what matches; the vendor row stays to prove old
			// payload shapes keep loading (configsync normalization dedupes
			// it when this info goes through the real load path).
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:               "glm-coding-chat",
				OutboundProtocol:   "glm",
				PathPrefix:         "/api/coding/paas/v4",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: openaiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "glm_coding", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}, {
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}},
			})
		case "anthropic":
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:               "anthropic-messages",
				OutboundProtocol:   "anthropic",
				PathPrefix:         "/v1",
				AuthScheme:         "x-api-key",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: anthropicFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages",
				}, {
					Protocol: "anthropic", Capabilities: []string{"count_tokens"}, RequestContract: "anthropic_count_tokens",
				}},
			}, configsync.ProtocolBinding{
				Name:               "openai-to-anthropic-messages",
				OutboundProtocol:   "anthropic",
				PathPrefix:         "/v1",
				AuthScheme:         "x-api-key",
				TranslatorKey:      "standard_to_anthropic",
				CapabilityProfiles: anthropicFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}},
			}, configsync.ProtocolBinding{
				Name:               "responses-to-anthropic-messages",
				OutboundProtocol:   "anthropic",
				PathPrefix:         "/v1",
				AuthScheme:         "x-api-key",
				TranslatorKey:      "responses_to_chat_synthesis",
				CapabilityProfiles: anthropicFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "responses", Capabilities: []string{"chat"}, RequestContract: "responses",
				}},
			}, configsync.ProtocolBinding{
				Name:               "gemini-to-anthropic-messages",
				OutboundProtocol:   "anthropic",
				PathPrefix:         "/v1",
				AuthScheme:         "x-api-key",
				TranslatorKey:      "standard_to_anthropic",
				CapabilityProfiles: anthropicFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "gemini", Capabilities: []string{"chat"}, RequestContract: "gemini_generate",
				}},
			})
		case "gemini":
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:               "gemini-generate",
				OutboundProtocol:   "gemini",
				PathPrefix:         "/v1beta",
				AuthScheme:         "google-key",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: geminiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "gemini", Capabilities: []string{"chat"}, RequestContract: "gemini_generate",
				}, {
					Protocol: "openai", Capabilities: []string{"embeddings"}, RequestContract: "embeddings",
				}},
			}, configsync.ProtocolBinding{
				Name:               "openai-to-gemini-generate",
				OutboundProtocol:   "gemini",
				PathPrefix:         "/v1beta",
				AuthScheme:         "google-key",
				TranslatorKey:      "standard_to_gemini",
				CapabilityProfiles: geminiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}},
			}, configsync.ProtocolBinding{
				Name:               "anthropic-to-gemini-generate",
				OutboundProtocol:   "gemini",
				PathPrefix:         "/v1beta",
				AuthScheme:         "google-key",
				TranslatorKey:      "standard_to_gemini",
				CapabilityProfiles: geminiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages",
				}},
			}, configsync.ProtocolBinding{
				Name:               "responses-to-gemini-generate",
				OutboundProtocol:   "gemini",
				PathPrefix:         "/v1beta",
				AuthScheme:         "google-key",
				TranslatorKey:      "responses_to_chat_synthesis",
				CapabilityProfiles: geminiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "responses", Capabilities: []string{"chat"}, RequestContract: "responses",
				}},
			})
		case "doubao_ark":
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:               "doubao-ark-openai",
				OutboundProtocol:   "doubao_ark",
				PathPrefix:         "/api/v3",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: openaiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}, {
					Protocol: "openai", Capabilities: []string{"embeddings"}, RequestContract: "embeddings",
				}},
			})
		case "azure_openai":
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:               "azure-openai-chat",
				OutboundProtocol:   "azure_openai",
				PathPrefix:         "/openai/deployments/{upstream_model}",
				AuthScheme:         "azure-key",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: openaiFull,
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions",
				}, {
					Protocol: "openai", Capabilities: []string{"embeddings"}, RequestContract: "embeddings",
				}},
			})
		case "cohere_v2":
			bindings = append(bindings, configsync.ProtocolBinding{
				Name:             "cohere-rerank",
				OutboundProtocol: "cohere_v2",
				PathPrefix:       "/v2",
				AuthScheme:       "bearer",
				TranslatorKey:    "passthrough",
				Accepts: []configsync.BindingAccept{{
					Protocol: "openai", Capabilities: []string{"rerank"}, RequestContract: "rerank",
				}},
			})
		}
	}
	return bindings
}

// newMultiBindingGateway builds a gateway whose single zhipu provider
// declares protocol_bindings covering both std GLM and GLM Coding inbound
// prefixes. Both bindings share the same upstream URL + key — the
// planner's job is to pick the right api_type per request via the
// inbound APIPath.
func newMultiBindingGateway(upstreamURL string, apiTypes []string, keys []model.PoolKey) http.Handler {
	return newMultiBindingGatewayWithEmitter(upstreamURL, apiTypes, keys, nil)
}

func newMultiBindingGatewayWithEmitter(upstreamURL string, apiTypes []string, keys []model.PoolKey, emitter *e2eCaptureEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4", []model.ModelRoute{{
		ProviderID:   "zhipu",
		UpstreamName: "glm-4",
		BaseURL:      upstreamURL,
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("zhipu", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"zhipu": {
			ID:               "zhipu",
			BaseURL:          upstreamURL,
			ProtocolBindings: e2eProtocolBindings(apiTypes),
		},
	})
	gates := providerctl.NewGateChain()
	adapters := multiBindingAdapters()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	var eventSink observe.EventEmitter
	if emitter != nil {
		eventSink = emitter
	}
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, eventSink, nil, adapters, multiBindingFormatters())

	opts := ingress.ServerOptions{}
	if emitter != nil {
		opts.Emitter = emitter
	}
	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil, opts)
	return srv.Handler()
}

// =====================================================================
// Scenario 1 — Three inbound paths, same provider + same key
// =====================================================================

// Standard GLM inbound (/api/paas/v4/chat/completions) → resolves to the
// glm-chat binding, forwards to upstream's standard /api/paas/v4 path.
//
// G4 P1: the zhipu decoder stamps InboundProtocol=openai (design §1.1), so
// std-vs-coding can no longer be split INSIDE one provider by inbound
// protocol enums — that mechanism was vendor-as-protocol pollution and no
// live provider ever used it (prod runs separate providers per line). The
// harness therefore models the live topology: this provider carries only
// the std GLM line, and the test keeps its real value — the binding's
// path_prefix drives the upstream path root (#69).
func TestE2E_MultiBinding_StdGLMInbound_ResolvesToGLM(t *testing.T) {
	var gotPath string
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-std",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "std reply"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newMultiBindingGateway(up.URL,
		[]string{"glm"},
		[]model.PoolKey{{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"glm-4","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/api/paas/v4/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, b)
	}
	if gotPath != "/api/paas/v4/chat/completions" {
		t.Errorf("upstream path: want /api/paas/v4/chat/completions, got %q", gotPath)
	}
}

// GLM Coding inbound (/api/coding/paas/v4/chat/completions) → resolves to
// the glm-coding-chat binding, AND (#69 2026-05-27) the upstream request
// targets the coding path root /api/coding/paas/v4/chat/completions instead
// of the std GLM /api/paas/v4. The test pins both: binding_name stamped on
// the attempt event AND the wire path diverged.
//
// G4 P1: like the std test above, the provider now carries only the coding
// line (live topology — prod GLM coding providers have exactly this shape);
// the inbound stamp is openai and the coding URL keeps working because the
// binding accepts openai×chat_completions.
func TestE2E_MultiBinding_CodingInbound_ResolvesToGLMCoding(t *testing.T) {
	emitter := &e2eCaptureEmitter{}
	var gotUpstreamPath string
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUpstreamPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-coding",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "coding reply"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newMultiBindingGatewayWithEmitter(up.URL,
		[]string{"glm_coding"},
		[]model.PoolKey{{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1}},
		emitter,
	))
	defer gateway.Close()

	body := `{"model":"glm-4","messages":[{"role":"user","content":"write tests"}]}`
	resp, err := http.Post(gateway.URL+"/api/coding/paas/v4/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 from coding inbound, got %d body=%s", resp.StatusCode, b)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if len(emitter.request) == 0 {
		t.Fatalf("expected request event for coding inbound")
	}
	attempts := emitter.request[len(emitter.request)-1].Decision.Attempts
	if len(attempts) == 0 {
		t.Fatalf("expected attempts recorded on request event")
	}
	gotBindingName, _ := attempts[0].Attributes["binding_name"].(string)
	if gotBindingName != "glm-coding-chat" {
		t.Fatalf("expected binding_name=glm-coding-chat, got %q", gotBindingName)
	}
	// #69: the wire path must diverge from std GLM — glm_coding hits the
	// coding endpoint root.
	if gotUpstreamPath != "/api/coding/paas/v4/chat/completions" {
		t.Fatalf("glm_coding upstream path: got %q want /api/coding/paas/v4/chat/completions", gotUpstreamPath)
	}
}

// =====================================================================
// Scenario 2 — /v1/responses Native vs Compatible
// =====================================================================

// Native binding: provider declares ApiTypes=["openai_responses"],
// /v1/responses request gets routed with rc.ResponsesMode flipped
// to NativePassthrough. The upstream must receive the original
// stateful Responses fields verbatim instead of the Compatible path's
// downgrade / strip behavior.
func TestE2E_Responses_NativeBinding_PreservesStatefulFields(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		assert func(t *testing.T, gotBody map[string]any)
	}{
		{
			name: "previous_response_id",
			body: `{"model":"gpt-4o","input":"hi","previous_response_id":"resp_prior"}`,
			assert: func(t *testing.T, gotBody map[string]any) {
				t.Helper()
				if gotBody["previous_response_id"] != "resp_prior" {
					t.Fatalf("expected previous_response_id preserved, got %+v", gotBody)
				}
			},
		},
		{
			name: "store false",
			body: `{"model":"gpt-4o","input":"hi","store":false}`,
			assert: func(t *testing.T, gotBody map[string]any) {
				t.Helper()
				if gotBody["store"] != false {
					t.Fatalf("expected store=false preserved, got %+v", gotBody)
				}
			},
		},
		{
			name: "truncation auto",
			body: `{"model":"gpt-4o","input":"hi","truncation":"auto"}`,
			assert: func(t *testing.T, gotBody map[string]any) {
				t.Helper()
				if gotBody["truncation"] != "auto" {
					t.Fatalf("expected truncation preserved, got %+v", gotBody)
				}
			},
		},
		{
			name: "reasoning effort",
			body: `{"model":"gpt-4o","input":"hi","reasoning":{"effort":"high"}}`,
			assert: func(t *testing.T, gotBody map[string]any) {
				t.Helper()
				reasoning, _ := gotBody["reasoning"].(map[string]any)
				if reasoning["effort"] != "high" {
					t.Fatalf("expected reasoning.effort preserved, got %+v", gotBody)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody map[string]any

			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":      "resp_abc",
					"object":  "response",
					"output":  []any{},
					"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
					"usage":   map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5},
				})
			}))
			defer up.Close()

			gateway := newIPv4TestServer(t, newResponsesGateway(up.URL,
				[]string{"openai_responses"},
				[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
			))
			defer gateway.Close()

			resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("Native binding must preserve stateful field; got %d body=%s", resp.StatusCode, b)
			}

			tc.assert(t, gotBody)
		})
	}
}

func TestE2E_MultiBinding_AnthropicInbound_ResolvesToAnthropicViaZhipu(t *testing.T) {
	emitter := &e2eCaptureEmitter{}
	var gotPath, gotAPIKey string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_zhipu_anthropic",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "anthropic binding reply"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 3, "output_tokens": 4},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newMultiBindingGatewayWithEmitter(up.URL,
		[]string{"glm", "glm_coding", "anthropic"},
		[]model.PoolKey{{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1}},
		emitter,
	))
	defer gateway.Close()

	body := `{"model":"glm-4","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 from anthropic inbound, got %d body=%s", resp.StatusCode, b)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected anthropic upstream path /v1/messages, got %q", gotPath)
	}
	if gotAPIKey != "testid.testsecret" {
		t.Fatalf("expected shared upstream key forwarded as x-api-key, got %q", gotAPIKey)
	}
	if len(emitter.request) == 0 {
		t.Fatalf("expected request event for anthropic inbound")
	}
	attempts := emitter.request[len(emitter.request)-1].Decision.Attempts
	if len(attempts) == 0 {
		t.Fatalf("expected attempts recorded on request event")
	}
	gotBindingName, _ := attempts[0].Attributes["binding_name"].(string)
	if gotBindingName != "anthropic-messages" {
		t.Fatalf("expected binding_name=anthropic-messages, got %q", gotBindingName)
	}
}

// Compatible binding: replay/truncation are outside the responses_to_chat
// admitted subset and fail closed before upstream. store is intentionally not
// listed here: in emulated mode it is a gateway-side hint.
func TestE2E_Responses_Compatible_RejectsReplayAndTruncation(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"previous_response_id", `{"model":"gpt-4o","input":"hi","previous_response_id":"resp_prior"}`},
		{"truncation auto", `{"model":"gpt-4o","input":"hi","truncation":"auto"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			defer up.Close()

			gateway := newIPv4TestServer(t, newResponsesGateway(up.URL,
				[]string{"openai"}, // Compatible only
				[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
			))
			defer gateway.Close()

			resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusUnprocessableEntity {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("compatible mode must 422 on stateful field; got %d body=%s", resp.StatusCode, b)
			}
			bodyBytes, _ := io.ReadAll(resp.Body)
			if got := resp.Header.Get("X-Gateway-Protocol-Reason"); got != model.ProtocolStrategyReasonResponsesStatefulRequiresNative {
				t.Fatalf("X-Gateway-Protocol-Reason=%q, want %q body=%s", got, model.ProtocolStrategyReasonResponsesStatefulRequiresNative, bodyBytes)
			}
		})
	}
}

// Compatible binding with store/reasoning is inside the admitted
// responses_to_chat subset and reaches the upstream chat bridge.
func TestE2E_Responses_Compatible_StoreAndReasoningAdmitted(t *testing.T) {
	var upstreamCalls int
	var upstreamBodies []map[string]any
	var mu sync.Mutex
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		upstreamCalls++
		upstreamBodies = append(upstreamBodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-x",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newResponsesGateway(up.URL,
		[]string{"openai"},
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	cases := []struct {
		name       string
		body       string
		assertBody func(t *testing.T, got map[string]any)
	}{
		{
			name: "store false reaches bridge and is not forwarded",
			body: `{"model":"gpt-4o","input":"hi","store":false}`,
			assertBody: func(t *testing.T, got map[string]any) {
				t.Helper()
				if _, ok := got["store"]; ok {
					t.Fatalf("store must not be forwarded to chat upstream: %+v", got)
				}
			},
		},
		{
			name: "reasoning reaches bridge as chat reasoning effort",
			body: `{"model":"gpt-4o","input":"hi","reasoning":{"effort":"high"}}`,
			assertBody: func(t *testing.T, got map[string]any) {
				t.Helper()
				if got["reasoning_effort"] != "high" {
					t.Fatalf("reasoning_effort=%v, want high body=%+v", got["reasoning_effort"], got)
				}
			},
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			bodyBytes, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("compatible admitted request must be 200; got %d body=%s", resp.StatusCode, bodyBytes)
			}
			if got := resp.Header.Get("X-Gateway-Protocol-Reason"); got != model.ProtocolStrategyReasonBridgeLowLoss {
				t.Fatalf("X-Gateway-Protocol-Reason=%q, want %q body=%s", got, model.ProtocolStrategyReasonBridgeLowLoss, bodyBytes)
			}
			mu.Lock()
			gotCalls := upstreamCalls
			gotBody := upstreamBodies[i]
			mu.Unlock()
			if gotCalls != i+1 {
				t.Fatalf("mock upstream calls=%d, want %d", gotCalls, i+1)
			}
			tc.assertBody(t, gotBody)
		})
	}
}

// =====================================================================
// Scenario 2b — Stateful Responses: Native preferred over Compatible
//
// Design §15.3/§23.8: when a stateful Responses request can route to both a
// Compatible (chat-completions) provider AND a Native (openai_responses)
// provider, the gateway MUST attempt only Native — the Compatible upstream
// outbound count must be 0, and the request must succeed (no
// responses_native_required 400). This is the regression guard for F1: the
// pre-fix dispatch gate only inspected plans[0] and 400'd when the
// higher-priority plan happened to be Compatible.
// =====================================================================
func TestE2E_Responses_StatefulPrefersNativeOverCompatible(t *testing.T) {
	var compatHits, nativeHits int
	var mu sync.Mutex

	compatUp := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		compatHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-compat",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "compat"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer compatUp.Close()

	nativeUp := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		nativeHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "resp_native",
			"object": "response",
			"output": []any{},
			"usage":  map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer nativeUp.Close()

	// Real provider IDs configured with "responses" inbound bindings
	// support — the legacy RequestPolicyFilter (design condition-1 layer)
	// fail-closes cross-protocol inbound for providers it doesn't know.
	// deepseek = Compatible (openai chat), kimi = Native (openai_responses).
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		// Compatible provider has the HIGHER priority (1) so it lands at
		// plans[0] — exactly the case the pre-fix gate mishandled.
		{ProviderID: "deepseek", UpstreamName: "gpt-4o", BaseURL: compatUp.URL, Priority: 1, Capabilities: e2eDefaultRouteCapabilities},
		{ProviderID: "kimi", UpstreamName: "gpt-4o", BaseURL: nativeUp.URL, Priority: 2, Capabilities: e2eDefaultRouteCapabilities},
	})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("deepseek", []model.PoolKey{{ID: "kc", ProviderID: "deepseek", Plaintext: "sk-compat", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("kimi", []model.PoolKey{{ID: "kn", ProviderID: "kimi", Plaintext: "sk-native", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"deepseek": {ID: "deepseek", BaseURL: compatUp.URL, ProtocolBindings: e2eProtocolBindings([]string{"openai"})},
		"kimi":     {ID: "kimi", BaseURL: nativeUp.URL, ProtocolBindings: e2eProtocolBindings([]string{"openai_responses"})},
	})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)
	gateway := newIPv4TestServer(t, ingress.NewServer(testGatewayConfig(), dispatcher, nil).Handler())
	defer gateway.Close()

	// Stateful field present → Compatible cannot honor it; Native must win.
	body := `{"model":"gpt-4o","input":"hi","previous_response_id":"resp_prior"}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("stateful Responses with a native candidate must succeed; got %d body=%s", resp.StatusCode, b)
	}
	mu.Lock()
	defer mu.Unlock()
	if nativeHits != 1 {
		t.Fatalf("expected native upstream hit once, got %d", nativeHits)
	}
	if compatHits != 0 {
		t.Fatalf("compatible upstream must NOT be contacted for stateful request, got %d hits", compatHits)
	}
}

// =====================================================================
// Scenario 4 — Catalog-derived default binding serves plain chat
// =====================================================================

// newOpenAIGateway installs a provider snapshot derived from the catalog
// (e2eInstallProviderSnapshotFromCatalog → default openai protocol_bindings),
// so a plain /v1/chat/completions request resolves an OutboundSpec and routes
// normally. Under strict-first there is NO no-snapshot legacy fallback (the
// adapter registry fails closed without an OutboundSpec); this test guards the
// common catalog-derived-binding happy path that most other e2e helpers rely
// on. (Renamed 2026-06-02: the old name/comment claimed a no-snapshot legacy
// fallback that strict-first removed — newOpenAIGateway always installs one.)
func TestE2E_CatalogDerivedDefaultBinding_ServesChat(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-legacy",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "legacy ok"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
		})
	}))
	defer up.Close()

	// newOpenAIGateway installs a catalog-derived snapshot (default openai
	// protocol_bindings) — no per-test SetProviderSnapshot needed.
	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL,
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("catalog-derived default binding must serve 200; got %d body=%s", resp.StatusCode, b)
	}
}

// =====================================================================
// Scenario 3 — Provider binding misconfig → startup reject
//
// Covered by cmd/gateway/provider_validate_test.go: missing / invalid /
// ambiguous protocol_bindings are warn-skipped at provider-precheck time
// (strict-first removed the old InboundPathPrefixes / DuplicatePrefixes
// validation). The cmd/gateway tests exercise the same public surface a
// startup probe hits; replicating in e2e would duplicate without signal.
// =====================================================================

// Helper to build a Responses-API gateway with configurable protocol bindings.
// Mirrors newOpenAIGateway but installs a snapshot for the planner
// and registers openai_responses formatter so /v1/responses works.
func newResponsesGateway(upstreamURL string, apiTypes []string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      upstreamURL,
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"openai": {
			ID:               "openai",
			BaseURL:          upstreamURL,
			ProtocolBindings: e2eProtocolBindings(apiTypes),
		},
	})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}
