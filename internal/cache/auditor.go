package cache

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"
)

// Auditable is something the GlobalAuditor can periodically reconcile
// against its Redis source of truth. Each implementation knows its own
// Redis hash key, its own drift-detection strategy, and its own
// invalidation/refresh policy. The auditor stays generic.
type Auditable interface {
	// Name is a human-readable label used in audit logs and metrics
	// (e.g. "model_catalog", "key_pool"). Stable across the process
	// lifetime — used as a metric dimension.
	Name() string

	// Audit reconciles the in-memory entries against Redis. The
	// implementation should:
	//   - be quick (single HGETALL or a small set of HGETs),
	//   - log structured drift evidence on detect,
	//   - invalidate (or refresh) stale local entries,
	//   - return an error only on infra failure; routine "nothing to
	//     do" returns nil.
	// ctx is the auditor's lifetime context — implementations may
	// derive shorter timeouts but must observe cancellation.
	Audit(ctx context.Context) error
}

// GlobalAuditor runs a single goroutine that periodically invokes Audit
// on every registered Auditable. The "single goroutine for everything"
// rule keeps the auditor blast-radius small: one stuck Audit call delays
// the next sweep across all caches, but cannot fan out into N stuck
// goroutines. The trade-off is that a slow Auditable holds up siblings
// on the same tick — keep Audit implementations short.
//
// Tick spacing is base + random[0, jitter), re-randomized every tick.
// This prevents multi-node fleets from synchronising their Redis
// HGETALL calls into a thundering herd at exact tick boundaries.
// rand/v2 is goroutine-safe so no additional locking is required.
type GlobalAuditor struct {
	base   time.Duration
	jitter time.Duration

	mu      sync.RWMutex
	members []Auditable
}

// NewGlobalAuditor returns an unstarted auditor. base is the floor of
// the inter-tick interval; jitter is the maximum additional duration
// added per tick (uniform in [0, jitter)). A jitter of 0 disables
// randomization and produces a fixed-interval ticker.
func NewGlobalAuditor(base, jitter time.Duration) *GlobalAuditor {
	return &GlobalAuditor{base: base, jitter: jitter}
}

// Register adds m to the membership. Safe to call before or after
// Start; new members participate from the next tick. There is no
// Deregister — Auditables are expected to live for the process
// lifetime alongside the caches they reconcile.
func (a *GlobalAuditor) Register(m Auditable) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.members = append(a.members, m)
}

// Start blocks on the caller's goroutine, ticking until ctx is done.
// Wire as `go auditor.Start(ctx)` from the gateway's main goroutine
// once all caches have registered.
func (a *GlobalAuditor) Start(ctx context.Context) {
	timer := time.NewTimer(a.nextInterval())
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			a.tickOnce(ctx)
			timer.Reset(a.nextInterval())
		}
	}
}

// nextInterval returns base + uniform[0, jitter). Re-evaluated each
// tick so a fleet of N gateway nodes diverges in audit timing over a
// handful of ticks rather than locking into synchronised herd waves.
func (a *GlobalAuditor) nextInterval() time.Duration {
	if a.jitter <= 0 {
		return a.base
	}
	return a.base + time.Duration(rand.Int64N(int64(a.jitter)))
}

// tickOnce snapshots the membership under a read lock, then iterates
// outside the lock so a slow Audit call can't block Register from new
// caches. Errors are logged; routine returns from individual Audits
// do not abort the sweep.
func (a *GlobalAuditor) tickOnce(ctx context.Context) {
	a.mu.RLock()
	snapshot := make([]Auditable, len(a.members))
	copy(snapshot, a.members)
	a.mu.RUnlock()

	for _, m := range snapshot {
		if err := m.Audit(ctx); err != nil {
			slog.Warn("cache audit failed",
				"name", m.Name(),
				"error", err.Error())
		}
	}
}
