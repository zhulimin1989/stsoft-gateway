package routing

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

var installPlannerBenchLoggerOnce sync.Once

func installPlannerBenchLogger() {
	installPlannerBenchLoggerOnce.Do(func() {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	})
}

func makeBenchPlannerContext() *model.RequestContext {
	rc := model.NewRequestContext(60_000)
	rc.RequestID = "planner-bench"
	rc.APIPath = "/v1/chat/completions"
	rc.RequestMethod = http.MethodPost
	rc.InboundProtocol = "openai"
	rc.Model = "gpt-4o"
	return rc
}

func makeBenchCatalogAndPool(providerCount, keysPerProvider int, addFallback bool) (*model.ModelCatalog, *model.KeyPool) {
	catalog := model.NewModelCatalog()
	pool := model.NewKeyPool()

	routes := make([]model.ModelRoute, 0, providerCount)
	for i := 0; i < providerCount; i++ {
		providerID := "provider-" + strconvItoa(i)
		routes = append(routes, model.ModelRoute{
			ProviderID:   providerID,
			UpstreamName: "gpt-4o-upstream-" + strconvItoa(i),
			BaseURL:      "http://upstream-" + strconvItoa(i),
			Priority:     i + 1,
			Weight:       100,
			Capabilities: []string{"chat", "tools", "json_mode"},
		})

		keys := make([]model.PoolKey, 0, keysPerProvider)
		for j := 0; j < keysPerProvider; j++ {
			keys = append(keys, model.PoolKey{
				ID:         providerID + "-key-" + strconvItoa(j),
				ProviderID: providerID,
				Plaintext:  "sk-" + providerID + "-" + strconvItoa(j),
				Status:     "enabled",
				Priority:   j + 1,
				Weight:     100,
			})
		}
		pool.SetProviderKeys(providerID, keys)
	}

	catalog.InjectSingleModel("gpt-4o", routes)
	catalog.DefaultStrategies["gpt-4o"] = "priority"
	catalog.DefaultRoutePolicies["gpt-4o"] = model.RoutePolicy{
		RequiredCapabilities: []string{"chat"},
	}

	if addFallback {
		allowFallback := true
		catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"
		catalog.DefaultRoutePolicies["gpt-4o"] = model.RoutePolicy{
			AllowFallback:        &allowFallback,
			RequiredCapabilities: []string{"chat"},
		}
		catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{{
			ProviderID:   "provider-fallback",
			UpstreamName: "gpt-4o-mini-upstream",
			BaseURL:      "http://fallback-upstream",
			Priority:     1,
			Weight:       100,
			Capabilities: []string{"chat"},
		}})
		pool.SetProviderKeys("provider-fallback", []model.PoolKey{{
			ID:         "provider-fallback-key-0",
			ProviderID: "provider-fallback",
			Plaintext:  "sk-provider-fallback-0",
			Status:     "enabled",
			Priority:   1,
			Weight:     100,
		}})
	}

	return catalog, pool
}

func BenchmarkPlanner_SingleRoute(b *testing.B) {
	installPlannerBenchLogger()
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	catalog, pool := makeBenchCatalogAndPool(1, 1, false)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		plans, err := planner.Plan(context.Background(), makeBenchPlannerContext(), catalog, pool)
		if err != nil {
			b.Fatalf("unexpected error: %v", err)
		}
		if len(plans) != 1 {
			b.Fatalf("expected 1 plan, got %d", len(plans))
		}
	}
}

func BenchmarkPlanner_MultiProviderMultiKey(b *testing.B) {
	installPlannerBenchLogger()
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	catalog, pool := makeBenchCatalogAndPool(10, 5, false)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		plans, err := planner.Plan(context.Background(), makeBenchPlannerContext(), catalog, pool)
		if err != nil {
			b.Fatalf("unexpected error: %v", err)
		}
		if len(plans) != 50 {
			b.Fatalf("expected 50 plans, got %d", len(plans))
		}
	}
}

func BenchmarkPlanner_WithFallbackChain(b *testing.B) {
	installPlannerBenchLogger()
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(1)
	catalog, pool := makeBenchCatalogAndPool(4, 3, true)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		plans, err := planner.Plan(context.Background(), makeBenchPlannerContext(), catalog, pool)
		if err != nil {
			b.Fatalf("unexpected error: %v", err)
		}
		if len(plans) != 13 {
			b.Fatalf("expected 13 plans, got %d", len(plans))
		}
	}
}

func strconvItoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
