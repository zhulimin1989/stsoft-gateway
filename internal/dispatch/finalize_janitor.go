package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

const defaultFinalizePendingLedgerJanitorInterval = 30 * time.Second

type FinalizePendingLedgerJanitor struct {
	interval  time.Duration
	redis     infra.RedisClient
	indexKey  string
	stop      chan struct{}
	done      chan struct{}
	started   sync.Once
	running   atomic.Bool
	stopOnce  sync.Once
	newTicker func(time.Duration) finalizeJanitorTicker
}

type finalizeJanitorTicker interface {
	Chan() <-chan time.Time
	Stop()
}

type systemFinalizeJanitorTicker struct {
	ticker *time.Ticker
}

func newSystemFinalizeJanitorTicker(interval time.Duration) finalizeJanitorTicker {
	return &systemFinalizeJanitorTicker{ticker: time.NewTicker(interval)}
}

func (t *systemFinalizeJanitorTicker) Chan() <-chan time.Time {
	return t.ticker.C
}

func (t *systemFinalizeJanitorTicker) Stop() {
	t.ticker.Stop()
}

func NewFinalizePendingLedgerJanitor(interval time.Duration) *FinalizePendingLedgerJanitor {
	if interval <= 0 {
		interval = defaultFinalizePendingLedgerJanitorInterval
	}
	return &FinalizePendingLedgerJanitor{
		interval:  interval,
		indexKey:  finalizePendingLedgerIndexKey,
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		newTicker: newSystemFinalizeJanitorTicker,
	}
}

func NewFinalizePendingLedgerJanitorWithRedis(redis infra.RedisClient, interval time.Duration) *FinalizePendingLedgerJanitor {
	j := NewFinalizePendingLedgerJanitor(interval)
	j.redis = redis
	return j
}

func (j *FinalizePendingLedgerJanitor) Start(ctx context.Context) {
	j.started.Do(func() {
		j.running.Store(true)
		go func() {
			defer close(j.done)
			defer j.running.Store(false)

			ticker := j.newTicker(j.interval)
			defer ticker.Stop()

			for {
				select {
				case <-ctx.Done():
					return
				case <-j.stop:
					return
				case <-ticker.Chan():
					select {
					case <-ctx.Done():
						return
					case <-j.stop:
						return
					default:
					}
					j.sweep(ctx)
				}
			}
		}()
	})
	slog.Info("finalize pending ledger janitor started", "interval", j.interval)
}

func (j *FinalizePendingLedgerJanitor) Stop() {
	j.stopOnce.Do(func() {
		close(j.stop)
	})
	if j.running.Load() {
		<-j.done
	}
}

func (j *FinalizePendingLedgerJanitor) Done() <-chan struct{} {
	return j.done
}

func (j *FinalizePendingLedgerJanitor) sweep(ctx context.Context) {
	if j == nil || j.redis == nil {
		return
	}
	index, err := j.redis.HGetAll(ctx, j.indexKey)
	if err != nil {
		slog.Warn("finalize pending ledger janitor failed to load index", "error", err)
		return
	}
	if len(index) == 0 {
		return
	}

	reconciled := 0
	for requestID, ledgerKey := range index {
		raw, err := j.redis.Get(ctx, ledgerKey)
		if err != nil {
			if isRedisNilLike(err) {
				_ = j.redis.HDel(ctx, j.indexKey, requestID)
			} else {
				slog.Warn("finalize pending ledger janitor read failed", "request_id", requestID, "ledger_key", ledgerKey, "error", err)
			}
			continue
		}
		if strings.TrimSpace(raw) == "" {
			_ = j.redis.HDel(ctx, j.indexKey, requestID)
			continue
		}

		var ledger finalizePendingLedger
		if err := json.Unmarshal([]byte(raw), &ledger); err != nil {
			slog.Warn("finalize pending ledger janitor unmarshal failed", "request_id", requestID, "ledger_key", ledgerKey, "error", err)
			_ = j.redis.HDel(ctx, j.indexKey, requestID)
			continue
		}
		if ledger.RequestID == "" {
			ledger.RequestID = requestID
		}

		if err := j.replay(ctx, requestID, ledgerKey, &ledger); err != nil {
			slog.Warn("finalize pending ledger janitor replay failed", "request_id", requestID, "client_request_id", ledger.ClientRequestID, "ledger_key", ledgerKey, "error", err)
			continue
		}
		reconciled++
	}

	if reconciled > 0 {
		slog.Info("finalize pending ledger janitor reconciled entries", "count", reconciled)
	}
}

// replay re-runs the cluster-safe 4-phase finalize for an orphaned
// ledger. Uses the same orchestration as redisRequestFinalizer.runSettle
// — the janitor instantiates a temporary finalizer wrapper around its
// own Redis client and delegates. Keeping a single orchestration path
// guarantees the janitor + online finalize stay in sync; refactor risk
// of two parallel implementations was the original root cause of the
// [E][1] CROSSSLOT regression sitting unfixed for months.
//
// 2026-05-24 audit [E][1] follow-up.
func (j *FinalizePendingLedgerJanitor) replay(ctx context.Context, requestID string, ledgerKey string, ledger *finalizePendingLedger) error {
	_ = ledgerKey // legacy parameter — runSettle derives the canonical hash-tagged key from RequestID
	if ledger.RequestID == "" {
		ledger.RequestID = requestID
	}
	f := &redisRequestFinalizer{redis: j.redis}
	f.runSettle(ctx, ledger, ledger.QuotaSettlement)
	// runSettle handles index Hash cleanup on success internally.
	// Existence of the index row after this call indicates a transient
	// failure — return an error so the janitor sweep counter increments
	// and the row stays for next pass.
	val, err := j.redis.HGet(ctx, j.indexKey, requestID)
	if err != nil && !isRedisNilLike(err) {
		return err
	}
	if val != "" {
		return fmt.Errorf("retryable: ledger index still present after replay")
	}
	return nil
}

func isRedisNilLike(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, infra.ErrRedisNil) || strings.Contains(strings.ToLower(err.Error()), "nil")
}

