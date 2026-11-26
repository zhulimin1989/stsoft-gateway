package runtime

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

const luaLeaderAcquireOrRenew = `
local key = KEYS[1]
local holder = ARGV[1]
local ttl_seconds = tonumber(ARGV[2])

local current = redis.call('GET', key)
if (not current) or current == holder then
    redis.call('SET', key, holder, 'EX', ttl_seconds)
    return 1
end
return 0
`

type redisLeaderLease struct {
	redis      infra.RedisClient
	name       string
	key        string
	holderID   string
	ttlSeconds int
}

func newRedisLeaderLease(redis infra.RedisClient, name, key string, ttl time.Duration, holderID string) *redisLeaderLease {
	if redis == nil || key == "" {
		return nil
	}
	if holderID == "" {
		holderID = defaultLeaderHolderID(name)
	}
	ttlSeconds := int((ttl + time.Second - 1) / time.Second)
	if ttlSeconds <= 0 {
		ttlSeconds = 1
	}
	return &redisLeaderLease{
		redis:      redis,
		name:       name,
		key:        key,
		holderID:   holderID,
		ttlSeconds: ttlSeconds,
	}
}

func (l *redisLeaderLease) TryAcquireOrRenew(ctx context.Context) bool {
	if l == nil || l.redis == nil {
		return true
	}
	result, err := l.redis.Eval(ctx, luaLeaderAcquireOrRenew, []string{l.key}, l.holderID, l.ttlSeconds)
	if err != nil {
		slog.Warn("leader lease refresh failed", "name", l.name, "key", l.key, "holder", l.holderID, "error", err)
		return false
	}
	switch v := result.(type) {
	case int64:
		return v == 1
	case int:
		return v == 1
	case bool:
		return v
	default:
		return false
	}
}

func defaultLeaderHolderID(name string) string {
	for _, key := range []string{"GATEWAY_POD_ID", "NODE_ID", "HOSTNAME"} {
		if value := os.Getenv(key); value != "" {
			return value
		}
	}
	if host, err := os.Hostname(); err == nil && host != "" {
		return host
	}
	if name == "" {
		name = "gateway"
	}
	return name + "-unknown"
}
