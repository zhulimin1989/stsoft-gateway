package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/routing"
)

// shadowState owns the latency shadow components: local sample buffer,
// alias registry, in-memory cluster snapshot, and the periodic flusher /
// puller workers. The selector still uses EWMA in T29/T30; T31 cuts over.
type shadowState struct {
	mode          routing.ShadowMode
	region        string
	localStore    routing.LatencyLocalStore
	aliases       *routing.AliasRegistry
	shadow        routing.ClusterShadow
	inMemShadow   *routing.InMemoryClusterShadow // concrete pointer for the puller
	flusherWorker *routing.PeriodicWorker
	pullerWorker  *routing.PeriodicWorker
}

// Shadow tuning constants. Match design doc §5.4 / §6.3.2 defaults. They
// are not currently exposed as env vars because v1 doesn't need to tune
// them per environment — promote to env if that changes.
const (
	shadowFlushInterval        = 5 * time.Second
	shadowPullInterval         = 5 * time.Second
	shadowKeyTTL               = 600 * time.Second
	shadowFreshnessTTL         = 300 * time.Second
	shadowBootstrapTimeout     = 3 * time.Second
	shadowQuantileOverflowMs   = 60000
	flusherWorkerStopPriority  = 10
	pullerWorkerStopPriority   = 11
	overrideRefreshStopPriority = 12

	overrideRefreshInterval = 30 * time.Second
)

// buildShadowState resolves the configured shadow mode + region, builds the
// local store / cluster shadow / alias registry, and constructs (but does
// not start) the flusher and puller workers. Startup blocks until the
// bootstrap pull completes (or its 3s deadline elapses).
//
// Fatal errors:
//   - GATEWAY_LATENCY_SHADOW_MODE malformed
//   - GATEWAY_REGION missing / pseudo when mode != off
func buildShadowState(cfg *infra.Config, redis infra.RedisClient) (shadowState, error) {
	mode, err := routing.ParseShadowMode(os.Getenv("GATEWAY_LATENCY_SHADOW_MODE"))
	if err != nil {
		return shadowState{}, err
	}
	region, err := routing.ResolveRegion(os.Getenv("GATEWAY_REGION"), cfg.Region, mode)
	if err != nil {
		return shadowState{}, err
	}

	if mode == routing.ShadowModeOff {
		slog.Info("latency shadow disabled", "envvar", "GATEWAY_LATENCY_SHADOW_MODE", "mode", mode.String())
		return shadowState{
			mode:       mode,
			region:     region,
			localStore: noopLocalStore{},
			shadow:     routing.NoopClusterShadow{},
			aliases:    routing.NewAliasRegistry(),
		}, nil
	}

	slog.Info("latency shadow enabled",
		"envvar", "GATEWAY_LATENCY_SHADOW_MODE",
		"mode", mode.String(),
		"region", region,
		"bounds_version", routing.BoundsVersionV1,
	)

	localStore := routing.NewLatencyLocalStore()
	aliases := routing.NewAliasRegistry()
	clusterShadow := routing.NewInMemoryClusterShadow(shadowFreshnessTTL)

	podID := podIdentifier()
	flusher := routing.NewLatencyFlusher(
		localStore, redis, region, podID,
		aliases.AliasOf,
		shadowKeyTTL,
	)
	puller := routing.NewLatencyPuller(
		redis, region, aliases.Aliases, clusterShadow,
		shadowFreshnessTTL,
		[]int{routing.BoundsVersionV1},
		shadowQuantileOverflowMs,
	)

	// Bootstrap pull — best-effort, bounded by shadowBootstrapTimeout. A
	// failure here logs but does NOT abort startup: the puller worker
	// retries every tick and the selector tolerates an empty shadow.
	bootstrapCtx, cancel := context.WithTimeout(context.Background(), shadowBootstrapTimeout)
	defer cancel()
	if err := puller.Pull(bootstrapCtx); err != nil {
		slog.Warn("latency shadow bootstrap pull failed; will retry on tick",
			"region", region, "error", err.Error())
	}

	flusherWorker := routing.NewPeriodicWorker("latency_flusher", flusherWorkerStopPriority, shadowFlushInterval, flusher.Flush)
	pullerWorker := routing.NewPeriodicWorker("latency_puller", pullerWorkerStopPriority, shadowPullInterval, puller.Pull)

	return shadowState{
		mode:          mode,
		region:        region,
		localStore:    localStore,
		aliases:       aliases,
		shadow:        clusterShadow,
		inMemShadow:   clusterShadow,
		flusherWorker: flusherWorker,
		pullerWorker:  pullerWorker,
	}, nil
}

// podIdentifier returns a stable label that distinguishes this pod from
// peers in the same region. Order of preference matches typical Kubernetes
// deployment conventions: explicit GATEWAY_POD_ID, then NODE_ID, then
// HOSTNAME. Empty fallback is "pod-unknown" — operators should configure
// one of these so flusher fields don't collide.
func podIdentifier() string {
	for _, k := range []string{"GATEWAY_POD_ID", "NODE_ID", "HOSTNAME"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return "pod-unknown"
}

// noopLocalStore swallows samples without allocating per-scope state. Used
// when latency shadow is disabled so the recorder hook (added in T31) can
// call Record unconditionally without a nil check.
type noopLocalStore struct{}

func (noopLocalStore) Record(routing.Scope, routing.Sample)                    {}
func (noopLocalStore) SnapshotDirty() map[routing.Scope]routing.LatencySummary { return nil }
func (noopLocalStore) ResetDirty([]routing.Scope)                              {}
