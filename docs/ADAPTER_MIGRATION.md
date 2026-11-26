# Adapter migration guide

## TL;DR

When adding a new provider or upstream protocol to the gateway, use the
**bundle + provider profile** path. **Do not** call
`AdapterRegistry.RegisterRequest` / `RegisterResponse` — those are
deprecated and slated for removal once the test suite migrates off them.

## The two paths

The `internal/upstream` adapter registry today supports two registration
styles for historical reasons:

| Path | API | Status |
|---|---|---|
| **Bundle + profile (canonical)** | `RegisterProtocolBundle(bundleKey, bundle)` + `SetProviderProfiles(...)` | ✅ Production wiring uses this |
| **Per-provider legacy** | `RegisterRequest(providerID, ...)` / `RegisterResponse(providerID, ...)` | ⚠️ Deprecated 2026-05-26 — test-only |

The legacy path keys a single adapter per provider, which breaks the
`api_type × bundle` matrix that multi-binding providers (e.g. Zhipu
serving `glm` + `glm_coding` + `anthropic` from one account) need. The
boot audit at `NewDefaultAdapterRegistry` logs INFO with the split and
bumps to WARN if any legacy registrations were detected.

## Adding a new provider — the canonical path

Most new providers don't need a new protocol bundle — they're OpenAI-
compatible variants and just need a profile entry.

1. **Pick the bundle.** If the upstream wire shape matches an existing
   provider, reuse its bundle key. Examples in
   `internal/providerprofile/profile.go`:
   - `BundleOpenAI` — any vanilla OpenAI-compatible
   - `BundleAnthropic` — Anthropic Messages API
   - `BundleGemini` — Gemini generateContent
   - `BundleAzure`, `BundleDoubao`, `BundleGLM`, `BundleCohere`,
     `BundleOpenAIResponses`

2. **Declare provider capability** in `internal/providercaps/<provider>.go`.
   Most OpenAI-compatible variants just compose `openAIBaseSupportedParams`
   with provider-specific overrides. The capability profile is the single
   source of truth for `/v1/capabilities/{provider}` introspection,
   dropped-parameter audits, and consistency tests.

3. **Register the api_type → bundle mapping** in
   `internal/providerprofile/builtin.go`. One `Profile` per api_type the
   provider can serve.

4. **(Optional) Capabilities consistency test** — if the convert layer
   doesn't yet handle the provider, `providercaps/consistency_test.go`
   will fail. Add the convert wiring (`internal/convert/<provider>.go`)
   or skip params not yet supported.

## Adding a new upstream protocol — needs a new bundle

When the upstream's request shape, response shape, or SSE event stream
differs from every existing bundle, you need a new bundle.

1. **Implement the protocol adapter** in
   `internal/upstream/protocol/chat/<protocol>.go` (or `/embed/`, `/rerank/`).
   The adapter implements `protocol.ChatAdapter` (BuildRequest +
   ParseResponse + ParseSSEEvent) and optionally `RawChatPassthrough`
   for raw-body fast path.

2. **Add the bundle key** in `internal/providerprofile/profile.go`
   (`BundleXxx = "xxx"`).

3. **Wire the bundle in `BuiltinProtocolBundles()`**
   (`internal/upstream/bundle_templates.go`) with the request and
   response adapter halves.

4. **Add api_type → bundle profile** in `internal/providerprofile/builtin.go`.

5. **Tests:**
   - Adapter tests next to the implementation:
     - `BuildRequest_URLAndAuth`
     - `ParseResponse_<Shape>`
     - `ParseSSEEvent_*` for each event type
     - `IsTerminalFrame` if implemented
   - Cross-protocol e2e — see `internal/e2e/cross_protocol_e2e_test.go`
     for the canonical multi-binding scenario.

## Forbidden patterns

- `reg.RegisterRequest(providerID, adapter)` in production code paths.
  Tests may still use this for narrow fixture setup but the long-term
  direction is to migrate every test fixture to bundle registration too.
- Calling `GetRequestAdapter(providerID)` to bypass plan-aware resolution.
  Use `ResolveRequestAdapterForPlan(plan)` so multi-binding providers
  pick the right bundle per attempt.
- Hard-coded provider-ID switch statements anywhere outside
  `internal/providercaps/` and `internal/providerprofile/`. Cross-protocol
  routing must key off `Capabilities.UpstreamProtocol`, not a literal
  provider name list.

## Verifying the boot audit

In production, the gateway logs at boot:

```
adapter registry initialized
  protocol_bundle_count=8
  protocol_bundle_keys=[anthropic,azure,cohere_v2,doubao,gemini,glm,openai,openai_responses]
  provider_profile_count=N
  legacy_request_count=0
  legacy_response_count=0
```

`legacy_request_count` / `legacy_response_count` must be 0. If they
aren't, grep `adapter_audit_test.go` for the test that pins the
invariant — a non-zero count means someone's wiring slipped through
review.

## Related

- `internal/upstream/adapter.go` — registry + `ResolveBinding`
- `internal/upstream/bundle_templates.go` — built-in bundles
- `internal/providerprofile/builtin.go` — provider → api_type → bundle
- `internal/providercaps/` — capability declarations
- `CLAUDE.md` — overall architecture, multi-binding routing notes
