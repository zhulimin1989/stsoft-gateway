package runtime

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// PR-22AH-followup observability: TryAcquireProbesWithLayer must name the
// layer that rejected so the executor can emit
// "circuit_breaker_probe scope=<layer>" decision events. Operators
// otherwise can't tell which tier (kr / pm / pe) is hot.

// ProbeLimit <= 0 normalizes to 1 in cb_tracker — so a forced reject
// requires pre-consuming the existing slot, not setting limit=0.

func TestTryAcquireProbesWithLayer_KeyRouteRejected(t *testing.T) {
	tight := CBConfig{
		Window: 5, FailThreshold: 1, MinRequests: 1,
		RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1,
	}
	cb := NewScopedCB(ScopedCBConfig{
		KeyRoute:      tight,
		ProviderModel: tight,
		ProviderEndpt: tight,
	})

	plan := model.AttemptPlan{ProviderID: "openai", KeyID: "k1", BaseURL: "https://x", UpstreamModel: "gpt"}
	cb.SetStateFromRemote("kr", KeyRouteScope(plan), StateHalfOpen)
	cb.SetStateFromRemote("pm", ProviderModelScope(plan), StateHalfOpen)
	cb.SetStateFromRemote("pe", ProviderEndptScope(plan), StateHalfOpen)

	// Pre-consume keyRoute's only probe slot so the next attempt rejects
	// at the kr layer (after pe and pm both succeed).
	if !cb.keyRoute.TryAcquireProbe(KeyRouteScope(plan)) {
		t.Fatal("setup: pre-consume keyRoute probe should succeed")
	}

	lease, layer, ok := cb.TryAcquireProbesWithLayer(plan)
	if ok {
		t.Fatalf("expected reject at kr layer, got lease=%+v", lease)
	}
	if layer != "kr" {
		t.Fatalf("expected rejected layer = kr, got %q", layer)
	}
}

func TestTryAcquireProbesWithLayer_ProviderEndptRejectedFirst(t *testing.T) {
	tight := CBConfig{
		Window: 5, FailThreshold: 1, MinRequests: 1,
		RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1,
	}
	cb := NewScopedCB(ScopedCBConfig{
		KeyRoute:      tight,
		ProviderModel: tight,
		ProviderEndpt: tight,
	})
	plan := model.AttemptPlan{ProviderID: "openai", KeyID: "k1", BaseURL: "https://x", UpstreamModel: "gpt"}
	cb.SetStateFromRemote("pe", ProviderEndptScope(plan), StateHalfOpen)
	cb.SetStateFromRemote("pm", ProviderModelScope(plan), StateHalfOpen)
	cb.SetStateFromRemote("kr", KeyRouteScope(plan), StateHalfOpen)

	// Pre-consume providerEndpt's only probe slot — pe is checked first
	// in TryAcquireProbesWithLayer's ordering so we should fail there.
	if !cb.providerEndpt.TryAcquireProbe(ProviderEndptScope(plan)) {
		t.Fatal("setup: pre-consume providerEndpt probe should succeed")
	}

	_, layer, ok := cb.TryAcquireProbesWithLayer(plan)
	if ok {
		t.Fatal("expected reject at pe layer")
	}
	if layer != "pe" {
		t.Fatalf("expected pe to be the first-rejected layer, got %q", layer)
	}
}

func TestTryAcquireProbesWithLayer_NoRejectReturnsEmptyLayer(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := model.AttemptPlan{ProviderID: "openai", KeyID: "k1", BaseURL: "https://x", UpstreamModel: "gpt"}
	// All layers Closed → TryAcquireProbes succeeds without taking probe slots.
	lease, layer, ok := cb.TryAcquireProbesWithLayer(plan)
	if !ok {
		t.Fatalf("expected ok on fresh CB, got reject layer=%q", layer)
	}
	if layer != "" {
		t.Fatalf("layer should be empty on success, got %q", layer)
	}
	if lease == nil {
		t.Fatal("lease should be non-nil on success")
	}
}
