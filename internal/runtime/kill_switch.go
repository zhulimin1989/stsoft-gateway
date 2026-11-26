// Package runtime ... (existing package header in other files)
package runtime

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// KillSwitch represents a single boolean control toggle. Reads are
// lock-free (atomic.Bool); writes go through the registry which fires
// the SIEM audit log + Prometheus metric + Redis persistence.
type KillSwitch struct {
	// Name is the URL-shaped identifier (slash-separated).
	Name string
	// Description is operator-facing help text.
	Description string

	state atomic.Bool
}

// IsEnabled returns true if the switch is currently flipped on.
// Lock-free; safe for hot-path reads.
func (k *KillSwitch) IsEnabled() bool {
	if k == nil {
		return false
	}
	return k.state.Load()
}

// killSwitchStateGauge mirrors every kill switch as a Prom gauge
// (1=enabled / 0=disabled) so dashboards can show "what's currently
// flipped" at a glance without scraping the admin endpoint.
var killSwitchStateGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "gw_kill_switch_state",
	Help: "State of each admin kill switch (1=enabled, 0=disabled). Per-switch label `name` carries the switch identifier.",
}, []string{"name"})

// KillSwitchRegistry is the central registry of all known kill switches.
// The 12 named switches are pre-registered at construction; the registry
// owns persistence to Redis (best-effort) and audit emission to the
// configured EventEmitter (as OpsEvent — see RegisterEmitter).
//
// Lifecycle:
//
//  1. NewKillSwitchRegistry() at process start (in main / wire layer).
//  2. RegisterEmitter(em) once the event emitter is wired.
//  3. SyncFromRedis(ctx) at startup to inherit any switches flipped by
//     previous pods / before this restart.
//
// Spec:
//
//	docs/2026-05-14-gateway-event-reliability-and-dr-design.md §7
type KillSwitchRegistry struct {
	redis   infra.RedisClient // may be nil — registry still works in-memory only
	emitter observe.EventEmitter

	mu       sync.RWMutex
	switches map[string]*KillSwitch

	// State persistence key in Redis. Hash field = switch name,
	// value = "1" / "0".
	redisHashKey string
}

// NewKillSwitchRegistry registers the small set of "infrastructure
// switches the operator simply cannot prevent" — Kafka/Redis hard
// outages where the gate has to be flipped manually because no
// prevention layer (CB, retry, autoscale) can recover. T61 (2026-05-15)
// trimmed the registry from 12 to 3 switches; the dropped 6 are all
// "anti-prevention" gates (limits/disable, abuse/disable, etc.) whose
// existence contradicted the "prevention > emergency bypass" principle,
// or operator tools that belong in admin APIs (outbox/replay), or
// dashboard signals (operation_mode/force_disaster).
//
// The retained 3:
//
//	kafka/bypass       — Kafka cluster outage; events fall to L2 outbox
//	outbox/pause       — MySQL under pressure; pause background drain
//	redis/fail_open    — Redis severely degraded; bypass all Redis checks
//
// Caller MUST also call SyncFromRedis after the Redis client is reachable.
func NewKillSwitchRegistry(redis infra.RedisClient) *KillSwitchRegistry {
	r := &KillSwitchRegistry{
		redis:        redis,
		switches:     make(map[string]*KillSwitch, 4),
		redisHashKey: "gw:kill_switches",
	}

	register := func(name, desc string) {
		r.switches[name] = &KillSwitch{Name: name, Description: desc}
		killSwitchStateGauge.WithLabelValues(name).Set(0)
	}

	register("kafka/bypass",
		"Skip L1 Kafka direct send; route every event straight to L2 outbox. "+
			"Use when Kafka is known unavailable and the 200ms timeout on every "+
			"request would otherwise pile up sync-path latency.")
	register("outbox/pause",
		"Pause the outbox retry worker. Use when MySQL is under pressure to "+
			"stop background drain from making it worse — events accumulate "+
			"in the queue until unpause.")
	register("redis/fail_open",
		"Force every Redis-backed check to fail-open immediately without "+
			"calling Redis. Use when Redis is severely degraded so the call "+
			"timeout cost is avoided.")

	return r
}

// RegisterEmitter wires an EventEmitter so toggles fire OpsEvents.
// Safe to call later than NewKillSwitchRegistry — toggles before this
// call will not be audit-emitted (only logged + gauged).
func (r *KillSwitchRegistry) RegisterEmitter(em observe.EventEmitter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emitter = em
}

// Set flips the named switch. Returns ErrUnknownKillSwitch if the name
// is not registered. Idempotent — same-value writes do not fire audit
// events. Reason is recorded in the audit log and OpsEvent.
func (r *KillSwitchRegistry) Set(ctx context.Context, name string, enabled bool, operator, reason string) error {
	r.mu.RLock()
	sw, ok := r.switches[name]
	emitter := r.emitter
	redis := r.redis
	hashKey := r.redisHashKey
	r.mu.RUnlock()

	if !ok {
		return ErrUnknownKillSwitch
	}

	prev := sw.state.Swap(enabled)
	if prev == enabled {
		// Same-state write is a no-op (no churn in metric/audit).
		return nil
	}

	// Metric
	val := 0.0
	if enabled {
		val = 1
	}
	killSwitchStateGauge.WithLabelValues(name).Set(val)

	// SIEM audit log
	slog.Warn("kill switch toggled",
		"event", "kill_switch_change",
		"name", name,
		"from", prev,
		"to", enabled,
		"operator", operator,
		"reason", reason,
		"ts", time.Now().UTC().Format(time.RFC3339Nano),
	)

	// OpsEvent for downstream observability pipeline
	if emitter != nil {
		if oe, ok := emitter.(observe.OpsEventEmitter); ok {
			oe.EmitOps(&model.OpsEvent{
				Version:    model.OpsEventVersion,
				EventType:  "kill_switch_change",
				EventID:    uuid.New().String(),
				OccurredAt: time.Now().UTC(),
				Source:     "gateway.admin",
				Operation:  "kill_switch.set",
				Severity:   model.OpsSeverityWarn,
				Message:    "kill switch toggled",
				Attributes: map[string]any{
					"name":     name,
					"from":     prev,
					"to":       enabled,
					"operator": operator,
					"reason":   reason,
				},
			})
		}
	}

	// Persist to Redis (best effort — registry stays in-memory if Redis
	// is down, which is the §6 fail-open principle).
	if redis != nil {
		bgCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		field := "0"
		if enabled {
			field = "1"
		}
		_ = redis.HSet(bgCtx, hashKey, name, field)
	}

	return nil
}

// IsEnabled returns the current state of the named switch. Unknown
// names return false (fail-safe).
func (r *KillSwitchRegistry) IsEnabled(name string) bool {
	r.mu.RLock()
	sw, ok := r.switches[name]
	r.mu.RUnlock()
	if !ok {
		return false
	}
	return sw.IsEnabled()
}

// Snapshot returns the current state of every registered switch.
// Order is stable (alphabetical by name) so output is deterministic
// for tests and dashboards.
func (r *KillSwitchRegistry) Snapshot() []KillSwitchState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]KillSwitchState, 0, len(r.switches))
	for _, sw := range r.switches {
		out = append(out, KillSwitchState{
			Name:        sw.Name,
			Description: sw.Description,
			Enabled:     sw.state.Load(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// SyncFromRedis loads the persisted state from Redis at startup.
// Failures are logged and skipped (registry stays at zero values).
func (r *KillSwitchRegistry) SyncFromRedis(ctx context.Context) {
	r.mu.RLock()
	redis := r.redis
	hashKey := r.redisHashKey
	r.mu.RUnlock()
	if redis == nil {
		return
	}
	data, err := redis.HGetAll(ctx, hashKey)
	if err != nil {
		slog.Warn("kill switch sync from redis failed; starting all-disabled",
			"error", err)
		return
	}
	for name, val := range data {
		r.mu.RLock()
		sw, ok := r.switches[name]
		r.mu.RUnlock()
		if !ok {
			// Unknown switch in Redis — ignore (probably an orphaned entry
			// from a previous deploy).
			continue
		}
		enabled := val == "1"
		sw.state.Store(enabled)
		v := 0.0
		if enabled {
			v = 1
		}
		killSwitchStateGauge.WithLabelValues(name).Set(v)
	}
}

// KillSwitchState is the JSON-marshallable snapshot of one switch.
type KillSwitchState struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

// ErrUnknownKillSwitch is returned by Set when a name is not registered.
var ErrUnknownKillSwitch = killSwitchError("unknown kill switch name")

type killSwitchError string

func (e killSwitchError) Error() string { return string(e) }

