package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func productContextTestRequest() *http.Request {
	return httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
}

func productContextAssertion(products []string, mode string) *model.GateAssertion {
	return &model.GateAssertion{
		Pattern:  "POST /v1/messages",
		Products: products,
		Mode:     mode,
	}
}

func productContextDecisionStep(t *testing.T, rc *model.RequestContext) *model.RequestEventDecisionStep {
	t.Helper()
	var found *model.RequestEventDecisionStep
	for i := range rc.EventDecisionSteps {
		step := &rc.EventDecisionSteps[i]
		if step.Component == "product_context" {
			if found != nil {
				t.Fatalf("expected at most one product_context decision step, got %d", len(rc.EventDecisionSteps))
			}
			found = step
		}
	}
	return found
}

// G7 §2.1 consistency truth table: assertion state × key product × mode ×
// global env gate. Authorization code — every branch pinned.
func TestProductContextChecker_TruthTable(t *testing.T) {
	tests := []struct {
		name        string
		assertion   *model.GateAssertion
		keyProduct  string
		envOn       bool
		wantErr     bool
		wantOutcome string
	}{
		// Gate unasserted → always pass, regardless of key/env.
		{name: "unasserted keyed product env off", keyProduct: "pc_payg", wantOutcome: ProductContextOutcomeUnasserted},
		{name: "unasserted keyed product env on", keyProduct: "pc_payg", envOn: true, wantOutcome: ProductContextOutcomeUnasserted},
		{name: "unasserted productless key env on", envOn: true, wantOutcome: ProductContextOutcomeUnasserted},

		// Key product ∈ allowed set → match, pass.
		{name: "match warn env off", assertion: productContextAssertion([]string{"pc_payg"}, model.GateAssertionModeWarn), keyProduct: "pc_payg", wantOutcome: ProductContextOutcomeMatch},
		{name: "match enforce env on", assertion: productContextAssertion([]string{"pc_glm_coding", "pc_payg"}, model.GateAssertionModeEnforce), keyProduct: "pc_payg", envOn: true, wantOutcome: ProductContextOutcomeMatch},

		// Key has no product_id → unknown, NEVER rejected (R1 PAYG insurance),
		// independent of mode and env.
		{name: "unknown warn env off", assertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeWarn), wantOutcome: ProductContextOutcomeUnknown},
		{name: "unknown warn env on", assertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeWarn), envOn: true, wantOutcome: ProductContextOutcomeUnknown},
		{name: "unknown enforce env off", assertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeEnforce), wantOutcome: ProductContextOutcomeUnknown},
		{name: "unknown enforce env on never rejects", assertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeEnforce), envOn: true, wantOutcome: ProductContextOutcomeUnknown},

		// Mismatch only rejects when BOTH gates are open: mode=enforce AND env on.
		{name: "mismatch warn env off", assertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeWarn), keyProduct: "pc_payg", wantOutcome: ProductContextOutcomeWarnMismatch},
		{name: "mismatch warn env on", assertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeWarn), keyProduct: "pc_payg", envOn: true, wantOutcome: ProductContextOutcomeWarnMismatch},
		{name: "mismatch enforce env off", assertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeEnforce), keyProduct: "pc_payg", wantOutcome: ProductContextOutcomeWarnMismatch},
		{name: "mismatch enforce env on rejects", assertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeEnforce), keyProduct: "pc_payg", envOn: true, wantErr: true, wantOutcome: ProductContextOutcomeReject},

		// Mode normalization: empty / unknown values fail open to warn;
		// matching is case-insensitive so a publisher-side "ENFORCE" still
		// counts as an explicit enforce.
		{name: "empty mode defaults to warn", assertion: productContextAssertion([]string{"pc_glm_coding"}, ""), keyProduct: "pc_payg", envOn: true, wantOutcome: ProductContextOutcomeWarnMismatch},
		{name: "unknown mode treated as warn", assertion: productContextAssertion([]string{"pc_glm_coding"}, "block"), keyProduct: "pc_payg", envOn: true, wantOutcome: ProductContextOutcomeWarnMismatch},
		{name: "mode case-insensitive enforce", assertion: productContextAssertion([]string{"pc_glm_coding"}, "ENFORCE"), keyProduct: "pc_payg", envOn: true, wantErr: true, wantOutcome: ProductContextOutcomeReject},

		// Empty allowed set is still set semantics: a keyed product is a
		// mismatch. Publisher/compile validation (Phase B) rejects such
		// entries before they can ever be published; the checker stays pure.
		{name: "empty products mismatches keyed product", assertion: productContextAssertion(nil, model.GateAssertionModeWarn), keyProduct: "pc_payg", wantOutcome: ProductContextOutcomeWarnMismatch},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker := NewProductContextChecker(tt.envOn)
			rc := &model.RequestContext{
				GateAssertion: tt.assertion,
				ProductID:     tt.keyProduct,
			}

			err := checker.Check(productContextTestRequest(), rc)

			if tt.wantErr {
				if err != model.ErrProductContextMismatch {
					t.Fatalf("Check err=%v, want ErrProductContextMismatch sentinel", err)
				}
			} else if err != nil {
				t.Fatalf("Check must pass, got err=%v", err)
			}

			step := productContextDecisionStep(t, rc)
			if step == nil {
				t.Fatalf("expected decision step with outcome %q, got none", tt.wantOutcome)
			}
			if step.Result != tt.wantOutcome {
				t.Fatalf("decision outcome=%q, want %q (attrs=%+v)", step.Result, tt.wantOutcome, step.Attributes)
			}

			wantPriority := model.EventPriorityNormal
			if tt.wantOutcome == ProductContextOutcomeWarnMismatch || tt.wantOutcome == ProductContextOutcomeReject {
				wantPriority = model.EventPriorityCritical
			}
			if step.Priority != wantPriority {
				t.Fatalf("decision priority=%q, want %q for outcome %q", step.Priority, wantPriority, tt.wantOutcome)
			}
		})
	}
}

// Mismatch evidence must reach the decision event: oncall triages
// gate_pattern × key_product without the client ever seeing internals.
func TestProductContextChecker_MismatchDecisionAttrs(t *testing.T) {
	checker := NewProductContextChecker(false)
	rc := &model.RequestContext{
		GateAssertion: productContextAssertion([]string{"pc_glm_coding", "pc_kimi_coding"}, model.GateAssertionModeEnforce),
		ProductID:     "pc_payg",
	}
	if err := checker.Check(productContextTestRequest(), rc); err != nil {
		t.Fatalf("warn-path Check must pass, got %v", err)
	}
	step := productContextDecisionStep(t, rc)
	if step == nil {
		t.Fatal("expected product_context decision step")
	}
	attrs := step.Attributes
	if got := attrs["gate_pattern"]; got != "POST /v1/messages" {
		t.Errorf("gate_pattern=%v", got)
	}
	if got, ok := attrs["gate_products"].([]string); !ok || len(got) != 2 || got[0] != "pc_glm_coding" || got[1] != "pc_kimi_coding" {
		t.Errorf("gate_products=%v (%T)", attrs["gate_products"], attrs["gate_products"])
	}
	if got := attrs["key_product"]; got != "pc_payg" {
		t.Errorf("key_product=%v", got)
	}
	if got := attrs["mode"]; got != model.GateAssertionModeEnforce {
		t.Errorf("mode=%v", got)
	}
	if got := attrs["enforce_env"]; got != false {
		t.Errorf("enforce_env=%v", got)
	}
}

// The rejection error must stay the bare sentinel: no metadata that the
// protocol error writers could leak to the client wire (§2.4).
func TestProductContextChecker_RejectErrorCarriesNoMetadata(t *testing.T) {
	checker := NewProductContextChecker(true)
	rc := &model.RequestContext{
		GateAssertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeEnforce),
		ProductID:     "pc_payg",
	}
	err := checker.Check(productContextTestRequest(), rc)
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.Metadata != nil {
		t.Fatalf("reject error must not carry metadata, got %+v", apiErr.Metadata)
	}
	if apiErr.HTTPStatus != http.StatusForbidden || apiErr.Code != "product_context_mismatch" {
		t.Fatalf("unexpected error shape: %+v", apiErr)
	}
}

func TestProductContextChecker_Counters(t *testing.T) {
	checker := NewProductContextChecker(true)

	// warn_mismatch (warn mode keeps env-on traffic flowing)
	rcWarn := &model.RequestContext{
		GateAssertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeWarn),
		ProductID:     "pc_payg",
	}
	// unknown
	rcUnknown := &model.RequestContext{
		GateAssertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeEnforce),
	}
	// reject
	rcReject := &model.RequestContext{
		GateAssertion: productContextAssertion([]string{"pc_glm_coding"}, model.GateAssertionModeEnforce),
		ProductID:     "pc_payg",
	}
	// pass paths must not count
	rcMatch := &model.RequestContext{
		GateAssertion: productContextAssertion([]string{"pc_payg"}, model.GateAssertionModeEnforce),
		ProductID:     "pc_payg",
	}
	rcUnasserted := &model.RequestContext{ProductID: "pc_payg"}

	_ = checker.Check(productContextTestRequest(), rcWarn)
	_ = checker.Check(productContextTestRequest(), rcUnknown)
	_ = checker.Check(productContextTestRequest(), rcReject)
	_ = checker.Check(productContextTestRequest(), rcMatch)
	_ = checker.Check(productContextTestRequest(), rcUnasserted)

	if got := checker.WarnMismatchCount(); got != 1 {
		t.Errorf("WarnMismatchCount=%d, want 1", got)
	}
	if got := checker.UnknownCount(); got != 1 {
		t.Errorf("UnknownCount=%d, want 1", got)
	}
	if got := checker.RejectCount(); got != 1 {
		t.Errorf("RejectCount=%d, want 1", got)
	}
}

func TestProductContextChecker_NilSafety(t *testing.T) {
	checker := NewProductContextChecker(true)
	if err := checker.Check(productContextTestRequest(), nil); err != nil {
		t.Fatalf("nil rc must pass, got %v", err)
	}
}

func TestProductContextChecker_Name(t *testing.T) {
	if got := NewProductContextChecker(false).Name(); got != "product_context" {
		t.Fatalf("Name()=%q, want product_context", got)
	}
}

// R7 regression: product_context_mismatch is a "credential valid, request
// denied" 403 — it must never feed the brute-force counter. Bug#3
// (2026-05-22) is what happens otherwise: legit traffic bans its own IP.
func TestProductContextMismatch_DoesNotFeedAbuseDetector(t *testing.T) {
	if ShouldRecordAuthFailure(model.ErrProductContextMismatch) {
		t.Fatal("product_context_mismatch must NOT be a brute-force signal (Bug#3)")
	}
	if credentialInvalidCodes[model.ErrProductContextMismatch.Code] {
		t.Fatal("product_context_mismatch must NOT be in credentialInvalidCodes")
	}
}
