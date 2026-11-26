package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/runtime"
)

type Config struct {
	Gateways      []string
	MockAdmin     string
	RedisAddr     string
	Suite         string
	ReportDir     string
	AuthToken     string
	AuthKeyID     string
	HMACSecret    string
	BaselineRPM   int
	BaselineTPM   int
	BaselineQuota int64
	BaselineCC    int
}

type Result struct {
	Name     string `json:"name"`
	Passed   bool   `json:"passed"`
	Duration string `json:"duration"`
	Error    string `json:"error,omitempty"`
}

type Reporter struct {
	Results []Result `json:"results"`
}

type SuiteBaseline struct {
	RouteConfigs map[string]string
	TestKeyMeta  string
}

type suiteCase struct {
	name string
	run  func(context.Context, Config) Result
}

func main() {
	var cfg Config
	var gateways string

	flag.StringVar(&gateways, "gateways", "", "comma-separated gateway URLs")
	flag.StringVar(&cfg.MockAdmin, "mock-admin", "http://127.0.0.1:18080", "mock admin URL")
	flag.StringVar(&cfg.RedisAddr, "redis", "127.0.0.1:6379", "redis addr")
	flag.StringVar(&cfg.Suite, "suite", "p0", "suite name")
	flag.StringVar(&cfg.ReportDir, "report-dir", "reports/dist/latest", "report dir")
	flag.StringVar(&cfg.AuthToken, "auth-token", "", "optional gateway auth token")
	flag.StringVar(&cfg.AuthKeyID, "auth-key-id", "integration-test-key", "gateway internal key id used for Redis quota assertions")
	flag.StringVar(&cfg.HMACSecret, "hmac-secret", "dist-test-secret", "gateway HMAC secret used to find Redis keymeta entry")
	flag.IntVar(&cfg.BaselineRPM, "baseline-rpm", 1000, "baseline test key rpm limit")
	flag.IntVar(&cfg.BaselineTPM, "baseline-tpm", 500000, "baseline test key tpm limit")
	flag.Int64Var(&cfg.BaselineQuota, "baseline-quota", 0, "baseline test key quota_total")
	flag.IntVar(&cfg.BaselineCC, "baseline-cc", 50, "baseline test key concurrency")
	flag.Parse()

	if gateways == "" {
		fmt.Fprintln(os.Stderr, "-gateways required")
		os.Exit(1)
	}
	cfg.Gateways = strings.Split(gateways, ",")

	results := runSuite(context.Background(), cfg)
	if err := os.MkdirAll(cfg.ReportDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	body, _ := json.MarshalIndent(Reporter{Results: results}, "", "  ")
	_ = os.WriteFile(cfg.ReportDir+"/summary.json", body, 0o644)

	failed := false
	for _, r := range results {
		if r.Passed {
			fmt.Printf("[PASS] %s (%s)\n", r.Name, r.Duration)
		} else {
			fmt.Printf("[FAIL] %s: %s\n", r.Name, r.Error)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}

func runSuite(ctx context.Context, cfg Config) []Result {
	var cases []suiteCase
	switch cfg.Suite {
	case "p0":
		cases = []suiteCase{
			{name: "shared_rpm", run: testSharedRPM},
			{name: "shared_quota", run: testSharedQuota},
			{name: "shared_tpm", run: testSharedTPM},
			{name: "model_update_propagates_to_all_instances", run: testModelUpdatePropagatesToAllInstances},
			{name: "key_revoke_propagates_to_all_instances", run: testKeyRevokePropagatesToAllInstances},
			{name: "idempotency_across_instances", run: testIdempotencyAcrossInstances},
			{name: "cooling_across_instances", run: testCoolingAcrossInstances},
		}
	case "p1":
		cases = []suiteCase{
			{name: "quota_rollback_across_instances", run: testQuotaRollbackAcrossInstances},
			{name: "idempotent_replay_across_instances", run: testIdempotentReplayAcrossInstances},
			{name: "fallback_after_primary_cooling_across_instances", run: testFallbackAfterPrimaryCoolingAcrossInstances},
			{name: "mock_override_survives_periodic_refresh", run: testMockOverrideSurvivesPeriodicRefresh},
		}
	case "p2":
		cases = []suiteCase{
			{name: "idempotency_failure_allows_retry_across_instances", run: testIdempotencyFailureAllowsRetryAcrossInstances},
			{name: "fallback_model_across_instances", run: testFallbackModelAcrossInstances},
		}
	case "all":
		cases = []suiteCase{
			{name: "shared_rpm", run: testSharedRPM},
			{name: "shared_quota", run: testSharedQuota},
			{name: "shared_tpm", run: testSharedTPM},
			{name: "model_update_propagates_to_all_instances", run: testModelUpdatePropagatesToAllInstances},
			{name: "key_revoke_propagates_to_all_instances", run: testKeyRevokePropagatesToAllInstances},
			{name: "idempotency_across_instances", run: testIdempotencyAcrossInstances},
			{name: "cooling_across_instances", run: testCoolingAcrossInstances},
			{name: "quota_rollback_across_instances", run: testQuotaRollbackAcrossInstances},
			{name: "idempotent_replay_across_instances", run: testIdempotentReplayAcrossInstances},
			{name: "fallback_after_primary_cooling_across_instances", run: testFallbackAfterPrimaryCoolingAcrossInstances},
			{name: "mock_override_survives_periodic_refresh", run: testMockOverrideSurvivesPeriodicRefresh},
			{name: "idempotency_failure_allows_retry_across_instances", run: testIdempotencyFailureAllowsRetryAcrossInstances},
			{name: "fallback_model_across_instances", run: testFallbackModelAcrossInstances},
		}
	default:
		cases = []suiteCase{
			{name: "shared_rpm", run: testSharedRPM},
		}
	}

	baseline, err := captureSuiteBaseline(ctx, cfg)
	if err != nil {
		start := time.Now()
		return []Result{fail("suite_baseline_capture", start, err)}
	}

	results := make([]Result, 0, len(cases))
	for _, tc := range cases {
		start := time.Now()
		if err := prepareCase(ctx, cfg, baseline); err != nil {
			results = append(results, fail(tc.name, start, fmt.Errorf("case setup failed: %w", err)))
			continue
		}
		result := tc.run(ctx, cfg)
		if err := cleanupCase(ctx, cfg, baseline); err != nil {
			if result.Passed {
				result = fail(tc.name, start, fmt.Errorf("case cleanup failed: %w", err))
			} else {
				result.Error = result.Error + "; cleanup failed: " + err.Error()
			}
			result.Duration = time.Since(start).String()
		}
		results = append(results, result)
	}
	return results
}

func testSharedRPM(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "shared_rpm"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := updateTestKeyMeta(ctx, cfg, func(meta *model.KeyMeta) {
		meta.Policies = buildTestKeyPolicies(cfg.AuthKeyID, 1, cfg.BaselineTPM, 0, 0)
	}); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": 200,
	}); err != nil {
		return fail(name, start, err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	statuses := make([]int, 0, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			gw := cfg.Gateways[n%len(cfg.Gateways)]
			code, _ := doChat(gw, cfg.AuthToken, "gpt-4o", "", 16, "hello")
			mu.Lock()
			statuses = append(statuses, code)
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	okCount := 0
	rateLimitedCount := 0
	for _, status := range statuses {
		if status >= 200 && status < 300 {
			okCount++
			continue
		}
		if status == http.StatusTooManyRequests {
			rateLimitedCount++
		}
	}
	if okCount != 1 {
		return fail(name, start, fmt.Errorf("expected exactly 1 success with shared RPM limit, got %d statuses=%v", okCount, statuses))
	}
	if rateLimitedCount != len(statuses)-1 {
		return fail(name, start, fmt.Errorf("expected remaining requests to be 429, got statuses=%v", statuses))
	}
	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqs) != 1 {
		return fail(name, start, fmt.Errorf("expected exactly 1 upstream call with shared RPM limit, got %d", len(reqs)))
	}
	return pass(name, start)
}

func testSharedQuota(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "shared_quota"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := updateTestKeyMeta(ctx, cfg, func(meta *model.KeyMeta) {
		meta.Policies = buildTestKeyPolicies(cfg.AuthKeyID, cfg.BaselineRPM, cfg.BaselineTPM, 0, 16)
	}); err != nil {
		return fail(name, start, err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": 200,
		"latency_ms":  800,
		"usage": map[string]any{
			"prompt_tokens":     10,
			"completion_tokens": 20,
			"total_tokens":      30,
		},
	}); err != nil {
		return fail(name, start, err)
	}

	pendingKey := "gw2:quota:key:" + cfg.AuthKeyID + ":token:lifetime:pending"
	settledKey := "gw2:quota:key:" + cfg.AuthKeyID + ":token:lifetime:settled"
	_, _ = rdb.Del(ctx, pendingKey, settledKey).Result()

	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			gw := cfg.Gateways[i%len(cfg.Gateways)]
			code, _ := doChat(gw, cfg.AuthToken, "gpt-4o", fmt.Sprintf("quota-%d", i), 16, "hello")
			codes[i] = code
		}(i)
	}
	wg.Wait()

	successes := 0
	quotaLimited := 0
	for _, code := range codes {
		if code >= 200 && code < 300 {
			successes++
			continue
		}
		if code == http.StatusTooManyRequests {
			quotaLimited++
		}
	}
	if successes != 1 || quotaLimited != 1 {
		return fail(name, start, fmt.Errorf("expected one success and one 429 due to shared quota, got codes=%v", codes))
	}
	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqs) != 1 {
		return fail(name, start, fmt.Errorf("expected exactly 1 upstream call with shared quota, got %d", len(reqs)))
	}
	if err := waitQuotaSettled(ctx, rdb, pendingKey, settledKey, 0, 30, 2*time.Second); err != nil {
		return fail(name, start, err)
	}
	return pass(name, start)
}

func testSharedTPM(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "shared_tpm"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := updateTestKeyMeta(ctx, cfg, func(meta *model.KeyMeta) {
		meta.Policies = buildTestKeyPolicies(cfg.AuthKeyID, cfg.BaselineRPM, 80, 0, 0)
	}); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}

	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			gw := cfg.Gateways[i%len(cfg.Gateways)]
			code, _ := doChat(gw, cfg.AuthToken, "gpt-4o", fmt.Sprintf("tpm-%d", i), 60, "tpm")
			codes[i] = code
		}(i)
	}
	wg.Wait()

	successes := 0
	tpmLimited := 0
	for _, code := range codes {
		if code >= 200 && code < 300 {
			successes++
			continue
		}
		if code == http.StatusTooManyRequests {
			tpmLimited++
		}
	}
	if successes != 1 || tpmLimited != 1 {
		return fail(name, start, fmt.Errorf("expected one success and one 429 due to shared TPM, got codes=%v", codes))
	}
	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqs) != 1 {
		return fail(name, start, fmt.Errorf("expected exactly 1 upstream call with shared TPM limit, got %d", len(reqs)))
	}
	return pass(name, start)
}

func testCoolingAcrossInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "cooling_across_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := deleteMockRequests(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": http.StatusTooManyRequests,
	}); err != nil {
		return fail(name, start, err)
	}

	firstCode, _ := doChat(cfg.Gateways[0], cfg.AuthToken, "gpt-4o", "cooling-first", 16, "trigger cooling")
	reqsAfterFirst, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqsAfterFirst) != 1 {
		return fail(name, start, fmt.Errorf("expected first request to hit upstream once, got %d", len(reqsAfterFirst)))
	}
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()
	coolingKey := "gw:key_cooling:openai-key-001"
	if err := waitCoolingKey(ctx, rdb, coolingKey, 2*time.Second); err != nil {
		return fail(name, start, err)
	}
	time.Sleep(150 * time.Millisecond)

	secondCode, secondBody := doChat(cfg.Gateways[1%len(cfg.Gateways)], cfg.AuthToken, "gpt-4o", "cooling-second", 16, "should avoid cooled key")
	reqsAfterSecond, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqsAfterSecond) != 1 {
		return fail(name, start, fmt.Errorf("expected cooled second request to avoid upstream, got %d upstream calls", len(reqsAfterSecond)))
	}
	if secondCode != http.StatusServiceUnavailable {
		return fail(name, start, fmt.Errorf("expected second request to fail fast with 503 after shared cooling, got first=%d second=%d", firstCode, secondCode))
	}
	if got := parseErrorCode(secondBody); got != "no_available_provider" {
		return fail(name, start, fmt.Errorf("expected second request error code no_available_provider after shared cooling, got %q body=%s", got, strings.TrimSpace(string(secondBody))))
	}
	return pass(name, start)
}

func testModelUpdatePropagatesToAllInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "model_update_propagates_to_all_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}

	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	originalRoute, err := getRouteConfig(ctx, rdb, "gpt-4o")
	if err != nil {
		return fail(name, start, err)
	}
	defer func() {
		_ = putRouteConfig(context.Background(), rdb, "gpt-4o", originalRoute)
		_ = publishConfigUpdate(context.Background(), rdb, runtime.UpdateMessage{Type: "model_update", ModelID: "gpt-4o"})
		time.Sleep(150 * time.Millisecond)
	}()

	updatedRoute := originalRoute
	updatedRoute.Providers = cloneRouteEntries(originalRoute.Providers)
	if len(updatedRoute.Providers) == 0 {
		return fail(name, start, fmt.Errorf("route gpt-4o has no providers"))
	}
	const propagatedModel = "gpt-4o-propagated"
	updatedRoute.Providers[0].UpstreamModel = propagatedModel
	if err := putRouteConfig(ctx, rdb, "gpt-4o", updatedRoute); err != nil {
		return fail(name, start, err)
	}
	if err := publishConfigUpdate(ctx, rdb, runtime.UpdateMessage{Type: "model_update", ModelID: "gpt-4o"}); err != nil {
		return fail(name, start, err)
	}
	if err := setMockScenario(cfg, "openai", propagatedModel, map[string]any{
		"provider":    "openai",
		"model":       propagatedModel,
		"mode":        "chat",
		"status_code": 200,
	}); err != nil {
		return fail(name, start, err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if err := deleteMockRequests(cfg); err != nil {
			return fail(name, start, err)
		}

		allOK := true
		for i, gw := range cfg.Gateways {
			code, _ := doChat(gw, cfg.AuthToken, "gpt-4o", fmt.Sprintf("model-update-%d", i), 16, "use updated upstream model")
			if code < 200 || code >= 300 {
				allOK = false
				break
			}
		}
		if !allOK {
			time.Sleep(120 * time.Millisecond)
			continue
		}

		reqs, err := fetchMockRequests(cfg)
		if err != nil {
			return fail(name, start, err)
		}
		if len(reqs) != len(cfg.Gateways) {
			time.Sleep(120 * time.Millisecond)
			continue
		}

		propagated := true
		for _, req := range reqs {
			modelName, _ := req["model"].(string)
			if modelName != propagatedModel {
				propagated = false
				break
			}
		}
		if propagated {
			return pass(name, start)
		}
		time.Sleep(120 * time.Millisecond)
	}

	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	return fail(name, start, fmt.Errorf("model update did not propagate to all instances, requests=%v", reqs))
}

func testKeyRevokePropagatesToAllInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "key_revoke_propagates_to_all_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}

	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	originalMeta, err := getTestKeyMeta(ctx, cfg, rdb)
	if err != nil {
		return fail(name, start, err)
	}
	defer func() {
		_ = putTestKeyMeta(context.Background(), cfg, rdb, originalMeta)
		_ = publishConfigUpdate(context.Background(), rdb, runtime.UpdateMessage{Type: "key_update", KeyHash: testKeyHash(cfg)})
		time.Sleep(150 * time.Millisecond)
	}()

	revoked := originalMeta
	revoked.Status = model.KeyStatusRevoked
	if err := putTestKeyMeta(ctx, cfg, rdb, revoked); err != nil {
		return fail(name, start, err)
	}
	if err := publishSecurityUpdate(ctx, rdb, runtime.UpdateMessage{Type: "key_revoke", KeyHash: testKeyHash(cfg)}); err != nil {
		return fail(name, start, err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		allRevoked := true
		for i, gw := range cfg.Gateways {
			code, _ := doChat(gw, cfg.AuthToken, "gpt-4o", fmt.Sprintf("revoke-%d", i), 16, "expect revoked")
			if code != http.StatusUnauthorized {
				allRevoked = false
				break
			}
		}
		if allRevoked {
			return pass(name, start)
		}
		time.Sleep(120 * time.Millisecond)
	}
	return fail(name, start, fmt.Errorf("revoked key did not propagate to all instances before timeout"))
}

func testIdempotencyAcrossInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "idempotency_across_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := deleteMockRequests(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": 200,
		"latency_ms":  700,
	}); err != nil {
		return fail(name, start, err)
	}

	idemKey := fmt.Sprintf("idem-%d", time.Now().UnixNano())
	var firstCode int
	var firstBody []byte
	done := make(chan struct{})
	go func() {
		defer close(done)
		firstCode, firstBody = doChat(cfg.Gateways[0], cfg.AuthToken, "gpt-4o", idemKey, 16, "hello")
	}()
	time.Sleep(100 * time.Millisecond)
	secondCode, secondBody := doChat(cfg.Gateways[1%len(cfg.Gateways)], cfg.AuthToken, "gpt-4o", idemKey, 16, "hello")
	<-done

	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqs) != 1 {
		return fail(name, start, fmt.Errorf("expected exactly 1 upstream call, got %d", len(reqs)))
	}

	if firstCode < 200 || firstCode >= 300 {
		return fail(name, start, fmt.Errorf("expected first request to succeed, got code=%d body=%s", firstCode, strings.TrimSpace(string(firstBody))))
	}
	if secondCode != http.StatusConflict {
		return fail(name, start, fmt.Errorf("expected second in-flight duplicate to return 409, got code=%d body=%s", secondCode, strings.TrimSpace(string(secondBody))))
	}
	if got := parseErrorCode(secondBody); got != "idempotency_conflict" {
		return fail(name, start, fmt.Errorf("expected second duplicate error code idempotency_conflict, got %q body=%s", got, strings.TrimSpace(string(secondBody))))
	}
	return pass(name, start)
}

func testQuotaRollbackAcrossInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "quota_rollback_across_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := updateTestKeyMeta(ctx, cfg, func(meta *model.KeyMeta) {
		meta.Policies = buildTestKeyPolicies(cfg.AuthKeyID, cfg.BaselineRPM, cfg.BaselineTPM, 0, 25)
	}); err != nil {
		return fail(name, start, err)
	}

	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()
	pendingKey := "gw2:quota:key:" + cfg.AuthKeyID + ":token:lifetime:pending"
	settledKey := "gw2:quota:key:" + cfg.AuthKeyID + ":token:lifetime:settled"
	_, _ = rdb.Del(ctx, pendingKey, settledKey).Result()

	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := deleteMockRequests(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": http.StatusServiceUnavailable,
	}); err != nil {
		return fail(name, start, err)
	}

	firstCode, firstBody, _ := doChatDetailed(cfg.Gateways[0], cfg.AuthToken, "gpt-4o", "quota-rollback-fail", 16, "quota rollback")
	if firstCode != http.StatusBadGateway {
		return fail(name, start, fmt.Errorf("expected first upstream failure to surface as 502, got code=%d body=%s", firstCode, strings.TrimSpace(string(firstBody))))
	}
	if got := parseErrorCode(firstBody); got != "upstream_unavailable" {
		return fail(name, start, fmt.Errorf("expected first failure code upstream_unavailable, got %q body=%s", got, strings.TrimSpace(string(firstBody))))
	}
	if err := waitQuotaSettled(ctx, rdb, pendingKey, settledKey, 0, 0, 2*time.Second); err != nil {
		return fail(name, start, err)
	}

	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": 200,
		"usage": map[string]any{
			"prompt_tokens":     3,
			"completion_tokens": 7,
			"total_tokens":      10,
		},
	}); err != nil {
		return fail(name, start, err)
	}

	secondCode, secondBody, _ := doChatDetailed(cfg.Gateways[1%len(cfg.Gateways)], cfg.AuthToken, "gpt-4o", "quota-rollback-success", 16, "quota recovery")
	if secondCode < 200 || secondCode >= 300 {
		return fail(name, start, fmt.Errorf("expected second request to succeed after quota rollback, got code=%d body=%s", secondCode, strings.TrimSpace(string(secondBody))))
	}
	if err := waitQuotaSettled(ctx, rdb, pendingKey, settledKey, 0, 10, 2*time.Second); err != nil {
		return fail(name, start, err)
	}

	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqs) != 2 {
		return fail(name, start, fmt.Errorf("expected exactly 2 upstream calls across failure+recovery, got %d", len(reqs)))
	}
	return pass(name, start)
}

func testIdempotentReplayAcrossInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "idempotent_replay_across_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := deleteMockRequests(cfg); err != nil {
		return fail(name, start, err)
	}

	idemKey := fmt.Sprintf("idem-replay-%d", time.Now().UnixNano())
	firstCode, firstBody, _ := doChatDetailed(cfg.Gateways[0], cfg.AuthToken, "gpt-4o", idemKey, 16, "replay me")
	if firstCode < 200 || firstCode >= 300 {
		return fail(name, start, fmt.Errorf("expected first request to succeed, got code=%d body=%s", firstCode, strings.TrimSpace(string(firstBody))))
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		code, body, headers := doChatDetailed(cfg.Gateways[1%len(cfg.Gateways)], cfg.AuthToken, "gpt-4o", idemKey, 16, "replay me")
		if code == http.StatusConflict {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if code != http.StatusOK {
			return fail(name, start, fmt.Errorf("expected replay to return 200 once cached, got code=%d body=%s", code, strings.TrimSpace(string(body))))
		}
		if headers.Get("X-Idempotent-Replayed") != "true" {
			return fail(name, start, fmt.Errorf("expected replay header X-Idempotent-Replayed=true, got %q", headers.Get("X-Idempotent-Replayed")))
		}
		if strings.TrimSpace(string(body)) != strings.TrimSpace(string(firstBody)) {
			return fail(name, start, fmt.Errorf("expected replay body to match first response\nfirst=%s\nreplay=%s", strings.TrimSpace(string(firstBody)), strings.TrimSpace(string(body))))
		}
		reqs, err := fetchMockRequests(cfg)
		if err != nil {
			return fail(name, start, err)
		}
		if len(reqs) != 1 {
			return fail(name, start, fmt.Errorf("expected replay not to reach upstream again, got %d upstream calls", len(reqs)))
		}
		return pass(name, start)
	}

	return fail(name, start, fmt.Errorf("replay response did not become available before timeout"))
}

func testFallbackAfterPrimaryCoolingAcrossInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "fallback_after_primary_cooling_across_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := deleteMockRequests(cfg); err != nil {
		return fail(name, start, err)
	}

	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	originalRoute, err := getRouteConfig(ctx, rdb, "gpt-4o")
	if err != nil {
		return fail(name, start, err)
	}
	defer func() {
		_ = putRouteConfig(context.Background(), rdb, "gpt-4o", originalRoute)
		_ = publishConfigUpdate(context.Background(), rdb, runtime.UpdateMessage{Type: "model_update", ModelID: "gpt-4o"})
		time.Sleep(150 * time.Millisecond)
	}()

	updatedRoute := originalRoute
	updatedRoute.Providers = []configsync.RouteEntry{
		{
			ProviderID:    "openai",
			UpstreamModel: "gpt-4o",
			Priority:      1,
			Weight:        100,
			Status:        "active",
		},
		{
			ProviderID:    "anthropic",
			UpstreamModel: "claude-haiku-4-5-20251001",
			Priority:      2,
			Weight:        100,
			Status:        "active",
		},
	}
	if err := putRouteConfig(ctx, rdb, "gpt-4o", updatedRoute); err != nil {
		return fail(name, start, err)
	}
	if err := publishConfigUpdate(ctx, rdb, runtime.UpdateMessage{Type: "model_update", ModelID: "gpt-4o"}); err != nil {
		return fail(name, start, err)
	}
	time.Sleep(150 * time.Millisecond)

	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": http.StatusTooManyRequests,
	}); err != nil {
		return fail(name, start, err)
	}
	if err := setMockScenario(cfg, "anthropic", "claude-haiku-4-5-20251001", map[string]any{
		"provider":    "anthropic",
		"model":       "claude-haiku-4-5-20251001",
		"mode":        "chat",
		"status_code": 200,
	}); err != nil {
		return fail(name, start, err)
	}

	firstCode, firstBody, _ := doChatDetailed(cfg.Gateways[0], cfg.AuthToken, "gpt-4o", "fallback-cooling-1", 16, "fallback please")
	if firstCode < 200 || firstCode >= 300 {
		return fail(name, start, fmt.Errorf("expected first request to succeed via backup provider, got code=%d body=%s", firstCode, strings.TrimSpace(string(firstBody))))
	}
	if err := waitCoolingKey(ctx, rdb, "gw:key_cooling:openai-key-001", 2*time.Second); err != nil {
		return fail(name, start, err)
	}

	secondCode, secondBody, _ := doChatDetailed(cfg.Gateways[1%len(cfg.Gateways)], cfg.AuthToken, "gpt-4o", "fallback-cooling-2", 16, "fallback again")
	if secondCode < 200 || secondCode >= 300 {
		return fail(name, start, fmt.Errorf("expected second request to bypass cooled primary and succeed via backup, got code=%d body=%s", secondCode, strings.TrimSpace(string(secondBody))))
	}

	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqs) != 3 {
		return fail(name, start, fmt.Errorf("expected first request to hit openai+anthropic and second to hit anthropic only, got total=%d", len(reqs)))
	}
	openaiCalls := countMockRequests(reqs, "openai", "gpt-4o")
	anthropicCalls := countMockRequests(reqs, "anthropic", "claude-haiku-4-5-20251001")
	if openaiCalls != 1 || anthropicCalls != 2 {
		return fail(name, start, fmt.Errorf("expected openai=1 anthropic=2 calls, got openai=%d anthropic=%d requests=%v", openaiCalls, anthropicCalls, reqs))
	}
	return pass(name, start)
}

func testMockOverrideSurvivesPeriodicRefresh(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "mock_override_survives_periodic_refresh"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := deleteMockRequests(cfg); err != nil {
		return fail(name, start, err)
	}

	// ConfigSubscriber periodic refresh runs every 30s. If mock overrides are lost,
	// this request will stop reaching mockllm after the refresh window elapses.
	time.Sleep(31 * time.Second)

	code, body, _ := doChatDetailed(cfg.Gateways[0], cfg.AuthToken, "gpt-4o", "mock-refresh-check", 16, "still mocked?")
	if code < 200 || code >= 300 {
		return fail(name, start, fmt.Errorf("expected request after periodic refresh to still succeed via mock, got code=%d body=%s", code, strings.TrimSpace(string(body))))
	}
	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	if len(reqs) != 1 {
		return fail(name, start, fmt.Errorf("expected exactly 1 mock request after periodic refresh, got %d", len(reqs)))
	}
	if provider, _ := reqs[0]["provider"].(string); provider != "openai" {
		return fail(name, start, fmt.Errorf("expected request after refresh to reach openai mock, got provider=%q request=%v", provider, reqs[0]))
	}
	return pass(name, start)
}

func testIdempotencyFailureAllowsRetryAcrossInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "idempotency_failure_allows_retry_across_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := deleteMockRequests(cfg); err != nil {
		return fail(name, start, err)
	}

	idemKey := fmt.Sprintf("idem-fail-retry-%d", time.Now().UnixNano())
	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": http.StatusServiceUnavailable,
	}); err != nil {
		return fail(name, start, err)
	}

	firstCode, firstBody, _ := doChatDetailed(cfg.Gateways[0], cfg.AuthToken, "gpt-4o", idemKey, 16, "retry after failure")
	if firstCode != http.StatusBadGateway {
		return fail(name, start, fmt.Errorf("expected first failed request to surface as 502, got code=%d body=%s", firstCode, strings.TrimSpace(string(firstBody))))
	}
	if got := parseErrorCode(firstBody); got != "upstream_unavailable" {
		return fail(name, start, fmt.Errorf("expected first failure code upstream_unavailable, got %q body=%s", got, strings.TrimSpace(string(firstBody))))
	}

	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": 200,
	}); err != nil {
		return fail(name, start, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		code, body, _ := doChatDetailed(cfg.Gateways[1%len(cfg.Gateways)], cfg.AuthToken, "gpt-4o", idemKey, 16, "retry after failure")
		if code == http.StatusConflict {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if code < 200 || code >= 300 {
			return fail(name, start, fmt.Errorf("expected retry to succeed after idempotency failure marker cleared, got code=%d body=%s", code, strings.TrimSpace(string(body))))
		}
		reqs, err := fetchMockRequests(cfg)
		if err != nil {
			return fail(name, start, err)
		}
		if len(reqs) != 2 {
			return fail(name, start, fmt.Errorf("expected failed request and retry to both reach upstream, got %d upstream calls", len(reqs)))
		}
		return pass(name, start)
	}

	return fail(name, start, fmt.Errorf("retry did not become available before timeout"))
}

func testFallbackModelAcrossInstances(ctx context.Context, cfg Config) Result {
	start := time.Now()
	const name = "fallback_model_across_instances"

	if err := resetGatewayState(ctx, cfg); err != nil {
		return fail(name, start, err)
	}
	if err := resetMock(cfg); err != nil {
		return fail(name, start, err)
	}
	if err := deleteMockRequests(cfg); err != nil {
		return fail(name, start, err)
	}

	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	originalRoute, err := getRouteConfig(ctx, rdb, "gpt-4o")
	if err != nil {
		return fail(name, start, err)
	}
	defer func() {
		_ = putRouteConfig(context.Background(), rdb, "gpt-4o", originalRoute)
		_ = publishConfigUpdate(context.Background(), rdb, runtime.UpdateMessage{Type: "model_update", ModelID: "gpt-4o"})
		time.Sleep(150 * time.Millisecond)
	}()

	updatedRoute := originalRoute
	updatedRoute.Providers = []configsync.RouteEntry{
		{
			ProviderID:    "openai",
			UpstreamModel: "gpt-4o",
			Priority:      1,
			Weight:        100,
			Status:        "active",
		},
	}
	updatedRoute.FallbackModel = "gpt-4o-mini"
	if err := putRouteConfig(ctx, rdb, "gpt-4o", updatedRoute); err != nil {
		return fail(name, start, err)
	}
	if err := publishConfigUpdate(ctx, rdb, runtime.UpdateMessage{Type: "model_update", ModelID: "gpt-4o"}); err != nil {
		return fail(name, start, err)
	}
	time.Sleep(150 * time.Millisecond)

	if err := setMockScenario(cfg, "openai", "gpt-4o", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o",
		"mode":        "chat",
		"status_code": http.StatusServiceUnavailable,
	}); err != nil {
		return fail(name, start, err)
	}
	if err := setMockScenario(cfg, "openai", "gpt-4o-mini", map[string]any{
		"provider":    "openai",
		"model":       "gpt-4o-mini",
		"mode":        "chat",
		"status_code": 200,
	}); err != nil {
		return fail(name, start, err)
	}

	for i, gw := range cfg.Gateways[:min(len(cfg.Gateways), 2)] {
		code, body, headers := doChatDetailed(gw, cfg.AuthToken, "gpt-4o", fmt.Sprintf("fallback-model-%d", i), 16, "fallback model")
		if code < 200 || code >= 300 {
			return fail(name, start, fmt.Errorf("expected fallback model request to succeed on gateway %d, got code=%d body=%s", i, code, strings.TrimSpace(string(body))))
		}
		if headers.Get("X-Model-ID") != "gpt-4o-mini" {
			return fail(name, start, fmt.Errorf("expected gateway %d to route to fallback model gpt-4o-mini, got X-Model-ID=%q", i, headers.Get("X-Model-ID")))
		}
		if headers.Get("X-Provider") != "openai" {
			return fail(name, start, fmt.Errorf("expected gateway %d to stay on provider openai for fallback model, got X-Provider=%q", i, headers.Get("X-Provider")))
		}
	}

	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return fail(name, start, err)
	}
	primaryCalls := countMockRequests(reqs, "openai", "gpt-4o")
	fallbackCalls := countMockRequests(reqs, "openai", "gpt-4o-mini")
	if primaryCalls != 2 || fallbackCalls != 2 {
		return fail(name, start, fmt.Errorf("expected each request to try primary gpt-4o then fallback gpt-4o-mini, got primary=%d fallback=%d requests=%v", primaryCalls, fallbackCalls, reqs))
	}
	return pass(name, start)
}

func doChat(baseURL, authToken, model, idemKey string, maxTokens int, prompt string) (int, []byte) {
	code, body, _ := doChatDetailed(baseURL, authToken, model, idemKey, maxTokens, prompt)
	return code, body
}

func doChatDetailed(baseURL, authToken, model, idemKey string, maxTokens int, prompt string) (int, []byte, http.Header) {
	if maxTokens <= 0 {
		maxTokens = 16
	}
	if prompt == "" {
		prompt = "hello"
	}
	body := map[string]any{
		"model":      model,
		"max_tokens": maxTokens,
		"messages": []map[string]any{
			{"role": "user", "content": prompt},
		},
	}
	reqBody, _ := json.Marshal(body)

	req, _ := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+"/v1/chat/completions", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}

	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, []byte(err.Error()), nil
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, respBody, resp.Header.Clone()
}

func resetMock(cfg Config) error {
	req, _ := http.NewRequest(http.MethodPost, strings.TrimRight(cfg.MockAdmin, "/")+"/admin/reset", nil)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("reset mock status=%d", resp.StatusCode)
	}
	return nil
}

func deleteMockRequests(cfg Config) error {
	req, _ := http.NewRequest(http.MethodDelete, strings.TrimRight(cfg.MockAdmin, "/")+"/admin/requests", nil)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("delete requests status=%d", resp.StatusCode)
	}
	return nil
}

func setMockScenario(cfg Config, provider, model string, payload map[string]any) error {
	body, _ := json.Marshal(payload)
	url := fmt.Sprintf("%s/admin/scenarios/%s/%s", strings.TrimRight(cfg.MockAdmin, "/"), provider, model)
	req, _ := http.NewRequest(http.MethodPut, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("set scenario status=%d", resp.StatusCode)
	}
	return nil
}

func fetchMockRequests(cfg Config) ([]map[string]any, error) {
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(strings.TrimRight(cfg.MockAdmin, "/") + "/admin/requests")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var out []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func countMockRequests(reqs []map[string]any, provider, modelName string) int {
	count := 0
	for _, req := range reqs {
		gotProvider, _ := req["provider"].(string)
		gotModel, _ := req["model"].(string)
		if gotProvider == provider && gotModel == modelName {
			count++
		}
	}
	return count
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func parseErrorCode(body []byte) string {
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	return payload.Error.Code
}

func captureSuiteBaseline(ctx context.Context, cfg Config) (*SuiteBaseline, error) {
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	routes, err := rdb.HGetAll(ctx, configsync.KeyRoutes).Result()
	if err != nil {
		return nil, err
	}
	testKeyMeta, err := rdb.HGet(ctx, configsync.KeyKeymeta, testKeyHash(cfg)).Result()
	if err != nil {
		return nil, err
	}
	return &SuiteBaseline{
		RouteConfigs: routes,
		TestKeyMeta:  testKeyMeta,
	}, nil
}

func prepareCase(ctx context.Context, cfg Config, baseline *SuiteBaseline) error {
	return restoreAndVerifyBaseline(ctx, cfg, baseline)
}

func cleanupCase(ctx context.Context, cfg Config, baseline *SuiteBaseline) error {
	return restoreAndVerifyBaseline(ctx, cfg, baseline)
}

func restoreAndVerifyBaseline(ctx context.Context, cfg Config, baseline *SuiteBaseline) error {
	if err := checkHarnessReady(ctx, cfg); err != nil {
		return err
	}

	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	if err := restoreRouteConfigs(ctx, cfg, rdb, baseline.RouteConfigs); err != nil {
		return err
	}
	if err := restoreTestKeyMetaRaw(ctx, cfg, rdb, baseline.TestKeyMeta); err != nil {
		return err
	}
	if err := resetGatewayRuntime(cfg); err != nil {
		return err
	}
	if err := clearEphemeralRedisState(ctx, rdb); err != nil {
		return err
	}
	if err := resetMock(cfg); err != nil {
		return err
	}
	if err := deleteMockRequests(cfg); err != nil {
		return err
	}
	return verifyBaselineState(ctx, cfg, rdb, baseline)
}

func checkHarnessReady(ctx context.Context, cfg Config) error {
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()
	if err := rdb.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis not ready: %w", err)
	}

	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(strings.TrimRight(cfg.MockAdmin, "/") + "/admin/state")
	if err != nil {
		return fmt.Errorf("mock admin not ready: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("mock admin status=%d", resp.StatusCode)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	for _, gw := range cfg.Gateways {
		resp, err := client.Get(strings.TrimRight(gw, "/") + "/health")
		if err != nil {
			return fmt.Errorf("gateway not ready %s: %w", gw, err)
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("gateway health status=%d for %s", resp.StatusCode, gw)
		}
	}
	return nil
}

func restoreRouteConfigs(ctx context.Context, cfg Config, rdb *redis.Client, routes map[string]string) error {
	currentRoutes, err := rdb.HGetAll(ctx, configsync.KeyRoutes).Result()
	if err != nil {
		return err
	}
	if err := rdb.Del(ctx, configsync.KeyRoutes).Err(); err != nil {
		return err
	}
	if len(routes) > 0 {
		fields := make(map[string]any, len(routes))
		for modelID, raw := range routes {
			fields[modelID] = raw
		}
		if err := rdb.HSet(ctx, configsync.KeyRoutes, fields).Err(); err != nil {
			return err
		}
	}

	modelIDSet := make(map[string]struct{}, len(currentRoutes)+len(routes))
	for modelID := range currentRoutes {
		modelIDSet[modelID] = struct{}{}
	}
	for modelID := range routes {
		modelIDSet[modelID] = struct{}{}
	}
	modelIDs := make([]string, 0, len(modelIDSet))
	for modelID := range modelIDSet {
		modelIDs = append(modelIDs, modelID)
	}
	sort.Strings(modelIDs)
	for _, modelID := range modelIDs {
		if err := publishConfigUpdate(ctx, rdb, runtime.UpdateMessage{Type: "model_update", ModelID: modelID}); err != nil {
			return err
		}
	}
	if len(modelIDs) > 0 {
		time.Sleep(200 * time.Millisecond)
	}
	return nil
}

func restoreTestKeyMetaRaw(ctx context.Context, cfg Config, rdb *redis.Client, raw string) error {
	if err := rdb.HSet(ctx, configsync.KeyKeymeta, testKeyHash(cfg), raw).Err(); err != nil {
		return err
	}
	if err := publishConfigUpdate(ctx, rdb, runtime.UpdateMessage{Type: "key_update", KeyHash: testKeyHash(cfg)}); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

func clearEphemeralRedisState(ctx context.Context, rdb *redis.Client) error {
	patterns := []string{
		"gw:rpm:key:*",
		"gw:rpm:tenant:*",
		"gw:rpm:org:*",
		"gw:rpm:model:*",
		"gw:rpm:upstream_key:*",
		"gw:tpm:key:*",
		"gw2:rl:*",
		"gw2:quota:*",
		"gw2:cc:*",
		"gw2:req:*",
		"gw2:idempotent:*",
		"gw:key_cooling:*",
		"gw2:budget:*",
		"gw:abuse:*",
		"gw:block:ip:*",
	}
	for _, pattern := range patterns {
		if err := deleteRedisPattern(ctx, rdb, pattern); err != nil {
			return err
		}
	}
	return nil
}

func deleteRedisPattern(ctx context.Context, rdb *redis.Client, pattern string) error {
	var cursor uint64
	for {
		keys, next, err := rdb.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := rdb.Del(ctx, keys...).Err(); err != nil {
				return err
			}
		}
		cursor = next
		if cursor == 0 {
			return nil
		}
	}
}

func verifyBaselineState(ctx context.Context, cfg Config, rdb *redis.Client, baseline *SuiteBaseline) error {
	if err := verifyRouteConfigs(ctx, rdb, baseline.RouteConfigs); err != nil {
		return err
	}
	if err := verifyTestKeyMeta(ctx, cfg, rdb, baseline.TestKeyMeta); err != nil {
		return err
	}
	if err := verifyNoEphemeralRedisState(ctx, rdb); err != nil {
		return err
	}
	reqs, err := fetchMockRequests(cfg)
	if err != nil {
		return err
	}
	if len(reqs) != 0 {
		return fmt.Errorf("mock request history not empty after restore: %v", reqs)
	}
	return nil
}

func verifyRouteConfigs(ctx context.Context, rdb *redis.Client, baseline map[string]string) error {
	current, err := rdb.HGetAll(ctx, configsync.KeyRoutes).Result()
	if err != nil {
		return err
	}
	want, err := decodeRouteConfigMap(baseline)
	if err != nil {
		return err
	}
	got, err := decodeRouteConfigMap(current)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("route config baseline mismatch after restore: got=%v want=%v", got, want)
	}
	return nil
}

func decodeRouteConfigMap(raw map[string]string) (map[string]configsync.RouteConfig, error) {
	out := make(map[string]configsync.RouteConfig, len(raw))
	for modelID, body := range raw {
		var route configsync.RouteConfig
		if err := json.Unmarshal([]byte(body), &route); err != nil {
			return nil, fmt.Errorf("decode route %s: %w", modelID, err)
		}
		out[modelID] = route
	}
	return out, nil
}

func verifyTestKeyMeta(ctx context.Context, cfg Config, rdb *redis.Client, baselineRaw string) error {
	var want model.KeyMeta
	if err := json.Unmarshal([]byte(baselineRaw), &want); err != nil {
		return err
	}
	got, err := getTestKeyMeta(ctx, cfg, rdb)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("test key meta baseline mismatch after restore: got=%+v want=%+v", got, want)
	}
	return nil
}

func verifyNoEphemeralRedisState(ctx context.Context, rdb *redis.Client) error {
	patterns := []string{
		"gw2:rl:*",
		"gw2:quota:*",
		"gw2:cc:*",
		"gw2:req:*",
		"gw2:idempotent:*",
		"gw:key_cooling:*",
		"gw2:budget:*",
		"gw:abuse:*",
		"gw:block:ip:*",
	}
	for _, pattern := range patterns {
		keys, err := rdb.Keys(ctx, pattern).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			return fmt.Errorf("ephemeral redis keys still present for pattern %s: %v", pattern, keys)
		}
	}
	return nil
}

func resetGatewayState(ctx context.Context, cfg Config) error {
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	if err := resetGatewayRuntime(cfg); err != nil {
		return err
	}
	if err := clearEphemeralRedisState(ctx, rdb); err != nil {
		return err
	}

	return updateTestKeyMeta(ctx, cfg, func(meta *model.KeyMeta) {
		meta.Status = model.KeyStatusActive
		meta.SchemaVersion = model.PolicySchemaVersion
		meta.Policies = buildTestKeyPolicies(cfg.AuthKeyID, cfg.BaselineRPM, cfg.BaselineTPM, cfg.BaselineCC, int64(cfg.BaselineQuota))
	})
}

func resetGatewayRuntime(cfg Config) error {
	client := &http.Client{Timeout: 5 * time.Second}
	for _, gw := range cfg.Gateways {
		adminURL, err := gatewayAdminURL(gw)
		if err != nil {
			return err
		}
		req, _ := http.NewRequest(http.MethodPost, adminURL+"/test/reset-runtime", nil)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("reset runtime status=%d for %s", resp.StatusCode, adminURL)
		}
	}
	return nil
}

func gatewayAdminURL(base string) (string, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		return "", err
	}
	host := u.Hostname()
	portText := u.Port()
	if portText == "" {
		if u.Scheme == "https" {
			portText = "443"
		} else {
			portText = "80"
		}
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return "", err
	}
	adminPort := port + 1000
	return fmt.Sprintf("%s://%s:%d", u.Scheme, host, adminPort), nil
}

func updateTestKeyMeta(ctx context.Context, cfg Config, mutate func(*model.KeyMeta)) error {
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()

	meta, err := getTestKeyMeta(ctx, cfg, rdb)
	if err != nil {
		return err
	}
	mutate(&meta)
	if err := putTestKeyMeta(ctx, cfg, rdb, meta); err != nil {
		return err
	}
	if err := publishConfigUpdate(ctx, rdb, runtime.UpdateMessage{Type: "key_update", KeyHash: testKeyHash(cfg)}); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

func buildTestKeyPolicies(keyID string, rpm, tpm, cc int, quota int64) []model.EffectivePolicy {
	policies := make([]model.EffectivePolicy, 0, 4)
	if rpm > 0 {
		policies = append(policies, model.EffectivePolicy{
			Version:         model.PolicySchemaVersion,
			PolicyID:        "disttest.key.rpm",
			PolicyType:      "rate_limit",
			ControlSemantic: "window_reject",
			SubjectSide:     "user",
			Metric:          "rpm",
			Scope:           "key",
			ScopeID:         keyID,
			Window:          "1m",
			LimitValue:      int64(rpm),
			RuntimeKeys: model.PolicyRuntimeKeys{
				Family:      "rl",
				CountSuffix: "key:{scope_id}:rpm:1m:{window_id}",
			},
		})
	}
	if tpm > 0 {
		policies = append(policies, model.EffectivePolicy{
			Version:         model.PolicySchemaVersion,
			PolicyID:        "disttest.key.tpm",
			PolicyType:      "rate_limit",
			ControlSemantic: "window_reject",
			SubjectSide:     "user",
			Metric:          "tpm",
			Scope:           "key",
			ScopeID:         keyID,
			Window:          "1m",
			LimitValue:      int64(tpm),
			RuntimeKeys: model.PolicyRuntimeKeys{
				Family:      "rl",
				CountSuffix: "key:{scope_id}:tpm:1m:{window_id}",
			},
		})
	}
	if cc > 0 {
		policies = append(policies, model.EffectivePolicy{
			Version:         model.PolicySchemaVersion,
			PolicyID:        "disttest.key.cc",
			PolicyType:      "concurrency",
			ControlSemantic: "lease",
			SubjectSide:     "user",
			Metric:          "cc",
			Scope:           "key",
			ScopeID:         keyID,
			LimitValue:      int64(cc),
			RuntimeKeys: model.PolicyRuntimeKeys{
				Family:      "cc",
				CountSuffix: "key:{scope_id}:cc:count",
				LeaseSuffix: "key:{scope_id}:cc:lease:{holder_id}",
			},
		})
	}
	if quota > 0 {
		policies = append(policies, model.EffectivePolicy{
			Version:         model.PolicySchemaVersion,
			PolicyID:        "disttest.key.quota",
			PolicyType:      "quota",
			ControlSemantic: "hard_cutoff",
			SubjectSide:     "user",
			Metric:          "token",
			Scope:           "key",
			ScopeID:         keyID,
			PeriodKind:      "lifetime",
			LimitValue:      quota,
			EnforcementMode: model.ParseEnforcementMode("hard_reject"),
			RuntimeKeys: model.PolicyRuntimeKeys{
				Family:        "quota",
				PendingSuffix: "key:{scope_id}:token:{period_id}:pending",
				SettledSuffix: "key:{scope_id}:token:{period_id}:settled",
			},
		})
	}
	return policies
}

func waitQuotaSettled(ctx context.Context, rdb *redis.Client, pendingKey, settledKey string, wantPending, wantSettled int64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		pending, perr := redisInt64(ctx, rdb, pendingKey)
		if perr != nil {
			return perr
		}
		settled, serr := redisInt64(ctx, rdb, settledKey)
		if serr != nil {
			return serr
		}
		if pending == wantPending && settled == wantSettled {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	pending, _ := redisInt64(ctx, rdb, pendingKey)
	settled, _ := redisInt64(ctx, rdb, settledKey)
	return fmt.Errorf("quota state did not settle to pending=%d settled=%d, got pending=%d settled=%d", wantPending, wantSettled, pending, settled)
}

func waitCoolingKey(ctx context.Context, rdb *redis.Client, key string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		val, err := rdb.Get(ctx, key).Result()
		if err != nil && err != redis.Nil {
			return err
		}
		if val != "" {
			pttl, err := rdb.PTTL(ctx, key).Result()
			if err != nil {
				return err
			}
			if pttl > 0 {
				return nil
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	val, _ := rdb.Get(ctx, key).Result()
	pttl, _ := rdb.PTTL(ctx, key).Result()
	return fmt.Errorf("cooling key %s not visible with positive ttl, val=%q pttl=%s", key, val, pttl)
}

func redisInt64(ctx context.Context, rdb *redis.Client, key string) (int64, error) {
	v, err := rdb.Get(ctx, key).Int64()
	if err == redis.Nil {
		return 0, nil
	}
	return v, err
}

func getTestKeyMeta(ctx context.Context, cfg Config, rdb *redis.Client) (model.KeyMeta, error) {
	raw, err := rdb.HGet(ctx, configsync.KeyKeymeta, testKeyHash(cfg)).Result()
	if err != nil {
		return model.KeyMeta{}, err
	}
	var meta model.KeyMeta
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return model.KeyMeta{}, err
	}
	return meta, nil
}

func putTestKeyMeta(ctx context.Context, cfg Config, rdb *redis.Client, meta model.KeyMeta) error {
	body, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return rdb.HSet(ctx, configsync.KeyKeymeta, testKeyHash(cfg), string(body)).Err()
}

func getRouteConfig(ctx context.Context, rdb *redis.Client, modelID string) (configsync.RouteConfig, error) {
	raw, err := rdb.HGet(ctx, configsync.KeyRoutes, modelID).Result()
	if err != nil {
		return configsync.RouteConfig{}, err
	}
	var route configsync.RouteConfig
	if err := json.Unmarshal([]byte(raw), &route); err != nil {
		return configsync.RouteConfig{}, err
	}
	return route, nil
}

func cloneRouteEntries(in []configsync.RouteEntry) []configsync.RouteEntry {
	if len(in) == 0 {
		return nil
	}
	out := make([]configsync.RouteEntry, len(in))
	copy(out, in)
	return out
}

func putRouteConfig(ctx context.Context, rdb *redis.Client, modelID string, route configsync.RouteConfig) error {
	body, err := json.Marshal(route)
	if err != nil {
		return err
	}
	return rdb.HSet(ctx, configsync.KeyRoutes, modelID, string(body)).Err()
}

func publishConfigUpdate(ctx context.Context, rdb *redis.Client, msg runtime.UpdateMessage) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return rdb.Publish(ctx, configsync.ChannelConfigUpdate, string(body)).Err()
}

func publishSecurityUpdate(ctx context.Context, rdb *redis.Client, msg runtime.UpdateMessage) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return rdb.Publish(ctx, configsync.ChannelSecurityUpdate, string(body)).Err()
}

func testKeyHash(cfg Config) string {
	mac := hmac.New(sha256.New, []byte(cfg.HMACSecret))
	mac.Write([]byte(cfg.AuthToken))
	return hex.EncodeToString(mac.Sum(nil))
}

func pass(name string, start time.Time) Result {
	return Result{Name: name, Passed: true, Duration: time.Since(start).String()}
}

func fail(name string, start time.Time, err error) Result {
	return Result{Name: name, Passed: false, Duration: time.Since(start).String(), Error: err.Error()}
}
