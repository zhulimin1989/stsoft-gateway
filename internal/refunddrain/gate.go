package refunddrain

import (
	"context"
	"fmt"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

const inflightTTLSeconds = 3600

const beginScript = `
if redis.call('GET', KEYS[1]) then
  return 0
end
redis.call('INCR', KEYS[2])
redis.call('EXPIRE', KEYS[2], ARGV[1])
redis.call('SET', KEYS[3], ARGV[2])
return 1
`

const endScript = `
local current = tonumber(redis.call('GET', KEYS[1]) or '0')
if current <= 1 then
  redis.call('DEL', KEYS[1])
  return 0
end
return redis.call('DECR', KEYS[1])
`

type Redis interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) (any, error)
}

type Gate struct {
	redis Redis
}

func New(redis Redis) *Gate {
	return &Gate{redis: redis}
}

func (g *Gate) Begin(ctx context.Context, keyHash string) (bool, error) {
	if g == nil || g.redis == nil || keyHash == "" {
		return false, fmt.Errorf("refund drain gate is not configured")
	}
	result, err := g.redis.Eval(
		ctx,
		beginScript,
		[]string{stateKey(keyHash), inflightKey(keyHash), requestSeenKey(keyHash)},
		inflightTTLSeconds,
		time.Now().UTC().UnixMilli(),
	)
	if err != nil {
		return false, fmt.Errorf("begin refund drain tracking: %w", err)
	}
	value, ok := result.(int64)
	if !ok {
		return false, fmt.Errorf("begin refund drain tracking returned %T", result)
	}
	switch value {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, fmt.Errorf("begin refund drain tracking returned unexpected value %d", value)
	}
}

func (g *Gate) End(ctx context.Context, keyHash string) error {
	if g == nil || g.redis == nil || keyHash == "" {
		return fmt.Errorf("refund drain gate is not configured")
	}
	if _, err := g.redis.Eval(ctx, endScript, []string{inflightKey(keyHash)}); err != nil {
		return fmt.Errorf("end refund drain tracking: %w", err)
	}
	return nil
}

func stateKey(keyHash string) string {
	return "gw:refund_drain:{" + keyHash + "}:state"
}

func inflightKey(keyHash string) string {
	return "gw:refund_drain:{" + keyHash + "}:inflight"
}

func requestSeenKey(keyHash string) string {
	return "gw:refund_drain:{" + keyHash + "}:request_seen"
}

var _ Redis = (infra.RedisClient)(nil)
