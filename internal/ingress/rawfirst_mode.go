package ingress

import (
	"log/slog"
	"os"
	"strings"
)

// G6 ingress raw-first three-state switches (design/G6-ingress-raw-first.md
// §3). Per-protocol switches stay independent and share ONE parser —
// generalizing the R1 responses parser instead of copying it per protocol
// (commit D). Each switch is resolved per request (mirrors
// responsesModeHeaderStrict) so tests and live rollback flip without
// redeploy.
const (
	// rawFirstModeLegacyReject: behavior == today. Features outside the
	// decoder's mapping vocabulary → decode-time 400. DEFAULT.
	rawFirstModeLegacyReject = "legacy_reject"
	// rawFirstModeShadow: behavior == legacy (still 400), plus the
	// divergence metric counts "raw-first would have admitted this".
	rawFirstModeShadow = "shadow"
	// rawFirstModeRawFirst: no decode-time semantic 400 — the decoder
	// registers the fact and admits; the post-planner chain owns rejection.
	rawFirstModeRawFirst = "raw_first"
)

// ingressRawFirstModeFromEnv resolves a raw-first three-state switch from
// the named env var. Unset / unknown / boolean-ish values resolve to
// legacy_reject: the migration must be an explicit, spelled-out operator
// decision (mirrors the productContextEnforceEnabledFromEnv "invalid stays
// off" convention).
func ingressRawFirstModeFromEnv(envName string) string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(envName)))
	switch raw {
	case rawFirstModeRawFirst:
		return rawFirstModeRawFirst
	case rawFirstModeShadow:
		return rawFirstModeShadow
	case "", rawFirstModeLegacyReject, "legacy", "off", "0", "false", "disabled":
		return rawFirstModeLegacyReject
	default:
		slog.Warn("invalid ingress raw-first mode ignored; staying on legacy_reject",
			"env", envName,
			"value", raw)
		return rawFirstModeLegacyReject
	}
}
