package routing

import (
	"fmt"
	"strings"
)

// pseudoRegions is the set of sentinel strings that callers sometimes
// configure when they don't know the real region. They look like a value
// but actually defeat the per-region bucket — see design doc §5.2.1. We
// reject them outright in observe / enforce modes so the operator must
// supply a real region.
var pseudoRegions = map[string]struct{}{
	"unknown": {},
	"default": {},
	"global":  {},
	"auto":    {},
	"none":    {},
	"n/a":     {},
}

// ResolveRegion produces the region label written into shadow Redis keys.
// envValue is GATEWAY_REGION; yamlValue is the gateway.yaml fallback. env
// wins over yaml; both are trimmed.
//
// In ShadowModeOff a missing region is allowed (the latency shadow won't
// run, so there's no key to write). In observe / enforce a missing or
// pseudo region returns an error so the gateway fails to start rather
// than silently collapsing multi-region pods into one bucket.
func ResolveRegion(envValue, yamlValue string, mode ShadowMode) (string, error) {
	region := strings.TrimSpace(envValue)
	if region == "" {
		region = strings.TrimSpace(yamlValue)
	}

	if mode == ShadowModeOff {
		// No bucket to write into — relaxed validation is fine.
		return region, nil
	}

	if region == "" {
		return "", fmt.Errorf("GATEWAY_REGION is required when shadow mode is %s; set the env var or gateway.yaml region field", mode)
	}
	if _, isPseudo := pseudoRegions[strings.ToLower(region)]; isPseudo {
		return "", fmt.Errorf("GATEWAY_REGION %q is a forbidden sentinel; use a concrete region label (cn-hz-a, us-east-1, ...)", region)
	}
	return region, nil
}
