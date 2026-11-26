package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

type mockProbeTransport struct {
	result   *model.UpstreamResult
	calls    atomic.Int32
	lastPlan model.AttemptPlan
}

func (m *mockProbeTransport) Do(_ context.Context, plan model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	m.calls.Add(1)
	m.lastPlan = plan
	return m.result
}

func testProbeOutboundSpecResolver(bindingName, outboundProtocol string) OutboundSpecResolver {
	return func(string, string) (*model.OutboundSpec, error) {
		return &model.OutboundSpec{
			BindingName:      bindingName,
			OutboundProtocol: outboundProtocol,
			PathPrefix:       "/v1",
			Method:           "POST",
			PathTemplate:     "/chat/completions",
			AuthScheme:       "bearer",
			TranslatorKey:    "passthrough",
		}, nil
	}
}

func newTestModelProber(cb *ScopedCB, transport probeDoer, keyPool func(string, string) []model.PoolKey, redis infra.RedisClient) *ModelProber {
	return NewModelProber(cb, transport, keyPool, testProbeOutboundSpecResolver("test-openai-chat", bindingspec.OutboundOpenAI), redis)
}

func TestModelProber_ProbeOneStampsDefaultOutboundSpec(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("minimax", "k1", "https://api.minimax.test/v1", "minimax-text-01")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	providers := routing.MapProviderSnapshot{
		"minimax": {
			ID:     "minimax",
			Status: "active",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:             "minimax-openai-chat",
				OutboundProtocol: bindingspec.OutboundOpenAI,
				PathPrefix:       "/v1",
				AuthScheme:       "bearer",
				TranslatorKey:    "passthrough",
				Accepts: []configsync.BindingAccept{{
					Protocol:        bindingspec.InboundOpenAI,
					Capabilities:    []string{bindingspec.CapabilityChat},
					RequestContract: bindingspec.ContractChatCompletions,
				}},
			}},
			DefaultProtocolBinding: "minimax-openai-chat",
		},
	}

	transport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	prober := NewModelProber(cb, transport, nil, routing.NewDefaultOutboundSpecResolver(providers).Resolve, nil)
	prober.ProbeOne(context.Background(), ProbeTarget{
		ProviderID:    plan.ProviderID,
		KeyID:         plan.KeyID,
		KeyPlaintext:  "sk-test",
		BaseURL:       plan.BaseURL,
		UpstreamModel: plan.UpstreamModel,
	})

	got := transport.lastPlan.OutboundSpec
	if got == nil {
		t.Fatal("probe transport received nil OutboundSpec")
	}
	if got.BindingName != "minimax-openai-chat" {
		t.Fatalf("BindingName=%q, want minimax-openai-chat", got.BindingName)
	}
	if got.OutboundProtocol != bindingspec.OutboundOpenAI {
		t.Fatalf("OutboundProtocol=%q, want %q", got.OutboundProtocol, bindingspec.OutboundOpenAI)
	}
	if got.PathPrefix != "/v1" || got.AuthScheme != "bearer" || got.PathTemplate != "/chat/completions" {
		t.Fatalf("unexpected outbound spec: %+v", got)
	}
	if adapter := upstream.NewDefaultAdapterRegistry(nil).ResolveRequestAdapterForPlan(transport.lastPlan); adapter == nil {
		t.Fatal("ResolveRequestAdapterForPlan returned nil for stamped probe plan")
	}
}

func TestModelProber_ProbeOneSkipsWhenOutboundSpecResolutionFails(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("minimax", "k1", "https://api.minimax.test/v1", "minimax-text-01")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	transport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	prober := NewModelProber(cb, transport, nil, func(string, string) (*model.OutboundSpec, error) {
		return nil, errors.New("default_protocol_binding_required")
	}, nil)
	prober.ProbeOne(context.Background(), ProbeTarget{
		ProviderID:    plan.ProviderID,
		KeyID:         plan.KeyID,
		KeyPlaintext:  "sk-test",
		BaseURL:       plan.BaseURL,
		UpstreamModel: plan.UpstreamModel,
	})

	if got := transport.calls.Load(); got != 0 {
		t.Fatalf("transport calls=%d, want 0 when outbound spec resolution fails", got)
	}
}

func TestModelProber_SuccessAdvancesRecovery(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("anthropic", "k1", "https://api.anthropic.com", "claude-3")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	transport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	prober := newTestModelProber(cb, transport, nil, nil)
	prober.ProbeOne(context.Background(), ProbeTarget{
		ProviderID:    plan.ProviderID,
		KeyID:         plan.KeyID,
		KeyPlaintext:  "sk-test",
		BaseURL:       plan.BaseURL,
		UpstreamModel: plan.UpstreamModel,
	})

	entry := cb.keyRoute.entries[KeyRouteScope(plan)]
	if entry == nil {
		t.Fatal("entry should exist after probing")
	}
	if entry.state == StateOpen {
		t.Fatal("state should not be Open after successful probe")
	}
}

func TestModelProber_ServerErrorKeepsOpen(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	transport := &mockProbeTransport{result: &model.UpstreamResult{StatusCode: 500}}
	prober := newTestModelProber(cb, transport, nil, nil)
	prober.ProbeOne(context.Background(), ProbeTarget{
		ProviderID: plan.ProviderID, KeyID: plan.KeyID,
		KeyPlaintext: "sk-test", BaseURL: plan.BaseURL, UpstreamModel: plan.UpstreamModel,
	})

	if cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("5xx probe should keep CB unhealthy")
	}
}

func TestModelProber_401QuarantinesKey(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	transport := &mockProbeTransport{result: &model.UpstreamResult{StatusCode: 401}}
	prober := newTestModelProber(cb, transport, nil, nil)
	prober.ProbeOne(context.Background(), ProbeTarget{
		ProviderID: plan.ProviderID, KeyID: plan.KeyID,
		KeyPlaintext: "sk-test", BaseURL: plan.BaseURL, UpstreamModel: plan.UpstreamModel,
	})

	entry := cb.keyRoute.entries[KeyRouteScope(plan)]
	if entry == nil || !entry.quarantined {
		t.Fatal("401 probe should quarantine the key")
	}
}

func TestModelProber_BuildTargets_OnlyOpenKeys(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	prober := newTestModelProber(cb, &mockProbeTransport{}, nil, nil)

	// No open keys → no targets
	targets := prober.BuildTargets()
	if len(targets) != 0 {
		t.Fatalf("expected 0 targets with no open keys, got %d", len(targets))
	}
}

func TestParseKeyRouteScope(t *testing.T) {
	key := "kr:anthropic:k1:https://api.anthropic.com:claude-3"
	target, ok := parseKeyRouteScope(key)
	if !ok {
		t.Fatal("parse should succeed")
	}
	if target.ProviderID != "anthropic" {
		t.Errorf("providerID: got %q", target.ProviderID)
	}
	if target.BaseURL != "https://api.anthropic.com" {
		t.Errorf("baseURL: got %q", target.BaseURL)
	}
	if target.UpstreamModel != "claude-3" {
		t.Errorf("upstreamModel: got %q", target.UpstreamModel)
	}
}

func TestModelProber_ProviderLeaderSkipsFollowerPod(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	transport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	redis := newLeaderLeaseRedis()
	redis.set("gw:probe:leader:openai", "other-pod")

	prober := newTestModelProber(cb, transport, nil, redis)
	prober.holderID = "this-pod"

	prober.probeAll(context.Background())

	if got := transport.calls.Load(); got != 0 {
		t.Fatalf("expected follower pod to skip probes, got %d calls", got)
	}
}

func TestModelProber_ProviderLeaderAllowsLeaderPod(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	transport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	redis := newLeaderLeaseRedis()
	prober := newTestModelProber(cb, transport, func(string, string) []model.PoolKey {
		return []model.PoolKey{{ID: plan.KeyID, Plaintext: "sk-test"}}
	}, redis)
	prober.holderID = "this-pod"

	prober.probeAll(context.Background())
	prober.wg.Wait()

	if got := transport.calls.Load(); got != 1 {
		t.Fatalf("expected leader pod to probe exactly once, got %d calls", got)
	}
}

func TestModelProber_ProviderLeaderFailoverToFollower(t *testing.T) {
	redis := newLeaderLeaseRedis()
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")

	leaderCB := NewScopedCB(ScopedCBConfig{})
	leaderCB.keyRoute.ForceOpen(KeyRouteScope(plan))
	leaderTransport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	leader := newTestModelProber(leaderCB, leaderTransport, func(string, string) []model.PoolKey {
		return []model.PoolKey{{ID: plan.KeyID, Plaintext: "sk-test"}}
	}, redis)
	leader.holderID = "pod-a"

	followerCB := NewScopedCB(ScopedCBConfig{})
	followerCB.keyRoute.ForceOpen(KeyRouteScope(plan))
	followerTransport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	follower := newTestModelProber(followerCB, followerTransport, func(string, string) []model.PoolKey {
		return []model.PoolKey{{ID: plan.KeyID, Plaintext: "sk-test"}}
	}, redis)
	follower.holderID = "pod-b"

	leader.probeAll(context.Background())
	leader.wg.Wait()
	if got := leaderTransport.calls.Load(); got != 1 {
		t.Fatalf("expected leader probe to run once, got %d", got)
	}

	follower.probeAll(context.Background())
	follower.wg.Wait()
	if got := followerTransport.calls.Load(); got != 0 {
		t.Fatalf("expected follower to skip while leader lease is held, got %d", got)
	}

	redis.clear("gw:probe:leader:openai")
	follower.probeAll(context.Background())
	follower.wg.Wait()
	if got := followerTransport.calls.Load(); got != 1 {
		t.Fatalf("expected follower to take over after leader lease disappears, got %d", got)
	}
}
