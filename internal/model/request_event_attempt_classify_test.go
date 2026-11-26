package model

import "testing"

// --------------------------------------------------------------------------
// PR-22S.4: surface error classification on RequestEventAttempt.
//
// Before S.4 the per-attempt record only carried status_code +
// should_fallback bool — ops had to walk the request body or guess to
// know "was this a key-scoped 429 or a provider-scoped 429?". After
// S.4 every failed attempt carries the structured classification
// produced upstream by response.Normalize + ClassifyError.
// --------------------------------------------------------------------------

// Bug it prevents: control-server's per-class failure dashboard reads
// blank values for every attempt because AddAttempt didn't copy the
// Normalized fields off UpstreamResult.
func TestAddAttempt_PopulatesErrorClassificationFromNormalized(t *testing.T) {
	rc := &RequestContext{}
	plan := AttemptPlan{ProviderID: "p1", KeyID: "k1", LogicalModel: "m1"}
	res := &UpstreamResult{
		Success:    false,
		StatusCode: 429,
		Normalized: &NormalizedError{
			Class:        ErrClassRateLimitProvider,
			Scope:        ScopeProvider,
			ProviderCode: "RESOURCE_EXHAUSTED",
			ProviderType: "rate_limit_error",
		},
	}
	rc.AddAttempt(plan, 1, res, "fallback")

	if len(rc.EventAttempts) != 1 {
		t.Fatalf("want 1 attempt recorded, got %d", len(rc.EventAttempts))
	}
	a := rc.EventAttempts[0]
	if a.ErrorClass != "rate_limit_provider" {
		t.Errorf("ErrorClass: want rate_limit_provider, got %q", a.ErrorClass)
	}
	if a.ErrorScope != "provider" {
		t.Errorf("ErrorScope: want provider, got %q", a.ErrorScope)
	}
	if a.ProviderCode != "RESOURCE_EXHAUSTED" {
		t.Errorf("ProviderCode: want RESOURCE_EXHAUSTED, got %q", a.ProviderCode)
	}
	if a.ProviderType != "rate_limit_error" {
		t.Errorf("ProviderType: want rate_limit_error, got %q", a.ProviderType)
	}
}

// Bug it prevents: nil Normalized (transport-level error, no body) panics
// or sets garbage classification fields.
func TestAddAttempt_NilNormalized_LeavesErrorFieldsEmpty(t *testing.T) {
	rc := &RequestContext{}
	plan := AttemptPlan{ProviderID: "p1", KeyID: "k1"}
	res := &UpstreamResult{Success: false, StatusCode: 500}
	rc.AddAttempt(plan, 1, res, "fallback")

	if len(rc.EventAttempts) != 1 {
		t.Fatalf("want 1 attempt, got %d", len(rc.EventAttempts))
	}
	a := rc.EventAttempts[0]
	if a.ErrorClass != "" || a.ErrorScope != "" || a.ProviderCode != "" || a.ProviderType != "" {
		t.Errorf("nil Normalized must leave classification empty; got %+v", a)
	}
}

// Bug it prevents: successful attempt accidentally gets ErrorClass set
// from a stale Normalized that some upstream might still attach (defensive
// — Success=true is the contract).
func TestAddAttempt_SuccessClearsErrorClassification(t *testing.T) {
	rc := &RequestContext{}
	plan := AttemptPlan{ProviderID: "p1", KeyID: "k1"}
	res := &UpstreamResult{
		Success:    true,
		StatusCode: 200,
		Normalized: &NormalizedError{Class: ErrClassRateLimitProvider}, // shouldn't happen, but defend
	}
	rc.AddAttempt(plan, 1, res, "success")

	if len(rc.EventAttempts) != 1 {
		t.Fatalf("want 1 attempt, got %d", len(rc.EventAttempts))
	}
	a := rc.EventAttempts[0]
	if a.ErrorClass != "" {
		t.Errorf("Success=true must not carry ErrorClass; got %q", a.ErrorClass)
	}
}

// Bug it prevents: nil receiver path on AddAttempt panics when tests or
// dry-run dispatch synthesize attempts without a full rc.
func TestAddAttempt_NilReceiver_NoPanic(t *testing.T) {
	var rc *RequestContext
	rc.AddAttempt(AttemptPlan{}, 1, &UpstreamResult{}, "any")
}
