package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tokenplatform/gateway/internal/infra"
)

// Replayer hands a previously-failed event back to Kafka. The worker
// loop calls this for each claimed row; ok=true means the payload made
// it onto the broker and the row may be marked delivered. The error
// (when ok=false) is persisted in last_error for triage.
//
// Implementations live in internal/observe (KafkaReplayer wraps the
// per-topic kafka.Writer set the KafkaEmitter already owns).
type Replayer interface {
	Replay(ctx context.Context, kind EventKind, partitionKey string, payload []byte) error
}

// PausePredicate is the optional kill-switch hook. When non-nil and it
// returns true the worker's next sweep is skipped (existing leases in
// flight are not cancelled). Maps to the `outbox/pause` admin switch.
type PausePredicate func() bool

// WorkerConfig captures all worker tuneables. Zero values are filled
// in with safe production defaults at NewWorker time so callers can
// supply just what they want to override.
type WorkerConfig struct {
	// Interval between sweeps. Default 5s. Worker uses a ticker so the
	// effective rate is (interval ± sweep duration).
	Interval time.Duration
	// BatchSize caps how many rows one sweep claims. Default 32 —
	// enough to drain a small backlog quickly without monopolising the
	// PG connection or holding the lease window for too many rows.
	BatchSize int
	// MaxAttempts overrides DefaultMaxAttempts. Useful in tests; in
	// production the design-doc default (12) should stand.
	MaxAttempts int
	// LeaseSeconds is how long a claimed row is hidden from other
	// workers while the current one attempts replay. Must exceed the
	// Kafka WriteMessages timeout (KafkaConfig.WriteTimeout, default
	// 200ms) plus PG round-trip. Default 60s — generous for slow
	// brokers, short enough that worker crashes don't park rows long.
	LeaseSeconds int
	// MetricsInterval governs the gw_outbox_pending_total /
	// _oldest_pending_age_seconds refresh cadence. Default 15s.
	// Refreshing on every sweep would be wasteful; refreshing
	// independently keeps the gauges live even during a quiet period.
	MetricsInterval time.Duration
	// Backoff is the per-attempt delay function. Zero ⇒ DefaultBackoff.
	Backoff func(attemptsMade int) time.Duration
	// Paused is consulted before each sweep. nil ⇒ never paused.
	Paused PausePredicate
}

const (
	defaultWorkerInterval        = 5 * time.Second
	defaultWorkerBatchSize       = 32
	defaultWorkerLeaseSeconds    = 60
	defaultWorkerMetricsInterval = 15 * time.Second
)

func (c *WorkerConfig) applyDefaults() {
	if c.Interval <= 0 {
		c.Interval = defaultWorkerInterval
	}
	if c.BatchSize <= 0 {
		c.BatchSize = defaultWorkerBatchSize
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = DefaultMaxAttempts
	}
	if c.LeaseSeconds <= 0 {
		c.LeaseSeconds = defaultWorkerLeaseSeconds
	}
	if c.MetricsInterval <= 0 {
		c.MetricsInterval = defaultWorkerMetricsInterval
	}
	if c.Backoff == nil {
		c.Backoff = DefaultBackoff
	}
}

// Worker drains pending gw_event_outbox rows back into Kafka with
// exponential backoff. One worker per pod is fine — PostgreSQL's
// `FOR UPDATE SKIP LOCKED` lets multiple pods cooperatively drain
// without coordination.
type Worker struct {
	client   infra.PostgresClient
	replayer Replayer
	cfg      WorkerConfig

	stop     chan struct{}
	done     chan struct{}
	started  sync.Once
	running  atomic.Bool
	stopOnce sync.Once

	newTicker func(time.Duration) workerTicker
}

type workerTicker interface {
	Chan() <-chan time.Time
	Stop()
}

type systemWorkerTicker struct{ t *time.Ticker }

func (s *systemWorkerTicker) Chan() <-chan time.Time { return s.t.C }
func (s *systemWorkerTicker) Stop()                  { s.t.Stop() }

func newSystemWorkerTicker(d time.Duration) workerTicker {
	return &systemWorkerTicker{t: time.NewTicker(d)}
}

// NewWorker assembles a worker bound to the supplied PG client and
// Kafka replayer. Returns nil when either dependency is nil — the
// caller should treat that as "outbox tier disabled" and log loudly.
func NewWorker(client infra.PostgresClient, replayer Replayer, cfg WorkerConfig) *Worker {
	if client == nil || replayer == nil {
		return nil
	}
	cfg.applyDefaults()
	return &Worker{
		client:    client,
		replayer:  replayer,
		cfg:       cfg,
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		newTicker: newSystemWorkerTicker,
	}
}

// Start launches the worker's sweep loop. Idempotent; safe to call
// multiple times — only the first invocation spawns the goroutine.
func (w *Worker) Start(ctx context.Context) {
	w.started.Do(func() {
		w.running.Store(true)
		go func() {
			defer close(w.done)
			defer w.running.Store(false)

			sweep := w.newTicker(w.cfg.Interval)
			defer sweep.Stop()
			metricsTicker := w.newTicker(w.cfg.MetricsInterval)
			defer metricsTicker.Stop()

			// One immediate metrics refresh so the first scrape after
			// startup is meaningful even before the first tick fires.
			w.refreshMetrics(ctx)

			for {
				select {
				case <-ctx.Done():
					return
				case <-w.stop:
					return
				case <-sweep.Chan():
					if w.cfg.Paused != nil && w.cfg.Paused() {
						continue
					}
					w.sweep(ctx)
				case <-metricsTicker.Chan():
					w.refreshMetrics(ctx)
				}
			}
		}()
	})
	slog.Info("outbox worker started",
		"interval", w.cfg.Interval,
		"batch_size", w.cfg.BatchSize,
		"max_attempts", w.cfg.MaxAttempts,
		"lease_seconds", w.cfg.LeaseSeconds,
	)
}

// Stop signals the worker to exit and waits for the goroutine to
// finish. Safe to call multiple times.
func (w *Worker) Stop() {
	w.stopOnce.Do(func() { close(w.stop) })
	if w.running.Load() {
		<-w.done
	}
}

// Done returns a channel closed after the worker goroutine exits.
func (w *Worker) Done() <-chan struct{} { return w.done }

type claimedRow struct {
	id            int64
	requestID     string
	eventType     EventKind
	payload       []byte
	attemptCount  int
	lastErrorPrev string
}

// claim runs the SELECT FOR UPDATE SKIP LOCKED + UPDATE in one
// statement: rows whose next_attempt_at is in the past get their
// attempt_count bumped and next_attempt_at pushed `lease_seconds` into
// the future. Other workers will not see them again until the lease
// expires (= crash safety: worker dies mid-flight, next worker picks
// up after the lease window).
//
// We use a CTE on UPDATE rather than two statements so the claim is
// atomic — there's no window where a row is "selected but not yet
// updated" that a peer could grab.
// $1 (LeaseSeconds) stays int — use make_interval so pgx doesn't try to
// encode it as TEXT for the (text || ' seconds')::interval path (which
// failed under binary protocol with "cannot find encode plan").
const claimSQL = `
UPDATE gw_event_outbox o
SET attempt_count   = o.attempt_count + 1,
    next_attempt_at = now() + make_interval(secs => $1)
FROM (
    SELECT id
    FROM gw_event_outbox
    WHERE status = 'pending'
      AND next_attempt_at <= now()
    ORDER BY next_attempt_at
    FOR UPDATE SKIP LOCKED
    LIMIT $2
) AS due
WHERE o.id = due.id
RETURNING o.id, o.request_id, o.event_type, o.payload, o.attempt_count, COALESCE(o.last_error, '')
`

func (w *Worker) sweep(ctx context.Context) {
	rows, err := w.claimBatch(ctx)
	if err != nil {
		slog.Warn("outbox worker claim failed", "error", err)
		return
	}
	if len(rows) == 0 {
		return
	}

	for _, row := range rows {
		w.attempt(ctx, row)
	}
}

func (w *Worker) claimBatch(ctx context.Context) ([]claimedRow, error) {
	rs, err := w.client.Query(ctx, claimSQL, w.cfg.LeaseSeconds, w.cfg.BatchSize)
	if err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}
	defer rs.Close()

	var out []claimedRow
	for rs.Next() {
		var (
			r       claimedRow
			kindStr string
		)
		if err := rs.Scan(&r.id, &r.requestID, &kindStr, &r.payload, &r.attemptCount, &r.lastErrorPrev); err != nil {
			return nil, fmt.Errorf("scan claimed row: %w", err)
		}
		r.eventType = EventKind(kindStr)
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		return nil, fmt.Errorf("iter claimed rows: %w", err)
	}
	return out, nil
}

func (w *Worker) attempt(ctx context.Context, row claimedRow) {
	err := w.replayer.Replay(ctx, row.eventType, row.requestID, row.payload)
	if err == nil {
		if err := w.markDelivered(ctx, row.id); err != nil {
			slog.Warn("outbox worker mark delivered failed", "id", row.id, "error", err)
			return
		}
		RecordReplayed(row.eventType, "ok")
		return
	}

	RecordReplayed(row.eventType, "fail")

	if row.attemptCount >= w.cfg.MaxAttempts {
		if updErr := w.markDeadLetter(ctx, row.id, err.Error()); updErr != nil {
			slog.Warn("outbox worker mark dead_letter failed", "id", row.id, "error", updErr)
			return
		}
		RecordDeadLetter(row.eventType)
		slog.Error("outbox row promoted to dead_letter; PAGE",
			"id", row.id, "request_id", row.requestID, "kind", row.eventType,
			"attempts", row.attemptCount, "last_error", err)
		return
	}

	wait := w.cfg.Backoff(row.attemptCount)
	if wait <= 0 {
		wait = w.cfg.Interval // last resort
	}
	if updErr := w.reschedule(ctx, row.id, err.Error(), wait); updErr != nil {
		slog.Warn("outbox worker reschedule failed", "id", row.id, "error", updErr)
	}
}

const markDeliveredSQL = `
UPDATE gw_event_outbox
SET status = 'delivered',
    delivered_at = now(),
    last_error = NULL
WHERE id = $1
`

const markDeadLetterSQL = `
UPDATE gw_event_outbox
SET status = 'dead_letter',
    last_error = $1
WHERE id = $2
`

const rescheduleSQL = `
UPDATE gw_event_outbox
SET next_attempt_at = now() + make_interval(secs => $1::double precision),
    last_error = $2
WHERE id = $3
`

func (w *Worker) markDelivered(ctx context.Context, id int64) error {
	_, err := w.client.Exec(ctx, markDeliveredSQL, id)
	return err
}

func (w *Worker) markDeadLetter(ctx context.Context, id int64, lastErr string) error {
	_, err := w.client.Exec(ctx, markDeadLetterSQL, lastErr, id)
	return err
}

func (w *Worker) reschedule(ctx context.Context, id int64, lastErr string, wait time.Duration) error {
	seconds := int(wait.Seconds())
	if seconds < 1 {
		seconds = 1
	}
	_, err := w.client.Exec(ctx, rescheduleSQL, seconds, lastErr, id)
	return err
}

// COUNT(CASE WHEN ... THEN 1 END) instead of the PG 9.4+ FILTER clause —
// the latter trips "syntax error at or near FILTER" on Aurora Serverless
// v1 / older RDS variants.
//
// COUNT (rather than SUM) chosen because SUM over an empty table returns
// NULL, which scans badly into *int64; COUNT returns 0 in the same case.
// MIN over an empty subset returns NULL too — wrapped in COALESCE so the
// EXTRACT path doesn't propagate NULL.
const pendingStatsSQL = `
SELECT
    COUNT(CASE WHEN status = 'pending'     THEN 1 END)::bigint AS pending,
    COUNT(CASE WHEN status = 'dead_letter' THEN 1 END)::bigint AS dead_letter,
    COALESCE(
        EXTRACT(EPOCH FROM (now() - MIN(CASE WHEN status = 'pending' THEN next_attempt_at END))),
        0
    )::float8 AS oldest_age_sec
FROM gw_event_outbox
`

func (w *Worker) refreshMetrics(ctx context.Context) {
	row := w.client.QueryRow(ctx, pendingStatsSQL)
	var pending, deadLetter int64
	var oldestAgeSec float64
	if err := row.Scan(&pending, &deadLetter, &oldestAgeSec); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("outbox worker metrics refresh failed", "error", err)
		}
		return
	}
	SetPending(pending)
	SetDeadLetterGauge(deadLetter)
	SetOldestPendingAge(oldestAgeSec)
}
