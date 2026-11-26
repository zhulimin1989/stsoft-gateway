package providerctl

import "errors"

// ErrProviderRPMExceeded survives PR-22AV; it's raised by
// CombinedProviderGate when a published rate-limit policy at provider
// scope rejects a request.
//
// PR-22AV: ModelRPMGate / ErrModelRPMExceeded were retired together with
// the entire logical-model RPM/TPM dimension — upstream RPM/TPM is
// naturally a (account, model) concept enforced at the upstream_key and
// provider scopes; aggregating across providers for the same logical
// model had no real product semantic.
var ErrProviderRPMExceeded = errors.New("provider global RPM exceeded")
