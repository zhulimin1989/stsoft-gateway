package runtime

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// Test fixtures
//
// PR-22Q switched scoped_cb to drive its decisions off the model.ErrorClass
// taxonomy. PR-22AU+AW+AY further trimmed it: the accountModel tier was
// retired and the AuthAccountDisabled / RateLimitAccount classes were
// collapsed into AuthInvalidKey / RateLimitProvider respectively. These
// tests describe the post-cleanup mapping (3 layers: kr / pm / pe).
// --------------------------------------------------------------------------

func fastCB() *ScopedCB {
	// One-shot threshold (FailThreshold=1, MinRequests=1) so a single
	// RecordFailure deterministically opens the breaker, letting tests
	// assert "was the layer charged?" as a state check.
	tight := CBConfig{
		Window: 5, FailThreshold: 1, MinRequests: 1,
		RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1,
	}
	return NewScopedCB(ScopedCBConfig{
		PromoteToProviderModel: 10, // Disable cascade in these tests; covered separately.
		PromoteToProviderEndpt: 10,
		KeyRoute:               tight,
		ProviderModel:          tight,
		ProviderEndpt:          tight,
	})
}

func planFor(provider, key string) model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID: provider, KeyID: key,
		BaseURL: "https://api.test", UpstreamModel: "gpt-x",
	}
}

// stateOf returns the local state of each layer as a string for diff-friendly
// asserts. Order: keyRoute / providerModel / providerEndpt.
func stateOf(cb *ScopedCB, p model.AttemptPlan) [3]string {
	return [3]string{
		cb.keyRoute.State(KeyRouteScope(p)).String(),
		cb.providerModel.State(ProviderModelScope(p)).String(),
		cb.providerEndpt.State(ProviderEndptScope(p)).String(),
	}
}

// --------------------------------------------------------------------------
// Section 1: RecordResult — ErrorClass → layer charge mapping
// --------------------------------------------------------------------------

// Half-open probe success closes the breaker.
func TestRecordResult_Success_RecordsKeyRouteSuccess(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{StatusCode: 500})
	cb.keyRoute.AdvanceToHalfOpen(KeyRouteScope(p))
	cb.RecordResult(p, &model.UpstreamResult{Success: true, StatusCode: 200})
	if cb.keyRoute.State(KeyRouteScope(p)) == StateOpen {
		t.Fatalf("expected keyRoute recovered to Closed/HalfOpen after success; got %v", stateOf(cb, p))
	}
}

// Invalid API key gets quarantined indefinitely; sibling layers stay healthy.
func TestRecordResult_401_QuarantinesKeyRoute(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{StatusCode: 401})
	if cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatalf("401 must quarantine keyRoute; got %v", stateOf(cb, p))
	}
}

// PR-22AU+AW+AY: 403 with account_deactivated wording used to quarantine
// accountModel; that layer is gone, so a 403 now collapses to AuthInvalidKey
// and quarantines the key-route only. The fallback matrix walks past
// sibling keys via DimChangeKey on each retry.
func TestRecordResult_403AccountDeactivated_QuarantinesKeyRoute(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{
		StatusCode: 403,
		Body:       []byte(`{"error":{"code":"account_deactivated","message":"account disabled"}}`),
	})
	if cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatalf("403 must quarantine keyRoute (account class retired); got %v", stateOf(cb, p))
	}
}

// Plain 429 is a rate limit, not breakage: key cooling owns it, so the
// key-route breaker must not be charged (otherwise a 429 burst opens it and
// the gateway rejects locally with 503 while the upstream would accept).
func TestRecordResult_429Plain_DoesNotChargeKeyRoute(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{StatusCode: 429})
	if !cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatalf("plain 429 must not charge keyRoute; got %v", stateOf(cb, p))
	}
}

// PR-22AU+AW+AY: 429 with long Retry-After previously charged accountModel;
// it now folds into RateLimitProvider and charges providerModel directly.
func TestRecordResult_429LongRetryAfter_RecordsProviderModel(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{
		StatusCode:   429,
		RetryAfterMs: 60_000,
	})
	if cb.providerModel.IsHealthy(ProviderModelScope(p)) {
		t.Fatalf("429+RetryAfter≥60s must charge providerModel; got %v", stateOf(cb, p))
	}
	if !cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatal("long-retry-after 429 must NOT charge keyRoute")
	}
}

// Provider-wide quota exhaustion charges providerModel.
func TestRecordResult_429ProviderScope_RecordsProviderModel(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{
		StatusCode: 429,
		Body:       []byte(`{"error":"provider quota exceeded"}`),
	})
	if cb.providerModel.IsHealthy(ProviderModelScope(p)) {
		t.Fatalf("429+provider-quota must charge providerModel; got %v", stateOf(cb, p))
	}
}

// 5xx remains the canonical keyRoute-failure trigger.
func TestRecordResult_500_RecordsKeyRouteFailure(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{StatusCode: 500})
	if cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatalf("500 must charge keyRoute; got %v", stateOf(cb, p))
	}
}

// 504 (gateway timeout) — TransientNetwork — also opens keyRoute.
func TestRecordResult_504_RecordsKeyRouteFailure(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{StatusCode: 504})
	if cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatalf("504 must charge keyRoute; got %v", stateOf(cb, p))
	}
}

// TCP / TLS / DNS failure (status=0) is TransientNetwork — opens keyRoute.
func TestRecordResult_NetworkError_RecordsKeyRouteFailure(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{
		StatusCode: 0,
		Error:      &net.OpError{Op: "dial", Err: errors.New("connection refused")},
	})
	if cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatalf("network error must charge keyRoute; got %v", stateOf(cb, p))
	}
}

// 404 model_not_found is a routing concern, not a CB signal — no-op.
func TestRecordResult_404ModelNotFound_NoOp(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{
		StatusCode: 404,
		Body:       []byte(`{"error":"model_not_found"}`),
	})
	want := [3]string{"closed", "closed", "closed"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("ModelUnavailable must be no-op on CB; got %v", got)
	}
}

// Content-policy 400 is request-specific — no CB charge.
func TestRecordResult_400ContentPolicy_NoOp(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{
		StatusCode: 400,
		Body:       []byte(`{"error":"content_policy_violation"}`),
	})
	want := [3]string{"closed", "closed", "closed"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("TerminalContent must be no-op on CB; got %v", got)
	}
}

// Plain 400 (malformed payload) is a request error — no CB charge.
func TestRecordResult_400Plain_NoOp(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{StatusCode: 400})
	want := [3]string{"closed", "closed", "closed"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("plain 400 must be no-op on CB; got %v", got)
	}
}

// Streamed-then-failed mustn't charge any layer (bytes already on wire).
func TestRecordResult_StreamMidAbort_NoOp(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	cb.RecordResult(p, &model.UpstreamResult{
		StatusCode: 500,
		Streamed:   true,
	})
	want := [3]string{"closed", "closed", "closed"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("stream mid-abort must be no-op on CB; got %v", got)
	}
}

// --------------------------------------------------------------------------
// Section 2: HandleResult — probe lease release semantics across 3 layers
// --------------------------------------------------------------------------

// setupAllHalfOpen puts every layer into HalfOpen so TryAcquireProbes
// returns a lease with all three slots occupied.
func setupAllHalfOpen(t *testing.T, cb *ScopedCB, p model.AttemptPlan) *ScopedProbeLease {
	t.Helper()
	cb.SetStateFromRemote("kr", KeyRouteScope(p), StateHalfOpen)
	cb.SetStateFromRemote("pm", ProviderModelScope(p), StateHalfOpen)
	cb.SetStateFromRemote("pe", ProviderEndptScope(p), StateHalfOpen)
	lease, ok := cb.TryAcquireProbes(p)
	if !ok || lease == nil {
		t.Fatal("expected to acquire probe slots on all 3 half-open layers")
	}
	if !(lease.keyRoute && lease.providerModel && lease.providerEndpt) {
		t.Fatalf("expected all 3 lease slots; got %+v", lease)
	}
	return lease
}

// Probe success closes every probing layer.
func TestHandleResult_Success_ClosesAllProbingLayers(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)
	cb.HandleResult(p, &model.UpstreamResult{Success: true, StatusCode: 200}, lease)
	want := [3]string{"closed", "closed", "closed"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("probe success must close every layer; got %v", got)
	}
}

// Probe 5xx reopens every probing layer.
func TestHandleResult_TransientServer_ReopensAllProbingLayers(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)
	cb.HandleResult(p, &model.UpstreamResult{StatusCode: 500}, lease)
	want := [3]string{"open", "open", "open"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("server-error probe must reopen every probing layer; got %v", got)
	}
}

// A throttled half-open probe is neutral for every layer: nothing reopens,
// and every probe slot (key-route included) is released so the next request
// can probe instead of the breaker sticking in half-open.
func TestHandleResult_RateLimitKey_ReleasesAllProbesWithoutCharging(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)
	cb.HandleResult(p, &model.UpstreamResult{StatusCode: 429}, lease)
	want := [3]string{"half_open", "half_open", "half_open"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("RateLimitKey probe must charge no layer; got %v", got)
	}
	if !cb.TryAcquireProbe(p) {
		t.Fatal("key-route probe slot must be released after a throttled probe")
	}
}

// Provider-scope 429 reopens providerModel + providerEndpt; key-route
// probe slot releases without charge.
func TestHandleResult_RateLimitProvider_OpensProviderAndEndpt(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)
	cb.HandleResult(p, &model.UpstreamResult{
		StatusCode: 429,
		Body:       []byte(`{"error":"global tpm exhausted globally"}`),
	}, lease)
	got := stateOf(cb, p)
	if got[1] != "open" || got[2] != "open" {
		t.Fatalf("pm + pe must reopen on provider-scope 429; got %v", got)
	}
	if got[0] == "open" {
		t.Fatalf("keyRoute must NOT reopen on provider-scope 429; got %v", got)
	}
}

// PR-22AU+AW+AY: long-retry-after 429 collapses to RateLimitProvider, so
// the probe-handling path charges pm + pe (not the retired accountModel).
func TestHandleResult_RateLimit429LongRetryAfter_OpensProviderAndEndpt(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)
	cb.HandleResult(p, &model.UpstreamResult{StatusCode: 429, RetryAfterMs: 60_000}, lease)
	got := stateOf(cb, p)
	if got[1] != "open" || got[2] != "open" {
		t.Fatalf("pm + pe must reopen on long-retry-after 429; got %v", got)
	}
	if got[0] == "open" {
		t.Fatalf("keyRoute must NOT reopen on long-retry-after 429; got %v", got)
	}
}

// 401 during probe quarantines keyRoute; upper layers release probes.
func TestHandleResult_AuthInvalidKey_OnlyKeyRouteQuarantined(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)
	cb.HandleResult(p, &model.UpstreamResult{StatusCode: 401}, lease)
	if cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatal("keyRoute must be quarantined after 401 probe")
	}
	got := stateOf(cb, p)
	for i, layer := range []string{"providerModel", "providerEndpt"} {
		if got[i+1] == "open" {
			t.Fatalf("%s must NOT reopen on 401 probe; got %v", layer, got)
		}
	}
}

// PR-22AU+AW+AY: 403 (formerly AccountDisabled) now quarantines keyRoute,
// same as 401. Upper layers release probes without charge.
func TestHandleResult_403AccountDeactivated_QuarantinesKeyRoute(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)
	cb.HandleResult(p, &model.UpstreamResult{
		StatusCode: 403,
		Body:       []byte(`{"error":"organization_disabled"}`),
	}, lease)
	if cb.keyRoute.IsHealthy(KeyRouteScope(p)) {
		t.Fatal("keyRoute must be quarantined after 403 probe (account class retired)")
	}
}

// Terminal client error during probe releases every slot without charging.
func TestHandleResult_TerminalClient_ReleasesAllNoCharge(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)
	cb.HandleResult(p, &model.UpstreamResult{StatusCode: 400}, lease)
	got := stateOf(cb, p)
	for i, layer := range []string{"keyRoute", "providerModel", "providerEndpt"} {
		if got[i] == "open" {
			t.Fatalf("%s must NOT reopen on terminal client error during probe; got %v", layer, got)
		}
	}
}

// --------------------------------------------------------------------------
// Section 3: ScopedCBConfig promotion defaults
// --------------------------------------------------------------------------

// Production yaml forgets to set Promote* → defaults must be > 0 so the
// multi-layer escalation still triggers.
func TestNewScopedCB_DefaultPromoteToProviderModel_NonZero(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	if cb.cfg.PromoteToProviderModel <= 0 {
		t.Fatalf("PromoteToProviderModel must default to a positive threshold; got %d", cb.cfg.PromoteToProviderModel)
	}
}

func TestNewScopedCB_DefaultPromoteToProviderEndpt_NonZero(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	if cb.cfg.PromoteToProviderEndpt <= 0 {
		t.Fatalf("PromoteToProviderEndpt must default to a positive threshold; got %d", cb.cfg.PromoteToProviderEndpt)
	}
}

// Default-injection must not overwrite a caller-supplied value.
func TestNewScopedCB_ExplicitPromoteValue_PreservedNotOverwritten(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{PromoteToProviderModel: 5})
	if cb.cfg.PromoteToProviderModel != 5 {
		t.Fatalf("explicit PromoteToProviderModel=5 must be preserved; got %d", cb.cfg.PromoteToProviderModel)
	}
}

// --------------------------------------------------------------------------
// Section 4: PARTIAL #10 — HandleResultWithContext disconnect-aware semantics
//
// Audit #10 noted that production switched to HandleResultWithContext
// (passes rc.DisconnectStage into ClassifyError) but tests still
// exercised RecordResult / HandleResult directly. The unit-level
// TestClassifyError_DisconnectStageOverridesNormalized pins the classify
// step; what was missing was the CB-INTEGRATION step — proving that a
// stream_mid abort flowing through HandleResultWithContext + a real
// ScopedProbeLease releases all 3 layers cleanly without charging any.
//
// These tests fail if a future refactor:
//   - drops the rc.DisconnectStage branch in error_classify.go (key would
//     be charged a TransientServer failure on every client cancel)
//   - changes the switch in HandleResultWithContext so StreamMidAbort
//     doesn't hit the catch-all "release everything" branch
//   - executor regresses to HandleResult(plan, result, lease) without rc
// --------------------------------------------------------------------------

// stream_mid through HandleResultWithContext + acquired lease MUST release
// all probe slots without charging any layer. The 500 status would
// otherwise be ErrClassTransientServer → would charge keyRoute + upper
// layers. DisconnectStage="stream_mid" wins via classify short-circuit.
func TestHandleResultWithContext_StreamMidAbort_ReleasesAllProbeSlots_NoCharge(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)

	rc := &model.RequestContext{DisconnectStage: "stream_mid"}
	// Body says 500, but stream_mid wins → StreamMidAbort.
	cb.HandleResultWithContext(p, &model.UpstreamResult{StatusCode: 500}, lease, rc)

	want := [3]string{"half_open", "half_open", "half_open"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("stream_mid via rc MUST NOT charge any layer (release-only); got %v want %v", got, want)
	}
	// And the probe slots themselves must be released so other plans
	// can probe. Try acquiring again — should succeed.
	if _, ok := cb.TryAcquireProbes(p); !ok {
		t.Errorf("probe slots must be free after stream_mid release; TryAcquireProbes failed")
	}
}

// Differentiator: same 500 result + same lease, but WITHOUT
// DisconnectStage on rc → standard TransientServer charges all probing
// layers. Proves the previous test isn't a vacuous always-no-op.
func TestHandleResultWithContext_500_NoDisconnectStage_ChargesAllLayers(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)

	rc := &model.RequestContext{} // empty — no DisconnectStage
	cb.HandleResultWithContext(p, &model.UpstreamResult{StatusCode: 500}, lease, rc)

	// 500 → TransientServer → recordUpperFailure on all probing layers.
	// fastCB has FailThreshold=1, so single failure trips each layer Open.
	want := [3]string{"open", "open", "open"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("500 without disconnect stage MUST charge all 3 layers; got %v want %v", got, want)
	}
}

// RecordResultWithContext (no lease branch) must also short-circuit on
// stream_mid — confirms the RC-aware variant of the record path uses
// the same classify gate.
func TestRecordResultWithContext_StreamMidAbort_NoLayerChanges(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")

	rc := &model.RequestContext{DisconnectStage: "stream_mid"}
	cb.RecordResultWithContext(p, &model.UpstreamResult{StatusCode: 500}, rc)

	want := [3]string{"closed", "closed", "closed"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("rc.DisconnectStage=stream_mid must short-circuit RecordResultWithContext; got %v want %v", got, want)
	}
}

// nil rc through HandleResultWithContext still routes 500 → server
// failure (the classify fallback for nil rc + non-streamed result is the
// normal status ladder). Pins the nil-safe contract — callers must be
// able to pass nil without panic.
func TestHandleResultWithContext_NilRC_500_StillChargesAllLayers(t *testing.T) {
	cb := fastCB()
	p := planFor("openai", "k1")
	lease := setupAllHalfOpen(t, cb, p)

	cb.HandleResultWithContext(p, &model.UpstreamResult{StatusCode: 500}, lease, nil)

	want := [3]string{"open", "open", "open"}
	if got := stateOf(cb, p); got != want {
		t.Fatalf("nil rc + 500 must still charge layers; got %v want %v", got, want)
	}
}
