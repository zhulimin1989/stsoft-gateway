// Package response owns client-facing response shaping after upstream returns.
//
// Responsibilities
//
//   - extract usage / finish-reason / response metadata into RequestContext
//   - convert normalized StandardResponse / StandardStreamEvent into the
//     client's inbound response contract via ResponseFormatter
//   - write universal gateway headers, protocol-aware errors and optional
//     gateway metadata
//   - keep response formatting keyed by inbound contract rather than provider
//
// # Core design rule
//
// Response format depends on how the client called the gateway, not on which
// provider finally served the request.
//
// Example:
//
//   - OpenAI inbound -> OpenAI / Responses formatter
//   - Anthropic inbound -> Anthropic formatter
//   - Gemini inbound -> Gemini formatter
//
// Even when multiple providers serve the same logical model, they typically
// share one formatter as long as the client-facing contract is unchanged.
//
// Extension path
//
//  1. add a new ResponseFormatter only when the gateway exposes a new inbound
//     response contract
//  2. register it in RegisterBuiltinFormatters or an equivalent custom
//     formatter registry
//  3. keep provider-specific parsing in upstream adapters; keep client-facing
//     shaping here
//
// # First-release debugging
//
// For non-streaming requests, the most useful steps are:
//
//   - "处理上游响应"
//   - "响应已写回客户端"
//
// Combined with upstream's provider-binding log, these steps make it clear
// whether a failure happened in provider parsing, contract formatting or raw
// passthrough fallback.
package response
