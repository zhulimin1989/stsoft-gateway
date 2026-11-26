package upstream

import (
	"fmt"
	"maps"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// RequestAdapter converts an internal StandardRequest into a Provider-specific HTTP request.
// Each provider (OpenAI, Anthropic, Gemini) implements this interface.
// Design ref: 网关功能.md 五-1 请求格式转换
type RequestAdapter interface {
	// BuildRequest creates the Provider-specific HTTP request from the standard request.
	BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error)
	// Name returns the adapter name.
	Name() string
}

// RawRequestAdapter is the optional fast-path companion to RequestAdapter.
// Adapters that implement it accept a pre-built body in upstream-protocol
// format and only contribute URL + headers + auth wrapping. Used by the
// dispatch fast path for same-protocol requests where the inbound rawBody
// can be patched (model rename, metadata strip) without a full
// decode/encode roundtrip.
//
// Adapters that do not implement RawRequestAdapter remain fully functional;
// the transport falls back to the standard BuildRequest path for them.
type RawRequestAdapter interface {
	// BuildRequestRaw wraps a pre-built body as a Provider HTTP request.
	// The body is opaque to the adapter — callers are responsible for any
	// upstream-format mutations (e.g. patching the model field).
	BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error)
}

// ResponseAdapter parses Provider-specific responses into internal standard format.
// Design ref: 网关功能.md 六-5 响应格式转换
type ResponseAdapter interface {
	// ParseResponse parses a non-streaming response body into StandardResponse.
	ParseResponse(body []byte) (*model.StandardResponse, error)
	// ParseEvent parses a single SSE event block into the internal stream event model.
	ParseEvent(event []byte) (*model.StandardStreamEvent, error)
	// Name returns the adapter name.
	Name() string
}

type adapterRuntime struct {
	requestAdapters  map[string]RequestAdapter
	responseAdapters map[string]ResponseAdapter
	protocolBundles  map[string]ProtocolAdapterBundle
	profiles         map[string]providerprofile.Profile
}

func newAdapterRuntime() *adapterRuntime {
	return &adapterRuntime{
		requestAdapters:  make(map[string]RequestAdapter),
		responseAdapters: make(map[string]ResponseAdapter),
		protocolBundles:  make(map[string]ProtocolAdapterBundle),
		profiles:         make(map[string]providerprofile.Profile),
	}
}

func (rt *adapterRuntime) clone() *adapterRuntime {
	if rt == nil {
		return newAdapterRuntime()
	}
	return &adapterRuntime{
		requestAdapters:  maps.Clone(rt.requestAdapters),
		responseAdapters: maps.Clone(rt.responseAdapters),
		protocolBundles:  maps.Clone(rt.protocolBundles),
		profiles:         maps.Clone(rt.profiles),
	}
}

// AdapterRegistry is the compatibility facade over adapter registration.
// Legacy callers can still register adapters directly by provider/bundle key,
// while new wiring can register protocol bundles and provider profiles
// separately, then let Resolve* select the concrete adapter.
type AdapterRegistry struct {
	mu sync.Mutex
	rt atomic.Pointer[adapterRuntime]
}

// ProviderBinding is the resolved transport-facing wiring for one provider
// attempt. It answers "which profile/bundle/protocol did this provider end up
// using?" and is safe to log.
//
// Plan-aware hot-path selection is uniquely determined by OutboundSpec's
// outbound protocol; no provider_id override mechanism exists.
type ProviderBinding struct {
	ProviderID        string
	ProfileFound      bool
	BundleKey         string
	ProfileProtocol   string
	UpstreamProtocol  string
	DefaultAuthType   string
	DefaultAPIVersion string
}

func NewAdapterRegistry() *AdapterRegistry {
	r := &AdapterRegistry{}
	r.rt.Store(newAdapterRuntime())
	return r
}

func (r *AdapterRegistry) runtime() *adapterRuntime {
	if r == nil {
		return newAdapterRuntime()
	}
	if rt := r.rt.Load(); rt != nil {
		return rt
	}
	return newAdapterRuntime()
}

func (r *AdapterRegistry) updateRuntimeLocked(mutate func(*adapterRuntime)) {
	if r == nil || mutate == nil {
		return
	}
	next := r.runtime().clone()
	mutate(next)
	r.rt.Store(next)
}

// RegisterRequest installs a request adapter keyed directly by providerID,
// bypassing the provider-profile → bundle resolution path. Production
// wiring should NEVER call this — use RegisterProtocolBundle with a stable
// bundle key (providerprofile.Bundle*) or the plan-aware OutboundSpec path.
//
// Deprecated: 2026-05-26 — test-only path. Production calls to this method
// register a single adapter per provider, breaking the protocol × bundle
// matrix (a multi-binding provider would silently lose all but one
// protocol adapter). The boot audit in NewDefaultAdapterRegistry logs a
// warning when this path has been used. Future cleanup: gate behind a
// testing.T sentinel and move tests to RegisterProtocolBundle.
func (r *AdapterRegistry) RegisterRequest(providerID string, a RequestAdapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateRuntimeLocked(func(rt *adapterRuntime) {
		rt.requestAdapters[providerID] = a
	})
}

// RegisterResponse is the response-side counterpart of RegisterRequest.
//
// Deprecated: 2026-05-26 — test-only path. Same rationale as
// RegisterRequest; see that doc.
func (r *AdapterRegistry) RegisterResponse(providerID string, a ResponseAdapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateRuntimeLocked(func(rt *adapterRuntime) {
		rt.responseAdapters[providerID] = a
	})
}

// LegacyAdapterAudit reports the number of providers registered through
// the deprecated RegisterRequest / RegisterResponse paths versus the
// canonical RegisterProtocolBundle path. Production wiring builds the
// registry via NewDefaultAdapterRegistry which only registers bundles,
// so a non-zero LegacyRequestCount / LegacyResponseCount in production
// indicates a regression (test fixture wired into prod, or a new
// integration that didn't follow the bundle path). Emitted at boot by
// NewDefaultAdapterRegistry for fleet-wide visibility.
type LegacyAdapterAudit struct {
	LegacyRequestCount   int
	LegacyResponseCount  int
	LegacyRequestKeys    []string
	LegacyResponseKeys   []string
	ProtocolBundleCount  int
	ProtocolBundleKeys   []string
	ProviderProfileCount int
}

// AuditLegacy returns a snapshot of the current registry split between
// legacy (per-provider) and bundle-based registrations. Safe to call any
// time after registration completes; reads the atomically-published
// runtime so concurrent registrations do not race the audit reader.
func (r *AdapterRegistry) AuditLegacy() LegacyAdapterAudit {
	rt := r.runtime()
	audit := LegacyAdapterAudit{
		LegacyRequestCount:   len(rt.requestAdapters),
		LegacyResponseCount:  len(rt.responseAdapters),
		ProtocolBundleCount:  len(rt.protocolBundles),
		ProviderProfileCount: len(rt.profiles),
	}
	for k := range rt.requestAdapters {
		audit.LegacyRequestKeys = append(audit.LegacyRequestKeys, k)
	}
	for k := range rt.responseAdapters {
		audit.LegacyResponseKeys = append(audit.LegacyResponseKeys, k)
	}
	for k := range rt.protocolBundles {
		audit.ProtocolBundleKeys = append(audit.ProtocolBundleKeys, k)
	}
	sort.Strings(audit.LegacyRequestKeys)
	sort.Strings(audit.LegacyResponseKeys)
	sort.Strings(audit.ProtocolBundleKeys)
	return audit
}

func (r *AdapterRegistry) GetRequestAdapter(providerID string) RequestAdapter {
	rt := r.runtime()
	if a := rt.requestAdapters[providerID]; a != nil {
		return a
	}
	if bundle, ok := rt.protocolBundles[providerID]; ok {
		return bundle.Request
	}
	return rt.requestAdapters[providerID]
}

func (r *AdapterRegistry) GetResponseAdapter(providerID string) ResponseAdapter {
	rt := r.runtime()
	if a := rt.responseAdapters[providerID]; a != nil {
		return a
	}
	if bundle, ok := rt.protocolBundles[providerID]; ok {
		return bundle.Response
	}
	return rt.responseAdapters[providerID]
}

func (r *AdapterRegistry) GetRerankAdapter(bundleKey string) protocol.RerankAdapter {
	if bundle, ok := r.runtime().protocolBundles[bundleKey]; ok {
		return bundle.Rerank
	}
	return nil
}

func (r *AdapterRegistry) RegisterProtocolBundle(bundleKey string, bundle ProtocolAdapterBundle) {
	if bundleKey == "" {
		panic("upstream: protocol bundle key must not be empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.runtime().protocolBundles[bundleKey]; exists {
		panic("upstream: duplicate protocol bundle: " + bundleKey)
	}
	r.updateRuntimeLocked(func(rt *adapterRuntime) {
		rt.protocolBundles[bundleKey] = bundle
	})
}

func (r *AdapterRegistry) GetProtocolBundle(bundleKey string) (ProtocolAdapterBundle, bool) {
	bundle, ok := r.runtime().protocolBundles[bundleKey]
	return bundle, ok
}

func (r *AdapterRegistry) SetProviderProfiles(profiles *providerprofile.Registry) {
	items := map[string]providerprofile.Profile(nil)
	if profiles != nil {
		items = profiles.All()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateRuntimeLocked(func(rt *adapterRuntime) {
		if items == nil {
			rt.profiles = make(map[string]providerprofile.Profile)
			return
		}
		rt.profiles = maps.Clone(items)
	})
}

// ResolveBinding is the legacy provider-profile lookup for non-plan callsites.
// Hot-path requests should use ResolveBindingForPlan so the planner-stamped
// OutboundSpec, not provider_id or api_type, selects the bundle.
func (r *AdapterRegistry) ResolveBinding(providerID string) ProviderBinding {
	rt := r.runtime()
	binding := ProviderBinding{
		ProviderID: providerID,
		BundleKey:  providerID,
	}
	if profile, ok := rt.profiles[providerID]; ok {
		binding.ProfileFound = true
		binding.ProfileProtocol = profile.UpstreamProtocol
		binding.DefaultAuthType = profile.DefaultAuthType
		binding.DefaultAPIVersion = profile.DefaultAPIVersion
		if key := profile.BundleKey(); key != "" {
			binding.BundleKey = key
		}
	}
	binding.UpstreamProtocol = binding.ProfileProtocol
	return binding
}

func (r *AdapterRegistry) ResolveAdapterKey(providerID string) string {
	return r.ResolveBinding(providerID).BundleKey
}

func (r *AdapterRegistry) ResolveRequestAdapter(providerID string) RequestAdapter {
	return r.GetRequestAdapter(r.ResolveAdapterKey(providerID))
}

func (r *AdapterRegistry) ResolveResponseAdapter(providerID string) ResponseAdapter {
	return r.GetResponseAdapter(r.ResolveAdapterKey(providerID))
}

// adapterBundleKeyForPlan resolves the adapter bundle key for an attempt
// plan. Preference order (G4 D1, design/G4-wire-purity-migration.md §3.0):
//
//  1. plan.OutboundSpec.AdapterBundle — the planner-stamped bundle, decoupled
//     from the outbound protocol enum (keeps GLM coding's zhipu body
//     adaptation selected once its outbound protocol turns pure "openai").
//  2. bindingspec.AdapterBundleKey(OutboundProtocol) — legacy fallback for
//     specs built outside the planner stamping path (probe/minimal specs).
//
// Missing OutboundSpec, or an empty/unknown protocol with no stamp, returns
// ok=false so every caller keeps failing closed instead of guessing from
// provider_id — the pre-G4 semantics, unchanged.
func adapterBundleKeyForPlan(plan model.AttemptPlan) (string, bool) {
	spec := plan.OutboundSpec
	if spec == nil {
		return "", false
	}
	if spec.AdapterBundle != "" {
		return spec.AdapterBundle, true
	}
	if spec.OutboundProtocol == "" {
		return "", false
	}
	return bindingspec.AdapterBundleKey(spec.OutboundProtocol)
}

// ResolveRequestAdapterForPlan is the binding-aware request-adapter lookup.
// The plan must carry an OutboundSpec produced by the planner; missing or
// unknown protocol returns nil so callers fail closed instead of guessing from
// provider_id.
func (r *AdapterRegistry) ResolveRequestAdapterForPlan(plan model.AttemptPlan) RequestAdapter {
	if bundle, ok := adapterBundleKeyForPlan(plan); ok {
		return r.GetRequestAdapter(bundle)
	}
	return nil
}

// ResolveResponseAdapterForPlan is the response-side counterpart to
// ResolveRequestAdapterForPlan.
func (r *AdapterRegistry) ResolveResponseAdapterForPlan(plan model.AttemptPlan) ResponseAdapter {
	if bundle, ok := adapterBundleKeyForPlan(plan); ok {
		return r.GetResponseAdapter(bundle)
	}
	return nil
}

// ResolveRerankAdapterForPlan selects the rerank-capability adapter from the
// planner-stamped OutboundSpec. Missing OutboundSpec or bundle support returns
// nil so transport/responder fail closed instead of guessing from provider_id.
func (r *AdapterRegistry) ResolveRerankAdapterForPlan(plan model.AttemptPlan) protocol.RerankAdapter {
	if bundle, ok := adapterBundleKeyForPlan(plan); ok {
		return r.GetRerankAdapter(bundle)
	}
	return nil
}

// ResolveAdapterKeyForPlan returns the bundle key for an attempt plan.
func (r *AdapterRegistry) ResolveAdapterKeyForPlan(plan model.AttemptPlan) string {
	bundle, _ := adapterBundleKeyForPlan(plan)
	return bundle
}

// ResolveBindingForPlan returns the full ProviderBinding for an attempt plan.
// The executor uses this to populate rc.UpstreamProtocol and log fields from
// the exact OutboundSpec that was selected by routing.
func (r *AdapterRegistry) ResolveBindingForPlan(plan model.AttemptPlan) ProviderBinding {
	if bundle, ok := adapterBundleKeyForPlan(plan); ok {
		return ProviderBinding{
			ProviderID:       plan.ProviderID,
			ProfileFound:     true,
			BundleKey:        bundle,
			ProfileProtocol:  plan.OutboundSpec.OutboundProtocol,
			UpstreamProtocol: plan.OutboundSpec.OutboundProtocol,
			DefaultAuthType:  plan.OutboundSpec.AuthScheme,
		}
	}
	return ProviderBinding{ProviderID: plan.ProviderID}
}

// ValidateProviderProfiles ensures every provider profile resolves to a
// registered adapter bundle. This gives the gateway a fast-fail startup check
// when a new provider is added but its adapter bundle registration is missing.
func (r *AdapterRegistry) ValidateProviderProfiles(profiles *providerprofile.Registry) error {
	bundles := r.runtime().protocolBundles
	if len(bundles) == 0 {
		return fmt.Errorf("upstream: no protocol bundles registered")
	}

	items := r.runtime().profiles
	if profiles != nil {
		items = profiles.All()
	}
	if len(items) == 0 {
		return nil
	}

	var missing []string
	for providerID, profile := range items {
		bundleKey := profile.BundleKey()
		bundle, ok := bundles[bundleKey]
		if !ok || bundle.Request == nil || bundle.Response == nil {
			missing = append(missing, providerID+"->"+bundleKey)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return fmt.Errorf("upstream: provider profiles missing adapter bundles: %v", missing)
}
