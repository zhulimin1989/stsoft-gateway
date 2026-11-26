package routing

import (
	"net/url"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

func recordOutboundSpecShadowDiff(rc *model.RequestContext, plan model.AttemptPlan) {
	diff := outboundSpecShadowDiff(plan)
	if len(diff) == 0 {
		return
	}
	field, _ := diff["diff_type"].(string)
	observe.RecordOutboundSpecShadowMismatch(plan.ProviderID, field)
	observe.RecordBindingDecisionTrace(rc, "outbound_spec_shadow", "mismatch", field, map[string]any{
		"selected_provider":         plan.ProviderID,
		"selected_key_id":           plan.KeyID,
		"resolved_api_type":         plan.ResolvedApiType,
		"outbound_protocol":         diffString(diff, "outbound_protocol"),
		"path_prefix":               diffString(diff, "new_path_prefix"),
		"auth_scheme":               diffString(diff, "new_auth"),
		"outbound_spec_shadow_diff": diff,
	})
}

func outboundSpecShadowDiff(plan model.AttemptPlan) map[string]any {
	if plan.ResolvedApiType == "" && plan.OutboundSpec == nil {
		return nil
	}
	if plan.ResolvedApiType != "" && plan.OutboundSpec == nil {
		return outboundSpecDiff(plan, "outbound_spec_missing")
	}
	if plan.OutboundSpec == nil {
		return nil
	}
	if plan.OutboundSpec.OutboundProtocol == "" {
		return outboundSpecDiff(plan, "outbound_protocol")
	}
	if plan.AuthType != "" && plan.OutboundSpec.AuthScheme != "" && plan.AuthType != plan.OutboundSpec.AuthScheme {
		return outboundSpecDiff(plan, "auth_scheme")
	}
	if plan.ResolvedBaseURL != "" && plan.BaseURL != "" && plan.ResolvedBaseURL != plan.BaseURL {
		return outboundSpecDiff(plan, "base_url")
	}
	if baseURLContainsPathPrefix(plan.BaseURL, plan.OutboundSpec.PathPrefix) {
		return outboundSpecDiff(plan, "path_prefix")
	}
	return nil
}

func outboundSpecDiff(plan model.AttemptPlan, diffType string) map[string]any {
	diff := map[string]any{
		"provider_id":     plan.ProviderID,
		"legacy_api_type": plan.ResolvedApiType,
		"legacy_base_url": plan.BaseURL,
		"new_base_url":    plan.BaseURL,
		"legacy_auth":     plan.AuthType,
		"diff_type":       diffType,
		"accepted":        false,
	}
	if plan.OutboundSpec != nil {
		diff["new_binding"] = plan.OutboundSpec.BindingName
		diff["new_path_prefix"] = plan.OutboundSpec.PathPrefix
		diff["new_auth"] = plan.OutboundSpec.AuthScheme
		diff["outbound_protocol"] = plan.OutboundSpec.OutboundProtocol
	}
	return diff
}

func baseURLContainsPathPrefix(rawBaseURL, pathPrefix string) bool {
	if rawBaseURL == "" || pathPrefix == "" {
		return false
	}
	u, err := url.Parse(rawBaseURL)
	if err != nil {
		return false
	}
	basePath := strings.TrimRight(u.EscapedPath(), "/")
	prefix := "/" + strings.Trim(strings.TrimSpace(pathPrefix), "/")
	if basePath == "" || prefix == "/" {
		return false
	}
	return basePath == prefix || strings.HasSuffix(basePath, prefix)
}

func diffString(diff map[string]any, key string) string {
	value, _ := diff[key].(string)
	return value
}
