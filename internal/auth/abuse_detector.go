package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// abuseThresholds is the hot-updatable triple of detector tuning knobs.
// Carried via atomic.Pointer so hot-path reads stay lock-free even while
// PlatformApplier swaps the snapshot in response to a control-server
// platform_update Pub/Sub message.
type abuseThresholds struct {
	threshold int64 // failures in window before auto-ban; default 20
	windowSec int64 // failure counting window in seconds; default 300 (5 min)
	banTTLSec int64 // how long the ban lasts in seconds; default 3600 (1 hour)
}

// AbuseDetector detects and blocks brute-force key scanning attempts.
//
// Two responsibilities:
//  1. Check() — runs in auth Chain: rejects IPs in the dynamic ban set.
//  2. RecordAuthFailure() — called after auth 401/403: increments failure counter
//     and auto-bans when threshold is exceeded within the window.
//
// Thresholds are runtime-mutable via SetThresholds — yaml provides the
// cold-start values; platform_update Pub/Sub can shift them without
// restart.
type AbuseDetector struct {
	redis      infra.RedisClient
	thresholds atomic.Pointer[abuseThresholds]
	cacheMu    sync.RWMutex
	cache      map[string]abuseCacheEntry
}

type abuseCacheEntry struct {
	blocked   bool
	expiresAt time.Time
}

// abuseAllowCacheTTL controls how long a "not banned" verdict survives in the
// in-memory cache. Was 1 s — too short to absorb high-RPS legit traffic:
// at 1000 RPS from one IP, each second's first request re-hits `GET gw:block:ip:*`,
// generating ~1000 wasted Redis Get calls/min per IP. 30 s balances:
//
//   - Hot-IP traffic now goes through ~2 Redis Gets per minute, not 60.
//   - When ops manually adds an IP to gw:block:ip:* the longest a legit-cached
//     verdict survives is 30 s — acceptable for non-emergency bans. Emergency
//     bans (set by RecordAuthFailure auto-ban) drive blocked-cache via
//     cacheBlocked() which is keyed to the actual ban TTL.
//   - Conf-driven bans (gw:block:ip:* set externally e.g. by SRE) propagate in
//     ≤ 30 s. For sub-second emergency push, pair with the gw:security:update
//     pub/sub channel (future work).
//
// Cited in task #29 Redis hot-path analysis as a P0 saving on the auth chain.
const abuseAllowCacheTTL = 30 * time.Second

// NewAbuseDetector creates an AbuseDetector. Pass nil redis to disable (fail-open).
// windowSec and banTTLSec must be > 0; non-positive values are replaced with safe defaults.
func NewAbuseDetector(redis infra.RedisClient, threshold, windowSec, banTTLSec int64) *AbuseDetector {
	d := &AbuseDetector{
		redis: redis,
		cache: make(map[string]abuseCacheEntry),
	}
	d.SetThresholds(threshold, windowSec, banTTLSec)
	return d
}

// SetThresholds atomically swaps the runtime tuning knobs. Safe to call
// from a config-reload goroutine while requests are flowing — hot-path
// reads via load() are lock-free. Non-positive values fall back to
// in-code safe defaults so an incomplete platform_update payload never
// silently disables the detector.
//
// Called by:
//   - NewAbuseDetector at cold start (yaml-sourced values)
//   - PlatformApplier on platform_update Pub/Sub (Redis-sourced)
func (d *AbuseDetector) SetThresholds(threshold, windowSec, banTTLSec int64) {
	if threshold <= 0 {
		threshold = 20
	}
	if windowSec <= 0 {
		windowSec = 300
	}
	if banTTLSec <= 0 {
		banTTLSec = 3600
	}
	d.thresholds.Store(&abuseThresholds{
		threshold: threshold,
		windowSec: windowSec,
		banTTLSec: banTTLSec,
	})
}

// load returns the current thresholds snapshot. Hot-path readers call
// this once per request and dereference the snapshot fields directly,
// so all three values are guaranteed consistent (no torn read where
// threshold and windowSec are from different SetThresholds calls).
func (d *AbuseDetector) load() abuseThresholds {
	t := d.thresholds.Load()
	if t == nil {
		return abuseThresholds{threshold: 20, windowSec: 300, banTTLSec: 3600}
	}
	return *t
}

func (d *AbuseDetector) Name() string { return "abuse_detector" }

// Check rejects requests from dynamically banned IPs.
// Runs in the auth Chain — fail-open on Redis errors.
func (d *AbuseDetector) Check(r *http.Request, rc *model.RequestContext) error {
	if d.redis == nil {
		return nil
	}
	ip := rc.ClientIP
	if ip == "" {
		return nil
	}
	if blocked, ok := d.cachedDecision(ip); ok {
		if blocked {
			return &model.APIError{
				HTTPStatus: 403,
				Type:       "auth_error",
				Code:       "ip_blocked",
				Message:    "Access denied",
			}
		}
		return nil
	}
	banKey := fmt.Sprintf("gw:block:ip:{%s}", ip)
	val, err := d.redis.Get(r.Context(), banKey)
	if err != nil {
		if errors.Is(err, infra.ErrRedisNil) {
			// Key absent = IP not banned. Cache the negative result.
			d.setCache(ip, false, abuseAllowCacheTTL)
		} else {
			// Real Redis error — fail-open per docs §4.3, surface via metric.
			// Pre-auth abuse is a soft layer; real defense is the WAF / CDN
			// in front of the gateway, so short-window degradation is OK.
			observe.RecordRedisFailOpen("abuse", observe.ClassifyRedisError(err))
		}
		return nil // key not found or Redis error → fail-open
	}
	if val != "" {
		d.cacheBlocked(ip, banKey)
		return &model.APIError{
			HTTPStatus: 403,
			Type:       "auth_error",
			Code:       "ip_blocked",
			Message:    "Access denied",
		}
	}
	d.setCache(ip, false, abuseAllowCacheTTL)
	return nil
}

// luaRecordAuthFail atomically increments the failure counter, sets TTL on first
// increment, and writes the ban key when the threshold is reached.
const luaRecordAuthFail = `
local count_key = KEYS[1]
local ban_key   = KEYS[2]
local win_ttl   = tonumber(ARGV[1])
local threshold = tonumber(ARGV[2])
local ban_ttl   = tonumber(ARGV[3])

local count = redis.call('INCR', count_key)
if count == 1 then
    redis.call('EXPIRE', count_key, win_ttl)
end
if count >= threshold then
    redis.call('SET', ban_key, '1', 'EX', ban_ttl)
end
return count
`

// RecordAuthFailureWithRequest is the rc-aware variant. requestID and
// clientRequestID land in the auto-ban slog so the audit trail can be
// joined to the specific request that triggered the threshold crossing.
// The plain RecordAuthFailure keeps the old signature for back-compat.
func (d *AbuseDetector) RecordAuthFailureWithRequest(ctx context.Context, ip, requestID, clientRequestID, keyID string) {
	d.recordAuthFailureCore(ctx, ip, requestID, clientRequestID, keyID)
}

// RecordAuthFailure increments the failure counter for ip and auto-bans when the
// threshold is reached. Called externally after the auth chain returns 401 or 403.
// Errors are swallowed — this must never block the response path.
func (d *AbuseDetector) RecordAuthFailure(ctx context.Context, ip string) {
	d.recordAuthFailureCore(ctx, ip, "", "", "")
}

func (d *AbuseDetector) recordAuthFailureCore(ctx context.Context, ip, requestID, clientRequestID, keyID string) {
	if d.redis == nil || ip == "" {
		return
	}
	t := d.load()
	window := time.Now().Unix() / t.windowSec
	// Both keys share the {ip} hashtag so they always hash to the same Redis
	// Cluster slot — required because the luaRecordAuthFail script touches both
	// in a single EVAL (Redis Cluster rejects multi-key commands across slots
	// with CROSSSLOT).
	countKey := fmt.Sprintf("gw:abuse:auth_fail:{%s}:%d", ip, window)
	banKey := fmt.Sprintf("gw:block:ip:{%s}", ip)

	result, err := d.redis.Eval(ctx, luaRecordAuthFail,
		[]string{countKey, banKey},
		t.windowSec, t.threshold, t.banTTLSec,
	)
	if err != nil {
		return
	}
	var count int64
	switch v := result.(type) {
	case int64:
		count = v
	case int:
		count = int64(v)
	}
	if count >= t.threshold {
		d.setCache(ip, true, time.Duration(t.banTTLSec)*time.Second)
		slog.Warn("ip auto-banned after auth failures",
			"request_id", requestID,
			"client_request_id", clientRequestID,
			"key_id", keyID,
			"ip", ip, "failures", count,
			"window_sec", t.windowSec, "ban_ttl_sec", t.banTTLSec,
		)
	}
}

func (d *AbuseDetector) cachedDecision(ip string) (bool, bool) {
	d.cacheMu.RLock()
	entry, ok := d.cache[ip]
	d.cacheMu.RUnlock()
	if !ok {
		return false, false
	}
	if time.Now().After(entry.expiresAt) {
		d.cacheMu.Lock()
		delete(d.cache, ip)
		d.cacheMu.Unlock()
		return false, false
	}
	return entry.blocked, true
}

func (d *AbuseDetector) cacheBlocked(ip, banKey string) {
	ttl := time.Duration(d.load().banTTLSec) * time.Second
	if d.redis != nil {
		if pttl, err := d.redis.PTTL(context.Background(), banKey); err == nil && pttl > 0 {
			ttl = time.Duration(pttl) * time.Millisecond
		}
	}
	d.setCache(ip, true, ttl)
}

func (d *AbuseDetector) setCache(ip string, blocked bool, ttl time.Duration) {
	if ip == "" || ttl <= 0 {
		return
	}
	d.cacheMu.Lock()
	d.cache[ip] = abuseCacheEntry{
		blocked:   blocked,
		expiresAt: time.Now().Add(ttl),
	}
	d.cacheMu.Unlock()
}
