package providerprofile

import (
	"sort"
	"strings"
	"sync"
)

// ProfileBuilder constructs a Profile for one provider instance given its
// system-wide unique providerID. Each protocol family registers one
// builder under its api_type key.
//
// Builders are stateless functions — adding a new protocol means dropping
// in a single new file (`builtin_xxx.go`) that calls RegisterProfileBuilder
// in init(). No need to modify the central provider list (there isn't one
// anymore) or touch any wiring code.
type ProfileBuilder func(providerID string) Profile

var (
	profileBuilders   = map[string]ProfileBuilder{}
	// profileAliases records legacy / vendor-name api_type values that
	// resolve to a canonical api_type's builder. Keyed by alias name,
	// value is the canonical api_type. Surfaced via RegisteredAPITypeAliases
	// so startup log and admindebug UI can show "zhipu → glm" rather than
	// listing both side-by-side as if they were distinct protocol families.
	profileAliases    = map[string]string{}
	profileBuildersMu sync.RWMutex
)

// RegisterProfileBuilder associates an api_type value with the profile
// builder used at provider-load time. Called once per protocol family
// from init() in builtin_<protocol>.go files. apiType is the wire-level
// `api_type` field admin sends in PUT /admin/api/v1/providers, e.g.
// "openai" / "anthropic" / "gemini" / "glm" / "doubao" / "azure".
//
// Panics on duplicate registration so init-time collisions surface
// during startup, not at runtime.
func RegisterProfileBuilder(apiType string, b ProfileBuilder) {
	if apiType == "" {
		panic("providerprofile: RegisterProfileBuilder with empty api_type")
	}
	if b == nil {
		panic("providerprofile: RegisterProfileBuilder with nil builder for " + apiType)
	}
	profileBuildersMu.Lock()
	defer profileBuildersMu.Unlock()
	if _, dup := profileBuilders[apiType]; dup {
		panic("providerprofile: duplicate ProfileBuilder for api_type: " + apiType)
	}
	profileBuilders[apiType] = b
}

// RegisterProfileBuilderAlias makes alias resolve to the same builder as
// canonical. Used for legacy vendor-name api_type values that pre-date
// the protocol-name convention (e.g. `api_type:"zhipu"` is an alias for
// `glm` because old admin records still publish the vendor name).
//
// Aliases participate in RegisteredAPITypes (so validation accepts them
// in PUT /admin/api/v1/providers) but are surfaced separately via
// RegisteredAPITypeAliases so log output and admindebug UI can
// distinguish "this is the same protocol under a different name" from
// "this is a new protocol family".
//
// Panics if canonical isn't registered yet, or if alias collides with an
// existing builder / alias — init-time collisions should surface at
// startup, not at runtime.
func RegisterProfileBuilderAlias(alias, canonical string) {
	if alias == "" {
		panic("providerprofile: RegisterProfileBuilderAlias with empty alias")
	}
	if canonical == "" {
		panic("providerprofile: RegisterProfileBuilderAlias with empty canonical")
	}
	profileBuildersMu.Lock()
	defer profileBuildersMu.Unlock()
	builder, ok := profileBuilders[canonical]
	if !ok {
		panic("providerprofile: alias target not registered: " + canonical)
	}
	if _, dup := profileBuilders[alias]; dup {
		panic("providerprofile: alias name collides with existing builder: " + alias)
	}
	profileBuilders[alias] = builder
	profileAliases[alias] = canonical
}

// GetProfileBuilder returns the builder registered for apiType. Returns
// false when no protocol family matches — callers should fall back to a
// known-good default (typically the "openai" builder) and emit a warn so
// operators notice misconfigured providers.
func GetProfileBuilder(apiType string) (ProfileBuilder, bool) {
	profileBuildersMu.RLock()
	defer profileBuildersMu.RUnlock()
	b, ok := profileBuilders[apiType]
	return b, ok
}

// DefaultAuthTypeFor returns the canonical auth header pattern for an api_type
// (e.g. "openai" → "bearer", "azure" → "x-api-key"). Returns AuthBearer when
// the api_type is empty, unknown, or whitespace — the same fallback the
// dispatch path uses.
//
// This helper is the single source of truth for "given api_type, what
// auth_type does the protocol require". Callers that historically read
// ProviderInfo.AuthType from the wire should switch to this; the wire field
// is being phased out as redundant (api_type → auth_type is a 1:1 function).
func DefaultAuthTypeFor(apiType string) string {
	builder, ok := GetProfileBuilder(strings.ToLower(strings.TrimSpace(apiType)))
	if !ok {
		return AuthBearer
	}
	if auth := builder("").DefaultAuthType; auth != "" {
		return auth
	}
	return AuthBearer
}

// APITypeSpec collapses everything routing / transport / responder
// need to know about an api_type into one resolved bundle. Returned by
// ResolveAPITypeSpec (PR-22AN.5) so the various downstream callsites
// don't drift on their own ad-hoc "ApiType → BundleKey / AuthType /
// Protocol" derivations.
type APITypeSpec struct {
	APIType          string // input, lower-cased and trimmed
	BundleKey        string // adapter bundle key (= UpstreamProtocol for current registry)
	DefaultAuthType  string // bearer / x-api-key / ...
	UpstreamProtocol string // wire protocol family
	// OutboundPathPrefix mirrors Profile.OutboundPathPrefix — the
	// api_type-specific upstream URL path root. Adapters read it to
	// diverge multi-binding providers on the wire (#69).
	OutboundPathPrefix string
}

// ResolveAPITypeSpec returns the resolved spec for a registered
// api_type. The boolean is false when the api_type isn't registered —
// callers handle that as the planner / precheck rejection path.
//
// PR-22AN.5: single helper so planner, transport, validate, and
// precheck all agree on "given api_type, what does this provider
// actually need?". Without this they'd each re-derive bundle/auth/
// protocol via inline lookups and drift over time.
func ResolveAPITypeSpec(apiType string) (APITypeSpec, bool) {
	key := strings.ToLower(strings.TrimSpace(apiType))
	builder, ok := GetProfileBuilder(key)
	if !ok {
		return APITypeSpec{APIType: key}, false
	}
	prof := builder("")
	bundle := prof.AdapterBundle
	if bundle == "" {
		bundle = prof.UpstreamProtocol
	}
	authType := prof.DefaultAuthType
	if authType == "" {
		authType = AuthBearer
	}
	return APITypeSpec{
		APIType:            key,
		BundleKey:          bundle,
		DefaultAuthType:    authType,
		UpstreamProtocol:   prof.UpstreamProtocol,
		OutboundPathPrefix: prof.OutboundPathPrefix,
	}, true
}

// RegisteredAPITypes returns all api_type values that have a builder,
// including aliases. Sorted for deterministic logging. Aliases are
// included so validation paths (admindebug PUT providers) still accept
// legacy `api_type:"zhipu"` payloads; use RegisteredAPITypeAliases to
// distinguish alias from canonical when surfacing to humans.
func RegisteredAPITypes() []string {
	profileBuildersMu.RLock()
	defer profileBuildersMu.RUnlock()
	out := make([]string, 0, len(profileBuilders))
	for k := range profileBuilders {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RegisteredAPITypeAliases returns a copy of the alias → canonical
// mapping. Used by startup log and admindebug UI to clarify that e.g.
// "zhipu" is the same protocol family as "glm", not a separate one.
// Returns an empty (non-nil) map when no aliases are registered.
func RegisteredAPITypeAliases() map[string]string {
	profileBuildersMu.RLock()
	defer profileBuildersMu.RUnlock()
	out := make(map[string]string, len(profileAliases))
	for k, v := range profileAliases {
		out[k] = v
	}
	return out
}
