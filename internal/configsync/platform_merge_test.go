package configsync

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// 2026-05-26 #64 reproducer: production deployed gateway saw
// admindebug/state/platform return zero defaults across the board.
// Root cause: catalog_loader.go's old behavior was "Redis GET succeeded
// → use Redis verbatim", so a sparse JSON like the production state
// below silently buried the yaml-sourced defaults.
//
// Post-fix contract: per-field merge between Redis and defaults so
// admin-pushed sparse / bootstrap objects don't blanket-suppress yaml.

// productionSparseJSON mirrors the actual bytes captured from the
// production Redis gw:platform:config that triggered the incident.
// All non-trivial fields are zero; only schema_version / revision /
// container shapes carry non-zero values.
const productionSparseJSON = `{
  "schema_version": 1,
  "revision": 9,
  "platform_rpm": 0,
  "platform_cc": 0,
  "default_provider_strategy": "",
  "default_route_policy": {},
  "default_timeout_ms": 0,
  "stream_timeout_ms": 0,
  "first_token_timeout_ms": 0,
  "attempt_timeout_ms": 0,
  "max_body_size": 0,
  "max_fallback_depth": 0,
  "retry_budget": {},
  "auth": {},
  "auth_health": {},
  "disclosure_policy": {},
  "operational": {}
}`

// yamlDefaults mirrors a real production gateway.yaml platform: block.
// Same as cmd/gateway/wire_infra.go:254 builds from infra.PlatformDefaultsConfig.
func yamlDefaults() *PlatformConfig {
	return &PlatformConfig{
		PlatformRPM:             0, // yaml "0 = no limit" is intentional
		PlatformCC:              0,
		DefaultProviderStrategy: "latency_first",
		DefaultTimeout:          60000,
		StreamTimeout:           1800000,
		FirstTokenTimeout:       60000,
		StreamIdleTimeoutMs:     300000,
		AttemptTimeoutMs:        0, // yaml "0 = no per-attempt limit" semantic
		MaxBodySize:             10 * 1024 * 1024,
		MaxFallbackDepth:        2,
		SSEKeepaliveIntervalMs:  15000,
	}
}

// TestResolvePlatform_ProductionStateRepro is the headline incident
// reproducer. With the sparse Redis JSON above and a populated yaml
// defaults, the resolved config MUST show yaml values for the fields
// where Redis is zero+unreasonable (timeouts, max_body_size,
// default_provider_strategy) and KEEP Redis zero for fields whose 0
// carries semantic meaning (attempt_timeout, max_fallback_depth).
func TestResolvePlatform_ProductionStateRepro(t *testing.T) {
	var redis PlatformConfig
	if err := json.Unmarshal([]byte(productionSparseJSON), &redis); err != nil {
		t.Fatalf("test fixture parse: %v", err)
	}
	defaults := yamlDefaults()

	resolved, resolutions := ResolvePlatformWithDefaults(&redis, []byte(productionSparseJSON), defaults)
	if resolved == nil {
		t.Fatal("resolved must not be nil")
	}

	// Defaults-applied fields (Redis zero = unreasonable here):
	if resolved.DefaultTimeout != 60000 {
		t.Errorf("DefaultTimeout: got %d, want yaml default 60000 (Redis zero unreasonable for timeout)", resolved.DefaultTimeout)
	}
	if resolved.StreamTimeout != 1800000 {
		t.Errorf("StreamTimeout: got %d, want yaml default 1800000", resolved.StreamTimeout)
	}
	if resolved.FirstTokenTimeout != 60000 {
		t.Errorf("FirstTokenTimeout: got %d, want yaml default 60000", resolved.FirstTokenTimeout)
	}
	if resolved.MaxBodySize != 10*1024*1024 {
		t.Errorf("MaxBodySize: got %d, want yaml default 10MB", resolved.MaxBodySize)
	}
	if resolved.DefaultProviderStrategy != "latency_first" {
		t.Errorf("DefaultProviderStrategy: got %q, want yaml default 'latency_first'", resolved.DefaultProviderStrategy)
	}

	// Semantic-zero fields MUST NOT be replaced even though Redis is zero —
	// these encode meaningful policy choices when explicitly written to 0.
	// But wait — in the production state, the Redis JSON has these keys
	// EXPLICITLY set to 0. That's distinguishable from "absent" only via
	// the raw JSON key presence check. The fix's spec: if the field key
	// is present in Redis JSON, treat 0 as semantic; if absent, use default.
	// In this fixture all keys are present → semantic preservation wins.
	if resolved.AttemptTimeoutMs != 0 {
		t.Errorf("AttemptTimeoutMs: got %d, want 0 preserved (Redis explicitly set to 0 = no per-attempt limit semantic)", resolved.AttemptTimeoutMs)
	}
	if resolved.MaxFallbackDepth != 0 {
		t.Errorf("MaxFallbackDepth: got %d, want 0 preserved (Redis explicitly set to 0 = disable fallback semantic)", resolved.MaxFallbackDepth)
	}

	// Resolutions list must enumerate each defaulted field so the
	// diagnostic log explains *what* and *why*.
	defaulted := map[string]FieldResolution{}
	for _, r := range resolutions {
		if r.Source == "default" {
			defaulted[r.Field] = r
		}
	}
	for _, field := range []string{"DefaultTimeout", "StreamTimeout", "FirstTokenTimeout", "MaxBodySize", "DefaultProviderStrategy"} {
		if _, ok := defaulted[field]; !ok {
			t.Errorf("FieldResolution missing for defaulted field %s; resolutions=%+v", field, resolutions)
		}
	}
}

// TestResolvePlatform_AbsentVsExplicitZero distinguishes "field key
// missing in Redis JSON" (→ use default) from "field key present with
// zero" (→ preserve zero as semantic for fields where 0 has meaning).
// This is THE rule the fix relies on so semantic-0 fields don't get
// silently rewritten by bootstrap sparse objects.
func TestResolvePlatform_AbsentVsExplicitZero(t *testing.T) {
	// max_fallback_depth = 0 explicit → preserve.
	explicit := `{"max_fallback_depth":0,"attempt_timeout_ms":0}`
	var r1 PlatformConfig
	_ = json.Unmarshal([]byte(explicit), &r1)
	res1, _ := ResolvePlatformWithDefaults(&r1, []byte(explicit), yamlDefaults())
	if res1.MaxFallbackDepth != 0 {
		t.Errorf("explicit 0 must be preserved; got %d", res1.MaxFallbackDepth)
	}
	if res1.AttemptTimeoutMs != 0 {
		t.Errorf("explicit attempt 0 must be preserved; got %d", res1.AttemptTimeoutMs)
	}

	// max_fallback_depth absent → use yaml default 2.
	absent := `{"platform_rpm":0}`
	var r2 PlatformConfig
	_ = json.Unmarshal([]byte(absent), &r2)
	res2, _ := ResolvePlatformWithDefaults(&r2, []byte(absent), yamlDefaults())
	if res2.MaxFallbackDepth != 2 {
		t.Errorf("absent max_fallback_depth must fall back to yaml default 2; got %d", res2.MaxFallbackDepth)
	}
}

// TestResolvePlatform_RedisFullyPopulated_NoDefaulting pins that when
// Redis carries real values, no defaulting happens — guards against
// the merge function overzealously overriding admin choices.
func TestResolvePlatform_RedisFullyPopulated_NoDefaulting(t *testing.T) {
	fullJSON := `{
		"schema_version": 1,
		"revision": 42,
		"platform_rpm": 100,
		"platform_cc": 50,
		"default_provider_strategy": "lowest_cost",
		"default_timeout_ms": 90000,
		"stream_timeout_ms": 600000,
		"first_token_timeout_ms": 20000,
		"attempt_timeout_ms": 45000,
		"max_body_size": 20971520,
		"max_fallback_depth": 3,
		"sse_keepalive_interval_ms": 10000
	}`
	var redis PlatformConfig
	if err := json.Unmarshal([]byte(fullJSON), &redis); err != nil {
		t.Fatalf("parse: %v", err)
	}
	resolved, resolutions := ResolvePlatformWithDefaults(&redis, []byte(fullJSON), yamlDefaults())

	if resolved.DefaultTimeout != 90000 || resolved.StreamTimeout != 600000 ||
		resolved.AttemptTimeoutMs != 45000 || resolved.MaxFallbackDepth != 3 ||
		resolved.DefaultProviderStrategy != "lowest_cost" {
		t.Errorf("fully-populated Redis was overridden somewhere: %+v", resolved)
	}

	// For scalar fields that the fixture DOES populate, no "default" allowed.
	// Sub-structs are intentionally omitted from this fixture and may
	// legitimately resolve to "default" (with empty values) — that's
	// not a bug, just no signal in this fixture.
	populatedScalars := map[string]bool{
		"DefaultTimeout": true, "StreamTimeout": true, "FirstTokenTimeout": true,
		"AttemptTimeoutMs": true, "MaxBodySize": true, "MaxFallbackDepth": true,
		"SSEKeepaliveIntervalMs": true, "DefaultProviderStrategy": true,
		"PlatformRPM": true, "PlatformCC": true,
	}
	for _, r := range resolutions {
		if populatedScalars[r.Field] && r.Source != "redis" {
			t.Errorf("populated scalar %s defaulted when Redis had value: %+v", r.Field, r)
		}
	}
}

// TestResolvePlatform_MixedSparse_PerFieldDecision covers the case where
// some Redis fields are real and others are missing/zero — each field
// decision must be independent.
func TestResolvePlatform_MixedSparse_PerFieldDecision(t *testing.T) {
	mixedJSON := `{
		"default_timeout_ms": 75000,
		"stream_timeout_ms": 0,
		"max_body_size": 0
	}`
	var redis PlatformConfig
	_ = json.Unmarshal([]byte(mixedJSON), &redis)
	resolved, _ := ResolvePlatformWithDefaults(&redis, []byte(mixedJSON), yamlDefaults())

	if resolved.DefaultTimeout != 75000 {
		t.Errorf("DefaultTimeout: Redis value 75000 must win; got %d", resolved.DefaultTimeout)
	}
	// stream_timeout_ms explicit 0 = unreasonable for a timeout, must default.
	if resolved.StreamTimeout != 1800000 {
		t.Errorf("StreamTimeout: explicit 0 unreasonable for timeout, must default to 1800000; got %d", resolved.StreamTimeout)
	}
	// max_body_size explicit 0 = unreasonable, must default.
	if resolved.MaxBodySize != 10*1024*1024 {
		t.Errorf("MaxBodySize: explicit 0 unreasonable, must default; got %d", resolved.MaxBodySize)
	}
	// first_token_timeout_ms ABSENT — must default.
	if resolved.FirstTokenTimeout != 60000 {
		t.Errorf("FirstTokenTimeout: absent must default; got %d", resolved.FirstTokenTimeout)
	}
}

// TestResolvePlatform_NilDefaults_FallsBackToHardcoded mirrors the
// legacy catalog_loader.go:181-187 path where there is no yaml-sourced
// defaultPlatform — gateway still must end up with sane numbers, not
// raw zeros that break SSE timeouts / body limits.
func TestResolvePlatform_NilDefaults_FallsBackToHardcoded(t *testing.T) {
	resolved, resolutions := ResolvePlatformWithDefaults(&PlatformConfig{}, []byte(`{}`), nil)
	if resolved.DefaultTimeout != HardcodedDefaultTimeoutMs {
		t.Errorf("nil-defaults DefaultTimeout: got %d, want %d", resolved.DefaultTimeout, HardcodedDefaultTimeoutMs)
	}
	if resolved.StreamTimeout != HardcodedStreamTimeoutMs {
		t.Errorf("nil-defaults StreamTimeout: got %d, want %d", resolved.StreamTimeout, HardcodedStreamTimeoutMs)
	}
	if resolved.MaxBodySize != HardcodedMaxBodySize {
		t.Errorf("nil-defaults MaxBodySize: got %d, want %d", resolved.MaxBodySize, HardcodedMaxBodySize)
	}
	// Source must say "hardcoded" not "default" so operators know yaml
	// was missing.
	gotHardcoded := false
	for _, r := range resolutions {
		if r.Source == "hardcoded" {
			gotHardcoded = true
			break
		}
	}
	if !gotHardcoded {
		t.Errorf("expected at least one resolution with Source=hardcoded; got %+v", resolutions)
	}
}

// TestResolvePlatform_DiagnosticLog asserts that the per-field diff
// helper emits one INFO log line per defaulted field with the
// triplet that operators need: Redis value, default value, final
// value. The user's incident report turned on this exact need —
// "为什么这个字段用了 default" must be answerable from logs alone.
func TestResolvePlatform_DiagnosticLog(t *testing.T) {
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	logger := slog.New(handler)

	var redis PlatformConfig
	_ = json.Unmarshal([]byte(productionSparseJSON), &redis)
	_, resolutions := ResolvePlatformWithDefaults(&redis, []byte(productionSparseJSON), yamlDefaults())

	LogPlatformResolutionsTo(logger, resolutions)
	out := buf.String()

	// Must mention each defaulted field at least once, with redis_value /
	// default_value / final_value all surfaced. Sparse Redis state means
	// timeouts are the canonical "see the default kicked in" example.
	if !strings.Contains(out, "DefaultTimeout") {
		t.Errorf("log missing DefaultTimeout field name; got: %s", out)
	}
	if !strings.Contains(out, "redis_value=0") {
		t.Errorf("log missing redis_value=0 trace; got: %s", out)
	}
	if !strings.Contains(out, "default_value=60000") {
		t.Errorf("log missing default_value=60000; got: %s", out)
	}
	if !strings.Contains(out, "final_value=60000") {
		t.Errorf("log missing final_value=60000; got: %s", out)
	}
	if !strings.Contains(out, "source=") {
		t.Errorf("log missing source=; got: %s", out)
	}
}

// TestResolvePlatform_SubStructFallthrough verifies sub-structs (Auth,
// AuthHealth, RetryBudget, DefaultRoutePolicy, Operational,
// DisclosurePolicy) — when Redis omits them, defaults supply; when
// Redis sets them (even partially), Redis wins and downstream
// PlatformApplier handles its own per-field zero defaults.
func TestResolvePlatform_SubStructFallthrough(t *testing.T) {
	// Redis omits auth → defaults' auth bubbles up.
	defaults := yamlDefaults()
	defaults.Auth = AuthRuntimeConfig{PreAuthIPRPM: 120, AbuseFailThreshold: 25}
	emptyJSON := `{}`
	var r PlatformConfig
	_ = json.Unmarshal([]byte(emptyJSON), &r)
	resolved, _ := ResolvePlatformWithDefaults(&r, []byte(emptyJSON), defaults)
	if resolved.Auth.PreAuthIPRPM != 120 || resolved.Auth.AbuseFailThreshold != 25 {
		t.Errorf("auth substruct fallthrough: got %+v want PreAuthIPRPM=120, AbuseFailThreshold=25", resolved.Auth)
	}

	// Redis sets PARTIAL auth (just PreAuthIPRPM) → Redis wins as a
	// whole; downstream PlatformApplier IsZero check + zero-as-unset
	// per-field logic handles propagation. Same as legacy contract.
	partialJSON := `{"auth":{"pre_auth_ip_rpm":300}}`
	var r2 PlatformConfig
	_ = json.Unmarshal([]byte(partialJSON), &r2)
	resolved2, _ := ResolvePlatformWithDefaults(&r2, []byte(partialJSON), defaults)
	if resolved2.Auth.PreAuthIPRPM != 300 {
		t.Errorf("partial auth from Redis: PreAuthIPRPM should be 300; got %d", resolved2.Auth.PreAuthIPRPM)
	}
	if resolved2.Auth.AbuseFailThreshold != 0 {
		t.Errorf("partial auth from Redis: untouched fields stay at Redis zero (downstream handles); got %d", resolved2.Auth.AbuseFailThreshold)
	}
}

// TestResolvePlatform_NegativeValues_AlwaysDefault covers the universal
// "negative is always unreasonable" rule. Even semantic-zero fields
// reject negative values.
func TestResolvePlatform_NegativeValues_AlwaysDefault(t *testing.T) {
	negJSON := `{"default_timeout_ms":-1,"attempt_timeout_ms":-5,"max_fallback_depth":-2,"sse_keepalive_interval_ms":-10}`
	var redis PlatformConfig
	_ = json.Unmarshal([]byte(negJSON), &redis)
	resolved, _ := ResolvePlatformWithDefaults(&redis, []byte(negJSON), yamlDefaults())

	if resolved.DefaultTimeout != 60000 {
		t.Errorf("negative timeout must default; got %d", resolved.DefaultTimeout)
	}
	if resolved.AttemptTimeoutMs != 0 {
		// AttemptTimeoutMs yaml default IS 0 (semantic "no limit"), so
		// the negative gets replaced by the default which IS 0 — that
		// is correct.
		t.Errorf("negative attempt_timeout must default to yaml's 0; got %d", resolved.AttemptTimeoutMs)
	}
	if resolved.MaxFallbackDepth != 2 {
		t.Errorf("negative max_fallback_depth must default; got %d", resolved.MaxFallbackDepth)
	}
	// SSE keepalive: yaml default 15000. But <0 means "disable" per
	// PlatformConfig comment line 315. The MERGE rule should still
	// default negative (since "disable" can be expressed by setting
	// a very large positive, and a typo'd -1 silently disabling
	// keepalive on production is a bigger footgun). So default applies.
	if resolved.SSEKeepaliveIntervalMs != 15000 {
		t.Errorf("negative sse_keepalive must default; got %d", resolved.SSEKeepaliveIntervalMs)
	}
}

// H3: stream idle / drain knobs use negative = explicit disable (preserved).
func TestResolvePlatform_DisableableNegativePreserved(t *testing.T) {
	negJSON := `{"stream_idle_timeout_ms":-1,"stream_usage_drain_ms":-1,"stream_usage_drain_max_concurrent":-1}`
	var redis PlatformConfig
	if err := json.Unmarshal([]byte(negJSON), &redis); err != nil {
		t.Fatal(err)
	}
	defaults := yamlDefaults()
	defaults.StreamIdleTimeoutMs = 300000
	defaults.StreamUsageDrainMs = 5000
	defaults.StreamUsageDrainMaxConcurrent = 64
	resolved, resolutions := ResolvePlatformWithDefaults(&redis, []byte(negJSON), defaults)
	if resolved.StreamIdleTimeoutMs != -1 {
		t.Errorf("StreamIdleTimeoutMs: got %d, want -1 (disable)", resolved.StreamIdleTimeoutMs)
	}
	if resolved.StreamUsageDrainMs != -1 {
		t.Errorf("StreamUsageDrainMs: got %d, want -1 (disable)", resolved.StreamUsageDrainMs)
	}
	if resolved.StreamUsageDrainMaxConcurrent != -1 {
		t.Errorf("StreamUsageDrainMaxConcurrent: got %d, want -1 (disable)", resolved.StreamUsageDrainMaxConcurrent)
	}
	found := false
	for _, r := range resolutions {
		if r.Field == "StreamUsageDrainMs" && r.Reason == "redis_negative_disables" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected redis_negative_disables resolution; got %+v", resolutions)
	}
}
