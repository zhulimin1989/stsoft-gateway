package configsync

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestProviderInfo_UnmarshalJSON_RejectsLegacyAPIType(t *testing.T) {
	for _, raw := range []string{
		`{"id":"p","api_type":"openai","status":"active"}`,
		`{"id":"p","api_types":["openai"],"status":"active"}`,
	} {
		t.Run(raw, func(t *testing.T) {
			var p ProviderInfo
			if err := json.Unmarshal([]byte(raw), &p); err == nil {
				t.Fatalf("expected legacy api_type/api_types payload to be rejected")
			}
		})
	}
}

func TestProviderInfo_UnmarshalJSON_ProtocolBindings_Preserved(t *testing.T) {
	raw := []byte(`{
		"id":"zhipu-prod",
		"name":"Zhipu",
		"base_url":"https://open.bigmodel.cn",
		"status":"active",
		"protocol_bindings":[{
			"name":"openai-chat-to-glm",
			"priority":100,
			"accepts":[{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions","models":["glm-4"]}],
			"outbound_protocol":"glm",
			"path_prefix":"/api/paas/v4",
			"auth_scheme":"bearer",
			"translator":"standard_to_openai"
		}],
		"default_protocol_binding":"openai-chat-to-glm"
	}`)
	var p ProviderInfo
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(p.ProtocolBindings) != 1 {
		t.Fatalf("ProtocolBindings size=%d, want 1", len(p.ProtocolBindings))
	}
	b := p.ProtocolBindings[0]
	if b.Name != "openai-chat-to-glm" || b.Priority != 100 || b.OutboundProtocol != "glm" || b.PathPrefix != "/api/paas/v4" || b.AuthScheme != "bearer" || b.TranslatorKey != "standard_to_openai" {
		t.Fatalf("binding fields lost: %+v", b)
	}
	if len(b.Accepts) != 1 || b.Accepts[0].Protocol != "openai" || b.Accepts[0].RequestContract != "chat_completions" {
		t.Fatalf("accepts fields lost: %+v", b.Accepts)
	}
	if p.DefaultProtocolBinding != "openai-chat-to-glm" {
		t.Fatalf("DefaultProtocolBinding=%q", p.DefaultProtocolBinding)
	}
}

func TestProviderInfo_UnmarshalJSON_IsolationFieldsPreserved(t *testing.T) {
	raw := []byte(`{
		"schema_version":2,
		"id":"pc_coding",
		"name":"Coding",
		"base_url":"https://coding.example",
		"status":"active",
		"visibility":"dedicated_only",
		"credential_source":"dedicated_upstream",
		"allowed_route_kinds":["dedicated_route"],
		"owner_scope":{
			"tenant_id":"",
			"product_id":"prod_coding",
			"entitlement_id":""
		},
		"unknown_optional_future_field":{"ignored":true},
		"protocol_bindings":[{
			"name":"openai-chat",
			"outbound_protocol":"openai",
			"auth_scheme":"bearer",
			"translator":"passthrough",
			"accepts":[{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions"}]
		}],
		"default_protocol_binding":"openai-chat"
	}`)

	var p ProviderInfo
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !p.VisibilityPresent {
		t.Fatal("VisibilityPresent=false, want true when visibility is published")
	}
	if p.Visibility != "dedicated_only" {
		t.Fatalf("Visibility=%q, want dedicated_only", p.Visibility)
	}
	if p.CredentialSource != "dedicated_upstream" {
		t.Fatalf("CredentialSource=%q, want dedicated_upstream", p.CredentialSource)
	}
	if !reflect.DeepEqual(p.AllowedRouteKinds, []string{"dedicated_route"}) {
		t.Fatalf("AllowedRouteKinds=%v, want [dedicated_route]", p.AllowedRouteKinds)
	}
	if p.OwnerScope == nil {
		t.Fatal("OwnerScope=nil, want product-level owner scope")
	}
	if p.OwnerScope.TenantID != "" || p.OwnerScope.ProductID != "prod_coding" || p.OwnerScope.EntitlementID != "" {
		t.Fatalf("OwnerScope=%+v, want only product_id populated", p.OwnerScope)
	}
}

func TestProviderInfo_UnmarshalJSON_IsolationDefaultsForLegacyPayload(t *testing.T) {
	raw := []byte(`{
		"id":"openai",
		"name":"OpenAI",
		"base_url":"https://api.openai.com",
		"status":"active",
		"protocol_bindings":[{
			"name":"openai-chat",
			"outbound_protocol":"openai",
			"auth_scheme":"bearer",
			"translator":"passthrough",
			"accepts":[{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions"}]
		}],
		"default_protocol_binding":"openai-chat"
	}`)

	var p ProviderInfo
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if p.VisibilityPresent {
		t.Fatal("VisibilityPresent=true, want false when visibility is omitted")
	}
	if p.Visibility != "product_route" {
		t.Fatalf("Visibility=%q, want product_route default", p.Visibility)
	}
	if !reflect.DeepEqual(p.AllowedRouteKinds, []string{"model_route", "product_route"}) {
		t.Fatalf("AllowedRouteKinds=%v, want default model/product route kinds", p.AllowedRouteKinds)
	}
	if p.OwnerScope != nil {
		t.Fatalf("OwnerScope=%+v, want nil default for legacy provider", p.OwnerScope)
	}
}

func TestProviderInfo_UnmarshalJSON_DistinguishesExplicitEmptyFields(t *testing.T) {
	raw := []byte(`{
		"id":"empty-is-explicit",
		"name":"Empty",
		"base_url":"https://empty.example",
		"status":"active",
		"visibility":"",
		"allowed_route_kinds":[],
		"protocol_bindings":[{
			"name":"openai-chat",
			"outbound_protocol":"openai",
			"auth_scheme":"bearer",
			"translator":"passthrough",
			"accepts":[{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions"}]
		}]
	}`)

	var p ProviderInfo
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !p.VisibilityPresent {
		t.Fatal("VisibilityPresent=false, want true for explicit empty visibility")
	}
	if p.Visibility != "" {
		t.Fatalf("Visibility=%q, want explicit empty string preserved", p.Visibility)
	}
	if p.AllowedRouteKinds == nil {
		t.Fatal("AllowedRouteKinds=nil, want explicit empty slice")
	}
	if len(p.AllowedRouteKinds) != 0 {
		t.Fatalf("AllowedRouteKinds=%v, want explicit empty slice", p.AllowedRouteKinds)
	}
}

func TestProviderInfo_MarshalJSON_EmitsProtocolBindingsOnly(t *testing.T) {
	p := ProviderInfo{
		ID:     "zhipu-prod",
		Status: "active",
		ProtocolBindings: []ProtocolBinding{{
			Name:             "openai-chat-to-glm",
			OutboundProtocol: "glm",
			AuthScheme:       "bearer",
			Accepts:          []BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
		}},
		DefaultProtocolBinding: "openai-chat-to-glm",
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(raw)
	if !contains(got, `"protocol_bindings"`) || !contains(got, `"default_protocol_binding":"openai-chat-to-glm"`) {
		t.Fatalf("marshal must emit protocol binding fields; got %s", got)
	}
	if contains(got, `"api_types"`) || contains(got, `"api_type"`) {
		t.Fatalf("marshal must not emit legacy api type fields: %s", got)
	}
}

func TestProviderInfo_MarshalJSON_ProtocolBindingsOnly_Golden(t *testing.T) {
	fixture, err := os.ReadFile("testdata/providerinfo_protocol_bindings_only_anthropic.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var p ProviderInfo
	if err := json.Unmarshal(fixture, &p); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	if err := ValidateProviderProtocolBindingsRegistry(p); err != nil {
		t.Fatalf("golden fixture must pass registry validation: %v", err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	assertJSONEqual(t, raw, fixture)
	if contains(string(raw), `"api_types"`) || contains(string(raw), `"api_type"`) {
		t.Fatalf("protocol-bindings-only golden must not emit legacy api type fields: %s", raw)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func assertJSONEqual(t *testing.T, got, want []byte) {
	t.Helper()
	got = compactJSON(t, got)
	want = compactJSON(t, want)
	if !bytes.Equal(got, want) {
		t.Fatalf("JSON mismatch:\n got: %s\nwant: %s", got, want)
	}
}

func compactJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		t.Fatalf("compact json: %v\nraw=%s", err, raw)
	}
	return buf.Bytes()
}
