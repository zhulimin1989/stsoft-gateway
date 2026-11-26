package runtime

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestScopeKeyFormat_Stable locks the exact byte format of the circuit-breaker
// scope keys. These keys ARE the CB bucket identity. If a future change to
// AttemptPlan's URL fields (e.g. OutboundSpec folding a binding path_prefix
// into BaseURL) altered the inputs, every open circuit already stored in Redis
// under the old key would be silently orphaned and re-bucketed. This guard
// fails the moment the format drifts, forcing a conscious scope-version
// migration (docs/2026-05-27-binding-based-routing-redesign.md §5.1 / §23.11
// PR4.4 / §23.11.1 rule on CB scope key churn).
func TestScopeKeyFormat_Stable(t *testing.T) {
	plan := model.AttemptPlan{
		ProviderID:    "zhipu-prod",
		KeyID:         "key-1",
		BaseURL:       "https://open.bigmodel.cn", // RAW provider base — NO path prefix folded in
		UpstreamModel: "glm-4.7",
	}
	if got, want := KeyRouteScope(plan), "kr:zhipu-prod:key-1:https://open.bigmodel.cn:glm-4.7"; got != want {
		t.Errorf("KeyRouteScope format drifted:\n got=%q\nwant=%q", got, want)
	}
	if got, want := ProviderModelScope(plan), "pm:zhipu-prod:https://open.bigmodel.cn:glm-4.7"; got != want {
		t.Errorf("ProviderModelScope format drifted:\n got=%q\nwant=%q", got, want)
	}
}

// TestScopeKey_PathPrefixFoldingChangesBucket documents and guards the exact
// landmine PR4.4 exists for. Today glm-standard and glm-coding share one
// provider BaseURL (https://open.bigmodel.cn) and therefore ONE CB bucket;
// they are distinguished downstream by path_prefix, not by BaseURL. If a
// refactor folded the binding path_prefix into AttemptPlan.BaseURL, the two
// bindings would split into separate buckets and a coding-endpoint outage
// would stop tripping the shared bucket — a silent CB behavior change.
//
// This asserts the folded form produces a DIFFERENT key (not a desired state —
// a tripwire): anyone who makes BaseURL absorb path_prefix will see this and
// must introduce an explicit CB scope version + migration runbook.
func TestScopeKey_PathPrefixFoldingChangesBucket(t *testing.T) {
	raw := model.AttemptPlan{ProviderID: "zhipu-prod", KeyID: "k", BaseURL: "https://open.bigmodel.cn", UpstreamModel: "glm-4.7"}
	folded := raw
	folded.BaseURL = "https://open.bigmodel.cn/api/coding/paas/v4"
	if ProviderModelScope(raw) == ProviderModelScope(folded) {
		t.Fatal("folding path_prefix into BaseURL must change the CB scope key — this guard catches the silent re-bucket landmine")
	}
}
