package configsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// LoadSingleModel performs the 3-hash compound lookup (gw:model_catalog +
// gw:routes + gw:providers) scoped to one model_id and returns the
// []ModelRoute that ModelCatalog.Resolve would have produced for that model.
// Designed to be wired into ModelCatalog.SetMissFallback so per-request
// in-memory cache misses fall through to Redis rather than declaring the
// model missing on in-memory absence alone.
//
// Field assembly mirrors BuildModelCatalog (catalog_loader.go) so the routes
// produced here are indistinguishable from what the startup bulk-load path
// would have placed in the catalog. Drift between the two would let a
// fallback-served request behave differently from a hit-served one —
// surfaces as "this model works after server restart but not before".
//
// Return semantics:
//   - (routes, nil)  — found, may be empty slice if all RouteEntries were
//     disabled or their providers were missing/disabled (legitimate "no
//     usable route" state).
//   - (nil, nil)     — Redis confirms the model truly doesn't exist (catalog
//     or routes hash lacks the field). Callers should treat this as a real
//     "model not found".
//   - (nil, err)     — Redis transport error. Callers must NOT treat this as
//     a real miss; surface as 5xx so retry can recover.
func (l *ConfigLoader) LoadSingleModel(ctx context.Context, modelID string) ([]model.ModelRoute, error) {
	v, err, _ := l.loadGroup.Do("model:"+modelID, func() (any, error) {
		loadCtx, cancel := detachedRedisCtx(ctx, fallbackTimeout)
		defer cancel()
		return l.loadSingleModelFromRedis(loadCtx, modelID)
	})
	if err != nil {
		return nil, err
	}
	routes, _ := v.([]model.ModelRoute)
	return routes, nil
}

func (l *ConfigLoader) loadSingleModelFromRedis(ctx context.Context, modelID string) ([]model.ModelRoute, error) {
	catJSON, err := l.redis.HGet(ctx, KeyModelCatalog, modelID)
	if err != nil {
		if isRedisNilErr(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("HGet %s/%s: %w", KeyModelCatalog, modelID, err)
	}
	var mc ModelCatalogEntry
	if err := json.Unmarshal([]byte(catJSON), &mc); err != nil {
		return nil, fmt.Errorf("unmarshal catalog entry %q: %w", modelID, err)
	}

	routeJSON, err := l.redis.HGet(ctx, KeyRoutes, modelID)
	if err != nil {
		if isRedisNilErr(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("HGet %s/%s: %w", KeyRoutes, modelID, err)
	}
	var route RouteConfig
	if err := json.Unmarshal([]byte(routeJSON), &route); err != nil {
		return nil, fmt.Errorf("unmarshal route %q: %w", modelID, err)
	}

	var routes []model.ModelRoute
	for _, entry := range route.Providers {
		if entry.Status != "active" {
			continue
		}
		provJSON, err := l.redis.HGet(ctx, KeyProviders, entry.ProviderID)
		if err != nil {
			if isRedisNilErr(err) {
				continue
			}
			return nil, fmt.Errorf("HGet %s/%s: %w", KeyProviders, entry.ProviderID, err)
		}
		var provider ProviderInfo
		if err := json.Unmarshal([]byte(provJSON), &provider); err != nil {
			continue
		}
		if provider.Status != "active" {
			continue
		}
		routes = append(routes, model.ModelRoute{
			ProviderID:               entry.ProviderID,
			UpstreamName:             entry.UpstreamModel,
			BaseURL:                  provider.BaseURL,
			Priority:                 entry.Priority,
			Weight:                   entry.Weight,
			MaxOutput:                mc.MaxOutput,
			ContextWindow:            mc.ContextWindow,
			Capabilities:             model.NormalizeCapabilities(mc.Capabilities),
			APIVersion:               entry.APIVersion,
			AnthropicBeta:            entry.AnthropicBeta,
			ComplianceTags:           model.NormalizeLowerStrings(entry.ComplianceTags),
			Compliance:               model.NormalizeCompliancePolicy(entry.Compliance),
			RequestParamPolicy:       mergeRequestParamPolicy(mc.RequestParamPolicy, entry.RequestParamPolicy),
			ProtocolStrategy:         entry.ProtocolStrategy,
			ProtocolStrategyOverride: cloneStringPtr(entry.ProtocolStrategyOverride),
			OwnedBy:                  mc.OwnedBy,
		})
	}

	return routes, nil
}

// isRedisNilErr returns true for the canonical "key/field absent" signal
// across both production paths (infra.ErrRedisNil sentinel from real
// RedisClient impls) and the configsync test mockHashRedis (which currently
// constructs a sibling fmt.Errorf("redis: nil") rather than reusing the
// sentinel). String fallback is harmless in production since
// infra.ErrRedisNil's own Error() text is exactly "redis: nil".
func isRedisNilErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, infra.ErrRedisNil) {
		return true
	}
	return err.Error() == "redis: nil"
}
