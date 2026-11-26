package auth

import (
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

type modelAliasResolver interface {
	ResolveAlias(model string) (string, bool)
}

// ModelPermissionChecker validates the requested model is in the key's allowed list.
// Design ref: 网关功能.md 二-6 模型权限检查
type ModelPermissionChecker struct {
	aliases modelAliasResolver
}

func NewModelPermissionChecker(aliases ...modelAliasResolver) *ModelPermissionChecker {
	checker := &ModelPermissionChecker{}
	if len(aliases) > 0 {
		checker.aliases = aliases[0]
	}
	return checker
}

func (c *ModelPermissionChecker) Name() string { return "model_permission" }

func (c *ModelPermissionChecker) Check(r *http.Request, rc *model.RequestContext) error {
	if rc.Meta == nil {
		return model.ErrInternal
	}
	// Model-list endpoints enumerate the catalog rather than invoking a specific model.
	// Enforcing AllowedModels here rejects the entire listing whenever the key
	// uses a whitelist, which is both user-hostile and dangerous: handleModels
	// mirrors auth 403s into the abuse detector, so a harmless catalog lookup
	// can contribute toward an IP auto-ban. The handler filters the returned
	// catalog after auth succeeds, which is the correct place to apply the
	// whitelist for this endpoint.
	if r != nil && isModelsListPath(r.URL.Path) {
		return nil
	}

	// BUG-14 (2026-05-21): defer to KeyMeta.IsModelAllowed so dispatch
	// and /v1/models listing share one source of truth. IsModelAllowed
	// treats a populated AllowedModels list as authoritative even when
	// EnforceModelWhitelist=false — closes the gap where publisher
	// misconfig (list populated + toggle absent) silently bypassed
	// dispatch enforcement while listing still filtered.
	if rc.Meta.IsModelAllowed(rc.Model) {
		return nil
	}
	// Alias resolution: rc.Model may be an alias; canonical form might be
	// the whitelisted name. Design ref: 测试用例 2.6.4 case-sensitive match.
	if c.aliases != nil {
		if canonicalModel, ok := c.aliases.ResolveAlias(rc.Model); ok && canonicalModel != "" {
			if rc.Meta.IsModelAllowed(canonicalModel) {
				return nil
			}
		}
	}
	return model.ErrModelNotAllowed
}

func isModelsListPath(path string) bool {
	switch path {
	case "/v1/models", "/models", "/v1/v1/models":
		return true
	default:
		return strings.HasPrefix(path, "/v1/models/")
	}
}
