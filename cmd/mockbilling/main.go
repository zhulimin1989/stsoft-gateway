// mockbilling is a local-only mock of the billing service. It subscribes to
// the gateway's UsageEvent Redis Stream (gateway.usage_events), deducts the
// token cost from a per-key in-memory balance, and when a key crosses zero
// fires a PUT against publisher's /billing/api/v1/key-balance endpoint to
// flip gw:key_balance to "0".
//
// The same balance map exposes a small admin HTTP surface so e2e scripts
// can seed initial budgets and credit refills:
//
//	POST /admin/credit       {"key_id":"<uuid>","tokens":1000}
//	POST /admin/set          {"key_id":"<uuid>","tokens":50}    # absolute set
//	GET  /admin/state                                            # debug dump
//
// Crediting back to a positive balance also fires the inverse publisher call
// (has_balance=true) so a refilled key resumes service end-to-end.
//
// This stands in for the control-server billing pipeline until the real one
// is wired. It's NOT a production service — single-process, no persistence,
// no auth on the admin port, no quota / pricing tiers. Just enough to drive
// the gateway↔publisher closed loop on a laptop without Kafka.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
)

type usageEvent struct {
	EventID     string `json:"event_id"`
	KeyID       string `json:"key_id"`
	TotalTokens int    `json:"total_tokens"`
	Model       string `json:"model"`
	Status      string `json:"status"`
}

type billingService struct {
	mu             sync.Mutex
	balances       map[string]int // key_id → remaining tokens
	hasBalance     map[string]bool
	defaultBudget  int

	redis     *redis.Client
	stream    string
	consumer  string
	publisher publisherClient

	totalProcessed int64
}

func main() {
	addr := flag.String("addr", envOr("MOCKBILLING_ADDR", ":18090"), "HTTP listen address")
	redisAddr := flag.String("redis", envOr("REDIS_ADDR", "127.0.0.1:6379"), "redis host:port")
	stream := flag.String("stream", envOr("USAGE_STREAM", "gateway.usage_events"), "redis stream to consume")
	publisherURL := flag.String("publisher", envOr("PUBLISHER_URL", "http://127.0.0.1:9080"), "publisher base URL")
	billingToken := flag.String("token", envOr("BILLING_TOKEN", "billing_a9d57c1f2117f7b960d2a1f66a61835568353325ea4fc97e6478abaad71626ca"), "publisher billing-namespace bearer")
	defaultBudget := flag.Int("default-budget", 1000, "starting per-key token budget when first observed")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rdb := redis.NewClient(&redis.Options{Addr: *redisAddr})
	if err := rdb.Ping(ctx).Err(); err != nil {
		slog.Error("redis ping failed", "addr", *redisAddr, "error", err)
		os.Exit(1)
	}

	svc := &billingService{
		balances:   make(map[string]int),
		hasBalance: make(map[string]bool),
		redis:      rdb,
		stream:     *stream,
		consumer:   "mockbilling",
		publisher: publisherClient{
			baseURL: *publisherURL,
			token:   *billingToken,
			http:    &http.Client{Timeout: 5 * time.Second},
		},
	}
	svc.defaultBudget = *defaultBudget

	go svc.consumeLoop(ctx)
	go svc.serveAdmin(ctx, *addr)

	slog.Info("mockbilling up",
		"addr", *addr,
		"redis", *redisAddr,
		"stream", *stream,
		"publisher", *publisherURL,
		"default_budget", *defaultBudget,
	)
	<-ctx.Done()
	slog.Info("mockbilling shutting down")
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// ── stream consumer ─────────────────────────────────────────────────────────

func (s *billingService) consumeLoop(ctx context.Context) {
	// Start from the latest message ("$"). On first run the stream may not
	// exist yet — XREAD will block until something is added.
	lastID := "$"
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		res, err := s.redis.XRead(ctx, &redis.XReadArgs{
			Streams: []string{s.stream, lastID},
			Block:   2 * time.Second,
			Count:   100,
		}).Result()
		if err != nil {
			if err == redis.Nil || ctx.Err() != nil {
				continue
			}
			slog.Warn("XREAD error", "error", err)
			time.Sleep(500 * time.Millisecond)
			continue
		}
		for _, str := range res {
			for _, msg := range str.Messages {
				lastID = msg.ID
				s.handleStreamMessage(ctx, msg.Values)
			}
		}
	}
}

func (s *billingService) handleStreamMessage(ctx context.Context, values map[string]interface{}) {
	// The Redis Stream emitter packs the event JSON under a "payload" or
	// equivalently named field. Try a few common shapes.
	var raw string
	for _, k := range []string{"payload", "event", "data", "json"} {
		if v, ok := values[k]; ok {
			if s, ok := v.(string); ok {
				raw = s
				break
			}
		}
	}
	if raw == "" {
		// Some emitters spread fields directly. Try to marshal the whole map.
		b, _ := json.Marshal(values)
		raw = string(b)
	}

	var ev usageEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		slog.Warn("usage event unmarshal failed", "error", err, "raw_prefix", truncate(raw, 200))
		return
	}
	if ev.KeyID == "" {
		// Not a usage event we care about (could be an error/request event
		// from a different stream — defensive guard for misconfig).
		return
	}
	s.applyUsage(ctx, ev)
}

var _ = io.Discard // silence import if unused

// ── balance accounting ──────────────────────────────────────────────────────

func (s *billingService) applyUsage(ctx context.Context, ev usageEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.totalProcessed++

	prev, ok := s.balances[ev.KeyID]
	if !ok {
		// First time we observed this key. Seed it from the default budget
		// and announce "has balance" so the gateway lets it through.
		prev = s.defaultBudget
		s.balances[ev.KeyID] = prev
		s.hasBalance[ev.KeyID] = true
		s.flipBalanceLocked(ctx, ev.KeyID, true, "first_seen")
		slog.Info("seeded new key", "key_id", ev.KeyID, "budget", prev)
	}
	cost := ev.TotalTokens
	if cost <= 0 {
		cost = 1 // failed / pre-dispatch errors still cost a unit of accounting
	}
	next := prev - cost
	s.balances[ev.KeyID] = next
	slog.Info("usage applied", "key_id", ev.KeyID, "cost", cost, "remaining", next, "model", ev.Model)

	if next <= 0 && s.hasBalance[ev.KeyID] {
		s.hasBalance[ev.KeyID] = false
		s.flipBalanceLocked(ctx, ev.KeyID, false, "balance_depleted")
	}
}

func (s *billingService) flipBalanceLocked(ctx context.Context, keyID string, has bool, reason string) {
	if err := s.publisher.setBalance(ctx, keyID, has, reasonForFlip(has, reason)); err != nil {
		slog.Error("publisher setBalance failed",
			"key_id", keyID, "has", has, "reason", reason, "error", err)
		return
	}
	slog.Info("publisher setBalance ok", "key_id", keyID, "has", has, "reason", reason)
}

// publisher's validateBalanceReason: when has_balance=true the reason MUST
// be empty; when has_balance=false the reason MUST be in the whitelist.
// Mockbilling collapses any deny pretext into balance_depleted (the only
// reason the spec is sure to accept). _raw is kept around for future use
// once we want differential reasons (per-key vs per-tenant exhaustion).
func reasonForFlip(has bool, _raw string) string {
	if has {
		return ""
	}
	return "balance_depleted"
}

// ── admin HTTP surface ──────────────────────────────────────────────────────

type adminCreditReq struct {
	KeyID  string `json:"key_id"`
	Tokens int    `json:"tokens"`
}
type adminSetReq struct {
	KeyID  string `json:"key_id"`
	Tokens int    `json:"tokens"`
}

func (s *billingService) serveAdmin(ctx context.Context, addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/state", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"balances":         s.balances,
			"has_balance":      s.hasBalance,
			"total_processed":  s.totalProcessed,
			"default_budget":   s.defaultBudget,
			"stream":           s.stream,
		})
	})
	mux.HandleFunc("POST /admin/credit", func(w http.ResponseWriter, r *http.Request) {
		var body adminCreditReq
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.KeyID == "" || body.Tokens <= 0 {
			http.Error(w, "key_id and positive tokens required", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.balances[body.KeyID] += body.Tokens
		newBal := s.balances[body.KeyID]
		if newBal > 0 && !s.hasBalance[body.KeyID] {
			s.hasBalance[body.KeyID] = true
			s.flipBalanceLocked(r.Context(), body.KeyID, true, "topped_up")
		}
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"key_id": body.KeyID, "balance": newBal})
	})
	mux.HandleFunc("POST /admin/set", func(w http.ResponseWriter, r *http.Request) {
		var body adminSetReq
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.KeyID == "" {
			http.Error(w, "key_id required", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.balances[body.KeyID] = body.Tokens
		shouldHaveBalance := body.Tokens > 0
		if shouldHaveBalance != s.hasBalance[body.KeyID] {
			s.hasBalance[body.KeyID] = shouldHaveBalance
			reason := "topped_up"
			if !shouldHaveBalance {
				reason = "manual_zero"
			}
			s.flipBalanceLocked(r.Context(), body.KeyID, shouldHaveBalance, reason)
		}
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"key_id": body.KeyID, "balance": body.Tokens})
	})

	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Shutdown(context.Background())
	}()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("admin server error", "error", err)
	}
}

// ── publisher client ────────────────────────────────────────────────────────

type publisherClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func (p *publisherClient) setBalance(ctx context.Context, keyID string, has bool, reason string) error {
	body := map[string]any{
		"has_balance": has,
		"revision":    time.Now().UnixMicro(),
	}
	if reason != "" {
		body["reason"] = reason
	}
	bbytes, _ := json.Marshal(body)
	url := fmt.Sprintf("%s/billing/api/v1/key-balance/%s", p.baseURL, keyID)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(bbytes))
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", fmt.Sprintf("mockbilling-%s-%d", keyID, time.Now().UnixNano()))
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("publisher returned %d: %s", resp.StatusCode, truncate(string(b), 200))
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

