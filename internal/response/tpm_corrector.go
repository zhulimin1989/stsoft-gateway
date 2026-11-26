package response

import (
	"context"
	"log/slog"

	"github.com/tokenplatform/gateway/internal/model"
)

// RedisIncrBy abstracts Redis INCRBY for TPM correction.
type RedisIncrBy interface {
	IncrBy(ctx context.Context, key string, value int64) (int64, error)
}

// TPMCorrector corrects TPM counters after actual usage is known.
// delta = actual_total - estimated_total (can be negative to release over-reservation).
//
// Per design §6.2 the corrector reads the canonical RateLimitReservations slice
// rather than the deprecated TPMxxxUsed string fields. Each reservation with
// Metric=tpm contributes one INCRBY against its CountKey.
type TPMCorrector struct {
	redis RedisIncrBy
}

func NewTPMCorrector(redis RedisIncrBy) *TPMCorrector {
	return &TPMCorrector{redis: redis}
}

// Correct adjusts every TPM rate-limit counter the request reserved at admission
// by (actual - estimated). Calls are best-effort: a Redis error on one key does
// not abort the rest.
func (c *TPMCorrector) Correct(ctx context.Context, rc *model.RequestContext) {
	if rc == nil || rc.EstimatedTotal <= 0 || rc.TotalTokens <= 0 {
		return
	}
	delta := int64(rc.TotalTokens - rc.EstimatedTotal)
	if delta == 0 {
		return
	}
	c.applyDelta(ctx, delta, rc.RateLimitReservations, rc.RequestID, rc.ClientRequestID, rc.KeyID)
	// 2026-05-26: hot-path slog.Debug 关闭(每请求 post-process 触发,生产无价值)。
	// slog.Debug("TPM corrected",
	// 	"request_id", rc.RequestID,
	// 	"client_request_id", rc.ClientRequestID,
	// 	"estimated", rc.EstimatedTotal,
	// 	"actual", rc.TotalTokens,
	// 	"delta", delta,
	// )
}

// CorrectValues exposes the same correction logic to callers that have already
// extracted the TPM reservation set from the RC (e.g. async finalize workers
// that can't safely retain the live RC pointer). requestID and clientRequestID
// are captured at the request boundary by the caller and stamped on any
// per-key correction failure logs.
func (c *TPMCorrector) CorrectValues(ctx context.Context, estimated, actual int, reservations []model.RateLimitReservation, requestID, clientRequestID string) {
	if estimated <= 0 || actual <= 0 {
		return
	}
	delta := int64(actual - estimated)
	if delta == 0 {
		return
	}
	c.applyDelta(ctx, delta, reservations, requestID, clientRequestID, "")
}

func (c *TPMCorrector) applyDelta(ctx context.Context, delta int64, reservations []model.RateLimitReservation, requestID, clientRequestID, keyID string) {
	if c == nil || c.redis == nil {
		return
	}
	for _, r := range reservations {
		if r.Metric != "tpm" || r.CountKey == "" {
			continue
		}
		if _, err := c.redis.IncrBy(ctx, r.CountKey, delta); err != nil {
			slog.Warn("TPM correction failed",
				"key", r.CountKey,
				"delta", delta,
				"request_id", requestID,
				"client_request_id", clientRequestID,
				"key_id", keyID,
				"error", err,
			)
		}
	}
}
