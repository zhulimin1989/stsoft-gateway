package configsync

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

// Design ref: 测试用例 6.2.1 编译含 Budget
func TestBuildKeyMeta_BasicFields(t *testing.T) {
	input := &KeyMetaInput{
		KeyID:       "key-001",
		WorkspaceID: "ws-001",
		TenantID:    "tenant-001",
		RawKey:      "tk-test-key",
		Status:      model.KeyStatusActive,
		ExpiresAt:   0,
		Policies: []model.EffectivePolicy{
			testutil.RateLimitPolicy("rpm", "key", "key-001", 1000),
			testutil.BudgetPolicy("key", "key-001", 10000000),
		},
	}

	meta := BuildKeyMeta(input)

	if meta.KeyID != "key-001" {
		t.Errorf("expected KeyID key-001, got %s", meta.KeyID)
	}
	if got := meta.ScopeAttrs["workspace_id"]; got != "ws-001" {
		t.Errorf("expected scope_attrs.workspace_id=ws-001, got %s", got)
	}
	if got := meta.ScopeAttrs["tenant_id"]; got != "tenant-001" {
		t.Errorf("expected scope_attrs.tenant_id=tenant-001, got %s", got)
	}
	if meta.Status != model.KeyStatusActive {
		t.Errorf("expected active status, got %s", meta.Status)
	}
	if meta.SchemaVersion != model.PolicySchemaVersion {
		t.Errorf("expected schema_version=%d, got %d", model.PolicySchemaVersion, meta.SchemaVersion)
	}
	if len(meta.Policies) != 2 {
		t.Errorf("expected 2 policies, got %d", len(meta.Policies))
	}
	if meta.Policies[0].LimitValue != 1000 {
		t.Errorf("expected rpm limit 1000, got %d", meta.Policies[0].LimitValue)
	}
	if meta.Policies[1].LimitValue != 10000000 {
		t.Errorf("expected budget LimitValue 10M, got %d", meta.Policies[1].LimitValue)
	}
	// T52: KeyHash / PolicyIDs fields removed from KeyMeta.
}

// Design ref: 测试用例 6.2.2 编译含 Limit
func TestBuildKeyMeta_WithLimits(t *testing.T) {
	input := &KeyMetaInput{
		KeyID:    "key-002",
		TenantID: "tenant-001",
		RawKey:   "tk-another-key",
		Status:   model.KeyStatusActive,
		Policies: []model.EffectivePolicy{
			testutil.RateLimitPolicy("rpm", "key", "key-002", 500),
			testutil.RateLimitPolicy("tpm", "key", "key-002", 50000),
			testutil.ConcurrencyPolicy("key", "key-002", 20),
		},
		AllowedModels: []string{"gpt-4o", "claude-sonnet"},
		IPWhitelist:   []string{"10.0.0.0/24"},
	}

	meta := BuildKeyMeta(input)

	if len(meta.Policies) != 3 {
		t.Errorf("expected 3 policies, got %d", len(meta.Policies))
	}
	if len(meta.AllowedModels) != 2 {
		t.Errorf("expected 2 allowed models, got %d", len(meta.AllowedModels))
	}
	if len(meta.IPWhitelist) != 1 {
		t.Errorf("expected 1 IP whitelist entry, got %d", len(meta.IPWhitelist))
	}
}

// T52: TestBuildKeyMeta_HashConsistency / TestBuildKeyMeta_DifferentKeys_DifferentHashes
// removed — KeyHash field was removed from KeyMeta. The hash is now the Redis
// Hash field and is computed by callers (keyhash.Compute), not stored in the
// value. See internal/auth/keyhash/keyhash_test.go for hash-algorithm coverage.

func TestBuildKeyMeta_NewFields(t *testing.T) {
	input := &KeyMetaInput{
		KeyID:       "k1",
		WorkspaceID: "ws1",
		TenantID:    "t1",
		RawKey:      "sk-test",
		Status:      "active",
		Policies: []model.EffectivePolicy{
			testutil.ConcurrencyPolicy("key", "k1", 10),
			testutil.BudgetPolicy("workspace", "ws1", 500000),
		},
	}
	meta := BuildKeyMeta(input)
	if got := meta.ScopeAttrs["workspace_id"]; got != "ws1" {
		t.Errorf("expected scope_attrs.workspace_id=ws1, got %q", got)
	}
	if len(meta.Policies) != 2 {
		t.Errorf("expected 2 policies, got %d", len(meta.Policies))
	}
}
