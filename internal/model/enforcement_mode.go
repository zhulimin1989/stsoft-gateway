package model

import "strings"

// EnforcementMode is the internal typed representation of quota/budget
// overflow behavior. The wire format remains a lowercase string so JSON/Redis
// compatibility is preserved.
type EnforcementMode string

const (
	EnforcementModeUnknown EnforcementMode = ""
	EnforcementModeBlock   EnforcementMode = "block"
	EnforcementModeCap     EnforcementMode = "cap"
)

func ParseEnforcementMode(raw string) EnforcementMode {
	switch normalizeEnforcementModeSemantic(raw) {
	case "record_only", "degrade":
		return EnforcementModeCap
	case "hard_reject":
		return EnforcementModeBlock
	default:
		return EnforcementModeUnknown
	}
}

// Normalized returns the canonical internal mode. Unknown values fail closed
// to block so hot-path enforcement does not silently weaken.
func (m EnforcementMode) Normalized() EnforcementMode {
	parsed := ParseEnforcementMode(string(m))
	if parsed == EnforcementModeUnknown {
		return EnforcementModeBlock
	}
	return parsed
}

func (m EnforcementMode) IsBlock() bool {
	return normalizeEnforcementModeSemantic(string(m)) == "hard_reject"
}

func (m EnforcementMode) IsCap() bool {
	switch normalizeEnforcementModeSemantic(string(m)) {
	case "record_only", "degrade":
		return true
	default:
		return false
	}
}

func (m EnforcementMode) WireValue() string {
	switch normalizeEnforcementModeSemantic(string(m)) {
	case "record_only", "degrade":
		return normalizeEnforcementModeSemantic(string(m))
	default:
		return string(EnforcementModeBlock)
	}
}

func normalizeEnforcementModeSemantic(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(EnforcementModeCap), "record_only":
		return "record_only"
	case "degrade":
		return "degrade"
	case string(EnforcementModeBlock), "hard_reject", "":
		return "hard_reject"
	default:
		return "hard_reject"
	}
}
