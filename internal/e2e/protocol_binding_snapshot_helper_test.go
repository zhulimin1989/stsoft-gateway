package e2e

import (
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
)

func e2eInstallProviderSnapshot(planner *routing.DefaultPlanner, routes ...model.ModelRoute) {
	snapshot := routing.MapProviderSnapshot{}
	for _, route := range routes {
		if route.ProviderID == "" {
			continue
		}
		if _, ok := snapshot[route.ProviderID]; ok {
			continue
		}
		snapshot[route.ProviderID] = configsync.ProviderInfo{
			ID:               route.ProviderID,
			BaseURL:          route.BaseURL,
			Status:           "active",
			ProtocolBindings: e2eProtocolBindingsForProvider(route.ProviderID),
		}
	}
	planner.SetProviderSnapshot(snapshot)
}

func e2eInstallProviderSnapshotFromCatalog(planner *routing.DefaultPlanner, catalog *model.ModelCatalog) {
	routesByModel := catalog.AllModels()
	routes := make([]model.ModelRoute, 0, len(routesByModel))
	for _, modelRoutes := range routesByModel {
		routes = append(routes, modelRoutes...)
	}
	e2eInstallProviderSnapshot(planner, routes...)
}

func e2eProtocolBindingsForProvider(providerID string) []configsync.ProtocolBinding {
	switch providerID {
	case "anthropic":
		return e2eProtocolBindings([]string{"anthropic"})
	case "gemini":
		return e2eProtocolBindings([]string{"gemini"})
	case "doubao":
		return e2eProtocolBindings([]string{"doubao_ark"})
	case "zhipu":
		// G4 P1: std + coding can no longer share one provider split by
		// inbound protocol enum (both URLs stamp openai now — design §1.1;
		// live GLM lines were always separate providers). The generic zhipu
		// provider models the std line; coding-line tests build their
		// provider explicitly with e2eProtocolBindings([]string{"glm_coding"}).
		return e2eProtocolBindings([]string{"glm"})
	case "azure":
		return e2eProtocolBindings([]string{"azure_openai"})
	case "cohere", "cohere_v2":
		return e2eProtocolBindings([]string{"cohere_v2"})
	default:
		return e2eProtocolBindings([]string{"openai"})
	}
}
