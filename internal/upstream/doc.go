// Package upstream owns outbound provider adaptation and transport.
//
// Responsibilities
//
//   - request adaptation: convert StandardRequest into provider-specific HTTP
//     requests via RequestAdapter
//   - response adaptation: parse provider-specific bodies / SSE events back
//     into StandardResponse / StandardStreamEvent via ResponseAdapter
//   - provider wiring: map provider -> provider profile -> adapter bundle ->
//     effective upstream protocol
//   - outbound transport: connection pooling, stream forwarding, first-token
//     timeout, retry-after capture and fast-path passthrough
//
// Boundaries
//
//   - ingress decides how the client talks to the gateway
//   - routing decides which logical model / provider / key to use
//   - upstream only decides how to talk to the chosen provider
//   - response decides how to format the normalized result back to the client
//
// # Extension path
//
// For a new provider, prefer the smallest change set:
//
//  1. add a provider profile under internal/providerprofile
//  2. if the provider is OpenAI-compatible, reuse the existing openai bundle
//  3. only add a new ProtocolAdapterBundle when request/response wire behavior
//     truly differs
//  4. register the bundle in BuiltinProtocolBundles or an equivalent custom
//     registry composition
//  5. rely on ValidateProviderProfiles at startup to catch missing bundle
//     wiring before the gateway serves traffic
//
// # First-release debugging
//
// The dispatch executor logs one explicit binding step before every attempt:
// "解析 provider profile 与 adapter bundle". That step is the primary place
// to verify provider profile hits, adapter_override, bundle selection and
// effective upstream protocol without exposing secrets.
package upstream
