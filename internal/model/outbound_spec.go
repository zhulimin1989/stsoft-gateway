package model

import "github.com/tokenplatform/gateway/internal/capabilityprofile"

const (
	// StreamingUsageSupportUnknown is fail-safe: the gateway must not inject
	// stream_options into an upstream whose contract is not explicit.
	StreamingUsageSupportUnknown = "unknown"
	// StreamingUsageSupportSupported means the selected binding explicitly
	// supports OpenAI-compatible stream_options.include_usage.
	StreamingUsageSupportSupported = "supported"
	// StreamingUsageSupportUnsupported means the selected binding explicitly
	// rejects either streaming_usage or stream_options.
	StreamingUsageSupportUnsupported = "unsupported"

	// Request correlation is binding-scoped because compatible upstreams do
	// not share one header/logging contract. Empty/none is fail-safe and sends
	// no gateway identifier upstream.
	RequestCorrelationNone                      = "none"
	RequestCorrelationGatewayHeader             = "gateway_header"
	RequestCorrelationUserAgent                 = "user_agent"
	RequestCorrelationGatewayHeaderAndUserAgent = "gateway_header_and_user_agent"
)

func IsRequestCorrelationMode(value string) bool {
	switch value {
	case "", RequestCorrelationNone, RequestCorrelationGatewayHeader,
		RequestCorrelationUserAgent, RequestCorrelationGatewayHeaderAndUserAgent:
		return true
	default:
		return false
	}
}

func RegisteredRequestCorrelationModes() []string {
	return []string{
		RequestCorrelationNone,
		RequestCorrelationGatewayHeader,
		RequestCorrelationUserAgent,
		RequestCorrelationGatewayHeaderAndUserAgent,
	}
}

// OutboundSpec is the immutable, planner-time-resolved description of how to
// assemble the upstream HTTP request, minus the per-attempt variables
// (api key, upstream model, api version). Mirrors docs/2026-05-27-binding-
// based-routing-redesign.md §5.1.
//
// PR4.1 introduced the type; PR4.2 hangs it off AttemptPlan and lets the
// planner fill it in shadow. It is NOT yet read by any adapter (that is the
// OutboundRequestBuilder PRs). Fields are plain strings so model stays free of
// an import cycle on bindingspec (bindingspec imports model); their values are
// validated against the bindingspec controlled enums by tests that import both
// packages.
type OutboundSpec struct {
	// BindingName is the provider binding that produced this spec (trace/metrics).
	BindingName string
	// OutboundProtocol is the upstream wire protocol (bindingspec.Outbound*).
	OutboundProtocol string
	// AdapterBundle names the upstream adapter bundle that executes this
	// attempt (providerprofile.Bundle*, e.g. "openai" / "glm" / "gemini").
	// G4 D1 (ADR-0009 wire purity): bundle selection is decoupled from the
	// outbound protocol enum so a vendor execution profile (GLM coding's
	// thinking/tool_stream body adaptation) survives the outbound protocol
	// turning into pure "openai". Stamped by the planner from the binding's
	// compat_api_type (providerprofile.ResolveAPITypeSpec), falling back to
	// bindingspec.AdapterBundleKey(OutboundProtocol). Empty means "not
	// stamped" — adapter resolution then falls back to the legacy
	// outbound-protocol lookup, preserving pre-G4 behavior.
	AdapterBundle string
	// LegacyProtocol is the ORIGINAL vendor outbound protocol value
	// (glm / glm_coding / doubao_ark / azure_openai) when configsync load
	// normalization rewrote the binding's OutboundProtocol to its pure wire
	// dialect (G4 D2 alias window). Purely observational: it feeds the
	// legacy_protocol attempt/request event fields (R9 dashboard re-keying)
	// and never participates in adapter/URL/auth selection — AdapterBundle
	// already carries the execution consequence. Empty when the binding was
	// published pure.
	LegacyProtocol string
	// PathPrefix is the provider/binding path root, e.g. "/api/paas/v4".
	// Kept separate from the provider base URL so the CB scope key (which
	// hashes the raw base URL) is unaffected — see runtime scope key guard.
	PathPrefix string
	// Method is the upstream HTTP method (e.g. "POST").
	Method string
	// PathTemplate is the protocol path template, e.g. "/chat/completions"
	// or "/{api_version}/models/{upstream_model}:generateContent".
	PathTemplate string
	// QueryTemplate is the protocol query-string template, e.g.
	// "api-version={api_version}" for Azure OpenAI.
	QueryTemplate string
	// AuthScheme names the upstream auth construction (bindingspec.Auth*).
	AuthScheme string
	// TranslatorKey names the request-body translator (bindingspec.Translator*).
	TranslatorKey string
	// Bridge names the explicit cross-protocol bridge selected by routing.
	// Empty means same-wire passthrough/normalization only.
	Bridge string
	// FormatterKey names the response formatter; empty = same-protocol passthrough.
	FormatterKey string
	// RequestFieldDisposition/ResponseFieldDisposition are the effective
	// binding-scoped field handling policy after profile composition. They let
	// OpenAI-compatible provider extensions preserve vendor fields without
	// inventing a new outbound protocol.
	RequestFieldDisposition  map[string]string
	ResponseFieldDisposition map[string]string
	// RequestParamPolicy is the binding-scoped client parameter compatibility
	// policy, e.g. fixed sampling param omit/normalize rules for Kimi K2.6.
	RequestParamPolicy map[string]capabilityprofile.RequestParamPolicy
	CompatibilityMode  *capabilityprofile.CompatibilityMode
	// StreamingUsageSupport is derived at planner time from the binding's
	// effective capability/profile contract. Transport consumes this tri-state
	// when deciding whether it is safe to force stream_options.include_usage
	// for authoritative internal metering. It is never inferred from provider
	// id, base URL, or adapter bundle.
	StreamingUsageSupport string
	// RequestCorrelationMode controls how the gateway-owned request id is made
	// searchable in the selected upstream's audit surface. It never changes or
	// aliases the provider-issued upstream_request_id.
	RequestCorrelationMode string
}
