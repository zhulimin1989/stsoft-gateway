package providerctl

// Test-Audit-Findings #21: ProviderConcurrencyGate (and the deleted
// AccountConcurrencyGate / UpstreamKeyRPMGate) is a standalone unit that
// production never wired — wire_dispatch.go only registers
// CombinedProviderGate, which runs the actual provider-CC reservation
// inside a single Redis Eval alongside budget / RPM / TPM. Keeping the
// standalone gate around gave readers (and the audit) false confidence
// that provider-concurrency had its own coverage tier; in reality every
// production check path now flows through CombinedProviderGate, and the
// per-key fair-share (PR-22AT) lives directly in the executor.
//
// The file is intentionally left as a marker so external doc references
// to "internal/providerctl/provider_cc_gate.go" don't 404. The exported
// types and the ErrProviderConcurrencyExceeded sentinel were removed.
