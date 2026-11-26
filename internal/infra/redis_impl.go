package infra

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Default Redis timeouts. Each is overridable via RedisConfig; the
// defaults are tuned for the gateway's hot-path SLO ("if Redis goes
// slow, fail fast so fail-open logic in §A7 kicks in").
const (
	defaultRedisCallTimeout  = 200 * time.Millisecond
	defaultRedisDialTimeout  = 2 * time.Second
	defaultRedisReadTimeout  = 500 * time.Millisecond
	defaultRedisWriteTimeout = 500 * time.Millisecond
)

// Default Redis pool sizing. go-redis defaults are PoolSize=10×GOMAXPROCS
// which under-provisions the gateway at 10万 user scale on small boxes
// (T90 perf audit). The values below assume a single Redis target shared
// across all goroutines; tune up for SSE-heavy traffic or larger fleets.
const (
	defaultRedisPoolSize        = 200
	defaultRedisMinIdleConns    = 40
	defaultRedisPoolTimeout     = 4 * time.Second
	defaultRedisConnMaxLifetime = 30 * time.Minute
)

// GoRedisClient implements RedisClient using go-redis.
type GoRedisClient struct {
	client      redis.UniversalClient
	callTimeout time.Duration
	// scripts memoizes *redis.Script per source text so Eval() can dispatch
	// via Script.Run (EvalSha + NOSCRIPT fallback) instead of paying the
	// per-call EVAL parse + ~100B wire overhead. Keyed by script text;
	// concurrent callers race to the same instance via LoadOrStore. T91.
	scripts sync.Map
}

// scriptFor returns the cached *redis.Script for the given source text,
// constructing one on first sight. Same source ⇒ same *redis.Script
// instance (so go-redis's internal SHA cache stays valid across calls).
// Concurrent first-call goroutines race to LoadOrStore; only one wins
// and the rest reuse it.
func (r *GoRedisClient) scriptFor(text string) *redis.Script {
	if v, ok := r.scripts.Load(text); ok {
		return v.(*redis.Script)
	}
	s := redis.NewScript(text)
	actual, _ := r.scripts.LoadOrStore(text, s)
	return actual.(*redis.Script)
}

// NewGoRedisClient creates a Redis client from config.
// Supports both standalone and cluster mode.
func NewGoRedisClient(cfg RedisConfig) (*GoRedisClient, error) {
	client, callTimeout, err := buildRedisClient(cfg)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, err
	}

	return &GoRedisClient{client: client, callTimeout: callTimeout}, nil
}

// buildRedisClient assembles the underlying redis.UniversalClient and
// resolves the per-call deadline, without performing the startup Ping.
// Split out from NewGoRedisClient so unit tests can verify the pool /
// timeout config wiring without needing a live Redis.
func buildRedisClient(cfg RedisConfig) (redis.UniversalClient, time.Duration, error) {
	callTimeout := durationOrDefault(cfg.CallTimeoutMs, defaultRedisCallTimeout)
	dialTimeout := durationOrDefault(cfg.DialTimeoutMs, defaultRedisDialTimeout)
	readTimeout := durationOrDefault(cfg.ReadTimeoutMs, defaultRedisReadTimeout)
	writeTimeout := durationOrDefault(cfg.WriteTimeoutMs, defaultRedisWriteTimeout)
	poolSize := intOrDefault(cfg.PoolSize, defaultRedisPoolSize)
	minIdleConns := intOrDefault(cfg.MinIdleConns, defaultRedisMinIdleConns)
	poolTimeout := durationOrDefault(cfg.PoolTimeoutMs, defaultRedisPoolTimeout)
	connMaxLifetime := durationOrDefault(cfg.ConnMaxLifetimeMs, defaultRedisConnMaxLifetime)

	// Accept both host:port and redis:// / rediss:// URL forms. AWS
	// ElastiCache surfaces a URL in the console; ParseURL also handles
	// embedded auth/db and rediss:// → TLS without extra plumbing.
	addr, isURL := cfg.Addr, false
	if strings.HasPrefix(addr, "redis://") || strings.HasPrefix(addr, "rediss://") {
		isURL = true
	}

	var client redis.UniversalClient

	if cfg.Cluster {
		hostPort := addr
		if isURL {
			opt, err := redis.ParseURL(addr)
			if err != nil {
				return nil, 0, fmt.Errorf("parse redis url: %w", err)
			}
			hostPort = opt.Addr
		}
		client = redis.NewClusterClient(&redis.ClusterOptions{
			Addrs:           []string{hostPort},
			Password:        cfg.Password,
			DialTimeout:     dialTimeout,
			ReadTimeout:     readTimeout,
			WriteTimeout:    writeTimeout,
			PoolSize:        poolSize,
			MinIdleConns:    minIdleConns,
			PoolTimeout:     poolTimeout,
			ConnMaxLifetime: connMaxLifetime,
		})
	} else if isURL {
		opt, err := redis.ParseURL(addr)
		if err != nil {
			return nil, 0, fmt.Errorf("parse redis url: %w", err)
		}
		if cfg.Password != "" {
			opt.Password = cfg.Password
		}
		if cfg.DB != 0 {
			opt.DB = cfg.DB
		}
		opt.DialTimeout = dialTimeout
		opt.ReadTimeout = readTimeout
		opt.WriteTimeout = writeTimeout
		opt.PoolSize = poolSize
		opt.MinIdleConns = minIdleConns
		opt.PoolTimeout = poolTimeout
		opt.ConnMaxLifetime = connMaxLifetime
		client = redis.NewClient(opt)
	} else {
		client = redis.NewClient(&redis.Options{
			Addr:            addr,
			Password:        cfg.Password,
			DB:              cfg.DB,
			DialTimeout:     dialTimeout,
			ReadTimeout:     readTimeout,
			WriteTimeout:    writeTimeout,
			PoolSize:        poolSize,
			MinIdleConns:    minIdleConns,
			PoolTimeout:     poolTimeout,
			ConnMaxLifetime: connMaxLifetime,
		})
	}

	return client, callTimeout, nil
}

// durationOrDefault returns ms milliseconds as a Duration, or def if
// ms <= 0. ms < 0 is treated as 0 (unbounded — only network-level
// timeouts apply); use this when callers want to opt out.
func durationOrDefault(ms int, def time.Duration) time.Duration {
	if ms < 0 {
		return 0
	}
	if ms == 0 {
		return def
	}
	return time.Duration(ms) * time.Millisecond
}

// intOrDefault returns v when v > 0 and def otherwise. Used for pool
// sizing knobs where 0 / unset should fall back to the gateway default
// rather than the go-redis library default. Negative values are also
// treated as "use default" because there's no meaningful semantics for
// a negative pool size or idle-conn count.
func intOrDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// withDeadline wraps ctx with the configured callTimeout. If parent
// already has a stricter deadline, leave it alone. If callTimeout is 0
// (explicitly disabled by config), pass parent through unchanged.
//
// This is the deadline-audit fix (A6): every short-lived Redis
// operation goes through here so a slow Redis can't drag down the
// request hot path.
//
// Long-lived ops (Subscribe / pubsub) deliberately bypass this — see
// Subscribe() for the alternate ctx flow.
func (r *GoRedisClient) withDeadline(parent context.Context) (context.Context, context.CancelFunc) {
	if r.callTimeout <= 0 {
		return parent, func() {}
	}
	if d, ok := parent.Deadline(); ok && time.Until(d) < r.callTimeout {
		return parent, func() {}
	}
	return context.WithTimeout(parent, r.callTimeout)
}

func (r *GoRedisClient) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	// T91 (2026-05-21): dispatch via cached *redis.Script.Run — EVALSHA
	// first, NOSCRIPT fallback automatically uploads + retries. Saves
	// ~30-40% Redis CPU (no source re-parse) and ~100B wire per call.
	// On cluster the Run() picks the right node and lazily loads sha
	// per-node on cold start.
	result, err := r.scriptFor(script).Run(ctx, r.client, keys, args...).Result()
	if err == redis.Nil {
		return nil, ErrRedisNil
	}
	return result, err
}

func (r *GoRedisClient) Get(ctx context.Context, key string) (string, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	result, err := r.client.Get(ctx, key).Result()
	if err == redis.Nil {
		return "", ErrRedisNil
	}
	return result, err
}

func (r *GoRedisClient) Set(ctx context.Context, key string, value string, ttlSeconds int) error {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	ttl := time.Duration(0)
	if ttlSeconds > 0 {
		ttl = time.Duration(ttlSeconds) * time.Second
	}
	return r.client.Set(ctx, key, value, ttl).Err()
}

func (r *GoRedisClient) Incr(ctx context.Context, key string) (int64, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	return r.client.Incr(ctx, key).Result()
}

func (r *GoRedisClient) IncrBy(ctx context.Context, key string, value int64) (int64, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	return r.client.IncrBy(ctx, key, value).Result()
}

func (r *GoRedisClient) Decr(ctx context.Context, key string) (int64, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	return r.client.Decr(ctx, key).Result()
}

func (r *GoRedisClient) Ping(ctx context.Context) error {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	return r.client.Ping(ctx).Err()
}

func (r *GoRedisClient) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	result, err := r.client.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	return result, nil
}

// HScan iterates field names of a hash key using cursor-based traversal.
// Implements infra.HScanner so the keymeta auditor can enumerate
// gw:keymeta efficiently without HGETALL (which would transfer every
// KeyMeta JSON for what is likely a 100k+ entry hash on a busy fleet).
//
// HSCAN operates inside a single Redis hash key, so it is safe under
// Redis Cluster — no cross-slot risk. The returned slice contains
// field names only (the NOVALUES variant of HSCAN, Redis 7.4+); we
// run a values-stripping loop on older Redis versions where the
// underlying go-redis call still pairs field+value.
func (r *GoRedisClient) HScan(ctx context.Context, key string, cursor uint64, count int64) ([]string, uint64, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	pairs, next, err := r.client.HScan(ctx, key, cursor, "", count).Result()
	if err != nil {
		return nil, 0, err
	}
	// go-redis HScan returns interleaved [field0, value0, field1, value1, ...]
	// — pick out fields. On Redis 7.4+ with NOVALUES we could skip this,
	// but the cost is tiny vs the bandwidth saved compared to HGETALL.
	fields := make([]string, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		fields = append(fields, pairs[i])
	}
	return fields, next, nil
}

func (r *GoRedisClient) HGet(ctx context.Context, key string, field string) (string, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	result, err := r.client.HGet(ctx, key, field).Result()
	if err == redis.Nil {
		return "", ErrRedisNil
	}
	return result, err
}

func (r *GoRedisClient) HSet(ctx context.Context, key string, field string, value string) error {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	return r.client.HSet(ctx, key, field, value).Err()
}

func (r *GoRedisClient) SMembers(ctx context.Context, key string) ([]string, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	result, err := r.client.SMembers(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (r *GoRedisClient) HDel(ctx context.Context, key string, field string) error {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	return r.client.HDel(ctx, key, field).Err()
}

// Del removes a single key. PR-22AS — see RedisClient.Del docs.
func (r *GoRedisClient) Del(ctx context.Context, key string) error {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	return r.client.Del(ctx, key).Err()
}

// SetAndHSetPipelined batches a SET + HSET into a single Redis pipeline
// round-trip. P1-1 (2026-05-25): the finalize ledger persist path used
// to issue these as two sequential client calls (~2ms × 2 RTT) on the
// hot path before returning settlement to the caller. Pipelining cuts
// that to ~2ms × 1 RTT — a measurable p99 win at high RPS.
//
// Atomicity: this is `Pipeline()`, NOT `TxPipeline()`. The two commands
// are sent in one TCP write and the responses arrive in one TCP read,
// but Redis does NOT execute them inside a MULTI/EXEC. That's
// deliberate: the finalize ledger lives on a hash-tagged slot
// (`gw2:req:finalize:pending:{<requestID>}`) while the index hash
// (`gw2:req:finalize:index`) lives wherever its untagged key routes —
// on Redis Cluster these are typically different slots and a
// transactional pipeline would CROSSSLOT-fail. The non-atomic
// pipeline succeeds; the only loss is "both or neither" — if Redis
// crashes between the two, we get a half-write (ledger persisted but
// not indexed, or vice versa) which the janitor reconciles the same
// way it reconciles a process-side crash.
//
// Optional interface — finalizer.go does a type assertion and falls
// back to the slower sequential Set + HSet when the underlying client
// doesn't implement this method (test stubs).
func (r *GoRedisClient) SetAndHSetPipelined(ctx context.Context,
	setKey, setVal string, setTTLSec int,
	hashKey, hashField, hashVal string,
) error {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	ttl := time.Duration(0)
	if setTTLSec > 0 {
		ttl = time.Duration(setTTLSec) * time.Second
	}
	pipe := r.client.Pipeline()
	setCmd := pipe.Set(ctx, setKey, setVal, ttl)
	hsetCmd := pipe.HSet(ctx, hashKey, hashField, hashVal)
	if _, err := pipe.Exec(ctx); err != nil {
		return err
	}
	if err := setCmd.Err(); err != nil {
		return err
	}
	return hsetCmd.Err()
}

func (r *GoRedisClient) Subscribe(ctx context.Context, channel string) (<-chan string, error) {
	pubsub := r.client.Subscribe(ctx, channel)

	// Verify subscription is active
	_, err := pubsub.Receive(ctx)
	if err != nil {
		pubsub.Close()
		return nil, err
	}

	ch := make(chan string, 100)
	go relayPubSubMessages(ctx, pubsub.Channel(), ch, pubsub.Close)

	return ch, nil
}

// SubscribeAdmission is the reconnect-aware variant used by the admission
// cache subscriber. go-redis transparently re-subscribes after connection
// loss; ChannelWithSubscriptions exposes that event so callers can purge
// decisions that may have gone stale while Pub/Sub was disconnected.
func (r *GoRedisClient) SubscribeAdmission(
	ctx context.Context,
	channel string,
) (<-chan AdmissionSubscriptionEvent, error) {
	pubsub := r.client.Subscribe(ctx, channel)

	// Consume and verify the initial subscribe acknowledgement. Subsequent
	// subscription events delivered by ChannelWithSubscriptions represent
	// go-redis reconnect/re-subscribe cycles.
	if _, err := pubsub.Receive(ctx); err != nil {
		_ = pubsub.Close()
		return nil, err
	}

	ch := make(chan AdmissionSubscriptionEvent, 100)
	go relayAdmissionPubSubEvents(ctx, pubsub.ChannelWithSubscriptions(), ch, pubsub.Close)
	return ch, nil
}

func relayAdmissionPubSubEvents(
	ctx context.Context,
	src <-chan interface{},
	dst chan AdmissionSubscriptionEvent,
	closeFn func() error,
) {
	defer close(dst)
	defer func() {
		if closeFn != nil {
			_ = closeFn()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case raw, ok := <-src:
			if !ok {
				return
			}
			var event AdmissionSubscriptionEvent
			switch value := raw.(type) {
			case *redis.Message:
				if value == nil {
					continue
				}
				event.Payload = value.Payload
			case *redis.Subscription:
				if value == nil || (value.Kind != "subscribe" && value.Kind != "psubscribe" && value.Kind != "ssubscribe") {
					continue
				}
				event.Reconnected = true
			default:
				continue
			}
			select {
			case dst <- event:
			case <-ctx.Done():
				return
			}
		}
	}
}

func relayPubSubMessages(ctx context.Context, src <-chan *redis.Message, dst chan string, closeFn func() error) {
	defer close(dst)
	defer func() {
		if closeFn != nil {
			_ = closeFn()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-src:
			if !ok {
				return
			}
			if msg == nil {
				continue
			}
			select {
			case dst <- msg.Payload:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (r *GoRedisClient) Publish(ctx context.Context, channel string, message string) error {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	return r.client.Publish(ctx, channel, message).Err()
}

// XAdd appends one entry to a Redis Stream. When maxLen > 0 the producer
// asks Redis to trim approximately to that length using `MAXLEN ~ N`, which
// is O(1) amortized. Returns the auto-assigned entry ID.
func (r *GoRedisClient) XAdd(ctx context.Context, stream string, maxLen int64, fields map[string]string) (string, error) {
	if stream == "" {
		return "", fmt.Errorf("redis: XAdd: stream name required")
	}
	if len(fields) == 0 {
		return "", fmt.Errorf("redis: XAdd: fields required")
	}
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	values := make(map[string]any, len(fields))
	for k, v := range fields {
		values[k] = v
	}
	args := &redis.XAddArgs{Stream: stream, Values: values}
	if maxLen > 0 {
		args.MaxLen = maxLen
		args.Approx = true
	}
	id, err := r.client.XAdd(ctx, args).Result()
	if err != nil {
		return "", fmt.Errorf("redis: XAdd %q: %w", stream, err)
	}
	return id, nil
}

func (r *GoRedisClient) PTTL(ctx context.Context, key string) (int64, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	dur, err := r.client.PTTL(ctx, key).Result()
	if err != nil {
		return -2, err
	}
	return dur.Milliseconds(), nil
}

func (r *GoRedisClient) Expire(ctx context.Context, key string, seconds int) error {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	_, err := r.client.Expire(ctx, key, time.Duration(seconds)*time.Second).Result()
	if err != nil {
		return fmt.Errorf("redis: EXPIRE %q %ds: %w", key, seconds, err)
	}
	return nil
}

// Scan iterates keys matching pattern. Cursor of 0 starts a fresh scan;
// returned nextCursor of 0 indicates the iteration is complete. The
// count argument is a hint; Redis may return fewer or more keys per
// call. Satisfies the optional infra.KeyScanner interface.
//
// Standalone: a normal cursor-paginated SCAN against the single server.
//
// Cluster: go-redis's *ClusterClient.Scan only walks ONE shard (the one
// the cursor resolves to), which would silently miss N-1 of N shards.
// Instead we fan out via ForEachMaster, iterate each master's SCAN cursor
// to completion, accumulate the union under a mutex (ForEachMaster runs
// the callback concurrently per master), and return nextCursor=0 so the
// caller's `for cursor != 0` loop terminates after a single call. The
// caller-supplied cursor is ignored on the cluster path because cluster-
// wide resumable iteration would require encoding per-master cursors,
// which none of our callers need — they always scan to completion.
func (r *GoRedisClient) Scan(ctx context.Context, cursor uint64, pattern string, count int64) ([]string, uint64, error) {
	ctx, cancel := r.withDeadline(ctx)
	defer cancel()
	if cc, ok := r.client.(*redis.ClusterClient); ok {
		keys, err := scanAllMasters(ctx, cc, pattern, count)
		if err != nil {
			return nil, 0, fmt.Errorf("redis: SCAN %q (cluster): %w", pattern, err)
		}
		return keys, 0, nil
	}
	keys, next, err := r.client.Scan(ctx, cursor, pattern, count).Result()
	if err != nil {
		return nil, 0, fmt.Errorf("redis: SCAN %q: %w", pattern, err)
	}
	return keys, next, nil
}

// scanAllMasters fans out a SCAN to every master in the cluster, walking
// each master's local cursor to completion, and returns the merged key
// set. ForEachMaster invokes the callback in parallel goroutines, so
// the shared accumulator slice is guarded by mu. count is forwarded as
// the per-page hint to each master's SCAN.
func scanAllMasters(ctx context.Context, cc *redis.ClusterClient, pattern string, count int64) ([]string, error) {
	var (
		mu      sync.Mutex
		allKeys []string
	)
	err := cc.ForEachMaster(ctx, func(ctx context.Context, master *redis.Client) error {
		var (
			cursor uint64
			local  []string
		)
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			keys, next, scanErr := master.Scan(ctx, cursor, pattern, count).Result()
			if scanErr != nil {
				return scanErr
			}
			local = append(local, keys...)
			if next == 0 {
				break
			}
			cursor = next
		}
		if len(local) > 0 {
			mu.Lock()
			allKeys = append(allKeys, local...)
			mu.Unlock()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return allKeys, nil
}

func (r *GoRedisClient) Close() error {
	return r.client.Close()
}

// UnlinkAllWithPrefix scans every key matching `<prefix>*` and removes
// them via UNLINK (non-blocking async deletion, Redis 4.0+). Returns the
// number of keys removed. Intended for startup-time "reset to clean
// slate" use cases gated by an env flag — never invoke from runtime hot
// paths. count hint defaults to 256 if <= 0.
//
// Standalone: cursor-paginated SCAN + batched UNLINK on the single node.
//
// Cluster: fans out via ForEachMaster — each master is SCANned to
// completion and its keys are UNLINKed against that same master in
// batches. We must scan AND unlink per-master because (a) ClusterClient.
// Scan only hits one random shard (the bug this PR fixes) and (b)
// ClusterClient.Unlink with mixed-slot keys returns CROSSSLOT, whereas
// the per-node *redis.Client bypasses slot routing and accepts any keys
// owned by that node — which is exactly what we just scanned out of it.
func (r *GoRedisClient) UnlinkAllWithPrefix(ctx context.Context, prefix string, count int64) (int64, error) {
	if prefix == "" {
		return 0, fmt.Errorf("redis: UnlinkAllWithPrefix: prefix required")
	}
	if count <= 0 {
		count = 256
	}
	pattern := prefix + "*"

	if cc, ok := r.client.(*redis.ClusterClient); ok {
		return unlinkAllMasters(ctx, cc, pattern, count)
	}

	var cursor uint64
	var removed int64
	for {
		select {
		case <-ctx.Done():
			return removed, ctx.Err()
		default:
		}
		keys, next, err := r.client.Scan(ctx, cursor, pattern, count).Result()
		if err != nil {
			return removed, fmt.Errorf("redis: SCAN %q: %w", pattern, err)
		}
		if len(keys) > 0 {
			n, err := r.client.Unlink(ctx, keys...).Result()
			if err != nil {
				return removed, fmt.Errorf("redis: UNLINK batch: %w", err)
			}
			removed += n
		}
		if next == 0 {
			return removed, nil
		}
		cursor = next
	}
}

// unlinkAllMasters scans and unlinks `pattern` on every master in the
// cluster, batching UNLINK in chunks of `count`. The per-master callback
// is invoked concurrently by ForEachMaster, so the accumulator is
// updated via atomic add. Each master only sees keys it owns, so
// batched UNLINK against the per-node *redis.Client never CROSSSLOTs.
func unlinkAllMasters(ctx context.Context, cc *redis.ClusterClient, pattern string, count int64) (int64, error) {
	var (
		mu      sync.Mutex
		removed int64
	)
	err := cc.ForEachMaster(ctx, func(ctx context.Context, master *redis.Client) error {
		var cursor uint64
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			keys, next, scanErr := master.Scan(ctx, cursor, pattern, count).Result()
			if scanErr != nil {
				return scanErr
			}
			if len(keys) > 0 {
				n, uerr := master.Unlink(ctx, keys...).Result()
				if uerr != nil {
					return uerr
				}
				mu.Lock()
				removed += n
				mu.Unlock()
			}
			if next == 0 {
				return nil
			}
			cursor = next
		}
	})
	if err != nil {
		return removed, fmt.Errorf("redis: UNLINK %q (cluster): %w", pattern, err)
	}
	return removed, nil
}
