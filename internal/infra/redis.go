package infra

import (
	"context"
	"fmt"
)

// RedisClient abstracts Redis operations needed by the gateway.
// Implementations: real Redis client (production), memory map (testing).
type RedisClient interface {
	// Eval executes a Lua script. Returns the result.
	Eval(ctx context.Context, script string, keys []string, args ...any) (any, error)
	// Get returns the value for a key.
	Get(ctx context.Context, key string) (string, error)
	// Set sets a key with optional TTL in seconds (0 = no expiry).
	Set(ctx context.Context, key string, value string, ttlSeconds int) error
	// Incr atomically increments a key and returns the new value.
	Incr(ctx context.Context, key string) (int64, error)
	// IncrBy atomically increments a key by a value and returns the new value.
	IncrBy(ctx context.Context, key string, value int64) (int64, error)
	// Decr atomically decrements a key and returns the new value.
	Decr(ctx context.Context, key string) (int64, error)
	// Ping checks connectivity.
	Ping(ctx context.Context) error
	// HGetAll returns all field-value pairs in a hash.
	HGetAll(ctx context.Context, key string) (map[string]string, error)
	// HGet returns the value of a single field in a hash.
	HGet(ctx context.Context, key string, field string) (string, error)
	// HSet sets a field in a hash.
	HSet(ctx context.Context, key string, field string, value string) error
	// HDel deletes a field from a hash.
	HDel(ctx context.Context, key string, field string) error
	// Del deletes a single key. PR-22AS: needed for the per-key health
	// mirror schema (gw:health:state:{scope}:{key}) and for admindebug
	// exact-key delete (fixes UnlinkAllWithPrefix prefix-vs-exact bug).
	// Returns nil even when the key doesn't exist (Redis DEL semantics).
	Del(ctx context.Context, key string) error
	// SMembers returns all members of a Set. Used by the SecurityPolicy
	// loader (gw:revoked_keys, gw:ip_blocklist) — publisher SADD/SREMs
	// individual entries; gateway just reads the whole set at admission /
	// reload time. Returns an empty slice (not nil) when the key is missing.
	SMembers(ctx context.Context, key string) ([]string, error)
	// Subscribe subscribes to a Redis Pub/Sub channel. Returns a channel that receives messages.
	Subscribe(ctx context.Context, channel string) (<-chan string, error)
	// PTTL returns the remaining time-to-live of a key in milliseconds.
	// Returns -2 if the key does not exist, -1 if the key has no TTL.
	PTTL(ctx context.Context, key string) (int64, error)
	// Expire sets a TTL on a key in seconds. Used after HSet to bound the
	// lifetime of latency shadow hashes — see design doc §7.2.E.
	Expire(ctx context.Context, key string, seconds int) error
	// Publish publishes a message to a Redis Pub/Sub channel.
	Publish(ctx context.Context, channel string, message string) error
	// XAdd appends one entry to a Redis Stream. maxLen <= 0 means no MAXLEN
	// trim; maxLen > 0 uses approximate trimming (`MAXLEN ~ N`) for O(1) cost.
	// Returns the auto-assigned entry ID.
	//
	// Used by the redis_streams emitter (gateway → control-server event path
	// without Kafka). See docs/网关余额MVP_e2e验证_2026-05-08.md.
	XAdd(ctx context.Context, stream string, maxLen int64, fields map[string]string) (string, error)
	// Close closes the Redis connection.
	Close() error
}

// AdmissionSubscriptionEvent is the reconnect-aware Publisher -> Gateway
// invalidation stream. Payload carries an ordinary pub/sub message;
// Reconnected marks go-redis automatically restoring its subscription after
// a connection loss, during which invalidation hints may have been missed.
type AdmissionSubscriptionEvent struct {
	Payload     string
	Reconnected bool
}

// AdmissionSubscriptionSource is an optional extension implemented by the
// production GoRedisClient. Keeping it separate from RedisClient avoids
// breaking lightweight test and alternate Redis implementations. Consumers
// that need cache correctness across go-redis's transparent reconnects should
// prefer this stream and purge local state on Reconnected.
type AdmissionSubscriptionSource interface {
	SubscribeAdmission(ctx context.Context, channel string) (<-chan AdmissionSubscriptionEvent, error)
}

// HScanner is the optional cursor-based hash-field enumeration interface.
// Production *GoRedisClient implements this; test mocks may opt out (the
// keymeta auditor degrades to a no-op when the underlying client does
// not support HSCAN, so failure mode is "audit doesn't fire" rather
// than panic). Used by RedisKeyMetaStore.Audit to reconcile the local
// LRU against gw:keymeta's field set in a single Redis hash key, which
// is safe to do under Redis Cluster (HSCAN operates inside one hash).
type HScanner interface {
	// HScan iterates field names of a hash key using cursor-based
	// traversal. Returns the field names for this batch and the next
	// cursor (0 = iteration complete). count is a hint for batch size.
	// Values are intentionally not returned — auditor only needs the
	// field-name set; transferring values would waste bandwidth on the
	// largest hash (gw:keymeta has one field per issued API key).
	HScan(ctx context.Context, key string, cursor uint64, count int64) (fields []string, nextCursor uint64, err error)
}

// KeyScanner is the optional cursor-based key enumeration interface.
// Production *GoRedisClient implements this; most test mocks do not
// (and don't need to — janitors degrade to no-op when the underlying
// client doesn't support SCAN). Used by lease-leak janitor and any
// future enumeration-based reconciliation job.
type KeyScanner interface {
	// Scan iterates keys matching pattern using cursor-based traversal.
	// Returns the matching keys for this batch and the next cursor (0
	// = iteration complete). count is a hint for batch size; Redis may
	// return more or fewer.
	Scan(ctx context.Context, cursor uint64, pattern string, count int64) (keys []string, nextCursor uint64, err error)
}

// ErrRedisNil is returned when a key does not exist.
var ErrRedisNil = fmt.Errorf("redis: nil")
