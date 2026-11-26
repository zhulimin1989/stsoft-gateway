package passthrough

import (
	"os"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
)

const SameWireCapabilityAdmissionEnv = "GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION"

// SameWireCapabilityAdmissionEnforced reports whether same-wire requests should
// use the legacy local capability/param/field admission gates.
func SameWireCapabilityAdmissionEnforced() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(SameWireCapabilityAdmissionEnv))) {
	case "enforce", "on", "true", "1", "enabled":
		return true
	default:
		return false
	}
}

// SameWireCapabilityAdmissionDisabled reports whether same-wire requests should
// be sent to the upstream for capability/parameter judgment.
func SameWireCapabilityAdmissionDisabled(inboundProtocol, outboundProtocol string) bool {
	return bindingspec.SameWireProtocol(inboundProtocol, outboundProtocol) &&
		!SameWireCapabilityAdmissionEnforced()
}
