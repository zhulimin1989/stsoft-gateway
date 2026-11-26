package outbox

import (
	"context"
	"fmt"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

const probeInsertSQL = `
INSERT INTO gw_event_outbox (request_id, event_type, payload, status, next_attempt_at)
VALUES ('billing-outlet-startup-probe', 'usage', '{"probe":true}'::jsonb, 'pending', now())
`

// ProbeWritable verifies the real INSERT permission and schema inside a
// transaction that is always rolled back, so no synthetic billing record can
// be consumed by the replay worker.
func ProbeWritable(ctx context.Context, client infra.PostgresClient) error {
	if client == nil {
		return ErrWriterDisabled
	}
	tx, err := client.Begin(ctx)
	if err != nil {
		return fmt.Errorf("outbox write probe begin: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	tag, err := tx.Exec(ctx, probeInsertSQL)
	if err != nil {
		return fmt.Errorf("outbox write probe insert: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("outbox write probe insert: unexpected rows_affected=%d", tag.RowsAffected())
	}
	if err := tx.Rollback(ctx); err != nil {
		return fmt.Errorf("outbox write probe rollback: %w", err)
	}
	return nil
}
