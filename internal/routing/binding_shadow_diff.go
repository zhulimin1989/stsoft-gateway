package routing

import (
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

type BindingShadowDiff struct {
	ProviderID    string            `json:"provider_id"`
	LegacyAPIType string            `json:"legacy_api_type,omitempty"`
	NewBinding    string            `json:"new_binding,omitempty"`
	LegacyBaseURL string            `json:"legacy_base_url,omitempty"`
	NewBaseURL    string            `json:"new_base_url,omitempty"`
	NewPathPrefix string            `json:"new_path_prefix,omitempty"`
	LegacyAuth    string            `json:"legacy_auth,omitempty"`
	NewAuth       string            `json:"new_auth,omitempty"`
	DiffType      string            `json:"diff_type,omitempty"`
	Accepted      bool              `json:"accepted"`
	RejectSummary map[string]string `json:"reject_summary,omitempty"`
}

func BuildBindingShadowDiff(providerID string, legacy model.AttemptPlan, resolved ResolvedBinding, err error) (BindingShadowDiff, bool) {
	diff := BindingShadowDiff{
		ProviderID:    providerID,
		LegacyAPIType: legacy.ResolvedApiType,
		LegacyBaseURL: legacy.BaseURL,
		NewBaseURL:    legacy.BaseURL,
		LegacyAuth:    legacy.AuthType,
		Accepted:      false,
	}
	if resolved.Binding.Name != "" {
		diff.NewBinding = resolved.Binding.Name
		diff.NewPathPrefix = resolved.Binding.PathPrefix
		diff.NewAuth = resolved.Binding.AuthScheme
	}
	if err != nil {
		diff.DiffType = bindingResolveErrorCode(err)
		diff.RejectSummary = resolved.RejectReasons
		return diff, true
	}
	if resolved.Binding.Name == "" {
		diff.DiffType = "binding_missing"
		return diff, true
	}
	if resolved.Binding.CompatAPIType != "" && legacy.ResolvedApiType != "" && resolved.Binding.CompatAPIType != legacy.ResolvedApiType {
		diff.DiffType = "resolved_api_type_diff"
		return diff, true
	}
	if resolved.Binding.AuthScheme != "" && legacy.AuthType != "" && resolved.Binding.AuthScheme != legacy.AuthType {
		diff.DiffType = "auth_scheme_diff"
		return diff, true
	}
	return BindingShadowDiff{}, false
}

func RecordBindingShadowDiff(rc *model.RequestContext, providerID string, legacy model.AttemptPlan, resolved ResolvedBinding, err error) {
	diff, mismatch := BuildBindingShadowDiff(providerID, legacy, resolved, err)
	if !mismatch {
		observe.RecordBindingShadow(providerID, "match", "", false)
		return
	}
	observe.RecordBindingShadow(providerID, "mismatch", diff.DiffType, true)
	observe.RecordBindingDecisionTrace(rc, "binding_shadow_diff", "mismatch", diff.DiffType, map[string]any{
		"selected_provider": providerID,
		"selected_binding":  diff.NewBinding,
		"resolved_api_type": diff.LegacyAPIType,
		"path_prefix":       diff.NewPathPrefix,
		"auth_scheme":       diff.NewAuth,
		"reject_reasons":    diff.RejectSummary,
		"binding_shadow_diff": map[string]any{
			"provider_id":     diff.ProviderID,
			"legacy_api_type": diff.LegacyAPIType,
			"new_binding":     diff.NewBinding,
			"legacy_base_url": diff.LegacyBaseURL,
			"new_base_url":    diff.NewBaseURL,
			"new_path_prefix": diff.NewPathPrefix,
			"legacy_auth":     diff.LegacyAuth,
			"new_auth":        diff.NewAuth,
			"diff_type":       diff.DiffType,
			"accepted":        diff.Accepted,
		},
	})
}
