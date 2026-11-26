package main

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/routing"
)

// Provider schema validation rejects missing/invalid protocol_bindings before
// the dispatcher starts. Invalid providers do NOT enter the runtime path; a
// structured ValidationResult is returned per provider so the caller can
// surface the state to admindebug / readiness probes.
//
// Production path uses strict=true: any invalid provider causes
// validateAndRegisterProviderProfiles to return an error, which buildDispatcher
// propagates as a startup panic — fail-close before listener comes up. Dev path
// uses strict=false: invalid providers are flagged in the result map but the
// function returns nil error so local rigs can still run.

// validationStatus is the per-provider outcome of protocol binding validation.
// Values appear in observability fields (RequestEvent.provider_validation,
// admindebug /state/providers entries) so operators can grep for the cause.
type validationStatus string

const (
	validationStatusOK                      validationStatus = "ok"
	validationStatusMissingProtocolBindings validationStatus = "missing_protocol_bindings"
	validationStatusInvalidProtocolBindings validationStatus = "invalid_protocol_bindings"
)

// ProviderValidation captures the outcome of one provider's pre-registration
// check. Message is empty when Status == ok; otherwise it carries human-
// readable detail with the offending raw value so operators don't have to
// cross-reference logs.
type ProviderValidation struct {
	Status  validationStatus
	Message string
}

// validateAndRegisterProviderProfiles validates the protocol_bindings-only
// provider contract. The legacy providerprofile registry is reset and no
// longer populated from api_types; request-time routing uses
// ProviderInfo.ProtocolBindings directly.
func validateAndRegisterProviderProfiles(
	profiles *providerprofile.Registry,
	providers map[string]configsync.ProviderInfo,
	strict bool,
) (map[string]ProviderValidation, error) {
	if profiles == nil {
		return nil, errors.New("provider validate: nil profile registry")
	}
	profiles.Reset()

	result := make(map[string]ProviderValidation, len(providers))
	// strict=true is startup fail-close. Reload paths call this with
	// strict=false so a bad control-plane push rejects only the offending
	// provider while healthy providers keep serving.
	var skippedIDs []string

	for uuid, p := range providers {
		if len(p.ProtocolBindings) == 0 {
			result[uuid] = ProviderValidation{
				Status:  validationStatusMissingProtocolBindings,
				Message: fmt.Sprintf("provider %s missing protocol_bindings (code=%s)", uuid, p.Code),
			}
			skippedIDs = append(skippedIDs, uuid)
			slog.Warn("provider skipped: missing protocol_bindings",
				"provider_id", uuid, "code", p.Code, "strict", strict)
			continue
		}
		if err := configsync.ValidateProviderProtocolBindingsRegistry(p); err != nil {
			result[uuid] = ProviderValidation{
				Status:  validationStatusInvalidProtocolBindings,
				Message: fmt.Sprintf("provider %s invalid protocol_bindings: %v", uuid, err),
			}
			skippedIDs = append(skippedIDs, uuid)
			slog.Warn("provider skipped: invalid protocol_bindings",
				"provider_id", uuid, "error", err, "strict", strict)
			continue
		}
		// design §14: a provider whose bindings overlap without a unique
		// winner must not enter the routable set. Reuse the real resolver so
		// the startup verdict matches request-time ranking exactly; an
		// ambiguous provider is warn-skipped like any other misconfig instead
		// of failing the specific request at runtime with ambiguous_binding.
		if err := routing.ValidateProviderBindingsUnambiguous(p); err != nil {
			result[uuid] = ProviderValidation{
				Status:  validationStatusInvalidProtocolBindings,
				Message: fmt.Sprintf("provider %s ambiguous protocol_bindings: %v", uuid, err),
			}
			skippedIDs = append(skippedIDs, uuid)
			slog.Warn("provider skipped: ambiguous protocol_bindings",
				"provider_id", uuid, "error", err, "strict", strict)
			continue
		}
		result[uuid] = ProviderValidation{Status: validationStatusOK}
	}

	totalRejected := len(skippedIDs)
	slog.Info("provider profiles registered",
		"ok", len(result)-totalRejected,
		"skipped", len(skippedIDs),
		"providers_total", len(providers),
		"strict", strict)

	if strict && totalRejected > 0 {
		sort.Strings(skippedIDs)
		return result, fmt.Errorf("provider validate: rejected providers in strict mode: %v", skippedIDs)
	}
	return result, nil
}
