// Package ingress owns client-facing HTTP entry, middleware and request decode.
//
// Responsibilities
//
//   - expose gateway HTTP endpoints and middleware chain
//   - parse inbound protocol requests into RequestContext + StandardRequest
//   - populate request-scoped metadata such as client IP, request IDs,
//     route-policy headers, model hints and protocol identity
//   - run the shared auth-and-dispatch pipeline after decode succeeds
//
// Boundaries
//
//   - ingress decides how the client talks to the gateway
//   - auth decides whether the request may proceed
//   - routing decides which provider/model/key should serve the request
//   - upstream decides how to speak to that provider
//   - response decides how to format the normalized result back to the client
//
// # Extension path
//
// To add a new client protocol:
//
//  1. add or reuse a Decode<X>Request function
//  2. wrap it in an InboundDecoder in decoder_registry.go
//  3. register it in DefaultDecoderRegistry (or inject a custom registry in tests)
//  4. add protocol-specific decode tests plus at least one e2e path
//
// Keep provider-specific transport quirks out of ingress. If a new client
// protocol reuses an existing internal StandardRequest shape, prefer adapting
// here once and letting routing/upstream stay unchanged.
//
// # First-release debugging
//
// The most useful ingress/auth boundary steps are:
//
//   - "请求进入网关"
//   - "请求解码"
//   - "开始执行认证与转发主链路"
//   - "执行认证链"
//   - "进入调度与转发"
//   - "请求结束"
//
// If a request never reaches provider-binding or upstream attempt logs, the
// issue is usually still inside ingress, auth or route-policy parsing.
package ingress
