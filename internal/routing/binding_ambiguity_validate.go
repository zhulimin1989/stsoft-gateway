package routing

import (
	"fmt"

	"github.com/tokenplatform/gateway/internal/configsync"
)

// ValidateProviderBindingsUnambiguous is the startup-time guard for design §14
// ("多 binding overlap 必须有唯一优先级,否则 provider validation =
// ambiguous_binding_config"). It probes every (inbound_protocol, capability,
// request_contract, logical_model?) tuple that any binding declares it accepts
// and asks the real BindingResolver to resolve it. If any tuple resolves to an
// ambiguous result, the provider is misconfigured and must not enter the
// routable set — surfacing the offending tuple so operators can fix the config
// instead of hitting an opaque request-time ambiguous_binding.
//
// Reusing Resolve guarantees the startup verdict matches runtime behavior
// byte-for-byte (same ranking, same tie predicate). The probe uses no policy
// overlay and no default binding: ambiguity is a property of the static
// candidate set, and a default binding is an explicit single fallback that can
// never itself be ambiguous.
func ValidateProviderBindingsUnambiguous(info configsync.ProviderInfo) error {
	if len(info.ProtocolBindings) == 0 {
		return nil
	}
	idx, err := BuildBindingIndex(protocolBindingsFromProvider(info.ProtocolBindings))
	if err != nil {
		// Shape/registry errors are the other validators' job; don't
		// double-report. A build failure here just means we can't probe.
		return nil
	}
	seen := make(map[string]struct{})
	for _, b := range idx.All {
		for _, a := range b.Accepts {
			models := a.Models
			if len(models) == 0 {
				models = []string{""}
			}
			for _, c := range a.Capabilities {
				for _, m := range models {
					key := a.Protocol + "|" + c + "|" + a.RequestContract + "|" + m
					if _, dup := seen[key]; dup {
						continue
					}
					seen[key] = struct{}{}
					_, rerr := idx.Resolve(BindingResolveInput{
						InboundProtocol: a.Protocol,
						Capability:      c,
						RequestContract: a.RequestContract,
						LogicalModel:    m,
					})
					if rerr != nil && rerr.Error() == "ambiguous_binding" {
						return fmt.Errorf("ambiguous_binding_config: inbound_protocol=%s capability=%s request_contract=%s logical_model=%q", a.Protocol, c, a.RequestContract, m)
					}
				}
			}
		}
	}
	return nil
}
