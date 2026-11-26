package main

import (
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
)

type fakePlannerPlatformApplier struct {
	resolver               routing.RoutePolicyResolver
	maxFallbackDepth       int
	crossProviderAllowed   bool
	sessionAffinityEnabled bool
}

func (f *fakePlannerPlatformApplier) SetPolicyResolver(resolver routing.RoutePolicyResolver) {
	f.resolver = resolver
}

func (f *fakePlannerPlatformApplier) SetMaxFallbackDepth(depth int) {
	f.maxFallbackDepth = depth
}

func (f *fakePlannerPlatformApplier) SetCrossProviderFallbackAllowed(allowed bool) {
	f.crossProviderAllowed = allowed
}

func (f *fakePlannerPlatformApplier) SetSessionAffinityEnabled(enabled bool) {
	f.sessionAffinityEnabled = enabled
}

type fakeProviderGateApplier struct {
	limits []model.EffectivePolicy
}

func (f *fakeProviderGateApplier) SetLimits(limits []model.EffectivePolicy) {
	f.limits = append([]model.EffectivePolicy(nil), limits...)
}

type fakeDispatcherPlatformApplier struct {
	providerCC        map[string]int
	attemptMs         int64
	disclosure        configsync.DisclosurePolicy
	retryKeysPerProv  int
	retryMaxProviders int
	retryTotalWallMs  int64
}

func (f *fakeDispatcherPlatformApplier) SetProviderCCLimits(limits map[string]int) {
	f.providerCC = cloneIntMapForTest(limits)
}

func (f *fakeDispatcherPlatformApplier) SetAttemptTimeoutMs(ms int64) {
	f.attemptMs = ms
}

func (f *fakeDispatcherPlatformApplier) SetDisclosurePolicy(policy configsync.DisclosurePolicy) {
	f.disclosure = policy
}

func (f *fakeDispatcherPlatformApplier) SetRetryBudget(maxKeysPerProvider, maxProviders int, totalWallTimeMs int64) {
	f.retryKeysPerProv = maxKeysPerProvider
	f.retryMaxProviders = maxProviders
	f.retryTotalWallMs = totalWallTimeMs
}

type fakeTransportTimeoutUpdater struct {
	timeoutMs           int
	streamTimeoutMs     int
	firstTokenTimeoutMs int
	idleMs              int
	drainMs             int
	drainMaxConcurrent  int
}

func (f *fakeTransportTimeoutUpdater) UpdateTimeouts(timeoutMs, streamTimeoutMs, firstTokenTimeoutMs int) {
	f.timeoutMs = timeoutMs
	f.streamTimeoutMs = streamTimeoutMs
	f.firstTokenTimeoutMs = firstTokenTimeoutMs
}

func (f *fakeTransportTimeoutUpdater) UpdateStreamUsageControls(idleMs, drainMs, drainMaxConcurrent int) {
	f.idleMs = idleMs
	f.drainMs = drainMs
	f.drainMaxConcurrent = drainMaxConcurrent
}

func TestCoherentDefaultRetryWallTimeMs_AllowsTwoAttemptWindows(t *testing.T) {
	platform := &configsync.PlatformConfig{
		DefaultTimeout:    60_000,
		FirstTokenTimeout: 60_000,
		AttemptTimeoutMs:  0,
	}
	if got := coherentDefaultRetryWallTimeMs(platform); got != 120_000 {
		t.Fatalf("coherent default retry wall time = %d, want 120000", got)
	}
}

func TestPlatformApplier_MissingRetryBudgetUsesCoherentDefault(t *testing.T) {
	dispatcher := &fakeDispatcherPlatformApplier{}
	platform := &configsync.PlatformConfig{
		DefaultTimeout:    60_000,
		FirstTokenTimeout: 60_000,
	}

	PlatformApplier{dispatcher: dispatcher}.Apply(platform)
	if dispatcher.retryKeysPerProv != 2 || dispatcher.retryMaxProviders != 3 {
		t.Fatalf("default retry fan-out = (%d, %d), want (2, 3)",
			dispatcher.retryKeysPerProv, dispatcher.retryMaxProviders)
	}
	if dispatcher.retryTotalWallMs != 120_000 {
		t.Fatalf("default retry wall time = %d, want 120000", dispatcher.retryTotalWallMs)
	}
}

func TestPlatformApplier_ExplicitRetryBudgetIsPreserved(t *testing.T) {
	dispatcher := &fakeDispatcherPlatformApplier{}
	platform := &configsync.PlatformConfig{
		DefaultTimeout:    60_000,
		FirstTokenTimeout: 60_000,
		RetryBudget: configsync.RetryBudgetConfig{
			MaxKeysPerProvider: 1,
			MaxProviders:       2,
			TotalWallTimeMs:    5_000,
		},
	}

	PlatformApplier{dispatcher: dispatcher}.Apply(platform)
	if dispatcher.retryTotalWallMs != 5_000 {
		t.Fatalf("explicit retry wall time changed to %d, want 5000", dispatcher.retryTotalWallMs)
	}
}

type fakePlatformLimiterApplier struct {
	rpm int
	cc  int
}

func (f *fakePlatformLimiterApplier) SetLimits(rpmLimit, ccLimit int) {
	f.rpm = rpmLimit
	f.cc = ccLimit
}

type fakeIngressTimeoutApplier struct {
	defaultTimeoutMs   int
	streamTimeoutMs    int
	maxClientTimeoutMs int
	maxBodySize        int
}

func cloneIntMapForTest(src map[string]int) map[string]int {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]int, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (f *fakeIngressTimeoutApplier) SetDefaultTimeoutMs(timeoutMs int) {
	f.defaultTimeoutMs = timeoutMs
}

func (f *fakeIngressTimeoutApplier) SetStreamTimeoutMs(timeoutMs int) {
	f.streamTimeoutMs = timeoutMs
}

func (f *fakeIngressTimeoutApplier) SetMaxClientTimeoutMs(timeoutMs int) {
	f.maxClientTimeoutMs = timeoutMs
}

func (f *fakeIngressTimeoutApplier) SetMaxBodySize(bytes int) {
	f.maxBodySize = bytes
}

func TestPlatformApplier_ApplyPropagatesRuntimeConfig(t *testing.T) {
	policies := []model.EffectivePolicy{
		{
			Version:         model.PolicySchemaVersion,
			PolicyID:        "cc.provider.p-openai.lease.test",
			PolicyType:      "concurrency",
			ControlSemantic: "lease",
			SubjectSide:     "procurement",
			Metric:          "cc",
			Scope:           "provider",
			ScopeID:         "provider-openai",
			LimitValue:      7,
		},
	}
	platform := &configsync.PlatformConfig{
		DefaultProviderStrategy: "latency_first",
		MaxFallbackDepth:        2,
		DisclosurePolicy:        configsync.DisclosurePolicy{Mode: "debug"},
		ProviderBudgetPolicies:  policies,
		AttemptTimeoutMs:        2500,
		DefaultTimeout:          61000,
		StreamTimeout:           305000,
		MaxClientTimeout:        240000,
		FirstTokenTimeout:       12000,
		MaxBodySize:             7_654_321,
		PlatformRPM:             1200,
		PlatformCC:              80,
	}

	planner := &fakePlannerPlatformApplier{}
	providerGate := &fakeProviderGateApplier{}
	dispatcher := &fakeDispatcherPlatformApplier{}
	transport := &fakeTransportTimeoutUpdater{}
	platformLimiter := &fakePlatformLimiterApplier{}
	ingress := &fakeIngressTimeoutApplier{}

	PlatformApplier{
		planner:         planner,
		providerGate:    providerGate,
		dispatcher:      dispatcher,
		transport:       transport,
		platformLimiter: platformLimiter,
		ingressServer:   ingress,
	}.Apply(platform)

	resolver, ok := planner.resolver.(*routing.DefaultRoutePolicyResolver)
	if !ok {
		t.Fatalf("expected default route policy resolver, got %T", planner.resolver)
	}
	if resolver.PlatformDefaultStrategy != "latency_first" {
		t.Fatalf("resolver strategy = %q, want latency_first", resolver.PlatformDefaultStrategy)
	}
	if planner.maxFallbackDepth != 2 {
		t.Fatalf("max fallback depth = %d, want 2", planner.maxFallbackDepth)
	}
	if !planner.crossProviderAllowed {
		t.Fatalf("cross-provider fallback should be allowed in debug disclosure mode")
	}
	if !reflect.DeepEqual(providerGate.limits, policies) {
		t.Fatalf("provider gate policies mismatch:\nwant=%#v\ngot =%#v", policies, providerGate.limits)
	}
	if got, want := dispatcher.providerCC, map[string]int{"provider-openai": 7}; !reflect.DeepEqual(got, want) {
		t.Fatalf("provider cc limits mismatch:\nwant=%v\ngot =%v", want, got)
	}
	if dispatcher.attemptMs != 2500 {
		t.Fatalf("attempt timeout = %d, want 2500", dispatcher.attemptMs)
	}
	if dispatcher.disclosure.Mode != "debug" {
		t.Fatalf("disclosure mode = %q, want debug", dispatcher.disclosure.Mode)
	}
	if transport.timeoutMs != 61000 || transport.streamTimeoutMs != 305000 || transport.firstTokenTimeoutMs != 12000 {
		t.Fatalf("transport timeouts = (%d,%d,%d), want (61000,305000,12000)",
			transport.timeoutMs, transport.streamTimeoutMs, transport.firstTokenTimeoutMs)
	}
	if platformLimiter.rpm != 1200 || platformLimiter.cc != 80 {
		t.Fatalf("platform limits = (%d,%d), want (1200,80)", platformLimiter.rpm, platformLimiter.cc)
	}
	if ingress.defaultTimeoutMs != 61000 || ingress.streamTimeoutMs != 305000 || ingress.maxClientTimeoutMs != 240000 {
		t.Fatalf("ingress timeouts = (%d,%d,%d), want (61000,305000,240000)",
			ingress.defaultTimeoutMs, ingress.streamTimeoutMs, ingress.maxClientTimeoutMs)
	}
	if ingress.maxBodySize != 7_654_321 {
		t.Fatalf("ingress max body size = %d, want 7654321", ingress.maxBodySize)
	}
}

// Test-Audit-Findings #20: PlatformApplier.Apply does call
// planner.SetSessionAffinityEnabled(ResponsesAffinityOn()), but no test
// asserts the runtime wiring picks up the published value. A schema
// regression that flips the semantics of ResponsesAffinityEnabled would
// pass publisher_schema_test but silently break the operational
// kill-switch for stateful /v1/responses routing.
func TestPlatformApplier_AppliesResponsesAffinityFlag_Off(t *testing.T) {
	off := false
	platform := &configsync.PlatformConfig{
		DisclosurePolicy:         configsync.DisclosurePolicy{Mode: "anonymized"},
		ResponsesAffinityEnabled: &off,
	}

	planner := &fakePlannerPlatformApplier{sessionAffinityEnabled: true}
	PlatformApplier{planner: planner}.Apply(platform)

	if planner.sessionAffinityEnabled {
		t.Fatal("ResponsesAffinityEnabled=false must flip planner.sessionAffinityEnabled to false")
	}
}

func TestPlatformApplier_AppliesResponsesAffinityFlag_DefaultOn(t *testing.T) {
	// nil = absent = default-on, per PlatformConfig.ResponsesAffinityOn.
	platform := &configsync.PlatformConfig{
		DisclosurePolicy: configsync.DisclosurePolicy{Mode: "anonymized"},
	}

	planner := &fakePlannerPlatformApplier{sessionAffinityEnabled: false}
	PlatformApplier{planner: planner}.Apply(platform)

	if !planner.sessionAffinityEnabled {
		t.Fatal("absent ResponsesAffinityEnabled must default-on the planner flag")
	}
}

func TestPlatformApplier_InvalidProviderPoliciesAreIgnored(t *testing.T) {
	providerGate := &fakeProviderGateApplier{}

	PlatformApplier{providerGate: providerGate}.Apply(&configsync.PlatformConfig{
		ProviderBudgetPolicies: []model.EffectivePolicy{
			{
				Version:         model.PolicySchemaVersion,
				PolicyID:        "broken",
				PolicyType:      "concurrency",
				ControlSemantic: "lease",
				SubjectSide:     "procurement",
				Metric:          "rpm",
				Scope:           "provider",
				ScopeID:         "provider-openai",
				LimitValue:      1,
			},
		},
	})

	if providerGate.limits != nil {
		t.Fatalf("invalid provider policies should be dropped, got %v", providerGate.limits)
	}
}

type fakePreAuthIPApplier struct {
	called bool
	limit  int
}

func (f *fakePreAuthIPApplier) SetLimit(limit int) {
	f.called = true
	f.limit = limit
}

type fakePreAuthIPWindowApplier struct {
	called   bool
	windowMs int64
}

func (f *fakePreAuthIPWindowApplier) SetWindowMs(windowMs int64) {
	f.called = true
	f.windowMs = windowMs
}

type fakeAbuseDetectorApplier struct {
	called    bool
	threshold int64
	windowSec int64
	banTTLSec int64
}

func (f *fakeAbuseDetectorApplier) SetThresholds(threshold, windowSec, banTTLSec int64) {
	f.called = true
	f.threshold = threshold
	f.windowSec = windowSec
	f.banTTLSec = banTTLSec
}

type fakeIdempotencyTTLApplier struct {
	called    bool
	ttlSec    int
	scopeAttr string
}

func (f *fakeIdempotencyTTLApplier) SetTTL(ttlSec int) {
	f.called = true
	f.ttlSec = ttlSec
}

func (f *fakeIdempotencyTTLApplier) SetScopeAttr(attr string) {
	f.scopeAttr = attr
}

func TestPlatformApplier_ApplyAuthRuntimeConfig(t *testing.T) {
	preAuth := &fakePreAuthIPApplier{}
	preAuthWindow := &fakePreAuthIPWindowApplier{}
	abuse := &fakeAbuseDetectorApplier{}
	idempotency := &fakeIdempotencyTTLApplier{}

	PlatformApplier{
		preAuthIPLimiter: preAuth,
		preAuthIPWindow:  preAuthWindow,
		abuseDetector:    abuse,
		idempotency:      idempotency,
	}.Apply(&configsync.PlatformConfig{
		Auth: configsync.AuthRuntimeConfig{
			PreAuthIPRPM:       120,
			PreAuthIPWindowMs:  600_000,
			AbuseFailThreshold: 30,
			AbuseWindowSec:     600,
			AbuseBanTTLSec:     7200,
			IdempotencyTTLSec:  43200,
		},
	})

	if !preAuth.called || preAuth.limit != 120 {
		t.Fatalf("preauth limit = (called=%v,%d), want (true,120)", preAuth.called, preAuth.limit)
	}
	if !preAuthWindow.called || preAuthWindow.windowMs != 600_000 {
		t.Fatalf("preauth window = (called=%v,%d), want (true,600000)", preAuthWindow.called, preAuthWindow.windowMs)
	}
	if !abuse.called || abuse.threshold != 30 || abuse.windowSec != 600 || abuse.banTTLSec != 7200 {
		t.Fatalf("abuse thresholds = (called=%v,%d,%d,%d), want (true,30,600,7200)",
			abuse.called, abuse.threshold, abuse.windowSec, abuse.banTTLSec)
	}
	if !idempotency.called || idempotency.ttlSec != 43200 {
		t.Fatalf("idempotency ttl = (called=%v,%d), want (true,43200)", idempotency.called, idempotency.ttlSec)
	}
}

// When the platform_update Pub/Sub payload carries no Auth block at all,
// the limiters must stay at their cold-start yaml values — verified by
// asserting none of the SetXxx methods are called.
func TestPlatformApplier_ApplyAuthSkippedWhenZero(t *testing.T) {
	preAuth := &fakePreAuthIPApplier{}
	preAuthWindow := &fakePreAuthIPWindowApplier{}
	abuse := &fakeAbuseDetectorApplier{}
	idempotency := &fakeIdempotencyTTLApplier{}

	PlatformApplier{
		preAuthIPLimiter: preAuth,
		preAuthIPWindow:  preAuthWindow,
		abuseDetector:    abuse,
		idempotency:      idempotency,
	}.Apply(&configsync.PlatformConfig{})

	if preAuth.called || preAuthWindow.called || abuse.called || idempotency.called {
		t.Fatalf("auth setters must not fire on zero AuthRuntimeConfig (preAuth=%v window=%v abuse=%v idemp=%v)",
			preAuth.called, preAuthWindow.called, abuse.called, idempotency.called)
	}
}

// Partial Auth payloads — only some fields set — should still update the
// fields that are present. PreAuthIPRPM=0 lands as "disable" (operator
// intent), but missing IdempotencyTTLSec / PreAuthIPWindowMs must NOT
// overwrite their existing runtime values (those setters guard on >0).
func TestPlatformApplier_ApplyAuthPartialPayload(t *testing.T) {
	preAuth := &fakePreAuthIPApplier{}
	preAuthWindow := &fakePreAuthIPWindowApplier{}
	abuse := &fakeAbuseDetectorApplier{}
	idempotency := &fakeIdempotencyTTLApplier{}

	PlatformApplier{
		preAuthIPLimiter: preAuth,
		preAuthIPWindow:  preAuthWindow,
		abuseDetector:    abuse,
		idempotency:      idempotency,
	}.Apply(&configsync.PlatformConfig{
		Auth: configsync.AuthRuntimeConfig{
			AbuseFailThreshold: 50,
		},
	})

	if preAuthWindow.called {
		t.Fatalf("preauth window setter must skip on zero windowMs to preserve cold-start value")
	}
	if idempotency.called {
		t.Fatalf("idempotency ttl setter must skip on zero ttlSec to preserve cold-start value")
	}
	if !preAuth.called || preAuth.limit != 0 {
		t.Fatalf("preauth limit setter expected to fire with explicit 0 (operator may disable), got called=%v limit=%d",
			preAuth.called, preAuth.limit)
	}
	if !abuse.called || abuse.threshold != 50 {
		t.Fatalf("abuse setter must fire with threshold=50, got called=%v threshold=%d", abuse.called, abuse.threshold)
	}
}

func TestPlatformApplier_NilPlatformIsNoop(t *testing.T) {
	planner := &fakePlannerPlatformApplier{}
	transport := &fakeTransportTimeoutUpdater{}

	PlatformApplier{
		planner:   planner,
		transport: transport,
	}.Apply(nil)

	if planner.resolver != nil || planner.maxFallbackDepth != 0 || planner.crossProviderAllowed {
		t.Fatalf("planner should not be mutated on nil platform")
	}
	if transport.timeoutMs != 0 || transport.streamTimeoutMs != 0 || transport.firstTokenTimeoutMs != 0 {
		t.Fatalf("transport should not be mutated on nil platform")
	}
}
