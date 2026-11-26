package admindebug

// handlers_resolve.go is admindebug's runtime "dry-run" surface, sibling
// of handlers_model_map.go. The ModelMap tab shows a STATIC join — what
// the config looks like if you just stare at the four Redis units. This
// handler shows the DYNAMIC view: feed it a model string the way a
// client request would, and it walks the same code path the planner
// would (normalize → alias resolve → catalog lookup → policy resolve →
// per-route static filter) and reports who accepted / rejected and why.
//
// This catches the "static ModelMap says usable but /v1/chat/completions
// still returns no_available_provider" bug class — typically caused by:
//   - client sent "openai/gpt-4o" but catalog only has "gpt-4o"
//   - alias points at a model_id that no longer exists
//   - request requires a capability no route advertises
//   - request has compliance_tags that don't match any route's compliance
//   - request's required_params don't match upstream supports

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
)

// handleStateResolveModel runs routing.ExplainRouting against an
// operator-supplied model name. Inputs are intentionally minimal — only
// the model field is required; advanced filters (capability /
// compliance_tags / required_params / preferred_providers) can be
// supplied as JSON in the POST body to reproduce a specific failure.
//
// GET  /admindebug/state/resolve_model?model=gpt-4o
// POST /admindebug/state/resolve_model   body: ResolveRequest JSON
func (m *module) handleStateResolveModel(w http.ResponseWriter, r *http.Request) {
	req, err := parseResolveRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		writeError(w, http.StatusBadRequest, "missing 'model' parameter")
		return
	}

	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "load config: "+err.Error())
		return
	}
	if m.deps.Loader == nil {
		writeError(w, http.StatusServiceUnavailable, "loader not wired — gateway booting?")
		return
	}
	catalog := m.deps.Loader.BuildModelCatalog(gw)

	// Build a request context that ExplainRouting will see. We don't run
	// the full ingress decode path — admindebug is post-mortem
	// inspection, not a request replay tool. The RoutePolicy fields
	// below are honoured by routing.NewRequestPolicyFilter so an
	// operator can reproduce a failing request body's policy.
	rc := model.NewRequestContext(60000)
	rc.Model = req.Model
	rc.InboundProtocol = firstNonEmpty(req.InboundProtocol, "openai")
	rc.Capability = firstNonEmpty(req.Capability, "chat")
	rc.RequestContract = firstNonEmpty(req.RequestContract, "chat_completions")
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
	if req.RoutePolicy != nil {
		rc.RoutePolicy = req.RoutePolicy
	}

	defaultStrategy := ""
	if gw.Platform != nil {
		defaultStrategy = gw.Platform.DefaultProviderStrategy
	}

	providers := routing.MapProviderSnapshot(gw.Providers)
	result, explainErr := routing.ExplainRoutingWithProviders(r.Context(), rc, catalog, providers, defaultStrategy)
	resp := map[string]any{
		"input_model":      req.Model,
		"default_strategy": defaultStrategy,
	}
	if alias, ok := catalog.ResolveAlias(req.Model); ok && alias != "" {
		resp["alias_resolved_to"] = alias
	}
	if explainErr != nil {
		// routing.PlannerError carries the structured reject reason —
		// expose it directly so operators don't have to grep logs.
		if perr, ok := explainErr.(*routing.PlannerError); ok {
			resp["error"] = map[string]any{
				"reason": string(perr.Reason),
				"model":  perr.Model,
			}
		} else {
			resp["error"] = explainErr.Error()
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	resp["result"] = result
	writeJSON(w, http.StatusOK, resp)
}

// resolveRequest is the POST body shape. GET requests use ?model= query
// only and skip RoutePolicy (the common 90% case).
type resolveRequest struct {
	Model           string             `json:"model"`
	InboundProtocol string             `json:"inbound_protocol,omitempty"`
	Capability      string             `json:"capability,omitempty"`
	RequestContract string             `json:"request_contract,omitempty"`
	RoutePolicy     *model.RoutePolicy `json:"route_policy,omitempty"`
}

func parseResolveRequest(r *http.Request) (*resolveRequest, error) {
	if r.Method == http.MethodGet {
		return &resolveRequest{Model: strings.TrimSpace(r.URL.Query().Get("model"))}, nil
	}
	if r.Body == nil {
		return nil, errBadResolveBody
	}
	defer r.Body.Close()
	var req resolveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	return &req, nil
}

var errBadResolveBody = httpErr("missing request body")

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// httpErr is a tiny error-string wrapper kept local — avoids pulling in
// the stdlib "errors" package for one literal.
type httpErr string

func (e httpErr) Error() string { return string(e) }

// Compile-time assertion: this file's handler depends on configsync's
// ConfigLoader.BuildModelCatalog being available. Captured here so a
// future API change in configsync surfaces as a build error in
// admindebug rather than at runtime.
var _ = (*configsync.ConfigLoader)(nil).BuildModelCatalog
