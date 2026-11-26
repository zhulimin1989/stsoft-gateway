package conformance

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// G4 P0 pre-lock for the GLM coding republish (design/G4-wire-purity-
// migration.md Phase 0 / §7 commit 2).
//
// After P2 the live GLM coding line republishes as:
//
//	outbound_protocol = "openai" (pure dialect)
//	compat_api_type   = "glm_coding" (bundle selector → "glm")
//	path_prefix       = "/api/coding/paas/v4"
//	auth_scheme       = "bearer"
//
// These fixtures lock the full semantics of that shape TODAY, through the
// real config → planner → OutboundSpec → adapter chain, so the republish
// cannot silently degrade the line (R2: thinking/tool_stream injection is a
// no-error quality loss — the hardest regression to spot):
//
//	URL   = {base}/api/coding/paas/v4/chat/completions
//	auth  = Bearer <key>
//	reasoning request injects thinking={"type":"enabled"} (and drops
//	        reasoning_effort — GLM V4 does not read it)
//	stream+tools injects tool_stream=true
//	SSE   parses as plain OpenAI chunks
func TestGLMCodingPureOpenAIOutboundFixtures(t *testing.T) {
	t.Run("reasoning_injects_thinking_enabled", func(t *testing.T) {
		fixture := loadFixtureForTest(t, "testdata/glm_coding_pure_openai_reasoning.json")
		plan := planAttemptFromGLMCodingFixture(t, fixture.Config)
		assertExpectedOutboundSpec(t, plan.OutboundSpec, fixture.Config.ExpectedOutboundSpec)
		if plan.OutboundSpec.AdapterBundle != "glm" {
			t.Fatalf("AdapterBundle=%q, want glm; spec=%+v", plan.OutboundSpec.AdapterBundle, plan.OutboundSpec)
		}

		req, upstreamBody := buildGLMCodingUpstreamRequest(t, fixture, plan)
		if got, want := req.URL.String(), "https://open.bigmodel.cn/api/coding/paas/v4/chat/completions"; got != want {
			t.Fatalf("upstream URL=%q, want %q", got, want)
		}
		if got, want := req.Header.Get("Authorization"), "Bearer "+plan.APIKey; plan.APIKey == "" || got != want {
			t.Fatalf("Authorization=%q, want %q (api key must be non-empty)", got, want)
		}

		for _, field := range fixture.Request.ExpectedPresentFields {
			if !topLevelFieldExists(upstreamBody, field) {
				t.Fatalf("expected upstream field %q present; upstream=%s", field, upstreamBody)
			}
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(upstreamBody, &payload); err != nil {
			t.Fatalf("unmarshal upstream body: %v", err)
		}
		var thinking struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(payload["thinking"], &thinking); err != nil || thinking.Type != "enabled" {
			t.Fatalf("thinking=%s err=%v, want {\"type\":\"enabled\"}", payload["thinking"], err)
		}
		if _, present := payload["reasoning_effort"]; present {
			t.Fatalf("reasoning_effort must be swapped for thinking on the GLM wire; upstream=%s", upstreamBody)
		}
	})

	t.Run("stream_tools_injects_tool_stream", func(t *testing.T) {
		fixture := loadFixtureForTest(t, "testdata/glm_coding_pure_openai_tools_stream.json")
		plan := planAttemptFromGLMCodingFixture(t, fixture.Config)
		assertExpectedOutboundSpec(t, plan.OutboundSpec, fixture.Config.ExpectedOutboundSpec)
		if plan.OutboundSpec.AdapterBundle != "glm" {
			t.Fatalf("AdapterBundle=%q, want glm; spec=%+v", plan.OutboundSpec.AdapterBundle, plan.OutboundSpec)
		}

		req, upstreamBody := buildGLMCodingUpstreamRequest(t, fixture, plan)
		if got, want := req.URL.String(), "https://open.bigmodel.cn/api/coding/paas/v4/chat/completions"; got != want {
			t.Fatalf("upstream URL=%q, want %q", got, want)
		}
		for _, field := range fixture.Request.ExpectedPresentFields {
			if !topLevelFieldExists(upstreamBody, field) {
				t.Fatalf("expected upstream field %q present; upstream=%s", field, upstreamBody)
			}
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(upstreamBody, &payload); err != nil {
			t.Fatalf("unmarshal upstream body: %v", err)
		}
		if string(payload["tool_stream"]) != "true" {
			t.Fatalf("tool_stream=%s, want true; upstream=%s", payload["tool_stream"], upstreamBody)
		}
	})

	t.Run("sse_parses_as_openai", func(t *testing.T) {
		fixture := loadFixtureForTest(t, "testdata/glm_coding_pure_openai_tools_stream.json")
		plan := planAttemptFromGLMCodingFixture(t, fixture.Config)

		registry := upstream.NewDefaultAdapterRegistry(providerprofile.NewRegistry())
		responseAdapter := registry.ResolveResponseAdapterForPlan(plan)
		if responseAdapter == nil {
			t.Fatal("no response adapter resolved for GLM coding pure-openai plan")
		}
		multi, ok := responseAdapter.(interface {
			ParseSSEEvents(line []byte) ([]*model.StandardStreamEvent, error)
		})
		if !ok {
			t.Fatalf("response adapter %s does not parse SSE batches", responseAdapter.Name())
		}
		var events []*model.StandardStreamEvent
		for _, raw := range fixture.Stream.RawEvents {
			parsed, err := multi.ParseSSEEvents([]byte(raw))
			if err != nil {
				t.Fatalf("ParseSSEEvents(%q): %v", raw, err)
			}
			events = append(events, parsed...)
		}
		if got := collectTextDeltas(events); !reflect.DeepEqual(got, fixture.Stream.ExpectedTextDeltas) {
			t.Fatalf("text deltas=%v, want %v", got, fixture.Stream.ExpectedTextDeltas)
		}
		if fixture.Stream.ExpectDone && !hasDoneEvent(events) {
			t.Fatalf("expected done event, got %+v", events)
		}
	})
}

func TestFixtureValidator_CoversGLMCodingPureOpenAIFixtures(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredProviders: []string{"zhipu-coding"},
		RequiredScenarios: []string{"glm_coding_pure_openai_reasoning", "glm_coding_pure_openai_tools_stream"},
	})
	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
}

// planAttemptFromGLMCodingFixture runs the fixture's config through the real
// loader + planner and returns the first attempt plan (including the
// planner-stamped OutboundSpec, base URL, and pool key).
func planAttemptFromGLMCodingFixture(t *testing.T, cfgFixture ConfigFixture) model.AttemptPlan {
	t.Helper()
	loader := configsync.NewConfigLoader(nil)
	cfg := &configsync.GatewayConfig{
		ModelCatalog: cfgFixture.ModelCatalog,
		Routes:       cfgFixture.Routes,
		Providers:    cfgFixture.Providers,
		KeyPools:     map[string]configsync.KeyPoolConfig{},
	}
	catalog := loader.BuildModelCatalog(cfg)
	pool := model.NewKeyPool()
	for providerID := range cfgFixture.Providers {
		pool.SetProviderKeys(providerID, []model.PoolKey{{
			ID:         "conformance-key",
			ProviderID: providerID,
			Plaintext:  "sk-conformance",
			Status:     "enabled",
			Priority:   1,
		}})
	}
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot(cfgFixture.Providers))
	rc := &model.RequestContext{
		Model:           cfgFixture.RequestContext.Model,
		InboundProtocol: cfgFixture.RequestContext.InboundProtocol,
		Capability:      cfgFixture.RequestContext.Capability,
		RequestContract: cfgFixture.RequestContext.RequestContract,
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) == 0 || plans[0].OutboundSpec == nil {
		t.Fatalf("expected plan with OutboundSpec, got %+v", plans)
	}
	return plans[0]
}

// buildGLMCodingUpstreamRequest resolves the request adapter exactly like the
// dispatch hot path (plan-stamped bundle first) and builds the upstream HTTP
// request from the fixture's client body.
func buildGLMCodingUpstreamRequest(t *testing.T, fixture Fixture, plan model.AttemptPlan) (*http.Request, []byte) {
	t.Helper()
	registry := upstream.NewDefaultAdapterRegistry(providerprofile.NewRegistry())
	adapter := registry.ResolveRequestAdapterForPlan(plan)
	if adapter == nil {
		t.Fatal("no request adapter resolved for GLM coding pure-openai plan")
	}
	var std model.StandardRequest
	if err := json.Unmarshal(fixture.Request.ClientBody, &std); err != nil {
		t.Fatalf("unmarshal client_body as StandardRequest: %v", err)
	}
	httpReq, err := adapter.BuildRequest(plan, &std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	upstreamBody, err := io.ReadAll(httpReq.Body)
	if err != nil {
		t.Fatalf("read upstream body: %v", err)
	}
	return httpReq, upstreamBody
}
