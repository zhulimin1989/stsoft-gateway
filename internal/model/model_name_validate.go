package model

import "strings"

// ValidateClientModelName enforces the PR-22Z naming policy: client-supplied
// model names must be bare (e.g. "gpt-4o"), not provider-prefixed
// (e.g. "openai/gpt-4o"). The gateway selects the provider via routing —
// the model string is identity, not address.
//
// Returns *APIError (ErrModelHasProviderPrefix) when the name contains '/',
// nil otherwise. Empty names are NOT rejected here — that's a separate
// "missing required field" check at the decoder level.
func ValidateClientModelName(name string) error {
	if strings.Contains(name, "/") {
		return ErrModelHasProviderPrefix
	}
	return nil
}
