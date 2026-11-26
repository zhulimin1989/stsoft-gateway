package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// BUG-2 sibling (per-model upper bound): the gateway's general
// ValidateStandardRequest only guards against pathological values
// (max_tokens > 0, integer-bounded). The per-model cap lives in
// ModelCatalog's ModelRoute.MaxOutput field and only the planner has the
// resolved-model context to enforce it. probe-019 confirmed
// MaxOutput is reported on `GET /v1/models`, so violating it should
// be a 400 invalid_param — not "upstream silently truncates" or
// "upstream 422 with vendor-specific JSON shape".

// buildCatalog produces a 1-model catalog with the given route(s).
func buildCatalog(name string, routes ...model.ModelRoute) *model.ModelCatalog {
	c := model.NewModelCatalog()
	c.InjectSingleModel(name, routes)
	return c
}

// poolWithKey returns a KeyPool with one enabled key for providerID.
func poolWithKey(providerID string) *model.KeyPool {
	p := model.NewKeyPool()
	p.SwapKeys(map[string][]model.PoolKey{
		providerID: {{
			ID:        "key-1",
			Plaintext: "k",
			Status:    model.PoolKeyStatusEnabled,
		}},
	})
	return p
}

func TestPlanner_RequestMaxTokens_WithinModelLimit_OK(t *testing.T) {
	cat := buildCatalog("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "https://api.openai.com",
		Priority:     1,
		MaxOutput:    4096,
	})
	pool := poolWithKey("openai")
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(p)

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		APIPath:         "/v1/chat/completions",
		MaxTokens:       1000, // well within 4096
	}
	plans, err := p.Plan(context.Background(), rc, cat, pool)
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected at least one plan")
	}
}

func TestPlanner_RequestMaxTokens_ExceedsModelLimit_400(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")

	cat := buildCatalog("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "https://api.openai.com",
		Priority:     1,
		MaxOutput:    4096,
	})
	pool := poolWithKey("openai")
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(p)

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		APIPath:         "/v1/chat/completions",
		MaxTokens:       8192, // exceeds 4096
	}
	_, err := p.Plan(context.Background(), rc, cat, pool)
	if err == nil {
		t.Fatal("expected 400 invalid_param when MaxTokens > MaxOutput, got nil")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	if apiErr.HTTPStatus != 400 {
		t.Errorf("expected 400, got %d", apiErr.HTTPStatus)
	}
	if apiErr.Code != "invalid_param" {
		t.Errorf("expected code invalid_param, got %q", apiErr.Code)
	}
	if apiErr.Param != "max_tokens" {
		t.Errorf("expected Param=max_tokens, got %q", apiErr.Param)
	}
}

func TestPlanner_RequestMaxTokens_ExactlyAtLimit_OK(t *testing.T) {
	// Boundary: MaxTokens == MaxOutput is allowed.
	cat := buildCatalog("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "https://api.openai.com",
		Priority:     1,
		MaxOutput:    4096,
	})
	pool := poolWithKey("openai")
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(p)

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		APIPath:         "/v1/chat/completions",
		MaxTokens:       4096,
	}
	_, err := p.Plan(context.Background(), rc, cat, pool)
	if err != nil {
		t.Fatalf("expected success at exact boundary, got %v", err)
	}
}

func TestPlanner_RequestMaxTokens_ModelMaxOutputUnset_NoCheck(t *testing.T) {
	// MaxOutput=0 means "unset" — catalog publisher hasn't told us. We
	// must NOT block, otherwise legitimate models without published caps
	// become unusable.
	cat := buildCatalog("custom-model", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "custom-model",
		BaseURL:      "https://api.openai.com",
		Priority:     1,
		MaxOutput:    0, // unset
	})
	pool := poolWithKey("openai")
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(p)

	rc := &model.RequestContext{
		Model:           "custom-model",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		APIPath:         "/v1/chat/completions",
		MaxTokens:       99999, // huge — would normally fail, but no cap available
	}
	_, err := p.Plan(context.Background(), rc, cat, pool)
	if err != nil {
		t.Fatalf("MaxOutput unset must skip per-model check, got %v", err)
	}
}

func TestPlanner_RequestMaxTokens_Absent_NoCheck(t *testing.T) {
	// MaxTokens=0 means "absent" (omitempty semantics). Don't block.
	cat := buildCatalog("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "https://api.openai.com",
		Priority:     1,
		MaxOutput:    4096,
	})
	pool := poolWithKey("openai")
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(p)

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		APIPath:         "/v1/chat/completions",
		MaxTokens:       0, // absent
	}
	_, err := p.Plan(context.Background(), rc, cat, pool)
	if err != nil {
		t.Fatalf("MaxTokens absent must skip check, got %v", err)
	}
}

func TestPlanner_RequestMaxTokens_MultiRoute_UsesMaxAcrossRoutes(t *testing.T) {
	// Multiple routes with different MaxOutput: use the MAX so the
	// client can be served by the more-permissive route. Per-route
	// truncation can still happen at the upstream level if the planner
	// picks the smaller-cap route, but the gateway shouldn't preemptively
	// reject a request that ANY available route could serve.
	cat := buildCatalog("gpt-4o",
		model.ModelRoute{
			ProviderID: "openai-eu", UpstreamName: "gpt-4o",
			BaseURL: "https://api.eu.openai.com", Priority: 1, MaxOutput: 2048,
		},
		model.ModelRoute{
			ProviderID: "openai-us", UpstreamName: "gpt-4o",
			BaseURL: "https://api.openai.com", Priority: 2, MaxOutput: 8192,
		},
	)
	pool := model.NewKeyPool()
	pool.SwapKeys(map[string][]model.PoolKey{
		"openai-eu": {{ID: "k-eu", Plaintext: "k", Status: model.PoolKeyStatusEnabled}},
		"openai-us": {{ID: "k-us", Plaintext: "k", Status: model.PoolKeyStatusEnabled}},
	})

	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(p)

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		APIPath:         "/v1/chat/completions",
		MaxTokens:       4096, // exceeds EU (2048) but within US (8192)
	}
	_, err := p.Plan(context.Background(), rc, cat, pool)
	if err != nil {
		t.Fatalf("multi-route: must accept request when any route allows it, got %v", err)
	}
}
