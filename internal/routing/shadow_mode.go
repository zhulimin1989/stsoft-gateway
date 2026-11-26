package routing

import (
	"fmt"
	"strings"
)

// ShadowMode controls whether the new ClusterShadow latency view is active and
// whether it participates in selection. Three values: off, observe, enforce.
//
// off     - new shadow components do not run; selector keeps using EWMA.
// observe - new shadow records samples and serves explain/admin snapshots,
//           but the selector still uses EWMA. Used for double-running before
//           cutover.
// enforce - selector reads ClusterShadow; EWMA tracker is kept one release
//           cycle as a rollback switch.
type ShadowMode int

const (
	ShadowModeOff ShadowMode = iota
	ShadowModeObserve
	ShadowModeEnforce
)

func (m ShadowMode) String() string {
	switch m {
	case ShadowModeOff:
		return "off"
	case ShadowModeObserve:
		return "observe"
	case ShadowModeEnforce:
		return "enforce"
	default:
		return fmt.Sprintf("shadow_mode(%d)", int(m))
	}
}

// ParseShadowMode parses GATEWAY_LATENCY_SHADOW_MODE. Empty string maps to off
// so that absence of the env var keeps the legacy EWMA path. Case-insensitive.
func ParseShadowMode(s string) (ShadowMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off":
		return ShadowModeOff, nil
	case "observe":
		return ShadowModeObserve, nil
	case "enforce":
		return ShadowModeEnforce, nil
	default:
		return ShadowModeOff, fmt.Errorf("invalid shadow mode %q: want off|observe|enforce", s)
	}
}
