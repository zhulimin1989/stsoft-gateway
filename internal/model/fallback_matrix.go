package model

// FallbackDimension labels the kind of next-hop transition between two
// AttemptPlans. The recovery matrix (FallbackMatrix) declares, per
// ErrorClass, which dimensions are permitted as a recovery move.
//
// PR-22T.1: replaces the implicit "ShouldFallback bool" branch in dispatch
// with an explicit ErrorClass × Dimension lookup. Until this PR, dispatch
// would happily switch keys on a 429-RateLimitProvider (which is the same
// throttle on a different door); the matrix makes "switch key isn't
// allowed when the whole provider is throttled" a data-driven fact.
//
// Design ref: docs/2026-05-15-fallback-strategy-matrix-design.md §4.1
type FallbackDimension string

const (
	// DimNone marks "no transition" — used for the very first attempt
	// where there is no previous plan to compare against. MatrixPermits
	// always returns true for DimNone regardless of ErrorClass.
	DimNone FallbackDimension = ""

	// DimRetrySameKey: prev == next on every routing-relevant field.
	// Only permitted for genuinely transient classes (TransientServer /
	// TransientNetwork) — retrying the same key on a 429 just gets the
	// same 429.
	DimRetrySameKey FallbackDimension = "retry_same_key"

	// DimChangeKey: same Provider, different KeyID. Productive when the
	// failure is key-scoped (RateLimitKey, AuthInvalidKey). Note: the
	// "account" dimension was retired alongside PoolKey.AccountID
	// (2026-05-25) — AccountID had been an empty string for every key
	// since the account-level CB layers were removed, so ChangeAccount
	// could never fire.
	DimChangeKey FallbackDimension = "change_key"

	// DimChangeProvider: different ProviderID, same LogicalModel.
	// Productive when the failure is provider-scoped (RateLimitProvider,
	// ModelUnavailable on this provider).
	DimChangeProvider FallbackDimension = "change_provider"

	// DimChangeModel: different LogicalModel. The "degrade" axis from
	// T.2 — productive when the request can't succeed on the original
	// model regardless of provider (ContextExceeded, hard policy block).
	DimChangeModel FallbackDimension = "change_model"
)

// RecoveryCell is a row in the recovery matrix: a set of FallbackDimension
// flags. A dimension is "allowed" iff its flag is true.
type RecoveryCell struct {
	RetrySameKey   bool
	ChangeKey      bool
	ChangeProvider bool
	ChangeModel    bool
}

// Allows reports whether the given dimension is permitted by this cell.
// DimNone is always allowed (it represents the first attempt, before any
// transition has happened).
func (c RecoveryCell) Allows(d FallbackDimension) bool {
	switch d {
	case DimNone:
		return true
	case DimRetrySameKey:
		return c.RetrySameKey
	case DimChangeKey:
		return c.ChangeKey
	case DimChangeProvider:
		return c.ChangeProvider
	case DimChangeModel:
		return c.ChangeModel
	default:
		return false
	}
}

// fallbackMatrix is the canonical (ErrorClass) -> RecoveryCell table.
// Per design doc §4.1. Keep in sync with error_class.go constants — the
// matrix-exhaustiveness test will fail if a new ErrorClass is added but
// not given a row here.
var fallbackMatrix = map[ErrorClass]RecoveryCell{
	// Success / terminal — no fallback is meaningful.
	ErrClassNone:            {},
	ErrClassTerminalClient:  {},
	ErrClassTerminalContent: {},
	ErrClassTerminalBudget:  {},
	ErrClassStreamMidAbort:  {},

	// Transient — everything allowed; dispatch may retry same key once
	// before escalating (the "≤1 same-key" bound is enforced by
	// RetryBudget, not the matrix).
	ErrClassTransientServer: {
		RetrySameKey: true, ChangeKey: true,
		ChangeProvider: true, ChangeModel: true,
	},
	ErrClassTransientNetwork: {
		RetrySameKey: true, ChangeKey: true,
		ChangeProvider: true, ChangeModel: true,
	},

	// Rate limits — progressive exclusion. Same-key retry is never
	// productive (the throttle is on the inbound side).
	ErrClassRateLimitKey: {
		ChangeKey: true,
		ChangeProvider: true, ChangeModel: true,
	},
	ErrClassRateLimitProvider: {
		ChangeProvider: true, ChangeModel: true,
	},

	// Auth failures.
	ErrClassAuthInvalidKey: {
		ChangeKey: true,
		ChangeProvider: true, ChangeModel: true,
	},

	// ContextExceeded — same model elsewhere still over context; must
	// change model (or, with operator opt-in, change provider for the
	// same model when the other provider exposes a larger window — but
	// the matrix expresses the strict default here; operator overrides
	// belong in route policy, not the matrix).
	ErrClassContextExceeded: {
		ChangeModel: true,
	},

	// ModelUnavailable — different provider for the same logical model,
	// or fall back to another model.
	ErrClassModelUnavailable: {
		ChangeProvider: true, ChangeModel: true,
	},
}

// LookupRecovery returns the matrix row for the given class. The second
// return is false iff the class is not present in the matrix — a
// programmer error: every ErrorClass constant must have a row. Callers
// should treat ok=false as "deny everything" to fail safe.
func LookupRecovery(c ErrorClass) (RecoveryCell, bool) {
	cell, ok := fallbackMatrix[c]
	return cell, ok
}

// ClassifyTransition computes which FallbackDimension a transition from
// prev to next represents. Returns DimNone when prev is nil (first
// attempt). The classification cascade goes from "highest" (model
// changed) to "lowest" (everything identical) so that, e.g., a hop that
// changes both provider AND model is reported as DimChangeModel.
func ClassifyTransition(prev *AttemptPlan, next AttemptPlan) FallbackDimension {
	if prev == nil {
		return DimNone
	}
	if prev.LogicalModel != next.LogicalModel {
		return DimChangeModel
	}
	if prev.ProviderID != next.ProviderID {
		return DimChangeProvider
	}
	if prev.KeyID != next.KeyID {
		return DimChangeKey
	}
	return DimRetrySameKey
}

// MatrixPermits is the top-level guard for dispatch: given the error
// class of the just-failed attempt, the transition we're about to make,
// and the request-scoped RoutePolicy, returns whether the matrix (plus
// compliance overrides) allow this hop.
//
// Compliance kill-switch: RoutePolicy.AllowFallback==false denies every
// transition except DimNone (which is the first attempt, where no
// fallback decision is being made).
func MatrixPermits(c ErrorClass, d FallbackDimension, rp *RoutePolicy) bool {
	if d == DimNone {
		return true
	}
	if rp != nil && rp.AllowFallback != nil && !*rp.AllowFallback {
		return false
	}
	cell, ok := LookupRecovery(c)
	if !ok {
		return false // fail safe — unknown class denies fallback
	}
	return cell.Allows(d)
}
