package model

// PR-22S.1/.2: NormalizedError + Scope live in model so UpstreamResult can
// embed a pointer to NormalizedError without creating an import cycle
// (response → model is fine; model → response is not). The bundle-specific
// decoders that PRODUCE a NormalizedError stay in internal/response (see
// response.Normalize) — only the data shape lives here.

// Scope categorises which CB layer / fallback strategy applies. Distinct
// from ErrorClass — class names the *category* of failure, scope names
// *whose* failure (the offending key vs the whole provider). No account
// scope: the gateway has retired the provider_account concept (see #18
// in-flight cleanup) — anything that would have been "account-level"
// (org-rate-limited, account_deactivated, billing) collapses to provider.
type Scope string

const (
	ScopeKey      Scope = "key"
	ScopeProvider Scope = "provider"
	ScopeModel    Scope = "model"
	ScopeRequest  Scope = "request"
	ScopeNone     Scope = ""
)

// NormalizedError is the bundle-agnostic decoded view of an upstream error,
// produced by response.Normalize() and consumed by ClassifyError + the
// dispatch matrix.
type NormalizedError struct {
	Class        ErrorClass
	Scope        Scope
	Retryable    bool
	ProviderCode string // raw upstream code field (e.g. "invalid_api_key" / "RESOURCE_EXHAUSTED")
	ProviderType string // raw upstream type field (e.g. "rate_limit_error")
	Message      string
	RetryAfterMs int64 // 0 = no Retry-After header / 0-valued
}
