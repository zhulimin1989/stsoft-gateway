package providerctl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

var ErrProviderTPMExceeded = errors.New("provider global TPM exceeded")
var ErrUpstreamKeyTPMExceeded = errors.New("upstream key TPM exceeded")

// PR-22AV: ModelTPMGate / ErrModelTPMExceeded were retired together with
// the entire logical-model RPM/TPM dimension. Upstream TPM is a
// (account, model) concept — enforced via plan.TPMLimit (upstream_key
// scope) and published provider-scope policies. Aggregating across
// providers for the same logical model had no real product semantic; for
// SKU-level caps use scope=model budget policies (cumulative tokens),
// which remain supported.

// defaultTPMEstimate is the token reservation used when rc.EstimatedTotal is not yet set.
// Actual usage is corrected post-response by TPMCorrector.
const defaultTPMEstimate = 500

// UpstreamKeyTPMGate enforces per-upstream-key tokens-per-minute limits.
// Design ref: 网关功能清单 #35 — 上游 Key TPM 限速
type UpstreamKeyTPMGate struct {
	limiter engine.RateLimiter
}

func NewUpstreamKeyTPMGate(limiter engine.RateLimiter) *UpstreamKeyTPMGate {
	return &UpstreamKeyTPMGate{limiter: limiter}
}

func (g *UpstreamKeyTPMGate) Name() string { return "upstream_key_tpm_gate" }

func (g *UpstreamKeyTPMGate) Check(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) error {
	if plan.TPMLimit <= 0 {
		return nil
	}

	estimated := defaultTPMEstimate
	if rc != nil && rc.EstimatedTotal > 0 {
		estimated = rc.EstimatedTotal
	}

	windowKey := engine.WindowKey("gw2:rl:upstream_key", plan.KeyID+":tpm:1m", 60000)
	result, err := g.limiter.AllowN(ctx, windowKey, plan.TPMLimit, estimated)
	if err != nil {
		return nil // fail-open
	}

	if !result.Allowed {
		slog.Info("upstream key TPM exceeded", "request_id", requestIDOf(rc), "client_request_id", clientRequestIDOf(rc), "key_id", plan.KeyID, "current", result.Current, "limit", plan.TPMLimit)
		return fmt.Errorf("%w: key=%s", ErrUpstreamKeyTPMExceeded, plan.KeyID)
	}

	if rc != nil {
		rc.RateLimitReservations = append(rc.RateLimitReservations, model.RateLimitReservation{
			Scope:     "upstream_key",
			ScopeID:   plan.KeyID,
			Metric:    "tpm",
			CountKey:  windowKey,
			Window:    "60s",
			Increment: estimated,
			TTLMillis: 60000,
		})
	}
	return nil
}
