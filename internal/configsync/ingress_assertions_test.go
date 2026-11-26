package configsync

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// G7 Phase B: gw:platform:config → ingress_product_assertions parsing.
//
// Wire-shape source of truth: publisher origin/test (5a1b959)
// contracts/golden/platform_config.g7_ingress_assertions.json and
// internal/types/ingress_assertion_wire_test.go — field names pattern /
// allowed_products / mode(omitempty). The assertions field is a
// Redis-only passthrough (like ProviderBudgetPolicies): yaml defaults
// never supply it, absent field ⇒ nil ⇒ empty index ⇒ every gate
// unasserted (byte-for-byte today's behavior).

// goldenIngressAssertionsField is the ingress_product_assertions value
// copied verbatim from the publisher golden fixture
// platform_config.g7_ingress_assertions.json (origin/test 5a1b959).
const goldenIngressAssertionsField = `[
    {
      "pattern": "POST /api/coding/paas/v4/chat/completions",
      "allowed_products": ["pc_glm_coding"],
      "mode": "warn"
    },
    {
      "pattern": "POST /v1/messages",
      "allowed_products": ["pc_payg", "pc_glm_coding", "pc_kimi_coding"],
      "mode": "enforce"
    },
    {
      "pattern": "GET /v1/models",
      "allowed_products": ["pc_payg"]
    }
  ]`

func TestPlatformConfig_UnmarshalsGoldenIngressAssertions(t *testing.T) {
	raw := `{"platform_rpm":60000,"ingress_product_assertions":` + goldenIngressAssertionsField + `}`
	var cfg PlatformConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := []IngressProductAssertion{
		{Pattern: "POST /api/coding/paas/v4/chat/completions", AllowedProducts: []string{"pc_glm_coding"}, Mode: "warn"},
		{Pattern: "POST /v1/messages", AllowedProducts: []string{"pc_payg", "pc_glm_coding", "pc_kimi_coding"}, Mode: "enforce"},
		{Pattern: "GET /v1/models", AllowedProducts: []string{"pc_payg"}},
	}
	if !reflect.DeepEqual(cfg.IngressProductAssertions, want) {
		t.Fatalf("decoded assertions mismatch\n got: %+v\nwant: %+v", cfg.IngressProductAssertions, want)
	}
}

func TestPlatformConfig_MissingAssertionsFieldDecodesNil(t *testing.T) {
	// Pre-G7 payload: no ingress_product_assertions key at all. Must decode
	// to nil (not empty slice) so downstream compile clears the index.
	var cfg PlatformConfig
	if err := json.Unmarshal([]byte(`{"platform_rpm":100}`), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.IngressProductAssertions != nil {
		t.Fatalf("missing field must decode nil, got %+v", cfg.IngressProductAssertions)
	}
}

func TestCompileIngressAssertions_GoldenEntries(t *testing.T) {
	var entries []IngressProductAssertion
	if err := json.Unmarshal([]byte(goldenIngressAssertionsField), &entries); err != nil {
		t.Fatalf("unmarshal golden field: %v", err)
	}
	got := CompileIngressAssertions(entries)
	want := map[string]model.GateAssertion{
		"POST /api/coding/paas/v4/chat/completions": {
			Pattern:  "POST /api/coding/paas/v4/chat/completions",
			Products: []string{"pc_glm_coding"},
			Mode:     model.GateAssertionModeWarn,
		},
		"POST /v1/messages": {
			Pattern:  "POST /v1/messages",
			Products: []string{"pc_payg", "pc_glm_coding", "pc_kimi_coding"},
			Mode:     model.GateAssertionModeEnforce,
		},
		"GET /v1/models": {
			Pattern:  "GET /v1/models",
			Products: []string{"pc_payg"},
			// mode absent on the wire ⇒ "" ⇒ warn at the Phase A checker.
			Mode: "",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compiled index mismatch\n got: %+v\nwant: %+v", got, want)
	}
}

func TestCompileIngressAssertions_NilAndEmptyInputReturnNil(t *testing.T) {
	if got := CompileIngressAssertions(nil); got != nil {
		t.Fatalf("nil input must compile to nil, got %+v", got)
	}
	if got := CompileIngressAssertions([]IngressProductAssertion{}); got != nil {
		t.Fatalf("empty input must compile to nil, got %+v", got)
	}
}

func TestCompileIngressAssertions_DropsBadEntriesKeepsGood(t *testing.T) {
	entries := []IngressProductAssertion{
		{Pattern: "", AllowedProducts: []string{"pc_x"}},                           // blank pattern → drop
		{Pattern: "   ", AllowedProducts: []string{"pc_x"}, Mode: "warn"},          // whitespace pattern → drop
		{Pattern: "POST /v1/messages", AllowedProducts: nil, Mode: "warn"},         // no products → drop
		{Pattern: "POST /v1/responses", AllowedProducts: []string{"", "  "}},       // all-blank products → drop
		{Pattern: "GET /v1/models", AllowedProducts: []string{" pc_payg ", ""}},    // usable after trim/filter
		{Pattern: "POST /v1/chat/completions", AllowedProducts: []string{"pc_c1"}}, // good
	}
	got := CompileIngressAssertions(entries)
	want := map[string]model.GateAssertion{
		"GET /v1/models": {
			Pattern: "GET /v1/models", Products: []string{"pc_payg"},
		},
		"POST /v1/chat/completions": {
			Pattern: "POST /v1/chat/completions", Products: []string{"pc_c1"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("bad-entry filtering mismatch\n got: %+v\nwant: %+v", got, want)
	}
}

func TestCompileIngressAssertions_AllBadReturnsNil(t *testing.T) {
	entries := []IngressProductAssertion{
		{Pattern: "", AllowedProducts: []string{"pc_x"}},
		{Pattern: "POST /v1/messages"},
	}
	if got := CompileIngressAssertions(entries); got != nil {
		t.Fatalf("all-bad input must compile to nil, got %+v", got)
	}
}

func TestCompileIngressAssertions_UnknownModePassesThroughVerbatim(t *testing.T) {
	// Unknown mode is NOT a reason to drop the entry: the Phase A checker
	// normalizes anything that isn't "enforce" to warn (fail-open), and the
	// verbatim string stays visible for debugging.
	got := CompileIngressAssertions([]IngressProductAssertion{
		{Pattern: "POST /v1/messages", AllowedProducts: []string{"pc_x"}, Mode: "audit"},
	})
	entry, ok := got["POST /v1/messages"]
	if !ok {
		t.Fatalf("entry with unknown mode must be kept, got %+v", got)
	}
	if entry.Mode != "audit" {
		t.Fatalf("mode must pass through verbatim, got %q", entry.Mode)
	}
}

func TestCompileIngressAssertions_DuplicatePatternLastWins(t *testing.T) {
	got := CompileIngressAssertions([]IngressProductAssertion{
		{Pattern: "POST /v1/messages", AllowedProducts: []string{"pc_old"}, Mode: "warn"},
		{Pattern: "POST /v1/messages", AllowedProducts: []string{"pc_new"}, Mode: "enforce"},
	})
	want := map[string]model.GateAssertion{
		"POST /v1/messages": {Pattern: "POST /v1/messages", Products: []string{"pc_new"}, Mode: "enforce"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate pattern must be last-wins\n got: %+v\nwant: %+v", got, want)
	}
}

func TestCompileIngressAssertions_DoesNotAliasInputSlices(t *testing.T) {
	products := []string{"pc_a"}
	entries := []IngressProductAssertion{{Pattern: "POST /v1/messages", AllowedProducts: products}}
	got := CompileIngressAssertions(entries)
	products[0] = "pc_mutated"
	if got["POST /v1/messages"].Products[0] != "pc_a" {
		t.Fatal("compiled Products must not alias the caller's slice")
	}
}

// Merge lane: ResolvePlatformWithDefaults must carry the field through as
// a Redis-only passthrough — absent in Redis ⇒ nil even when a defaults
// struct is supplied (yaml can never assert gates).
func TestResolvePlatformWithDefaults_IngressAssertionsPassthrough(t *testing.T) {
	raw := []byte(`{"platform_rpm":1,"ingress_product_assertions":` + goldenIngressAssertionsField + `}`)
	var redisCfg PlatformConfig
	if err := json.Unmarshal(raw, &redisCfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	resolved, _ := ResolvePlatformWithDefaults(&redisCfg, raw, &PlatformConfig{})
	if !reflect.DeepEqual(resolved.IngressProductAssertions, redisCfg.IngressProductAssertions) {
		t.Fatalf("resolved must pass Redis assertions through verbatim\n got: %+v\nwant: %+v",
			resolved.IngressProductAssertions, redisCfg.IngressProductAssertions)
	}
}

func TestResolvePlatformWithDefaults_IngressAssertionsAbsentStaysNil(t *testing.T) {
	raw := []byte(`{"platform_rpm":1}`)
	var redisCfg PlatformConfig
	if err := json.Unmarshal(raw, &redisCfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	defaults := &PlatformConfig{
		// Even a (misconfigured) yaml default carrying assertions must NOT
		// leak into the resolved config — the field is publisher-owned.
		IngressProductAssertions: []IngressProductAssertion{
			{Pattern: "POST /v1/messages", AllowedProducts: []string{"pc_yaml"}},
		},
	}
	resolved, _ := ResolvePlatformWithDefaults(&redisCfg, raw, defaults)
	if resolved.IngressProductAssertions != nil {
		t.Fatalf("absent-in-Redis must resolve nil (no yaml lane), got %+v", resolved.IngressProductAssertions)
	}
}
