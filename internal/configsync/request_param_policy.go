package configsync

import "github.com/tokenplatform/gateway/internal/capabilityprofile"

func mergeRequestParamPolicy(base, override map[string]capabilityprofile.RequestParamPolicy) map[string]capabilityprofile.RequestParamPolicy {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]capabilityprofile.RequestParamPolicy, len(base)+len(override))
	for k, v := range base {
		v.AllowedValues = append([]string(nil), v.AllowedValues...)
		out[k] = v
	}
	for k, v := range override {
		v.AllowedValues = append([]string(nil), v.AllowedValues...)
		out[k] = v
	}
	return out
}
