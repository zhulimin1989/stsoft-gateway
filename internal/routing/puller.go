package routing

import (
	"context"
	"encoding/json"
	"fmt"

	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
)

// AliasSource yields the set of currently active model_alias values to pull.
// The recorder populates a registry the routing layer reads from; pullers
// query a closure over that registry so they automatically pick up new
// aliases as routes warm up.
type AliasSource func() []string

// LatencyPuller reads the per-region Redis hashes, decodes pod summaries,
// drops stale + unsupported entries, and replaces the ClusterShadow's
// scope set with a freshly merged snapshot. Design doc §6.1.C.
type LatencyPuller struct {
	redis           infra.RedisClient
	region          string
	aliases         AliasSource
	shadow          *InMemoryClusterShadow
	freshness       time.Duration
	supported       []int
	overflowMs      int
	clock           gwclock.Clock
}

// NewLatencyPuller builds a puller. freshness is the shadow_freshness_ttl
// (design recommends 300s). overflowMs feeds quantile interpolation for
// the unbounded tail bucket.
func NewLatencyPuller(redis infra.RedisClient, region string, aliases AliasSource, shadow *InMemoryClusterShadow, freshness time.Duration, supported []int, overflowMs int) *LatencyPuller {
	if freshness <= 0 {
		freshness = 300 * time.Second
	}
	if overflowMs <= 0 {
		overflowMs = 60000
	}
	return &LatencyPuller{
		redis:      redis,
		region:     region,
		aliases:    aliases,
		shadow:     shadow,
		freshness:  freshness,
		supported:  supported,
		overflowMs: overflowMs,
		clock:      gwclock.System{},
	}
}

// SetClock swaps the clock used to evaluate sample freshness. Tests use
// this to drive deterministic stale/fresh transitions.
func (p *LatencyPuller) SetClock(c gwclock.Clock) {
	if c == nil {
		c = gwclock.System{}
	}
	p.clock = c
}

// Pull executes one cycle: HGETALL per alias key, decode, filter, build
// shadow, replace. Errors short-circuit and the existing shadow is left
// untouched — callers can either retry or fall back to static routing.
func (p *LatencyPuller) Pull(ctx context.Context) error {
	if p.aliases == nil {
		return nil
	}
	aliases := p.aliases()
	if len(aliases) == 0 {
		// No active routes; clear the shadow so the selector falls back to
		// static priority.
		p.shadow.Replace(map[Scope]ShadowEntry{})
		return nil
	}

	freshCutMs := p.clock.Now().UnixMilli() - p.freshness.Milliseconds()
	collected := make([]LatencySummary, 0, 16)

	for _, alias := range aliases {
		key := "gw:latency:" + p.region + ":" + alias
		raw, err := p.redis.HGetAll(ctx, key)
		if err != nil {
			return fmt.Errorf("puller: HGetAll %q: %w", key, err)
		}
		for _, v := range raw {
			var sum LatencySummary
			if err := json.Unmarshal([]byte(v), &sum); err != nil {
				// Skip corrupt field rather than panic — a single bad pod
				// upload should not stop the puller.
				continue
			}
			if sum.LastSeenUnixMs < freshCutMs {
				continue
			}
			collected = append(collected, sum)
		}
	}

	merged := BuildClusterShadow(collected, p.supported, p.overflowMs)
	p.shadow.Replace(merged)
	return nil
}
