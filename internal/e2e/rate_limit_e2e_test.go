package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type e2eKeyStore struct {
	data map[string]*model.KeyMeta
}

func (s *e2eKeyStore) GetByHash(hash string) (*model.KeyMeta, error) {
	return s.data[hash], nil
}

// e2eTestHMACSecret is the fixed secret all e2e tests use when computing
// hash fixtures via keyhash.Compute. Must match the value passed to
// auth.NewKeyValidator inside each test's setup.
const e2eTestHMACSecret = "e2e-hmac-secret-fixture"

func e2eKeyHash(token string) string {
	return keyhash.Compute(token, e2eTestHMACSecret)
}

type rateLimitRedisMock struct {
	mu   sync.Mutex
	data map[string]string
	ttl  map[string]time.Time
}

func newRateLimitRedisMock() *rateLimitRedisMock {
	return &rateLimitRedisMock{
		data: make(map[string]string),
		ttl:  make(map[string]time.Time),
	}
}

func (m *rateLimitRedisMock) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(keys) == 0 {
		entryCount := toIntRate(args[0])
		for i := range entryCount {
			base := 1 + i*7
			key := toStringRate(args[base])
			limit := toInt64Rate(args[base+1])
			incr := toInt64Rate(args[base+2])
			windowMs := toInt64Rate(args[base+3])
			name := toStringRate(args[base+4])
			mode := toStringRate(args[base+5])
			auxKey := toStringRate(args[base+6])

			m.expireIfNeeded(key)
			current, _ := strconv.ParseInt(m.data[key], 10, 64)

			if mode == "budget" {
				settled, _ := strconv.ParseInt(m.data[auxKey], 10, 64)
				if current+settled+incr > limit {
					return []any{int64(0), name, current + settled}, nil
				}
				if incr > 0 {
					current += incr
					m.data[key] = strconv.FormatInt(current, 10)
				}
				continue
			}

			if current+incr > limit {
				return []any{int64(0), name, current}, nil
			}
			current += incr
			m.data[key] = strconv.FormatInt(current, 10)
			if windowMs > 0 {
				if _, ok := m.ttl[key]; !ok {
					m.ttl[key] = time.Now().Add(time.Duration(windowMs) * time.Millisecond)
				}
			}
		}
		return []any{int64(1), "", int64(0)}, nil
	}

	key := keys[0]
	m.expireIfNeeded(key)

	limit := toIntRate(args[0])
	windowMs := toInt64Rate(args[1])
	current, _ := strconv.ParseInt(m.data[key], 10, 64)

	if len(args) >= 3 {
		n := toInt64Rate(args[2])
		if current+n > int64(limit) {
			return []any{int64(0), current, windowMs}, nil
		}
		current += n
		m.data[key] = strconv.FormatInt(current, 10)
		if _, ok := m.ttl[key]; !ok {
			m.ttl[key] = time.Now().Add(time.Duration(windowMs) * time.Millisecond)
		}
		return []any{int64(1), current, windowMs}, nil
	}

	if current >= int64(limit) {
		return []any{int64(0), current, windowMs}, nil
	}
	current++
	m.data[key] = strconv.FormatInt(current, 10)
	if _, ok := m.ttl[key]; !ok {
		m.ttl[key] = time.Now().Add(time.Duration(windowMs) * time.Millisecond)
	}
	return []any{int64(1), current, windowMs}, nil
}

func (m *rateLimitRedisMock) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireIfNeeded(key)
	v, ok := m.data[key]
	if !ok {
		return "", fmt.Errorf("redis: nil")
	}
	return v, nil
}

func (m *rateLimitRedisMock) Set(_ context.Context, key string, value string, ttlSeconds int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
	if ttlSeconds > 0 {
		m.ttl[key] = time.Now().Add(time.Duration(ttlSeconds) * time.Second)
	}
	return nil
}

func (m *rateLimitRedisMock) Incr(_ context.Context, key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, _ := strconv.ParseInt(m.data[key], 10, 64)
	v++
	m.data[key] = strconv.FormatInt(v, 10)
	return v, nil
}

func (m *rateLimitRedisMock) IncrBy(_ context.Context, key string, delta int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, _ := strconv.ParseInt(m.data[key], 10, 64)
	v += delta
	m.data[key] = strconv.FormatInt(v, 10)
	return v, nil
}

func (m *rateLimitRedisMock) Decr(_ context.Context, key string) (int64, error) {
	return m.IncrBy(context.Background(), key, -1)
}

func (m *rateLimitRedisMock) Ping(_ context.Context) error                        { return nil }
func (m *rateLimitRedisMock) Publish(_ context.Context, _ string, _ string) error { return nil }
func (m *rateLimitRedisMock) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *rateLimitRedisMock) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *rateLimitRedisMock) HSet(_ context.Context, _, _, _ string) error        { return nil }
func (m *rateLimitRedisMock) HDel(_ context.Context, _, _ string) error           { return nil }
func (m *rateLimitRedisMock) Del(_ context.Context, _ string) error               { return nil }
func (m *rateLimitRedisMock) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *rateLimitRedisMock) PTTL(_ context.Context, _ string) (int64, error) { return -2, nil }
func (m *rateLimitRedisMock) Close() error                                    { return nil }

func (m *rateLimitRedisMock) expireIfNeeded(key string) {
	if exp, ok := m.ttl[key]; ok && time.Now().After(exp) {
		delete(m.ttl, key)
		delete(m.data, key)
	}
}

func toIntRate(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	default:
		return 0
	}
}

func toInt64Rate(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	default:
		return 0
	}
}

func toStringRate(v any) string {
	switch x := v.(type) {
	case string:
		return x
	default:
		return fmt.Sprint(v)
	}
}

func newBudgetFallbackGateway(
	openaiURL string,
	backupURL string,
	gates *providerctl.GateChain,
	adapters *upstream.AdapterRegistry,
) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: openaiURL, Priority: 1},
		{ProviderID: "backup", UpstreamName: "gpt-4o", BaseURL: backupURL, Priority: 2},
	})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "backup-secret", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "debug"})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

// User-side RPM / TPM rate-limit E2E coverage (TestE2E_UserRPMExceeded,
// TestE2E_UserTPMExceeded) was removed 2026-05-26 when the standalone
// auth.RPMChecker / auth.TPMChecker types were deleted in favor of
// UnifiedPolicyGate (the production path). The equivalent assertions
// now run through the real production wire in
// cmd/gateway/wire_auth_ratelimit_test.go:
//   - TestBuildAuthChain_DrivesIngressAuthFlow/rpm_exceeded_returns_429
//   - TestBuildAuthChain_TPMExceeded
//   - TestBuildAuthChain_RateLimitWindowRollover
//   - TestBuildAuthChain_RateLimitSilentlyDisabled
//   - TestBuildAuthChain_RateLimitContractRejected

func TestE2E_ProviderBudgetExceededTriggersFallback(t *testing.T) {
	redis := newRateLimitRedisMock()
	gates := providerctl.NewGateChain()
	gates.Register(providerctl.NewCombinedProviderGate(redis, []model.EffectivePolicy{
		testutil.BudgetPolicy("provider", "openai", 100),
	}))

	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	adapters.RegisterRequest("backup", chat.NewOpenAI())
	adapters.RegisterResponse("backup", chat.NewOpenAI())

	var primaryCalls int
	var backupCalls int

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer primary.Close()

	backup := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "backup ok"}}},
			"usage":   map[string]int{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7},
		})
	}))
	defer backup.Close()

	gateway := newIPv4TestServer(t, newBudgetFallbackGateway(primary.URL, backup.URL, gates, adapters))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after provider-budget fallback, got %d", resp.StatusCode)
	}
	if primaryCalls != 0 {
		t.Fatalf("expected over-budget provider not to be called, got %d calls", primaryCalls)
	}
	if backupCalls != 1 {
		t.Fatalf("expected exactly one backup call, got %d", backupCalls)
	}
	if resp.Header.Get("X-Provider") != "backup" {
		t.Fatalf("expected X-Provider=backup, got %q", resp.Header.Get("X-Provider"))
	}
}

func (m *rateLimitRedisMock) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}

func (m *rateLimitRedisMock) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *rateLimitRedisMock) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
