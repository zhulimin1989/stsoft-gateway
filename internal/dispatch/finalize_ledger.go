package dispatch

import "github.com/tokenplatform/gateway/internal/model"

const (
	finalizePendingLedgerIndexKey = "gw2:req:finalize:index"
	requestFinalizeTTLSeconds     = 2678400
	// finalizeCountTTLSeconds matches engine.ccCountTTLSeconds (7d). The
	// finalize package can't import engine without an import cycle, so
	// the value is duplicated here. Kept in sync via grep-friendly name.
	finalizeCountTTLSeconds = 604800
)

type finalizePendingLedger struct {
	RequestID       string `json:"request_id"`
	ClientRequestID string `json:"client_request_id,omitempty"`
	// KeyID is rc.KeyID at the time the ledger was deferred — the safe
	// internal ID of the user API key (never the raw key string). Plumbed
	// through so async settle / janitor paths can log per-key triage
	// without needing the source rc. Pre-existing ledgers without this
	// field deserialize with KeyID="" (slog omits empty strings).
	KeyID           string `json:"key_id,omitempty"`
	QuotaAction     string `json:"quota_action,omitempty"`
	QuotaSettlement string `json:"quota_settlement,omitempty"`
	TotalTokens     int    `json:"total_tokens,omitempty"`
	// ChargeTokens is the amount actually credited to settled counters when
	// QuotaAction=settle. It diverges from TotalTokens for
	// "partial_settled_input" (stream interrupted mid-way with only the input
	// side trustworthy): TotalTokens keeps the full observed+estimated
	// evidence, ChargeTokens carries the input-only charge. Zero on legacy
	// ledgers — settle falls back to TotalTokens.
	ChargeTokens       int                       `json:"charge_tokens,omitempty"`
	FinalizeTTLSeconds int                       `json:"finalize_ttl_seconds,omitempty"`
	ConcurrencyLeases  []model.ConcurrencyLease  `json:"concurrency_leases,omitempty"`
	BudgetWinner       int                       `json:"budget_winner,omitempty"`
	BudgetReservations []model.BudgetReservation `json:"budget_reservations,omitempty"`
}
