package runtime

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
)

// KeyPoolState tracks per-upstream-key runtime metrics for smart selection.
// Updated after each request by Executor; read by KeySelector during routing.
// Design ref: 网关功能清单 #61 — 厂商 Key 池运行时状态管理
type KeyPoolState struct {
	mu           sync.RWMutex
	keys         map[string]*KeyRuntimeState // key_id → state
	remoteChecks map[string]time.Time        // key_id → next Redis check deadline for non-cooling state
	redis        infra.RedisClient           // optional; enables cross-node cooling awareness
	clock        clock.Clock
}

const (
	channelKeyCoolingUpdate = "gw:key_cooling:update"
	remoteCoolingMissTTL    = time.Second
)

// KeyRuntimeState holds real-time metrics for a single upstream key.
type KeyRuntimeState struct {
	ErrorCount    int       // errors in current window
	TotalCount    int       // total requests in current window
	IsCooling     bool      // true if recently got 429
	CooldownUntil time.Time // when cooling period ends
	LastUsed      time.Time
}

// NewKeyPoolState creates an empty key pool state tracker.
// Pass a non-nil redis client to enable cross-node cooling awareness.
func NewKeyPoolState(redis infra.RedisClient) *KeyPoolState {
	return NewKeyPoolStateWithClock(redis, clock.System{})
}

func NewKeyPoolStateWithClock(redis infra.RedisClient, clk clock.Clock) *KeyPoolState {
	if clk == nil {
		clk = clock.System{}
	}
	return &KeyPoolState{
		keys:         make(map[string]*KeyRuntimeState),
		remoteChecks: make(map[string]time.Time),
		redis:        redis,
		clock:        clk,
	}
}

// RecordSuccess records a successful request for a key.
func (s *KeyPoolState) RecordSuccess(keyID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ks := s.getOrCreate(keyID)
	ks.TotalCount++
	ks.LastUsed = s.clock.Now()
}

// RecordFailure records a failed request for a key.
func (s *KeyPoolState) RecordFailure(keyID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ks := s.getOrCreate(keyID)
	ks.TotalCount++
	ks.ErrorCount++
	ks.LastUsed = s.clock.Now()
}

// RecordRateLimited marks a key as cooling (received 429).
// Writes a Redis TTL key so other gateway nodes can observe the cooling state.
func (s *KeyPoolState) RecordRateLimited(keyID string, cooldown time.Duration) {
	s.mu.Lock()
	ks := s.getOrCreate(keyID)
	ks.IsCooling = true
	ks.CooldownUntil = s.clock.Now().Add(cooldown)
	delete(s.remoteChecks, keyID)
	s.mu.Unlock()

	// Publish cooling state to Redis so other nodes can react.
	if s.redis != nil {
		ttlSec := int(cooldown.Seconds())
		if ttlSec < 1 {
			ttlSec = 1
		}
		ttlMs := cooldown.Milliseconds()
		if ttlMs < 1 {
			ttlMs = 1
		}
		key := fmt.Sprintf("gw:key_cooling:%s", keyID)
		// best-effort; don't block the request path on Redis error
		_ = s.redis.Set(context.Background(), key, "1", ttlSec)
		_ = s.redis.Publish(context.Background(), channelKeyCoolingUpdate, fmt.Sprintf("%s:%d", keyID, ttlMs))
	}
}

// KeyCoolingEvidence returns a diagnostic attrs map explaining why this
// key is cooling on this instance: cooldown_until, remaining_sec.
// Returned map is empty (not nil) when no local cooling record — caller
// can distinguish "absent evidence" from "no evidence wanted" via the
// evidence_source sentinel. Cross-instance: when ANOTHER instance put
// the key in cooling and this instance hasn't yet seen the Redis sync,
// fields are zero — operator should grep all instance logs.
func (s *KeyPoolState) KeyCoolingEvidence(keyID string) map[string]any {
	out := map[string]any{}
	if s == nil {
		return out
	}
	s.mu.RLock()
	ks, ok := s.keys[keyID]
	s.mu.RUnlock()
	if !ok || !ks.IsCooling {
		out["evidence_source"] = "cooling_lookup_no_local_record"
		return out
	}
	now := s.clock.Now()
	out["evidence_source"] = "key_cooling_local"
	out["cooling_key_id"] = keyID
	out["cooling_until"] = ks.CooldownUntil.UTC().Format(time.RFC3339Nano)
	remaining := ks.CooldownUntil.Sub(now)
	if remaining < 0 {
		remaining = 0
	}
	remainingSec := int((remaining + time.Second - 1) / time.Second)
	if remaining > 0 && remainingSec < 1 {
		remainingSec = 1
	}
	out["cooling_remaining_sec"] = remainingSec
	return out
}

// IsKeyCooling returns whether a key is in its cooling period.
// Checks local state first; falls back to Redis if local says "not cooling"
// (covers the case where another node put this key in cooling).
func (s *KeyPoolState) IsKeyCooling(keyID string) bool {
	now := s.clock.Now()

	s.mu.Lock()
	ks, ok := s.keys[keyID]
	if ok && ks.IsCooling {
		if now.Before(ks.CooldownUntil) {
			s.mu.Unlock()
			return true
		}
		// Cooldown expired — clear it atomically
		ks.IsCooling = false
		s.mu.Unlock()
		return false
	}
	if nextCheck, ok := s.remoteChecks[keyID]; ok && now.Before(nextCheck) {
		s.mu.Unlock()
		return false
	}
	s.mu.Unlock()

	// Not cooling locally — check Redis for cross-node signal
	if s.redis != nil {
		redisKey := fmt.Sprintf("gw:key_cooling:%s", keyID)
		val, err := s.redis.Get(context.Background(), redisKey)
		if err == nil && val != "" {
			// Another node marked this key cooling; read remaining TTL and sync local state
			s.syncCoolingFromRedis(keyID, redisKey)
			return true
		}
	}

	s.mu.Lock()
	s.remoteChecks[keyID] = now.Add(remoteCoolingMissTTL)
	s.mu.Unlock()

	return false
}

// syncCoolingFromRedis reads the remaining TTL for a cooling key from Redis
// and updates local state WITHOUT writing back (avoids TTL extension).
func (s *KeyPoolState) syncCoolingFromRedis(keyID, redisKey string) {
	var cooldown time.Duration

	if pttl, err := s.redis.PTTL(context.Background(), redisKey); err == nil && pttl > 0 {
		cooldown = time.Duration(pttl) * time.Millisecond
	} else {
		// Key exists but no TTL info available — use conservative default
		cooldown = 30 * time.Second
	}

	s.mu.Lock()
	ks := s.getOrCreate(keyID)
	ks.IsCooling = true
	ks.CooldownUntil = s.clock.Now().Add(cooldown)
	delete(s.remoteChecks, keyID)
	s.mu.Unlock()
	// Note: do NOT write back to Redis here — that would extend the TTL
}

func (s *KeyPoolState) ApplyRemoteCooling(keyID string, cooldown time.Duration) {
	if keyID == "" || cooldown <= 0 {
		return
	}
	s.mu.Lock()
	ks := s.getOrCreate(keyID)
	ks.IsCooling = true
	ks.CooldownUntil = s.clock.Now().Add(cooldown)
	delete(s.remoteChecks, keyID)
	s.mu.Unlock()
}

// IsCooling is an alias for IsKeyCooling kept for backward compatibility.
// Prefer IsKeyCooling when calling from routing (implements KeyCoolingChecker).
func (s *KeyPoolState) IsCooling(keyID string) bool {
	return s.IsKeyCooling(keyID)
}

// ErrorRate returns the error rate for a key in the current window.
func (s *KeyPoolState) ErrorRate(keyID string) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ks, ok := s.keys[keyID]
	if !ok || ks.TotalCount == 0 {
		return 0
	}
	return float64(ks.ErrorCount) / float64(ks.TotalCount)
}

func (s *KeyPoolState) getOrCreate(keyID string) *KeyRuntimeState {
	ks, ok := s.keys[keyID]
	if !ok {
		ks = &KeyRuntimeState{}
		s.keys[keyID] = ks
	}
	return ks
}

// Reset clears local in-memory key runtime state.
// Redis-backed shared state is intentionally left untouched.
func (s *KeyPoolState) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = make(map[string]*KeyRuntimeState)
	s.remoteChecks = make(map[string]time.Time)
}
