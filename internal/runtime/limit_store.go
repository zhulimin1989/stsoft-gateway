package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// RedisLimitStore caches LimitConfig with inline singleflight (matches
// task #29 pattern). Negative cache absorbs repeated lookups for
// (scope, scope_id, metric) tuples that legitimately have no policy:
// without it, every request for an "unconfigured" scope re-hits Redis.
type RedisLimitStore struct {
	redis    infra.RedisClient
	cache    map[string]*limitEntry
	inflight map[string]*limitLoad
	mu       sync.RWMutex
	maxSize  int
	ttl      time.Duration
	negTTL   time.Duration
	clock    gwclock.Clock
}

type limitEntry struct {
	cfg       *model.LimitConfig // nil = negative-cache hit
	expiresAt time.Time
}

type limitLoad struct {
	done chan struct{}
	cfg  *model.LimitConfig
	err  error
}

const defaultLimitNegativeTTL = 5 * time.Second

func NewRedisLimitStore(redis infra.RedisClient, maxSize int, ttlMs int) *RedisLimitStore {
	return NewRedisLimitStoreWithClock(redis, maxSize, ttlMs, gwclock.System{})
}

func NewRedisLimitStoreWithClock(redis infra.RedisClient, maxSize int, ttlMs int, clock gwclock.Clock) *RedisLimitStore {
	if clock == nil {
		clock = gwclock.System{}
	}
	return &RedisLimitStore{
		redis:    redis,
		cache:    make(map[string]*limitEntry),
		inflight: make(map[string]*limitLoad),
		maxSize:  maxSize,
		ttl:      time.Duration(ttlMs) * time.Millisecond,
		negTTL:   defaultLimitNegativeTTL,
		clock:    clock,
	}
}

func LimitConfigRedisKey(scopeType, scopeID, metric string) string {
	return fmt.Sprintf("gw:cfg:limit:%s:%s:%s", strings.TrimSpace(scopeType), strings.TrimSpace(scopeID), strings.TrimSpace(metric))
}

func (s *RedisLimitStore) Get(scopeType, scopeID, metric string) (*model.LimitConfig, error) {
	key := LimitConfigRedisKey(scopeType, scopeID, metric)
	if scopeType == "" || scopeID == "" || metric == "" {
		return nil, nil
	}
	if cfg, hit := s.getFromLRU(key); hit {
		return cfg, nil // cfg may be nil for negative-cache hit
	}

	call, leader := s.startLoad(key)
	if !leader {
		<-call.done
		return call.cfg, call.err
	}

	cfg, err := s.loadFromRedis(key)
	s.finishLoad(key, call, cfg, err)
	return cfg, err
}

func (s *RedisLimitStore) loadFromRedis(key string) (*model.LimitConfig, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	data, err := s.redis.Get(ctx, key)
	if err != nil {
		if errors.Is(err, infra.ErrRedisNil) {
			return nil, nil
		}
		return nil, err
	}

	var cfg model.LimitConfig
	if err := json.Unmarshal([]byte(data), &cfg); err != nil {
		slog.Warn("limit config json parse error", "key", key, "error", err)
		return nil, nil
	}
	if err := cfg.Validate(); err != nil {
		slog.Warn("limit config contract validation failed", "key", key, "error", err)
		return nil, nil
	}
	return &cfg, nil
}

func (s *RedisLimitStore) Invalidate(scopeType, scopeID, metric string) {
	s.invalidateKey(LimitConfigRedisKey(scopeType, scopeID, metric))
}

func (s *RedisLimitStore) InvalidateAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache = make(map[string]*limitEntry)
}

func (s *RedisLimitStore) invalidateKey(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cache, key)
}

func (s *RedisLimitStore) startLoad(key string) (*limitLoad, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry, ok := s.cache[key]; ok {
		if s.clock.Now().After(entry.expiresAt) {
			delete(s.cache, key)
		} else {
			call := &limitLoad{done: make(chan struct{}), cfg: entry.cfg}
			close(call.done)
			return call, false
		}
	}
	if call, ok := s.inflight[key]; ok {
		return call, false
	}
	call := &limitLoad{done: make(chan struct{})}
	s.inflight[key] = call
	return call, true
}

func (s *RedisLimitStore) finishLoad(key string, call *limitLoad, cfg *model.LimitConfig, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		// Cache both positive and negative results. Without negative
		// caching, requests for (scope,scope_id,metric) tuples with no
		// configured limit re-hit Redis on every call.
		if len(s.cache) >= s.maxSize {
			s.evictOneLocked()
		}
		ttl := s.ttl
		if cfg == nil {
			ttl = s.negTTL
		}
		s.cache[key] = &limitEntry{
			cfg:       cfg,
			expiresAt: s.clock.Now().Add(ttl),
		}
	}
	call.cfg = cfg
	call.err = err
	delete(s.inflight, key)
	close(call.done)
}

// getFromLRU returns (cfg, hit). hit=true gives a definitive answer (cfg may
// be nil for negative-cache hit). hit=false means cache miss / expired.
func (s *RedisLimitStore) getFromLRU(key string) (*model.LimitConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.cache[key]
	if !ok {
		return nil, false
	}
	if s.clock.Now().After(entry.expiresAt) {
		return nil, false
	}
	return entry.cfg, true
}

func (s *RedisLimitStore) evictOneLocked() {
	now := s.clock.Now()
	var fallback string
	for k, v := range s.cache {
		if now.After(v.expiresAt) {
			delete(s.cache, k)
			return
		}
		fallback = k
	}
	if fallback != "" {
		delete(s.cache, fallback)
	}
}
