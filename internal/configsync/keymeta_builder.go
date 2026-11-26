package configsync

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// KeyMetaInput holds the source data for building a KeyMeta.
// In v0.1 this is populated from config; in later versions from PG entities.
type KeyMetaInput struct {
	KeyID                 string
	WorkspaceID           string
	TenantID              string
	AppID                 string
	KeyType               string
	ParentKeyID           string
	PolicyIDs             []string
	RawKey                string // plaintext key (only used during build, not stored)
	Status                string
	ExpiresAt             int64
	IPWhitelist           []string
	EnforceModelWhitelist bool
	AllowedModels         []string
	Policies              []model.EffectivePolicy
	Guardrails            *model.GuardrailPolicy
}

// BuildKeyMeta compiles a KeyMetaInput into a gateway-consumable KeyMeta.
// Design ref: configsync/ — Entitlement+Quota+Limit+APIKey → KeyMeta 组装
func BuildKeyMeta(input *KeyMetaInput) *model.KeyMeta {
	hash := computeSHA256(input.RawKey)
	policyIDs := input.PolicyIDs
	if len(policyIDs) == 0 {
		policyIDs = collectPolicyIDs(input.Policies)
	}

	// Business identity goes into ScopeAttrs (publisher V2 spec §23.2).
	// Empty inputs are skipped so the gateway sees "scope undeclared" not
	// "scope=empty" — keeps MatchScope semantics clean.
	scopeAttrs := make(map[string]string, 3)
	for k, v := range map[string]string{
		"tenant_id":    input.TenantID,
		"workspace_id": input.WorkspaceID,
		"app_id":       input.AppID,
	} {
		if v != "" {
			scopeAttrs[k] = v
		}
	}
	if len(scopeAttrs) == 0 {
		scopeAttrs = nil
	}

	_ = policyIDs // T52: KeyMeta.PolicyIDs removed; UnifiedPolicyGate populates rc.PolicyIDs from matched policies instead.
	_ = hash      // T52: KeyHash field removed; the Redis Hash field IS the hash, callers don't carry it in the value.

	return &model.KeyMeta{
		KeyID:                 input.KeyID,
		ScopeAttrs:            scopeAttrs,
		Status:                input.Status,
		ExpiresAt:             input.ExpiresAt,
		IPWhitelist:           input.IPWhitelist,
		EnforceModelWhitelist: input.EnforceModelWhitelist,
		AllowedModels:         input.AllowedModels,
		SchemaVersion:         model.PolicySchemaVersion,
		Policies:              input.Policies,
		Guardrails:            input.Guardrails,
	}
}

func computeSHA256(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func collectPolicyIDs(policies []model.EffectivePolicy) []string {
	if len(policies) == 0 {
		return nil
	}
	out := make([]string, 0, len(policies))
	for _, policy := range policies {
		if id := strings.TrimSpace(policy.PolicyID); id != "" {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
