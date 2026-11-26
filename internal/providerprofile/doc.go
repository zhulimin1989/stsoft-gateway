// Package providerprofile defines transport-facing provider wiring metadata.
//
// A Profile answers:
//
//   - which semantic upstream protocol the provider speaks
//   - which adapter bundle upstream should use
//   - which auth/header defaults apply when route config does not override them
//
// It intentionally does not decide:
//
//   - whether a provider is selectable for a model (routing/catalog concern)
//   - how a request body is decoded from the client (ingress concern)
//   - how a response is formatted back to the client (response concern)
//
// For new providers, start here first. If the provider is wire-compatible with
// an existing bundle, a profile alone is usually enough.
package providerprofile
