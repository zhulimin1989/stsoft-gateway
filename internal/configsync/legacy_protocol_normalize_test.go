package configsync

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// legacyNormalizedCounterValue reads the G4 D2 normalization counter
// (registered by internal/observe on the default prometheus registerer) for
// one legacy value label. Reading through the default gatherer keeps the
// wiring proof honest: the test fails if configsync stops calling
// observe.RecordLegacyVendorProtocolNormalized, not just if the local
// transformation logic changes.
func legacyNormalizedCounterValue(t *testing.T, value string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, mf := range families {
		if mf.GetName() != "gw_legacy_vendor_protocol_normalized_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, label := range m.GetLabel() {
				if label.GetName() == "value" && label.GetValue() == value {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func metricDelta(t *testing.T, value string, before float64) float64 {
	t.Helper()
	return legacyNormalizedCounterValue(t, value) - before
}

// liveShapeGLMCodingProvider reconstructs the 2026-06-30 prod redis shape of
// the GLM coding line (design/G4-wire-purity-migration.md §4): the native
// binding still speaks vendor enums (outbound=glm_coding + a glm_coding
// accepts row), the anthropic bridge binding was born pure openai.
func liveShapeGLMCodingProvider(id string) ProviderInfo {
	return ProviderInfo{
		ID:      id,
		Name:    "Zhipu GLM Coding",
		BaseURL: "https://open.bigmodel.cn",
		Status:  "active",
		ProtocolBindings: []ProtocolBinding{
			{
				Name:     "glm-coding-chat",
				Priority: 10,
				Accepts: []BindingAccept{
					{Protocol: "glm_coding", Capabilities: []string{"chat"}, RequestContract: "chat_completions"},
					{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"},
				},
				OutboundProtocol: "glm_coding",
				PathPrefix:       "/api/coding/paas/v4",
				AuthScheme:       "bearer",
				TranslatorKey:    "standard_to_openai",
				CompatAPIType:    "glm_coding",
			},
			{
				Name:     "anthropic-messages-to-openai",
				Priority: 5,
				Accepts: []BindingAccept{
					{Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages"},
				},
				OutboundProtocol: "openai",
				PathPrefix:       "/api/coding/paas/v4",
				AuthScheme:       "bearer",
				TranslatorKey:    "standard_to_openai",
				Bridge:           "anthropic_to_openai_chat",
				// no compat_api_type: the live bridge binding was born pure
				// openai and executes on the openai bundle (D1 proof table).
			},
		},
		DefaultProtocolBinding: "glm-coding-chat",
	}
}

// pureShapeGLMCodingProvider is the post-P2 republished shape: pure openai
// dialect + compat_api_type as the bundle selector. Loading it must be a
// byte-level no-op (G4 D2 bidirectional tolerance).
func pureShapeGLMCodingProvider(id string) ProviderInfo {
	p := liveShapeGLMCodingProvider(id)
	native := &p.ProtocolBindings[0]
	native.OutboundProtocol = "openai"
	native.Accepts = []BindingAccept{
		{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"},
	}
	return p
}

func TestLoadNormalization_OldShapeGLMCodingNormalizesToPureDialect(t *testing.T) {
	beforeCoding := legacyNormalizedCounterValue(t, "glm_coding")

	got, skipped, err := ValidateProviderProtocolBindingsRegistryForLoad(liveShapeGLMCodingProvider("zhipu-coding"))
	if err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsRegistryForLoad: %v", err)
	}
	if skipped != 0 {
		t.Fatalf("skipped=%d, want 0 (normalization must not prune live bindings)", skipped)
	}
	if len(got.ProtocolBindings) != 2 {
		t.Fatalf("bindings=%d, want 2", len(got.ProtocolBindings))
	}

	native := got.ProtocolBindings[0]
	if native.OutboundProtocol != "openai" {
		t.Fatalf("outbound_protocol=%q, want openai", native.OutboundProtocol)
	}
	if native.LegacyOutboundProtocol != "glm_coding" {
		t.Fatalf("LegacyOutboundProtocol=%q, want glm_coding (event trace field)", native.LegacyOutboundProtocol)
	}
	if len(native.Accepts) != 1 {
		t.Fatalf("accepts=%+v, want single deduped openai row", native.Accepts)
	}
	if a := native.Accepts[0]; a.Protocol != "openai" || a.RequestContract != "chat_completions" {
		t.Fatalf("accepts[0]=%+v, want openai×chat_completions", a)
	}
	// Everything the adapter/URL/auth path reads must be untouched.
	if native.CompatAPIType != "glm_coding" {
		t.Fatalf("compat_api_type=%q, want glm_coding kept (bundle selector)", native.CompatAPIType)
	}
	if native.PathPrefix != "/api/coding/paas/v4" || native.AuthScheme != "bearer" {
		t.Fatalf("path_prefix/auth_scheme mutated: %+v", native)
	}
	if got.DefaultProtocolBinding != "glm-coding-chat" {
		t.Fatalf("default_protocol_binding=%q, want glm-coding-chat", got.DefaultProtocolBinding)
	}

	bridge := got.ProtocolBindings[1]
	if bridge.OutboundProtocol != "openai" || bridge.LegacyOutboundProtocol != "" {
		t.Fatalf("bridge binding must be untouched (born pure): %+v", bridge)
	}

	// outbound(1) + accepts row(1) = 2 normalizations for this payload.
	if delta := metricDelta(t, "glm_coding", beforeCoding); delta != 2 {
		t.Fatalf("gw_legacy_vendor_protocol_normalized_total{value=glm_coding} delta=%v, want 2", delta)
	}
}

func TestLoadNormalization_NewShapeIsNoOp(t *testing.T) {
	before := legacyNormalizedCounterValue(t, "glm_coding")

	got, skipped, err := ValidateProviderProtocolBindingsRegistryForLoad(pureShapeGLMCodingProvider("zhipu-coding-pure"))
	if err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsRegistryForLoad: %v", err)
	}
	if skipped != 0 {
		t.Fatalf("skipped=%d, want 0", skipped)
	}
	native := got.ProtocolBindings[0]
	if native.OutboundProtocol != "openai" || native.LegacyOutboundProtocol != "" {
		t.Fatalf("pure shape must load unchanged: %+v", native)
	}
	if len(native.Accepts) != 1 || native.Accepts[0].Protocol != "openai" {
		t.Fatalf("pure shape accepts mutated: %+v", native.Accepts)
	}
	if delta := metricDelta(t, "glm_coding", before); delta != 0 {
		t.Fatalf("counter delta=%v, want 0 for pure shape", delta)
	}
}

func TestLoadNormalization_AcceptsOnlyLegacyRow(t *testing.T) {
	p := liveShapeGLMCodingProvider("zhipu-std")
	p.ProtocolBindings = p.ProtocolBindings[:1]
	p.DefaultProtocolBinding = "glm-coding-chat"
	native := &p.ProtocolBindings[0]
	native.OutboundProtocol = "openai" // outbound already pure
	native.Accepts = []BindingAccept{
		{Protocol: "glm", Capabilities: []string{"chat"}, RequestContract: "chat_completions"},
	}

	before := legacyNormalizedCounterValue(t, "glm")
	got, _, err := ValidateProviderProtocolBindingsRegistryForLoad(p)
	if err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsRegistryForLoad: %v", err)
	}
	b := got.ProtocolBindings[0]
	if b.LegacyOutboundProtocol != "" {
		t.Fatalf("LegacyOutboundProtocol=%q, want empty (outbound was already pure)", b.LegacyOutboundProtocol)
	}
	if len(b.Accepts) != 1 || b.Accepts[0].Protocol != "openai" {
		t.Fatalf("accepts=%+v, want normalized single openai row", b.Accepts)
	}
	if delta := metricDelta(t, "glm", before); delta != 1 {
		t.Fatalf("counter delta=%v, want 1", delta)
	}
}

// Pre-existing exact duplicate accepts rows on a pure payload must survive
// untouched: dedupe only fires when normalization itself created the
// collision, so non-legacy payloads stay byte-identical through load.
func TestLoadNormalization_PurePayloadDuplicateRowsKept(t *testing.T) {
	p := pureShapeGLMCodingProvider("zhipu-dup")
	native := &p.ProtocolBindings[0]
	native.Accepts = append(native.Accepts, native.Accepts[0])

	got, _, err := ValidateProviderProtocolBindingsRegistryForLoad(p)
	if err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsRegistryForLoad: %v", err)
	}
	if len(got.ProtocolBindings[0].Accepts) != 2 {
		t.Fatalf("accepts=%+v, want both duplicate rows kept on a pure payload", got.ProtocolBindings[0].Accepts)
	}
}

// doubao_ark / azure_openai normalize on the outbound axis (their only legal
// axis — they were never inbound enums, so accepts rows carrying them keep
// failing structural validation exactly as before).
func TestLoadNormalization_DoubaoAzureOutbound(t *testing.T) {
	cases := []struct {
		legacy string
	}{{"doubao_ark"}, {"azure_openai"}}
	for _, tc := range cases {
		t.Run(tc.legacy, func(t *testing.T) {
			p := pureShapeGLMCodingProvider("vendor-" + tc.legacy)
			p.ProtocolBindings = p.ProtocolBindings[:1]
			p.DefaultProtocolBinding = p.ProtocolBindings[0].Name
			p.ProtocolBindings[0].OutboundProtocol = tc.legacy
			p.ProtocolBindings[0].CompatAPIType = ""

			before := legacyNormalizedCounterValue(t, tc.legacy)
			got, _, err := ValidateProviderProtocolBindingsRegistryForLoad(p)
			if err != nil {
				t.Fatalf("ValidateProviderProtocolBindingsRegistryForLoad: %v", err)
			}
			b := got.ProtocolBindings[0]
			if b.OutboundProtocol != "openai" || b.LegacyOutboundProtocol != tc.legacy {
				t.Fatalf("binding=%+v, want outbound=openai legacy=%s", b, tc.legacy)
			}
			if delta := metricDelta(t, tc.legacy, before); delta != 1 {
				t.Fatalf("counter delta=%v, want 1", delta)
			}
		})
	}
}

func TestLoadNormalization_AcceptsRowWithNonInboundVendorValueStillRejected(t *testing.T) {
	p := pureShapeGLMCodingProvider("vendor-bad-accept")
	p.ProtocolBindings = p.ProtocolBindings[:1]
	p.DefaultProtocolBinding = p.ProtocolBindings[0].Name
	p.ProtocolBindings[0].Accepts = []BindingAccept{
		{Protocol: "doubao_ark", Capabilities: []string{"chat"}, RequestContract: "chat_completions"},
	}

	_, _, err := ValidateProviderProtocolBindingsRegistryForLoad(p)
	if err == nil {
		t.Fatal("doubao_ark was never a legal inbound protocol; normalization must not widen what loads")
	}
}
