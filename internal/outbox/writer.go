// Package outbox implements the L2 event-reliability tier: when Kafka
// (L1) is unavailable or its write times out, the affected event JSON
// payload is inserted into the gw_event_outbox PG table. A background
// worker (Worker, see worker.go in a later wave) drains pending rows
// back into Kafka; rows that exhaust the retry budget are parked as
// dead_letter and surfaced via Prometheus + alert.
//
// See docs/2026-05-14-gateway-event-reliability-and-dr-design.md §1.2.
package outbox

import (
	"context"
	"fmt"

	"github.com/tokenplatform/gateway/internal/infra"
)

// EventKind classifies the gateway event types that can land in the
// outbox. Matches the live Kafka topic taxonomy so the worker can fan
// back out to the right topic on replay.
//
// Audit Phase 7B (2026-05-24): KindError / KindProcess removed —
// ErrorEvent / ProcessEvent retired entirely. Any lingering outbox
// rows of those kinds (pre-upgrade leftovers) hit the KafkaReplayer
// default branch and get dead-lettered.
type EventKind string

const (
	KindRequest EventKind = "request"
	KindUsage   EventKind = "usage"
	KindOps     EventKind = "ops"
	KindRawBody EventKind = "raw_body"
)

// Writer is the narrow contract observe.KafkaEmitter uses to escalate a
// failed publish. Implementations must be safe for concurrent calls — the
// emitter is invoked from BufferedEmitter's drain goroutine plus the
// fast-fail sync paths.
type Writer interface {
	Insert(ctx context.Context, kind EventKind, requestID string, payload []byte) error
}

// NewPGWriter wraps the shared PG pool with an outbox-shaped Insert.
// Returns the writer pre-bound to the gw_event_outbox table so callers
// don't restate the SQL.
func NewPGWriter(client infra.PostgresClient) *PGWriter {
	return &PGWriter{client: client}
}

// PGWriter is the production Writer implementation backed by pgx.
type PGWriter struct {
	client infra.PostgresClient
}

const insertSQL = `
INSERT INTO gw_event_outbox (request_id, event_type, payload, status, next_attempt_at)
VALUES ($1, $2, $3, 'pending', now())
`

func (w *PGWriter) Insert(ctx context.Context, kind EventKind, requestID string, payload []byte) error {
	if w == nil || w.client == nil {
		return ErrWriterDisabled
	}
	if kind == "" {
		return fmt.Errorf("outbox.Insert: empty kind")
	}
	if len(payload) == 0 {
		return fmt.Errorf("outbox.Insert: empty payload")
	}
	tag, err := w.client.Exec(ctx, insertSQL, requestID, string(kind), payload)
	if err != nil {
		return fmt.Errorf("outbox insert: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("outbox insert: unexpected rows_affected=%d", tag.RowsAffected())
	}
	return nil
}

// Compile-time guard: PGWriter must implement Writer.
var _ Writer = (*PGWriter)(nil)
