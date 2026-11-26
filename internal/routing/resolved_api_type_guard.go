package routing

import (
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerprofile"
)

func recordResolvedAPITypeMissGuard(rc *model.RequestContext, plan model.AttemptPlan) {
	if plan.ResolvedApiType == "" {
		return
	}
	if _, ok := providerprofile.ResolveAPITypeSpec(plan.ResolvedApiType); ok {
		return
	}
	observe.RecordResolvedAPITypeMiss(plan.ProviderID, plan.ResolvedApiType)
	observe.RecordBindingDecisionTrace(rc, "resolved_api_type_guard", "miss", "resolved_api_type_spec_miss", map[string]any{
		"selected_provider":           plan.ProviderID,
		"selected_key_id":             plan.KeyID,
		"resolved_api_type":           plan.ResolvedApiType,
		"resolved_api_type_spec_miss": true,
	})
}
