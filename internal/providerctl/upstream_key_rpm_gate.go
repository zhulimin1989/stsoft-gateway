package providerctl

import "errors"

// Test-Audit-Findings #21: UpstreamKeyRPMGate's standalone struct was a
// dead unit — wire_dispatch.go registers only CombinedProviderGate, which
// runs the upstream-key RPM reservation inline via the same Lua batch.
// The struct and its constructor were removed; ErrUpstreamKeyRPMExceeded
// is kept because CombinedProviderGate's error-mapping switch still
// returns it on "upstream_key_rpm" rejections.
var ErrUpstreamKeyRPMExceeded = errors.New("upstream key RPM exceeded")
