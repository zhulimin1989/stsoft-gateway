package runtime

import (
	"errors"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// CB LastFailure must be recorded on every failure branch so planner /
// dispatch can surface "why is this key unhealthy" rather than just
// "key_route_cb_open". Without LastFailure, the 503 returned to user is
// opaque and SRE has to ssh into the pod to trace upstream errors.
//
// Field-by-field assertion (not just "non-empty") so any silent drop of
// upstream status / error class / normalized code stays visible.
func TestScopedCB_LastFailure_RecordedOnTransientServerError(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := model.AttemptPlan{
		ProviderID:    "openrouter",
		KeyID:         "tk-pool-key-42",
		BaseURL:       "https://openrouter.example",
		LogicalModel:  "claude-opus-4-7",
		UpstreamModel: "claude-opus-4-7",
	}
	result := &model.UpstreamResult{
		StatusCode: 502,
		Error:      errors.New("upstream connection reset by peer"),
		Normalized: &model.NormalizedError{
			Class:        model.ErrClassTransientServer,
			ProviderCode: "bad_gateway",
		},
	}
	cb.RecordResult(plan, result)

	snap, ok := cb.LastFailure("kr", KeyRouteScope(plan))
	if !ok {
		t.Fatal("LastFailure not recorded after 5xx; planner can't show evidence")
	}
	if snap.UpstreamStatus != 502 {
		t.Errorf("UpstreamStatus = %d, want 502", snap.UpstreamStatus)
	}
	if snap.UpstreamErr == "" {
		t.Error("UpstreamErr must carry truncated error text")
	}
	if snap.ErrorClass != string(model.ErrClassTransientServer) {
		t.Errorf("ErrorClass = %q, want %q", snap.ErrorClass, model.ErrClassTransientServer)
	}
	if snap.NormalizedCode != "bad_gateway" {
		t.Errorf("NormalizedCode = %q, want bad_gateway", snap.NormalizedCode)
	}
	if snap.ProviderID != "openrouter" || snap.KeyID != "tk-pool-key-42" {
		t.Errorf("plan identity lost: provider=%q key=%q", snap.ProviderID, snap.KeyID)
	}
	if time.Since(snap.At) > 5*time.Second {
		t.Errorf("At must be recent, got %v ago", time.Since(snap.At))
	}
}

func TestScopedCB_LastFailure_RecordedOnAuthInvalidKey(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := model.AttemptPlan{
		ProviderID:    "openai",
		KeyID:         "tk-bad",
		BaseURL:       "https://api.openai.com",
		LogicalModel:  "gpt-4o",
		UpstreamModel: "gpt-4o",
	}
	cb.RecordResult(plan, &model.UpstreamResult{
		StatusCode: 401,
		Error:      errors.New("incorrect api key"),
		Normalized: &model.NormalizedError{
			Class:        model.ErrClassAuthInvalidKey,
			ProviderCode: "invalid_api_key",
		},
	})

	snap, ok := cb.LastFailure("kr", KeyRouteScope(plan))
	if !ok {
		t.Fatal("LastFailure not recorded for AuthInvalidKey (Quarantine path)")
	}
	if snap.UpstreamStatus != 401 || snap.ErrorClass != string(model.ErrClassAuthInvalidKey) {
		t.Errorf("snap = %+v", snap)
	}
}

// KeyHealthEvidence is what planner / dispatch read at decision time.
// It must (1) carry the same fields as LastFailure flattened, (2) include
// an evidence_source sentinel so absence vs. failure is distinguishable.
func TestScopedCB_KeyHealthEvidence_FlattensLastFailure(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	route := model.ModelRoute{
		ProviderID:   "openrouter",
		BaseURL:      "https://openrouter.example",
		UpstreamName: "anthropic/claude-opus-4-7",
	}
	key := model.PoolKey{ID: "tk-pool-key-9"}

	// Pre-failure: empty map, with sentinel.
	pre := cb.KeyHealthEvidence(route, key)
	if pre["evidence_source"] != "cb_lookup_no_local_snapshot" {
		t.Errorf("pre-failure evidence_source = %v, want cb_lookup_no_local_snapshot", pre["evidence_source"])
	}

	// Drive a failure on a plan whose scope key matches (route, key).
	plan := model.AttemptPlan{
		ProviderID:    route.ProviderID,
		KeyID:         key.ID,
		BaseURL:       route.BaseURL,
		LogicalModel:  "claude-opus-4-7",
		UpstreamModel: route.UpstreamName,
	}
	cb.RecordResult(plan, &model.UpstreamResult{
		StatusCode: 503,
		Error:      errors.New("upstream service unavailable"),
		Normalized: &model.NormalizedError{
			Class:        model.ErrClassTransientServer,
			ProviderCode: "service_unavailable",
		},
	})

	got := cb.KeyHealthEvidence(route, key)
	if got["evidence_source"] != "cb_last_failure" {
		t.Errorf("evidence_source after failure = %v, want cb_last_failure", got["evidence_source"])
	}
	if got["cb_last_upstream_status"] != 503 {
		t.Errorf("cb_last_upstream_status = %v, want 503", got["cb_last_upstream_status"])
	}
	if got["cb_last_error_class"] != string(model.ErrClassTransientServer) {
		t.Errorf("cb_last_error_class = %v", got["cb_last_error_class"])
	}
	if got["cb_last_normalized_code"] != "service_unavailable" {
		t.Errorf("cb_last_normalized_code = %v", got["cb_last_normalized_code"])
	}
	if got["cb_last_provider_id"] != "openrouter" {
		t.Errorf("cb_last_provider_id = %v", got["cb_last_provider_id"])
	}
	if got["cb_last_key_id"] != "tk-pool-key-9" {
		t.Errorf("cb_last_key_id = %v", got["cb_last_key_id"])
	}
	if _, ok := got["cb_last_failure_at"]; !ok {
		t.Error("cb_last_failure_at missing — operator can't tell when the trigger fired")
	}
}

// Non-failure ErrorClass paths (model unavailable / context exceeded /
// terminal) must NOT clear or update an existing snapshot — they're
// request-specific, not key-health signals. Real Anthropic returning
// "context_length_exceeded" on a request after a 502 already opened
// the CB should leave the 502 evidence intact for the operator.
func TestScopedCB_LastFailure_NotClearedByRequestSpecificErrors(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := model.AttemptPlan{
		ProviderID:    "openrouter",
		KeyID:         "tk-1",
		BaseURL:       "https://example",
		LogicalModel:  "x",
		UpstreamModel: "x",
	}
	cb.RecordResult(plan, &model.UpstreamResult{
		StatusCode: 502,
		Error:      errors.New("upstream 502"),
		Normalized: &model.NormalizedError{Class: model.ErrClassTransientServer, ProviderCode: "bad_gateway"},
	})
	// Subsequent context-exceeded request must not stomp on the 502 snapshot.
	cb.RecordResult(plan, &model.UpstreamResult{
		StatusCode: 400,
		Error:      errors.New("context too long"),
		Normalized: &model.NormalizedError{Class: model.ErrClassContextExceeded, ProviderCode: "context_length_exceeded"},
	})
	snap, _ := cb.LastFailure("kr", KeyRouteScope(plan))
	if snap.UpstreamStatus != 502 {
		t.Errorf("non-CB error stomped on LastFailure: got status %d (want 502)", snap.UpstreamStatus)
	}
}
