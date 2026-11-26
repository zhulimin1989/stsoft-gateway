package model

import "testing"

// --------------------------------------------------------------------------
// PR-22T.1: ErrorClass × Dimension recovery matrix.
//
// Each test names the production bug it prevents. The matrix replaces the
// implicit `ShouldFallback bool` decision with an explicit per-class table:
// after classification, dispatch consults the matrix to know which kinds of
// next-hop transitions (same-key retry / change-key / change-provider /
// change-model) are permitted. The bool path remains as a safety net for
// callers that haven't classified.
// --------------------------------------------------------------------------

// Bug it prevents: LookupRecovery is called with an ErrorClass the matrix
// forgot to populate → returns a zero-value cell that the executor reads
// as "no fallback allowed", silently turning a transient error into a
// terminal client failure.
func TestLookupRecovery_AllClassesPopulated(t *testing.T) {
	classes := []ErrorClass{
		ErrClassNone, // None is success — must be terminal (no fallback needed)
		ErrClassTerminalClient,
		ErrClassTerminalContent,
		ErrClassTerminalBudget,
		ErrClassTransientServer,
		ErrClassTransientNetwork,
		ErrClassRateLimitKey,
		ErrClassRateLimitProvider,
		ErrClassAuthInvalidKey,
		ErrClassContextExceeded,
		ErrClassModelUnavailable,
		ErrClassStreamMidAbort,
	}
	for _, c := range classes {
		cell, ok := LookupRecovery(c)
		if !ok {
			t.Errorf("matrix missing row for ErrorClass=%q", c)
			continue
		}
		// Cell.AllAllowed and Cell.AnyAllowed are mutually informative,
		// just sanity-check the struct is reachable.
		_ = cell
	}
}

// Bug it prevents: terminal classes accidentally permit some dimension,
// causing a retry on a non-retryable error (e.g. client 400 -> change key
// -> still 400 -> ... -> burn the whole budget on a broken payload).
func TestLookupRecovery_TerminalClassesDenyEverything(t *testing.T) {
	terminals := []ErrorClass{
		ErrClassNone,
		ErrClassTerminalClient,
		ErrClassTerminalContent,
		ErrClassTerminalBudget,
		ErrClassStreamMidAbort,
	}
	dims := []FallbackDimension{
		DimRetrySameKey, DimChangeKey,
		DimChangeProvider, DimChangeModel,
	}
	for _, c := range terminals {
		cell, _ := LookupRecovery(c)
		for _, d := range dims {
			if cell.Allows(d) {
				t.Errorf("class=%q must deny dim=%q (terminal)", c, d)
			}
		}
	}
}

// Bug it prevents: RateLimitKey wrongly allows same-key retry, hammering the
// key that just 429'd. Design §4.1: same-key retry only on transient_*.
func TestLookupRecovery_RateLimitKey_NoSameKeyRetry(t *testing.T) {
	cell, _ := LookupRecovery(ErrClassRateLimitKey)
	if cell.Allows(DimRetrySameKey) {
		t.Error("RateLimitKey must NOT allow same-key retry")
	}
	if !cell.Allows(DimChangeKey) {
		t.Error("RateLimitKey must allow change-key (the whole point)")
	}
	if !cell.Allows(DimChangeProvider) || !cell.Allows(DimChangeModel) {
		t.Error("RateLimitKey must allow provider/model escalation")
	}
}

// Bug it prevents: RateLimitProvider tries another account on the same
// provider, which is the same throttle. Design §4.1: only change-provider /
// change-model survive.
func TestLookupRecovery_RateLimitProvider_OnlyCrossProviderOrModel(t *testing.T) {
	cell, _ := LookupRecovery(ErrClassRateLimitProvider)
	for _, denied := range []FallbackDimension{DimRetrySameKey, DimChangeKey} {
		if cell.Allows(denied) {
			t.Errorf("RateLimitProvider must deny %q", denied)
		}
	}
	if !cell.Allows(DimChangeProvider) || !cell.Allows(DimChangeModel) {
		t.Error("RateLimitProvider must allow change-provider and change-model")
	}
}

// Bug it prevents: TransientServer treated as terminal because the matrix
// row got copy-pasted from a Terminal* row. The whole motivation of the
// recovery matrix is that 5xx is the canonical retryable.
func TestLookupRecovery_TransientServer_AllowsAllDimensions(t *testing.T) {
	cell, _ := LookupRecovery(ErrClassTransientServer)
	for _, d := range []FallbackDimension{DimRetrySameKey, DimChangeKey, DimChangeProvider, DimChangeModel} {
		if !cell.Allows(d) {
			t.Errorf("TransientServer must allow %q (canonical retryable)", d)
		}
	}
}

// Bug it prevents: ContextExceeded retried on same model elsewhere, which
// will fail with the same context-too-long error. Must escalate to a
// different (larger-window) model.
func TestLookupRecovery_ContextExceeded_RequiresModelChange(t *testing.T) {
	cell, _ := LookupRecovery(ErrClassContextExceeded)
	for _, denied := range []FallbackDimension{DimRetrySameKey, DimChangeKey} {
		if cell.Allows(denied) {
			t.Errorf("ContextExceeded must deny %q (same model would still OOC)", denied)
		}
	}
	if !cell.Allows(DimChangeModel) {
		t.Error("ContextExceeded must allow change-model (the recovery path)")
	}
}

// --------------------------------------------------------------------------
// ClassifyTransition tests — given (prev, next) AttemptPlan pair, returns
// the dimension that changed. This is how dispatch maps "what's the next
// plan in the list" onto a matrix dimension for the permit check.
// --------------------------------------------------------------------------

// Bug it prevents: classification returns ChangeKey for the very first
// attempt (where prev is nil), causing the matrix to evaluate an undefined
// dimension on the primary plan.
func TestClassifyTransition_FirstAttempt_ReturnsNone(t *testing.T) {
	next := AttemptPlan{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA"}
	if got := ClassifyTransition(nil, next); got != DimNone {
		t.Errorf("first attempt (prev=nil) must be DimNone; got %q", got)
	}
}

// Bug it prevents: same plan twice (which dispatch does for in-place
// retries) gets misclassified as ChangeKey.
func TestClassifyTransition_SamePlan_ReturnsRetrySameKey(t *testing.T) {
	plan := AttemptPlan{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA"}
	if got := ClassifyTransition(&plan, plan); got != DimRetrySameKey {
		t.Errorf("identical plan must be DimRetrySameKey; got %q", got)
	}
}

// Bug it prevents: different key on same provider misclassified as
// ChangeProvider (because gaze fixated on KeyID without checking
// ProviderID equality).
func TestClassifyTransition_DifferentKey_SameProvider_IsChangeKey(t *testing.T) {
	prev := AttemptPlan{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA"}
	next := AttemptPlan{ProviderID: "p1", KeyID: "k2", LogicalModel: "modelA"}
	if got := ClassifyTransition(&prev, next); got != DimChangeKey {
		t.Errorf("same provider, different key must be DimChangeKey; got %q", got)
	}
}

// Bug it prevents: cross-provider hop classified incorrectly when caller
// would then check the wrong matrix cell.
func TestClassifyTransition_DifferentProvider_IsChangeProvider(t *testing.T) {
	prev := AttemptPlan{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA"}
	next := AttemptPlan{ProviderID: "p2", KeyID: "k2", LogicalModel: "modelA"}
	if got := ClassifyTransition(&prev, next); got != DimChangeProvider {
		t.Errorf("different provider must be DimChangeProvider; got %q", got)
	}
}

// Bug it prevents: model degrade hidden as ChangeProvider when both vary.
// Per design, ChangeModel dominates — it's the "highest" dimension.
func TestClassifyTransition_DifferentModel_IsChangeModel(t *testing.T) {
	prev := AttemptPlan{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA"}
	next := AttemptPlan{ProviderID: "p2", KeyID: "k2", LogicalModel: "modelB"}
	if got := ClassifyTransition(&prev, next); got != DimChangeModel {
		t.Errorf("different logical model must dominate -> DimChangeModel; got %q", got)
	}
}

// --------------------------------------------------------------------------
// MatrixPermits — top-level guard combining class lookup + transition.
// Includes AllowFallback=false compliance kill-switch.
// --------------------------------------------------------------------------

// Bug it prevents: kill-switch ignored — a customer that explicitly set
// AllowFallback=false still gets silently rerouted, breaking compliance.
func TestMatrixPermits_AllowFallbackFalse_AlwaysDenies(t *testing.T) {
	deny := false
	rp := &RoutePolicy{AllowFallback: &deny}
	if MatrixPermits(ErrClassTransientServer, DimChangeKey, rp) {
		t.Error("AllowFallback=false must deny even on the otherwise-permissive TransientServer")
	}
}

// Bug it prevents: nil RoutePolicy panics. The matrix runs in dispatch hot
// path before routing has populated all fields; nil must be treated as
// "no override" (the default — AllowFallback is true).
func TestMatrixPermits_NilRoutePolicy_UsesMatrixDefault(t *testing.T) {
	if !MatrixPermits(ErrClassTransientServer, DimChangeKey, nil) {
		t.Error("nil RoutePolicy must allow what the matrix allows")
	}
	if MatrixPermits(ErrClassTerminalClient, DimChangeKey, nil) {
		t.Error("nil RoutePolicy must still respect matrix denial")
	}
}

// Bug it prevents: DimNone (first attempt sentinel) accidentally rejected
// because the matrix doesn't have a "DimNone" column. Permits must always
// say yes for DimNone — it's not a transition.
func TestMatrixPermits_DimNone_AlwaysAllowed(t *testing.T) {
	for _, c := range []ErrorClass{ErrClassNone, ErrClassTerminalClient, ErrClassTransientServer} {
		if !MatrixPermits(c, DimNone, nil) {
			t.Errorf("DimNone (first attempt) must always be permitted; class=%q rejected", c)
		}
	}
}
