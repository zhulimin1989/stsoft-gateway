package outbox

import "errors"

// ErrWriterDisabled signals the writer is a no-op (PG client nil). Used
// when Postgres is intentionally unconfigured (dev / test). Callers in
// the hot path treat this as "drop with WARN" — there is no L3 tier.
var ErrWriterDisabled = errors.New("outbox writer disabled")
