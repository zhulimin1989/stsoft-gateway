package main

import (
	"fmt"
	"log/slog"
	"sort"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// PR-22R.2: startup provider precheck chain — second pass after
// validateAndRegisterProviderProfiles (R.1). Validates the next two hops:
//
//   binding.OutboundProtocol → bundle registered in upstream.AdapterRegistry
//   chat/embed/count_tokens bindings: bundle.Request != nil && bundle.Response != nil
//   rerank bindings: bundle.Rerank != nil
//
// Providers already flagged invalid by R.1 (status != ok) are skipped:
// they have no profile registered, so looking up a bundle would either
// return "not found" (overwriting R.1's more useful reason) or panic.
// R.1's reason is always preferred — it's closer to the root cause.
//
// Strict semantics mirror R.1:
//   - strict=true:  any newly flagged provider returns an error so the
//                   caller (buildDispatcher) can panic before listener.
//   - strict=false: no error; bad providers stay flagged in validations
//                   for admindebug surface, but the gateway continues.

const (
	validationStatusBundleNotRegistered validationStatus = "bundle_not_registered"
	validationStatusBundleIncomplete    validationStatus = "bundle_incomplete"
	validationStatusProfileNotFound     validationStatus = "profile_not_found"
)

// precheckProviderBundles walks every provider currently flagged ok by R.1
// and validates the bundle hop. PR-22AN.12: now walks EVERY declared
// api_type on the provider (not just the registered profile's first
// api_type) so multi-binding providers fail closed when one of their
// bindings has no adapter. Returns the same map with newly-flagged
// providers updated; providers already !=ok are not touched.
func precheckProviderBundles(
	validations map[string]ProviderValidation,
	profiles *providerprofile.Registry,
	providers map[string]configsync.ProviderInfo,
	adapters *upstream.AdapterRegistry,
	strict bool,
) (map[string]ProviderValidation, error) {
	if validations == nil {
		return nil, fmt.Errorf("provider precheck: nil validations map")
	}
	if profiles == nil {
		return validations, fmt.Errorf("provider precheck: nil profile registry")
	}
	if adapters == nil {
		return validations, fmt.Errorf("provider precheck: nil adapter registry")
	}
	if providers == nil {
		return validations, fmt.Errorf("provider precheck: nil providers map")
	}

	var newlyInvalid []string

	for providerID, v := range validations {
		if v.Status != validationStatusOK {
			// Already flagged by R.1 (or a prior precheck pass) — preserve
			// the original reason; don't overwrite with a downstream
			// observation that's a consequence of the upstream failure.
			continue
		}
		info := providers[providerID]
		failed := false
		for _, binding := range info.ProtocolBindings {
			bundleKey, ok := precheckAdapterBundleKey(binding)
			if !ok {
				validations[providerID] = ProviderValidation{
					Status: validationStatusBundleNotRegistered,
					Message: fmt.Sprintf("provider %s binding %q outbound_protocol %q has no adapter bundle mapping",
						providerID, binding.Name, binding.OutboundProtocol),
				}
				newlyInvalid = append(newlyInvalid, providerID)
				slog.Warn("provider precheck: outbound protocol has no adapter bundle",
					"provider_id", providerID, "binding", binding.Name,
					"outbound_protocol", binding.OutboundProtocol, "strict", strict)
				failed = true
				break
			}
			bundle, ok := adapters.GetProtocolBundle(bundleKey)
			if !ok {
				validations[providerID] = ProviderValidation{
					Status: validationStatusBundleNotRegistered,
					Message: fmt.Sprintf("provider %s binding %q outbound_protocol %q resolves to bundle %q which has no adapter registered",
						providerID, binding.Name, binding.OutboundProtocol, bundleKey),
				}
				newlyInvalid = append(newlyInvalid, providerID)
				slog.Warn("provider precheck: bundle not registered",
					"provider_id", providerID, "binding", binding.Name,
					"outbound_protocol", binding.OutboundProtocol,
					"bundle_key", bundleKey, "strict", strict)
				failed = true
				break
			}
			needRequestResponse := bindingNeedsRequestResponse(binding)
			needRerank := bindingNeedsRerank(binding)
			if (needRequestResponse && (bundle.Request == nil || bundle.Response == nil)) || (needRerank && bundle.Rerank == nil) {
				validations[providerID] = ProviderValidation{
					Status: validationStatusBundleIncomplete,
					Message: fmt.Sprintf("provider %s binding %q bundle %q is incomplete (Request=%v Response=%v Rerank=%v); at least one required adapter is unwired",
						providerID, binding.Name, bundleKey, bundle.Request != nil, bundle.Response != nil, bundle.Rerank != nil),
				}
				newlyInvalid = append(newlyInvalid, providerID)
				slog.Warn("provider precheck: bundle incomplete",
					"provider_id", providerID, "binding", binding.Name,
					"outbound_protocol", binding.OutboundProtocol,
					"bundle_key", bundleKey,
					"request_set", bundle.Request != nil, "response_set", bundle.Response != nil,
					"rerank_set", bundle.Rerank != nil,
					"strict", strict)
				failed = true
				break
			}
		}
		if failed {
			continue
		}
		// All declared bindings resolve to a complete bundle —
		// leave validations[providerID] as-is (ok).
	}

	slog.Info("provider bundle precheck done",
		"newly_rejected", len(newlyInvalid),
		"total_providers", len(validations),
		"strict", strict)

	if len(newlyInvalid) > 0 {
		sort.Strings(newlyInvalid)
		slog.Warn("provider precheck: bundle-stage issues found",
			"provider_ids", newlyInvalid, "strict", strict,
			"note", "strict startup fails closed; non-strict reload flags providers in validations map")
		if strict {
			return validations, fmt.Errorf("provider precheck: rejected providers in strict mode: %v", newlyInvalid)
		}
	}
	return validations, nil
}

// precheckAdapterBundleKey mirrors the planner's bundle stamping rule
// (G4 D1, routing.adapterBundleForBinding): compat_api_type resolves the
// bundle via providerprofile.ResolveAPITypeSpec, falling back to the
// outbound-protocol → bundle table. Precheck must validate the bundle the
// runtime will actually select — after the P2 republish the GLM coding line
// is outbound=openai + compat=glm_coding and the load-bearing bundle is
// "glm", not "openai". For every live shape the two rules agree (equivalence
// table in provider_precheck_bundle_test.go), so this changes no startup
// verdict today.
func precheckAdapterBundleKey(binding configsync.ProtocolBinding) (string, bool) {
	if binding.CompatAPIType != "" {
		if spec, ok := providerprofile.ResolveAPITypeSpec(binding.CompatAPIType); ok && spec.BundleKey != "" {
			return spec.BundleKey, true
		}
	}
	return bindingspec.AdapterBundleKey(binding.OutboundProtocol)
}

func bindingNeedsRequestResponse(binding configsync.ProtocolBinding) bool {
	for _, accept := range binding.Accepts {
		for _, capName := range accept.Capabilities {
			switch capName {
			case bindingspec.CapabilityChat, bindingspec.CapabilityEmbeddings, bindingspec.CapabilityCountTokens:
				return true
			}
		}
	}
	return false
}

func bindingNeedsRerank(binding configsync.ProtocolBinding) bool {
	for _, accept := range binding.Accepts {
		for _, capName := range accept.Capabilities {
			if capName == bindingspec.CapabilityRerank {
				return true
			}
		}
	}
	return false
}
