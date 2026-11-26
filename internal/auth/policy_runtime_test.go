package auth

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestResolveRateLimitPolicies_CachesMatchedPolicies(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-1"
	rc.ProviderID = "openai"
	rc.Meta = &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		Policies: []model.EffectivePolicy{
			{
				Version:    model.PolicySchemaVersion,
				PolicyID:   "rpm.provider.openai",
				PolicyType: "rate_limit",
				Metric:     "rpm",
				Scope:      "key",
				ScopeID:    "k1",
				Window:     "1m",
				LimitValue: 100,
				Conditions: model.PolicyConditions{
					Providers: []string{"openai"},
				},
				RuntimeKeys: model.PolicyRuntimeKeys{
					Family:      "rl",
					CountSuffix: "key:{scope_id}:rpm:1m:{window_id}",
				},
			},
		},
	}

	first := resolveRateLimitPolicies(rc)
	if len(first) != 1 {
		t.Fatalf("expected 1 matched rate policy, got %d", len(first))
	}
	if !rc.MatchedPolicies.Resolved {
		t.Fatal("expected matched policies to be cached on request context")
	}

	rc.ProviderID = "anthropic"
	second := resolveRateLimitPolicies(rc)
	if len(second) != 1 {
		t.Fatalf("expected cached match to remain stable, got %d", len(second))
	}
	if second[0].PolicyID != "rpm.provider.openai" {
		t.Fatalf("expected cached policy id rpm.provider.openai, got %q", second[0].PolicyID)
	}
}

func TestResolveConcurrencyPolicies_CachesAllFamiliesTogether(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-1"
	rc.Meta = &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		Policies: []model.EffectivePolicy{
			{
				Version:    model.PolicySchemaVersion,
				PolicyID:   "rl.key.rpm",
				PolicyType: "rate_limit",
				Metric:     "rpm",
				Scope:      "key",
				ScopeID:    "k1",
				Window:     "1m",
				LimitValue: 100,
				RuntimeKeys: model.PolicyRuntimeKeys{
					Family:      "rl",
					CountSuffix: "key:{scope_id}:rpm:1m:{window_id}",
				},
			},
			{
				Version:    model.PolicySchemaVersion,
				PolicyID:   "cc.key",
				PolicyType: "concurrency",
				Metric:     "cc",
				Scope:      "key",
				ScopeID:    "k1",
				LimitValue: 2,
				RuntimeKeys: model.PolicyRuntimeKeys{
					Family:      "cc",
					CountSuffix: "key:{scope_id}:cc:count",
				},
			},
		},
	}

	concurrency := resolveConcurrencyPolicies(rc)
	if len(concurrency) != 1 {
		t.Fatalf("expected 1 concurrency policy, got %d", len(concurrency))
	}
	if len(rc.MatchedPolicies.RateLimit) != 1 {
		t.Fatalf("expected rate-limit policies to be cached together, got %d", len(rc.MatchedPolicies.RateLimit))
	}
}

// TestMatchesPolicySubject_Workspace covers the post-V2 workspace match —
// gateway no longer walks an ancestor list (publisher V2 spec §23.2:
// control-plane expands parent policies into separate EffectivePolicy
// entries at compile time). A single workspace_id in ScopeAttrs is matched
// 1:1 against the policy's ScopeID.
func TestMatchesPolicySubject_Workspace(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	rc.ScopeAttrs = map[string]string{"workspace_id": "ws-project"}

	if !matchesPolicySubject(model.EffectivePolicy{Scope: "workspace", ScopeID: "ws-project"}, rc) {
		t.Fatal("expected exact workspace match to succeed")
	}
	if matchesPolicySubject(model.EffectivePolicy{Scope: "workspace", ScopeID: "ws-other"}, rc) {
		t.Fatal("did not expect non-matching workspace policy to match")
	}
}
