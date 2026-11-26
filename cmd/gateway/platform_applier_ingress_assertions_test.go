package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// G7 Phase B: PlatformApplier fanout of ingress_product_assertions into
// ingress.Server.SetIngressAssertions. Wire shape aligned with publisher
// origin/test (5a1b959) golden fixture
// contracts/golden/platform_config.g7_ingress_assertions.json.

// fakeIngressAssertionApplier records every SetIngressAssertions call so
// tests can assert both the compiled payload and the whole-snapshot
// replace semantics (one call per Apply, nil = clear).
type fakeIngressAssertionApplier struct {
	calls []map[string]model.GateAssertion
}

func (f *fakeIngressAssertionApplier) SetIngressAssertions(assertions map[string]model.GateAssertion) {
	f.calls = append(f.calls, assertions)
}

func TestPlatformApplier_CompilesAndAppliesIngressAssertions(t *testing.T) {
	// Assertion entries verbatim from the publisher golden fixture.
	raw := `{
	  "platform_rpm": 60000,
	  "ingress_product_assertions": [
	    {"pattern": "POST /api/coding/paas/v4/chat/completions",
	     "allowed_products": ["pc_glm_coding"],
	     "mode": "warn"},
	    {"pattern": "POST /v1/messages",
	     "allowed_products": ["pc_payg", "pc_glm_coding", "pc_kimi_coding"],
	     "mode": "enforce"},
	    {"pattern": "GET /v1/models",
	     "allowed_products": ["pc_payg"]}
	  ]
	}`
	var platform configsync.PlatformConfig
	if err := json.Unmarshal([]byte(raw), &platform); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	fake := &fakeIngressAssertionApplier{}
	PlatformApplier{ingressAssertions: fake}.Apply(&platform)

	if len(fake.calls) != 1 {
		t.Fatalf("SetIngressAssertions calls = %d, want 1", len(fake.calls))
	}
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
			Mode:     "",
		},
	}
	if !reflect.DeepEqual(fake.calls[0], want) {
		t.Fatalf("applied index mismatch\n got: %+v\nwant: %+v", fake.calls[0], want)
	}
}

// Regression lock ①: a platform payload WITHOUT the field must clear the
// index (SetIngressAssertions(nil)) — pre-G7 payloads keep every gate
// unasserted, and a publisher rollback (field removed) takes effect on the
// next hot reload.
func TestPlatformApplier_AbsentAssertionsFieldClearsIndex(t *testing.T) {
	fake := &fakeIngressAssertionApplier{}
	PlatformApplier{ingressAssertions: fake}.Apply(&configsync.PlatformConfig{PlatformRPM: 1})

	if len(fake.calls) != 1 {
		t.Fatalf("SetIngressAssertions calls = %d, want 1", len(fake.calls))
	}
	if fake.calls[0] != nil {
		t.Fatalf("absent field must apply nil (clear), got %+v", fake.calls[0])
	}
}

// Regression lock ③: consecutive Apply calls each push a fresh whole
// snapshot — hot reload replaces, never merges.
func TestPlatformApplier_HotReloadReplacesAssertionsWholesale(t *testing.T) {
	fake := &fakeIngressAssertionApplier{}
	applier := PlatformApplier{ingressAssertions: fake}

	applier.Apply(&configsync.PlatformConfig{IngressProductAssertions: []configsync.IngressProductAssertion{
		{Pattern: "POST /v1/messages", AllowedProducts: []string{"pc_old"}, Mode: "warn"},
	}})
	applier.Apply(&configsync.PlatformConfig{IngressProductAssertions: []configsync.IngressProductAssertion{
		{Pattern: "GET /v1/models", AllowedProducts: []string{"pc_new"}, Mode: "enforce"},
	}})
	applier.Apply(&configsync.PlatformConfig{}) // field dropped ⇒ clear

	if len(fake.calls) != 3 {
		t.Fatalf("SetIngressAssertions calls = %d, want 3", len(fake.calls))
	}
	if _, stale := fake.calls[1]["POST /v1/messages"]; stale {
		t.Fatalf("second apply must not carry first snapshot's entries: %+v", fake.calls[1])
	}
	if got := fake.calls[1]["GET /v1/models"].Products; !reflect.DeepEqual(got, []string{"pc_new"}) {
		t.Fatalf("second snapshot products = %v, want [pc_new]", got)
	}
	if fake.calls[2] != nil {
		t.Fatalf("third apply (field dropped) must clear, got %+v", fake.calls[2])
	}
}

// Regression lock ④: a bad assertion entry is skipped without poisoning
// the rest of the platform apply — the same payload carries retry / auth
// / timeout config that must still land.
func TestPlatformApplier_BadAssertionEntryDoesNotPoisonPlatformApply(t *testing.T) {
	fake := &fakeIngressAssertionApplier{}
	planner := &fakePlannerPlatformApplier{}
	ingressTimeouts := &fakeIngressTimeoutApplier{}

	PlatformApplier{
		planner:           planner,
		ingressServer:     ingressTimeouts,
		ingressAssertions: fake,
	}.Apply(&configsync.PlatformConfig{
		DefaultProviderStrategy: "latency_first",
		MaxFallbackDepth:        2,
		DefaultTimeout:          61000,
		StreamTimeout:           305000,
		MaxBodySize:             1024,
		IngressProductAssertions: []configsync.IngressProductAssertion{
			{Pattern: "", AllowedProducts: []string{"pc_bad"}},              // dropped
			{Pattern: "POST /v1/messages", AllowedProducts: nil},            // dropped
			{Pattern: "GET /v1/models", AllowedProducts: []string{"pc_ok"}}, // kept
		},
	})

	if len(fake.calls) != 1 {
		t.Fatalf("SetIngressAssertions calls = %d, want 1", len(fake.calls))
	}
	want := map[string]model.GateAssertion{
		"GET /v1/models": {Pattern: "GET /v1/models", Products: []string{"pc_ok"}},
	}
	if !reflect.DeepEqual(fake.calls[0], want) {
		t.Fatalf("good entry must survive bad siblings\n got: %+v\nwant: %+v", fake.calls[0], want)
	}
	// The rest of the platform payload still applied.
	if planner.maxFallbackDepth != 2 {
		t.Fatalf("planner fallback depth = %d, want 2 — assertion parsing leaked into platform apply", planner.maxFallbackDepth)
	}
	if ingressTimeouts.defaultTimeoutMs != 61000 || ingressTimeouts.maxBodySize != 1024 {
		t.Fatalf("ingress timeouts (%d,%d) not applied", ingressTimeouts.defaultTimeoutMs, ingressTimeouts.maxBodySize)
	}
}

// nil applier (component not wired, e.g. tests or partial deployments)
// must be a no-op, matching every other PlatformApplier field.
func TestPlatformApplier_NilIngressAssertionApplierIsNoop(t *testing.T) {
	PlatformApplier{}.Apply(&configsync.PlatformConfig{
		IngressProductAssertions: []configsync.IngressProductAssertion{
			{Pattern: "POST /v1/messages", AllowedProducts: []string{"pc_x"}},
		},
	})
}
