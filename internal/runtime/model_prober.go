package runtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// probeErrText safely renders an err string for log fields. Empty when
// nil; truncated to keep the log line manageable. Mirrors the truncation
// scoped_cb.recordLastFailure uses.
func probeErrText(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 200 {
		msg = msg[:200] + "...[truncated]"
	}
	return msg
}

// ProbeTarget describes a single key-route to probe.
//
// PR-22AE: AdapterKey field removed. It was never set in production
// code (no caller assigned it) and its zero-value defaulted to
// ProviderID via the now-deleted fallback — which tripped the
// "adapter override unknown" silent-fallback path whenever ProviderID
// wasn't a registered bundle key. The probe now lets the upstream
// resolver pick the bundle from the provider's api_type profile,
// same as a real request with no rc.AdapterOverride header.
type ProbeTarget struct {
	ProviderID    string
	KeyID         string
	KeyPlaintext  string // decrypted key value
	BaseURL       string
	UpstreamModel string
}

// probeDoer is the minimal transport interface needed by ModelProber.
// Matches upstream.Transport.Do signature.
type probeDoer interface {
	Do(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult
}

// OutboundSpecResolver stamps probe attempts with the provider's
// default_protocol_binding OutboundSpec before transport.Do. Returning nil or
// an error makes the probe skip the attempt instead of sending an unstamped
// request that the adapter registry must reject fail-closed.
type OutboundSpecResolver func(providerID, upstreamModel string) (*model.OutboundSpec, error)

// ModelProber actively probes Open key-routes with real minimal requests.
// It supplements HealthChecker (which only checks base-URL connectivity).
type ModelProber struct {
	scopedCB             *ScopedCB
	transport            probeDoer
	keyPool              func(providerID, modelHint string) []model.PoolKey // optional
	outboundSpecResolver OutboundSpecResolver
	redis                infra.RedisClient

	interval     time.Duration
	probeTimeout time.Duration
	leaderTTL    time.Duration
	holderID     string

	inFlight        sync.Map // scope key → struct{}: prevents duplicate concurrent probes
	providerLeaders sync.Map // provider id → *redisLeaderLease
	wg              sync.WaitGroup
}

// NewModelProber creates a ModelProber.
// transport must not be nil.
// keyPool is optional: when non-nil, used to refresh plaintext key values.
func NewModelProber(cb *ScopedCB, transport probeDoer, keyPool func(string, string) []model.PoolKey, outboundSpecResolver OutboundSpecResolver, redis infra.RedisClient) *ModelProber {
	return &ModelProber{
		scopedCB:             cb,
		transport:            transport,
		keyPool:              keyPool,
		outboundSpecResolver: outboundSpecResolver,
		redis:                redis,
		interval:             10 * time.Second,
		probeTimeout:         5 * time.Second,
		leaderTTL:            15 * time.Second,
		holderID:             defaultLeaderHolderID("model_prober"),
	}
}

// Start launches the background probing goroutine.
func (p *ModelProber) Start(ctx context.Context) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		ticker := time.NewTicker(p.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				p.probeAll(ctx)
			}
		}
	}()
}

// Wait blocks until the background goroutine exits.
func (p *ModelProber) Wait() { p.wg.Wait() }

func (p *ModelProber) probeAll(ctx context.Context) {
	targets := p.BuildTargets()
	byProvider := make(map[string][]ProbeTarget)
	for _, target := range targets {
		byProvider[target.ProviderID] = append(byProvider[target.ProviderID], target)
	}
	for providerID, providerTargets := range byProvider {
		if !p.acquireProviderLeadership(ctx, providerID) {
			continue
		}
		for _, target := range providerTargets {
			t := target
			p.wg.Add(1)
			go func() {
				defer p.wg.Done()
				probeCtx, cancel := context.WithTimeout(ctx, p.probeTimeout)
				defer cancel()
				p.ProbeOne(probeCtx, t)
			}()
		}
	}
}

func (p *ModelProber) acquireProviderLeadership(ctx context.Context, providerID string) bool {
	if p.redis == nil || providerID == "" {
		return true
	}
	leader := p.providerLeader(providerID)
	return leader.TryAcquireOrRenew(ctx)
}

func (p *ModelProber) providerLeader(providerID string) *redisLeaderLease {
	if v, ok := p.providerLeaders.Load(providerID); ok {
		return v.(*redisLeaderLease)
	}
	leader := newRedisLeaderLease(
		p.redis,
		"model_prober",
		"gw:probe:leader:"+providerID,
		p.leaderTTL,
		p.holderID,
	)
	actual, _ := p.providerLeaders.LoadOrStore(providerID, leader)
	return actual.(*redisLeaderLease)
}

// BuildTargets returns probe targets for all Open/HalfOpen key-route entries.
// Exported for testing.
func (p *ModelProber) BuildTargets() []ProbeTarget {
	openKeys := p.scopedCB.keyRoute.OpenKeys()
	var targets []ProbeTarget
	for _, scopeKey := range openKeys {
		if _, already := p.inFlight.Load(scopeKey); already {
			continue
		}
		target, ok := parseKeyRouteScope(scopeKey)
		if !ok {
			continue
		}
		// Try to resolve plaintext key from pool
		if p.keyPool != nil {
			for _, k := range p.keyPool(target.ProviderID, target.UpstreamModel) {
				if k.ID == target.KeyID && k.Plaintext != "" {
					target.KeyPlaintext = k.Plaintext
					break
				}
			}
		}
		if target.KeyPlaintext == "" {
			// 2026-05-25: prober 拿不到 plaintext = KMS 还没解 / 已失败,
			// 探测必然会发空 Auth → 401 → 污染 CB。pre-fix 这里是静默
			// continue,operator 看不到"我等的 key 永远不会被恢复探测"。
			// 改成 WARN。理论上 planner 那层 IsEnabled() filter 已经
			// 先一步 skip 了 decrypt_failed key + KeyPool 不会再让这
			// 把 key 进 prober target;触发说明 catalog / keypool 状态
			// 不一致或 KMS 半失败,值得 ops 看到。OpsEvent 由 KMS
			// retry 路径自己负责 (config_sync_kms_decrypt_failed
			// allow-list 已覆盖),这里不重复 emit,只补 slog。
			slog.Warn("model probe: skipping (no plaintext — CB cannot auto-recover for this key)",
				"provider", target.ProviderID,
				"key_id", target.KeyID,
				"upstream_model", target.UpstreamModel,
				"base_url", target.BaseURL,
				"diagnostic_hint", "fix KMS decrypt or remove key from publisher",
			)
			continue
		}
		targets = append(targets, target)
	}
	return targets
}

// ProbeOne sends a single minimal probe request and records the result.
// Exported for testing.
func (p *ModelProber) ProbeOne(ctx context.Context, target ProbeTarget) {
	scopeKey := KeyRouteScope(model.AttemptPlan{
		ProviderID:    target.ProviderID,
		KeyID:         target.KeyID,
		BaseURL:       target.BaseURL,
		UpstreamModel: target.UpstreamModel,
	})

	if _, loaded := p.inFlight.LoadOrStore(scopeKey, struct{}{}); loaded {
		return
	}
	defer p.inFlight.Delete(scopeKey)

	// Probe plans must carry an explicitly resolved OutboundSpec: transport
	// only accepts OutboundSpec-stamped plans (fail-closed, e1831f5), so an
	// unstamped probe would be rejected as no_adapter and could never close a
	// tripped breaker. resolveProbeOutboundSpec resolves the spec from the
	// provider's default protocol binding and skips the probe when it can't.
	outboundSpec, ok := p.resolveProbeOutboundSpec(target)
	if !ok {
		return
	}
	plan := model.AttemptPlan{
		ProviderID:    target.ProviderID,
		KeyID:         target.KeyID,
		BaseURL:       target.BaseURL,
		APIKey:        target.KeyPlaintext,
		UpstreamModel: target.UpstreamModel,
		MaxOutput:     1,
		OutboundSpec:  outboundSpec,
	}
	// 2026-05-25: 必须设 rc.Std 否则 adapter.BuildRequest →
	// convert.StandardToX(nil) → errNilStandardRequest → transport
	// 包成 503/NoRetry=true → 之前的 prober 硬归 transient_server
	// 触发 CB Quarantine。即使有 ClassifyError NoRetry 兜底,这里
	// 也应该塞一个最小 valid StandardRequest 让探测真到上游,而不
	// 是在 convert 阶段就挂掉。
	rc := &model.RequestContext{
		RequestID: "probe-" + target.KeyID,
		Model:     target.UpstreamModel,
		Stream:    false,
		Std: &model.StandardRequest{
			Model:     target.UpstreamModel,
			Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"ping"`)}},
			MaxTokens: 1,
		},
	}

	result := p.transport.Do(ctx, plan, rc)
	if result == nil {
		return
	}

	p2 := model.AttemptPlan{
		ProviderID:    target.ProviderID,
		KeyID:         target.KeyID,
		BaseURL:       target.BaseURL,
		UpstreamModel: target.UpstreamModel,
	}

	// 2026-05-25: classify via ClassifyError instead of hardcoded
	// status-based switch. Critical for NoRetry=true (gateway-internal
	// build_request failures) — pre-fix the prober would see status=503
	// from a nil-StandardRequest convert error and incorrectly mark the
	// upstream as "transient server down", tripping CB on the gateway's
	// OWN bug. ClassifyError honors NoRetry → ErrClassTerminalClient,
	// which the switch below ignores (no CB action).
	class := model.ClassifyError(result, rc)

	switch class {
	case model.ErrClassNone:
		// Advance Open→HalfOpen before recording success so the CB state machine
		// actually processes the probe result (records in StateOpen are ignored).
		p.scopedCB.keyRoute.AdvanceToHalfOpen(scopeKey)
		p.scopedCB.keyRoute.RecordSuccess(scopeKey)
		slog.Info("model probe success", "provider", target.ProviderID, "key", target.KeyID)

	// Evidence ordering: recordLastFailure BEFORE the state-modifying call
	// (Quarantine / ForceOpen / SetStateFromRemote) so the transition
	// callback at cmd/gateway/wire_dispatch.go's cb_transition_open slog
	// sees the FRESH snapshot, not the previous one.
	case model.ErrClassAuthInvalidKey:
		// 401/403 from upstream — key is bad.
		p.scopedCB.recordLastFailure("kr", scopeKey, p2, result, class, rc)
		p.scopedCB.keyRoute.Quarantine(scopeKey)
		slog.Warn("model probe: key quarantined (auth invalid)",
			"provider", target.ProviderID, "key", target.KeyID,
			"upstream_status", result.StatusCode,
			"upstream_err", probeErrText(result.Error),
		)

	case model.ErrClassModelUnavailable:
		// 404 from upstream — provider/model not found.
		p.scopedCB.recordLastFailure("pm", ProviderModelScope(p2), p2, result, class, rc)
		p.scopedCB.providerModel.ForceOpen(ProviderModelScope(p2))
		slog.Warn("model probe: provider_model forced open (model unavailable)",
			"provider", target.ProviderID, "model", target.UpstreamModel,
			"upstream_status", result.StatusCode,
			"upstream_err", probeErrText(result.Error),
		)

	case model.ErrClassRateLimitKey, model.ErrClassRateLimitProvider:
		// rate-limited — do not modify CB

	case model.ErrClassTransientServer, model.ErrClassTransientNetwork:
		// Provider still down: refresh lastChange to delay HalfOpen.
		// NoRetry=true paths (build_request failures, missing adapters)
		// classify as ErrClassTerminalClient BEFORE reaching here, so
		// gateway-internal bugs no longer pollute CB.
		p.scopedCB.recordLastFailure("kr", scopeKey, p2, result, class, rc)
		p.scopedCB.keyRoute.SetStateFromRemote(scopeKey, StateOpen)
		slog.Warn("model probe: provider still down",
			"provider", target.ProviderID, "key", target.KeyID,
			"upstream_status", result.StatusCode,
			"upstream_err", probeErrText(result.Error),
		)

	case model.ErrClassTerminalClient,
		model.ErrClassTerminalContent,
		model.ErrClassTerminalBudget,
		model.ErrClassContextExceeded,
		model.ErrClassStreamMidAbort:
		// Gateway-side / request-specific failures — NOT upstream
		// availability signals. Log but do not touch CB so a probe-side
		// bug (nil StandardRequest / missing adapter / corrupted plan)
		// doesn't trip CB on real traffic.
		slog.Warn("model probe: non-upstream failure (skipped CB update)",
			"provider", target.ProviderID, "key", target.KeyID,
			"upstream_status", result.StatusCode,
			"error_class", string(class),
			"upstream_err", probeErrText(result.Error),
			"diagnostic_hint", "result.NoRetry=true → gateway/probe bug, not upstream issue",
		)
	}
}

func (p *ModelProber) resolveProbeOutboundSpec(target ProbeTarget) (*model.OutboundSpec, bool) {
	if p == nil || p.outboundSpecResolver == nil {
		slog.Warn("model probe: skipping (outbound spec resolver unavailable)",
			"provider", target.ProviderID,
			"key_id", target.KeyID,
			"upstream_model", target.UpstreamModel,
			"base_url", target.BaseURL,
			"diagnostic_hint", "wire model prober to default_protocol_binding resolver; unstamped probes are intentionally not sent",
		)
		return nil, false
	}
	spec, err := p.outboundSpecResolver(target.ProviderID, target.UpstreamModel)
	if err != nil {
		slog.Warn("model probe: skipping (outbound spec resolution failed)",
			"provider", target.ProviderID,
			"key_id", target.KeyID,
			"upstream_model", target.UpstreamModel,
			"base_url", target.BaseURL,
			"error", err.Error(),
			"diagnostic_hint", "fix provider default_protocol_binding/protocol_bindings; unstamped probes are intentionally not sent",
		)
		return nil, false
	}
	if spec == nil || spec.OutboundProtocol == "" {
		slog.Warn("model probe: skipping (outbound spec incomplete)",
			"provider", target.ProviderID,
			"key_id", target.KeyID,
			"upstream_model", target.UpstreamModel,
			"base_url", target.BaseURL,
			"diagnostic_hint", "resolver returned nil/empty outbound protocol; unstamped probes are intentionally not sent",
		)
		return nil, false
	}
	return spec, true
}

// parseKeyRouteScope extracts ProbeTarget fields from a key-route scope key.
// Format: "kr:providerID:keyID:baseURL:upstreamModel"
//
// baseURL may contain "://" (e.g. "https://api.anthropic.com"), so we split the
// first 2 fields left-to-right and the last field (upstreamModel) right-to-left;
// everything in between is the baseURL.
func parseKeyRouteScope(key string) (ProbeTarget, bool) {
	if !strings.HasPrefix(key, "kr:") {
		return ProbeTarget{}, false
	}
	rest := key[3:] // strip "kr:"

	// Split first 2 fields from the left: providerID, keyID
	fields := make([]string, 0, 2)
	for i := 0; i < 2; i++ {
		idx := strings.Index(rest, ":")
		if idx < 0 {
			return ProbeTarget{}, false
		}
		fields = append(fields, rest[:idx])
		rest = rest[idx+1:]
	}
	// rest is now "baseURL:upstreamModel"
	// Split last field from the right to handle baseURL containing "://"
	lastColon := strings.LastIndex(rest, ":")
	if lastColon < 0 {
		return ProbeTarget{}, false
	}
	baseURL := rest[:lastColon]
	upstreamModel := rest[lastColon+1:]

	return ProbeTarget{
		ProviderID:    fields[0],
		KeyID:         fields[1],
		BaseURL:       baseURL,
		UpstreamModel: upstreamModel,
	}, true
}
