package ingress

import (
	"log/slog"
	"sync/atomic"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// capabilityShadowMismatches counts how many requests had their new structured
// rc.Capability disagree with the legacy CallType-derived capability. Shadow
// signal only - exported for metrics/tests. Stays 0 in a correctly-wired
// gateway; a non-zero value means a decoder declared a Capability inconsistent
// with the CallType it sets, which must be fixed before dispatch starts relying
// on rc.Capability (PR3.5 / section 23.6).
var capabilityShadowMismatches atomic.Int64

// CapabilityShadowMismatchCount returns the cumulative shadow-mismatch count.
func CapabilityShadowMismatchCount() int64 { return capabilityShadowMismatches.Load() }

// legacyCapabilityFromCallType maps the legacy CallType (the pre-binding
// observability label set by each decoder) to a bindingspec coarse capability,
// so the shadow compare is apples-to-apples with rc.Capability. Returns "" when
// the CallType has no capability mapping (skip the compare).
func legacyCapabilityFromCallType(callType string) string {
	switch callType {
	case "chat", "zhipu_chat", "zhipu_coding_chat":
		return bindingspec.CapabilityChat
	case "embedding", "zhipu_embedding":
		return bindingspec.CapabilityEmbeddings
	case "rerank":
		return bindingspec.CapabilityRerank
	case "count_tokens":
		return bindingspec.CapabilityCountTokens
	default:
		return ""
	}
}

// capabilityShadowMismatch reports whether the new structured rc.Capability
// disagrees with the legacy CallType-derived capability. Pure; no side effects.
// Returns mismatch=false (and empty strings) when either side is unknown - the
// shadow only fires on a genuine disagreement between two known values.
func capabilityShadowMismatch(rc *model.RequestContext) (legacy, got string, mismatch bool) {
	if rc == nil {
		return "", "", false
	}
	legacy = legacyCapabilityFromCallType(rc.CallType)
	if legacy == "" || rc.Capability == "" {
		return "", "", false
	}
	if legacy != rc.Capability {
		return legacy, rc.Capability, true
	}
	return "", "", false
}

// recordCapabilityShadow runs the shadow compare and, on mismatch, bumps the
// counter and logs. Side-effect only - never alters rc or routing.
func recordCapabilityShadow(rc *model.RequestContext) {
	legacy, got, mismatch := capabilityShadowMismatch(rc)
	if !mismatch {
		return
	}
	capabilityShadowMismatches.Add(1)
	observe.RecordCapabilityShadowMismatch(rc.APIPath, legacy, got)
	slog.Warn("capability shadow mismatch",
		"request_id", rc.RequestID,
		"api_path", rc.APIPath,
		"call_type", rc.CallType,
		"legacy_capability", legacy,
		"new_capability", got,
	)
}
