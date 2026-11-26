# Protocol Contract Full Audit and Conformance Plan

Date: 2026-06-03
Scope: tokenplatform-gateway `main` worktree protocol compatibility audit.

## 1. Why this exists

Protocol compatibility must not be fixed by adding one field after each incident.
For every protocol the gateway already adapts, we must maintain a complete protocol
contract inventory and use provider/model profiles only for support deltas.

Rules:

1. Official protocol docs define whether a field is real.
2. Gateway code defines whether the field can be decoded, represented, converted,
   parsed, formatted, and evidenced.
3. Provider/model profile decides whether a real field is supported for a specific
   upstream model.
4. Semantic fields must never be silently dropped. They must be preserved, adapted,
   rejected, or recorded with FieldDisposition evidence.
5. Adding a provider-specific field requires a profile + conformance fixture, not a
   provider_id hard-code.

## 2. Current gateway protocol surface

Code-bound values are in `internal/bindingspec/spec.go`.

Inbound protocols:

- `openai`
- `responses`
- `anthropic`
- `gemini`
- `glm`
- `glm_coding`

Request contracts:

- `chat_completions`
- `responses`
- `anthropic_messages`
- `anthropic_count_tokens`
- `gemini_generate`
- `embeddings`
- `rerank`

Outbound protocols / bundles:

- `openai`
- `openai_responses`
- `anthropic`
- `gemini`
- `glm`
- `glm_coding`
- `doubao_ark`
- `azure_openai`
- `cohere_v2`

Implementation files to audit:

- Ingress decoders: `internal/ingress/decoder*.go`
- Standard model: `internal/model/standard.go`, `internal/model/request_requirement.go`
- Request converters: `internal/convert/*.go`
- Upstream adapters/parsers: `internal/upstream/protocol/**`
- Client formatters: `internal/response/formatter_*.go`
- Binding capability profiles: `internal/capabilityprofile/profile.go`
- Binding/conformance: `internal/conformance/**`

## 3. Source-of-truth docs to verify

Primary official docs:

- OpenAI Chat Completions API: `https://platform.openai.com/docs/api-reference/chat/create`
- OpenAI Responses API: `https://platform.openai.com/docs/api-reference/responses`
- Anthropic Messages API: `https://docs.anthropic.com/en/api/messages`
- Anthropic Extended Thinking: `https://docs.anthropic.com/en/docs/build-with-claude/extended-thinking`
- Gemini GenerateContent API: `https://ai.google.dev/api/generate-content`
- Gemini function calling: `https://ai.google.dev/gemini-api/docs/function-calling`
- Zhipu/GLM Chat API: `https://docs.bigmodel.cn/api-reference/模型-api/对话补全`
- MiniMax OpenAI API: `https://platform.minimax.io/docs/api-reference/text-openai-api`
- MiniMax ChatCompletion v2: `https://platform.minimax.io/document/Chatcompletion_v2?key=68abd8bcaf3fef26183d5a33`
- Kimi/Moonshot Chat API: `https://platform.moonshot.cn/docs/api/chat`

Reference implementation to compare:

- LiteLLM Anthropic transformation: `https://github.com/BerriAI/litellm/blob/main/litellm/llms/anthropic/chat/transformation.py`
- LiteLLM OpenAI transformations under `litellm/llms/openai/`
- LiteLLM Gemini transformations under `litellm/llms/vertex_ai/` and `litellm/llms/gemini/`

## 4. Audit matrix template

Every protocol must have this matrix completed before more compatibility patches.

| Protocol | Request body | Headers/query | Response body | Stream events | Errors | Gateway decode | Standard model | Convert | Parse | Format | Evidence | Profile fields |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| OpenAI Chat | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| OpenAI Responses | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| Anthropic Messages | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| Gemini GenerateContent | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| GLM/Zhipu Chat | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| Azure OpenAI | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| Doubao Ark | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| Cohere V2 Chat | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| OpenAI Embeddings | TODO | TODO | TODO | n/a | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| Gemini Embeddings | TODO | TODO | TODO | n/a | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| Cohere Rerank | TODO | TODO | TODO | n/a | TODO | TODO | TODO | TODO | TODO | TODO | TODO | TODO |

## 5. Known gap classes to verify across all protocols

### 5.1 Tools and tool choice

Fields/semantics to verify per protocol:

- tool declarations
- tool choice / forced tool
- tool result roundtrip
- streaming tool call deltas
- parallel tool call control
- server-side/builtin tools vs function tools

Critical rule: `parallel_tool_calls=false` or equivalent serial-tool intent must
not be silently dropped. If no equivalent exists for a target protocol/model, the
binding must reject unless a documented adapter implements the mapping.

Known mappings to verify:

- OpenAI Chat: `tools`, `tool_choice`, `parallel_tool_calls`.
- Anthropic Messages: `tools`, `tool_choice`, and `tool_choice.disable_parallel_tool_use`.
- Gemini: function declarations and function calling config.
- GLM/Zhipu: OpenAI-compatible `tools` / `tool_choice` if official docs confirm.

### 5.2 Reasoning / thinking

Fields/semantics to verify per protocol:

- OpenAI: `reasoning`, `reasoning_effort`, reasoning summaries/details.
- Anthropic: `thinking`, `thinking` content blocks, `redacted_thinking`, signatures.
- Gemini: `thinkingConfig` / `thinkingBudget` and thought token usage.
- MiniMax: vendor-specific `thinking`, `reasoning_split`, `reasoning_details` if official docs confirm.
- GLM: vendor-specific thinking switch if official docs confirm.

Critical rule: native thinking state required for multi-turn continuity must be
round-tripped in the same protocol. Cross-protocol formatting may drop only with
explicit evidence and only when the target client cannot consume it.

### 5.3 Metadata / user / session labels

Fields/semantics to verify per protocol:

- OpenAI Chat: `user`, `metadata` depending endpoint.
- OpenAI Responses: `user`, `metadata`.
- Anthropic Messages: `metadata.user_id` only unless official docs add more keys.
- Gateway extension: `X-Session-ID` is gateway-owned. Do not treat body
  `session_id` as an Anthropic official field unless official docs confirm it.

Critical rule: user labels are not platform internals. They may be stripped by
forwarding policy, but must be preserved in RequestEvent/UsageEvent and recorded
when dropped from upstream body.

### 5.4 Stop / finish reason

Fields/semantics to verify per protocol:

- OpenAI: `finish_reason`, `stop` request.
- Anthropic: `stop_reason`, `stop_sequence`, `stop_sequences` request.
- Gemini: `finishReason`, stop sequences in generation config.
- GLM/OpenAI-compatible: OpenAI finish reason semantics.

Critical rule: response fields required by SDKs, such as Anthropic
`stop_sequence`, must be emitted and real upstream values must be preserved.

### 5.5 Usage and billing extras

Fields/semantics to verify per protocol:

- prompt/input tokens, completion/output tokens, cache read/write tokens.
- Anthropic cache creation TTL bucket fields and service tier.
- Gemini thoughts token count and cached content.
- Kimi/DeepSeek top-level cached tokens.
- MiniMax response extension/token fields.
- Cohere billed units such as search units.

Critical rule: billing-relevant vendor extras must be parsed into token extras or
vendor extras and formatter must reverse-project protocol-native fields when the
client protocol expects them.

## 6. Immediate code review guardrails

Before committing any patch in this area:

1. Add or update an official-doc-backed row in this audit doc.
2. Add a conformance fixture proving the field is decoded/converted/parsed/formatted.
3. Add a negative fixture for unsupported profile/model behavior.
4. Add FieldDisposition evidence for every non-preserve action.
5. Run targeted tests for all affected protocols, not just the incident protocol.

## 7. Current pending patch review notes

The `main` audit worktree currently has exploratory changes for Anthropic
metadata/thinking/parallel tool control. These must be revalidated against the
matrix before they are kept:

- `metadata.user_id` is official for Anthropic Messages and may map from/to
  gateway `StandardRequest.User`.
- Body `session_id` is not accepted as official Anthropic Messages contract in
  this plan unless official docs confirm it; use `X-Session-ID` as gateway-owned
  context only.
- Anthropic `tool_choice.disable_parallel_tool_use` is the candidate mapping for
  OpenAI `parallel_tool_calls=false`; confirm with official docs and add tests.
- Non-streaming Anthropic thinking/redacted thinking/signature must be audited
  together with streaming thinking events, not patched as isolated fields.


## 8. LiteLLM as reference baseline

LiteLLM has already adapted most of these protocols, so gateway compatibility work
should use it as a reference baseline before changing code. We do not copy LiteLLM
code; we compare its protocol decisions with official docs and then implement them
through gateway profile + binding + conformance layers.

Important LiteLLM design lessons to borrow:

1. Adapter granularity is provider/protocol-family, not one adapter per model.
   Model-specific behavior lives in model metadata / capability checks / optional
   param filtering. This matches our bundle + provider_profile split.
2. Supported OpenAI-compatible params are explicit per provider/model. LiteLLM
   exposes provider `get_supported_openai_params`; our equivalent is
   `capability_profiles`, `supported_params`, `unsupported_params`,
   `request_param_policy`, and conformance fixtures.
3. Anthropic tool names require request-scoped sanitization and reverse mapping.
   LiteLLM avoids lossy global replacement because response-side tool names must
   map back to the caller's original tool name. Gateway must not implement a
   global provider_id tool-name rewrite; if needed, it must be per request and
   evidenced.
4. Anthropic `parallel_tool_calls` is not dropped. LiteLLM maps OpenAI
   `parallel_tool_calls` to Anthropic `tool_choice.disable_parallel_tool_use`,
   which is the inverse boolean. Gateway should do the same when the binding
   declares support; otherwise reject.
5. Anthropic `metadata` is not arbitrary gateway metadata. LiteLLM documents the
   official Anthropic shape as `metadata: {"user_id": ...}`. Gateway should map
   `StandardRequest.User` / `metadata.user_id` to that field and keep other user
   metadata for observability unless a profile explicitly supports forwarding.
6. Anthropic thinking is model-capability gated. LiteLLM only advertises
   `thinking` / `reasoning_effort` for Claude models that support reasoning.
   Gateway should use model/profile capability constraints instead of global
   Anthropic support.
7. Structured output is not uniform. LiteLLM filters Anthropic output schema
   constraints that Anthropic cannot express. Gateway must avoid treating
   OpenAI `response_format` as universally portable.
8. Provider-specific hosted/server tools are separate from function tools.
   LiteLLM differentiates function tools, web search, code execution, MCP, etc.
   Gateway profiles must distinguish `function_tools` from server-side tools and
   reject unsupported server-side tools instead of silently stripping them.

### 8.1 Gateway implementation implications

- Add protocol tests that compare behavior at the semantic level:
  OpenAI request intent -> target protocol body -> normalized response -> client
  protocol response.
- Do not add fields to `StandardRequest` unless they are cross-protocol semantic
  fields or required native-state carriers. Protocol-private fields should live
  in raw/native blocks or vendor extras with field disposition evidence.
- Any provider profile added for Kimi/MiniMax/GLM must include both positive and
  negative fixtures so the next unsupported param does not become another
  one-off patch.

## 9. First-pass filled protocol risk matrix

This matrix is intentionally conservative: `profile` means the gateway mechanism
exists but support must be model/provider configured; `code gap` means config
cannot solve it by itself.

| Area | OpenAI Chat | OpenAI Responses | Anthropic Messages | Gemini GenerateContent | GLM/Zhipu | MiniMax/Kimi OpenAI-compatible | Required action |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Function tools | native fields | native tools/items | native `tools` | functionDeclarations | OpenAI-like if docs/model support | OpenAI-like if docs/model support | profile + route caps + conformance |
| Server/builtin tools | limited/new model dependent | native server tools | hosted tools / MCP depending model | googleSearch/codeExecution | provider-specific | provider-specific | separate feature names; no silent drop |
| Tool choice | native | native | native but different shape | tool config | OpenAI-like | OpenAI-like | adapter mappings + value constraints |
| Parallel tool control | `parallel_tool_calls` | `parallel_tool_calls` | `tool_choice.disable_parallel_tool_use` inverse | verify official equivalent | verify official equivalent | verify per provider | implement mappings or reject |
| Streaming tool deltas | `delta.tool_calls` | output item events | content block events | functionCall parts | OpenAI-like SSE | OpenAI-like SSE | end-to-end stream fixtures |
| JSON/structured output | `response_format` | text/format schema | output_format/output_schema model-gated | responseMimeType/responseSchema | provider-specific | provider-specific | no OpenAI-full inheritance |
| Reasoning/thinking | reasoning_effort/reasoning | reasoning + summaries | thinking blocks/signatures | thinkingConfig/thoughts | provider-specific | Kimi/MiniMax-specific | profile gate + native state carriers |
| Metadata/user | `user`, maybe metadata by endpoint | metadata/user | `metadata.user_id` | labels not same wire shape | provider-specific | OpenAI-like mostly | map only official fields; observe rest |
| Stop fields | request `stop`, finish_reason | output status/reason | request `stop_sequences`, response `stop_sequence` | stopSequences/finishReason | OpenAI-like | OpenAI-like | preserve response stop details |
| Usage extras | token details | token details | cache TTL/service tier/server tool use | thoughts/cached tokens | provider-specific | cached/reasoning extras | parse + reverse-project per protocol |

## 10. Concrete next tasks before code completion

1. Replace this first-pass matrix with official-doc checked field lists for each
   protocol.
2. Add `internal/conformance/testdata/protocol_contract_*.json` fixtures for all
   protocol rows.
3. Add a LiteLLM comparison note per fixture: same mapping, stricter reject, or
   intentional divergence.
4. Implement only gaps proven by the matrix. Current exploratory Anthropic patch
   must be reviewed against this list before commit.
5. Run targeted tests by package: `ingress`, `convert`, `routing`, `upstream`,
   `response`, `conformance`, then full `go test ./...` if time permits.

## 11. Protocol contract inventory v0

This is the first actionable inventory. `official` means the field is part of the
provider protocol docs linked in section 3. `profile-gated` means the field is
real but not universally supported by every model/provider. `gateway-gap` means
current gateway code must be checked or fixed before we claim compatibility.

### 11.1 OpenAI Chat Completions

Official request areas:

- Identity/model: `model`, `messages`, `user`.
- Generation: `max_tokens` / `max_completion_tokens`, `temperature`, `top_p`,
  `n`, `stop`, `seed`, `logprobs`, `top_logprobs`, `logit_bias`.
- Output format: `response_format` (`text`, `json_object`, `json_schema`).
- Streaming: `stream`, `stream_options.include_usage`.
- Tools: `tools`, `tool_choice`, `parallel_tool_calls`.
- Reasoning: `reasoning_effort` / newer reasoning fields are model-gated.
- Metadata: endpoint/model dependent; do not assume every OpenAI-compatible
  provider accepts arbitrary `metadata` on Chat Completions.

Official response areas:

- Top-level: `id`, `object`, `created`, `model`, `choices`, `usage`,
  `system_fingerprint`, `service_tier`.
- Choice: `index`, `message`, `finish_reason`, `logprobs`.
- Message: `role`, `content`, `refusal`, `tool_calls`, vendor reasoning fields
  from compatible providers such as `reasoning_content` / `reasoning_details`.
- Stream: `chat.completion.chunk`, `delta.content`, `delta.tool_calls`, final
  usage chunk when requested.

Gateway status to verify:

- Decode: `internal/ingress/decoder.go` covers most OpenAI Chat fields and
  validates message/tools/tool_choice shapes.
- Convert: `internal/convert/openai.go` preserves OpenAI-family fields via
  struct copy, but parameter policies must be applied before marshal.
- Parse/format: `internal/upstream/protocol/chat/openai.go` and
  `internal/response/formatter_openai.go` cover standard response and SSE.
- Gap: `parallel_tool_calls` must be present in requirement/admission and must
  not disappear on cross-protocol routes.
- Gap: `metadata` forwarding must be profile-controlled; current default strips
  metadata in OpenAI convert, but evidence must exist.

### 11.2 OpenAI Responses

Official request areas:

- Identity/model: `model`.
- Input: `input`, messages/items, tool outputs.
- Stateful fields: `previous_response_id`, `store`, `truncation`.
- Generation: `max_output_tokens`, `temperature`, `top_p`.
- Reasoning: `reasoning` object and summaries.
- Tools: function tools and server-side tools such as web/file/code tools,
  depending model/account availability.
- Output: text format / structured output configuration.
- Streaming: event stream of response/item/content events.
- Metadata/user: `metadata`, `user` where supported.

Gateway status to verify:

- Decode: `internal/ingress/decoder_responses.go` preserves Responses-stateful
  fields and tools.
- Convert: `internal/convert/openai.go::StandardToOpenAIResponses` handles
  native body generation when raw passthrough is impossible.
- Dispatch: Compatible mode explicitly rejects stateful/server-side tools that
  Chat Completions cannot honor.
- Gap: server-side tools must remain separate from function tools in profiles.
- Gap: Responses event stream conformance needs to cover tool calls, reasoning,
  final usage, and stateful IDs together.

### 11.3 Anthropic Messages

Official request areas:

- Identity/model: `model`.
- Conversation: `messages`, `system`.
- Generation: `max_tokens`, `temperature`, `top_p`, `top_k`, `stop_sequences`.
- Streaming: `stream`.
- Tools: `tools`, `tool_choice`; Anthropic supports serial tool-use control via
  `tool_choice.disable_parallel_tool_use`.
- Thinking: `thinking` request object, model/profile gated.
- Metadata: official shape is `metadata.user_id`.
- Headers: `x-api-key`, `anthropic-version`, optional `anthropic-beta`.

Official response areas:

- Top-level: `id`, `type`, `role`, `model`, `content`, `stop_reason`,
  `stop_sequence`, `usage`.
- Content blocks: `text`, `tool_use`, `thinking`, `redacted_thinking`.
- Thinking continuity: thinking signatures / redacted thinking blobs must survive
  same-protocol multi-turn echo-back when present.
- Usage: input/output tokens, cache creation/read tokens, cache creation TTL
  buckets, server tool usage, service tier where returned.
- Stream: event-typed SSE (`message_start`, `content_block_start`,
  `content_block_delta`, `content_block_stop`, `message_delta`, `message_stop`),
  including `thinking_delta` and `signature_delta`.

Gateway status to verify:

- Decode: `internal/ingress/decoder_anthropic.go` supports core fields and tools.
- Convert: `internal/convert/anthropic.go` maps OpenAI/Gemini standard requests
  into Anthropic messages and tool schema.
- Parse/stream: `internal/upstream/protocol/chat/anthropic.go` handles stream
  thinking/signature events, but non-streaming native thinking block roundtrip is
  a known gap to verify with tests.
- Format: `internal/response/formatter_anthropic.go` emits required wire-shape
  fields; stop_sequence value reverse-projection must be verified.
- Gap: `metadata.user_id` should map from `StandardRequest.User` and inbound
  `metadata.user_id`; arbitrary metadata must not be blindly forwarded.
- Gap: OpenAI `parallel_tool_calls=false` should map to
  `tool_choice.disable_parallel_tool_use=true` only when Anthropic binding
  declares support; otherwise reject.

### 11.4 Gemini GenerateContent

Official request areas:

- Identity/model is path-bound.
- Conversation: `contents`, roles, `parts`.
- System: `systemInstruction`.
- Generation: `generationConfig` including temperature/topP/topK,
  maxOutputTokens, stopSequences.
- Structured output: `responseMimeType`, `responseSchema`.
- Tools: `tools.functionDeclarations`, Google-native tools such as search/code
  execution, and `toolConfig`.
- Safety: `safetySettings`.
- Thinking: `thinkingConfig` / thinking budget for supported models.
- Streaming: streamGenerateContent event frames.

Official response areas:

- `candidates`, `content.parts`, `finishReason`, `safetyRatings`.
- Tool calls: `functionCall` parts and `functionResponse` parts.
- Usage: `usageMetadata`, including prompt/candidates/total tokens and thought
  token counts when returned.

Gateway status to verify:

- Decode: `internal/ingress/decoder_gemini.go` maps contents/system/generation
  config/tools/structured output into standard fields.
- Convert: `internal/convert/gemini.go` maps standard request to Gemini body.
- Parse/format: `internal/upstream/protocol/chat/gemini.go` and
  `internal/response/formatter_gemini.go` handle candidates/parts/usage.
- Gap: parallel tool-call control equivalence must be officially verified; do
  not infer from OpenAI.
- Gap: Google-native server tools must be separate profile features, not merged
  into `function_tools`.

### 11.5 GLM / Zhipu Chat and GLM Coding

Official request areas to verify from Zhipu docs:

- OpenAI-compatible chat fields: `model`, `messages`, `stream`, generation
  params, `tools`, `tool_choice`, `response_format` where supported.
- Zhipu-specific auth/path: `/api/paas/v4/chat/completions` and coding endpoint.
- Zhipu-specific thinking/reasoning fields for models that support them.

Gateway status to verify:

- Inbound: GLM and GLM coding decoders preserve inbound protocol identities.
- Outbound: `internal/upstream/protocol/chat/zhipu.go` owns URL/auth and embeds
  OpenAI-shaped response handling.
- Gap: tools support must be driven by route capabilities and binding profiles,
  not provider_id. Existing tests already diagnose this path.
- Gap: any Zhipu-specific thinking field must be profile-gated and not inherited
  from OpenAI `reasoning_effort` unless adapter maps it explicitly.

### 11.6 Azure OpenAI

Official request areas:

- OpenAI-compatible body with Azure-specific endpoint path and query
  `api-version`.
- Auth via `api-key` header or Azure auth variants depending deployment.
- Model/deployment is path-bound; request body `model` behavior differs from
  public OpenAI.

Gateway status to verify:

- `internal/upstream/protocol/chat/azure.go` handles URL/query/auth and embeds
  OpenAI response parsing.
- Gap: `api_version` must remain controlled profile/route config, not arbitrary
  user body field.
- Gap: Azure model/deployment rewrite needs conformance for Chat and embeddings.

### 11.7 Doubao Ark

Official request areas:

- OpenAI-compatible body with Ark path/auth variants.
- Model support for tools/response_format/reasoning is provider/model specific.

Gateway status to verify:

- `internal/upstream/protocol/chat/doubao.go` owns URL/auth and OpenAI-shaped
  response parsing.
- Gap: do not inherit OpenAI full profile for every Doubao model; use profile
  deltas and fixtures.

### 11.8 Cohere V2 Chat and Rerank

Official request areas:

- Cohere V2 chat uses message/content blocks and event-typed streaming, not pure
  OpenAI Chat shape.
- Cohere rerank has `query`, `documents`, `top_n`, and billed search units.

Gateway status to verify:

- Chat bundle: `internal/upstream/protocol/chat/cohere_v2.go`.
- Rerank bundle: `internal/upstream/protocol/rerank/cohere_v2.go`.
- Gap: tool/structured-output support must not be assumed unless official docs
  and adapter support exist.
- Gap: rerank usage/search units must be covered in billing conformance.

### 11.9 OpenAI-compatible vendor profiles: Kimi, MiniMax, DeepSeek, Qwen, Groq, Mistral

General rule:

- Same wire family does not mean same capability set.
- These providers should share the OpenAI adapter when the body is truly
  OpenAI-compatible, but use provider/model profiles for capability deltas.

Known deltas to encode via profiles:

- Kimi K2.6 fixed sampling: `temperature=1`, `top_p=0.95`, penalties fixed or
  omitted. Use `request_param_policy`, not converter hard-code.
- MiniMax OpenAI API: verify tools per model; do not assume `stream_options`,
  `response_format`, or `reasoning_effort` are supported for M3/M2.7. Vendor
  fields such as `thinking`, `reasoning_split`, and response extensions must be
  profile-declared and evidenced.
- DeepSeek/Qwen/Groq/Mistral: use OpenAI-compatible base plus documented deltas;
  reasoning/cached-token/vendor extras require fixtures before enabling.

## 12. Code gaps promoted from incidents

These are now protocol-contract tasks, not one-off incident patches:

1. `parallel_tool_calls` end-to-end:
   - Include in request requirement/admission.
   - Preserve on OpenAI-family routes.
   - Map to Anthropic serial-tool control when supported.
   - Reject or evidence-drop for targets with no official equivalent.
2. Anthropic non-streaming thinking roundtrip:
   - Parse native thinking/redacted/signature blocks.
   - Preserve in standard/native carrier.
   - Format back to Anthropic client protocol.
   - Add cross-protocol evidence when target cannot represent it.
3. Anthropic `metadata.user_id`:
   - Decode official metadata shape.
   - Map OpenAI `user` to Anthropic `metadata.user_id` on Anthropic outbound.
   - Do not forward arbitrary metadata keys by default.
4. Anthropic `stop_sequence` value:
   - Parse upstream value.
   - Reverse-project to Anthropic formatter, not just emit null.
5. OpenAI-compatible provider profiles:
   - Kimi K2.6 fixed sampling.
   - MiniMax supported/unsupported params and vendor extensions.
   - GLM tools and thinking profile.
6. FieldDisposition evidence:
   - Any normalized/omitted/rejected/drop field must be visible in request events.

## 13. Conformance fixture plan

Add fixtures in `internal/conformance/testdata`:

- `protocol_openai_chat_tools_parallel.json`
- `protocol_openai_chat_stream_usage.json`
- `protocol_responses_stateful_tools_reasoning.json`
- `protocol_anthropic_metadata_user_id.json`
- `protocol_anthropic_parallel_tool_calls_mapping.json`
- `protocol_anthropic_nonstream_thinking_roundtrip.json`
- `protocol_anthropic_stop_sequence_roundtrip.json`
- `protocol_gemini_function_calling_structured_output.json`
- `protocol_gemini_thinking_usage.json`
- `protocol_glm_tools_profile.json`
- `profile_kimi_k26_fixed_sampling_and_tools.json`
- `profile_minimax_m3_param_whitelist.json`
- `profile_minimax_vendor_extensions.json`
- `profile_cohere_rerank_usage.json`

Each fixture must declare:

- official source URL
- LiteLLM comparison note
- input protocol/body
- chosen outbound binding/profile
- expected upstream body or expected rejection
- expected response/client body when applicable
- expected FieldDisposition entries

## 14. Stop/go criteria for code changes

Do not continue compatibility implementation until these are true:

- The changed field is present in section 11 or a new section 11 row.
- The source URL is documented.
- LiteLLM behavior is checked or an intentional divergence is documented.
- There is at least one positive and one negative conformance case for model
  profile behavior.
- Targeted package tests pass.

## 15. 2026-06-03 implementation slice on main

This slice intentionally stays protocol-contract based. It does not add
provider_id special cases.

### 15.1 Anthropic Messages official-contract fixes

Implemented and tested:

- `metadata.user_id`:
  - Inbound Anthropic decoder reads official `metadata.user_id` into
    `StandardRequest.User` and keeps the metadata map for observability.
  - Outbound Anthropic converter forwards only `metadata.user_id`, preferring
    `StandardRequest.User` over `Metadata["user_id"]`.
  - Arbitrary metadata keys are not forwarded to Anthropic by default because
    Anthropic Messages metadata is not an arbitrary map contract.
- `parallel_tool_calls` semantic intent:
  - `BuildRequestRequirement` now records explicit `parallel_tool_calls` and
    its boolean value.
  - `parallel_tool_calls` is classified as high-risk for pre-binding diagnostics.
  - `anthropic.messages.tools` declares `parallel_tool_calls` as a supported
    binding param with `true`/`false` constraints.
  - OpenAI `parallel_tool_calls=false` maps to Anthropic
    `tool_choice.disable_parallel_tool_use=true`. If no `tool_choice` exists,
    the converter emits `tool_choice:{"type":"auto","disable_parallel_tool_use":true}`.
- Native Anthropic non-streaming thinking fidelity:
  - Non-streaming Anthropic parser preserves native `thinking`,
    `redacted_thinking`, `text`, and `tool_use` blocks in
    `StandardMessage.AnthropicContentBlocks`.
  - Anthropic formatter emits those native blocks when present, so
    Anthropic->Anthropic same-protocol multi-turn continuity does not lose
    thinking signatures or redacted thinking blobs.
- `stop_sequence`:
  - Anthropic parser stores non-empty `stop_sequence` under
    `Usage.VendorExtras["stop_sequence"]`.
  - Anthropic formatter reverse-projects the value; missing values still emit
    JSON `null` to satisfy Anthropic wire-shape clients.

### 15.2 Conformance/test coverage added

Added protocol-contract fixtures:

- `internal/conformance/testdata/protocol_anthropic_metadata_user_id.json`
- `internal/conformance/testdata/protocol_anthropic_parallel_tool_calls_mapping.json`

Added/updated tests:

- `internal/conformance/protocol_contract_fixture_test.go`
- `internal/capabilityprofile/profile_test.go`
- `internal/convert/anthropic_test.go`
- `internal/ingress/decoder_anthropic_test.go`
- `internal/model/request_requirement_test.go`
- `internal/response/formatter_anthropic_wire_conformance_test.go`
- `internal/routing/unknown_provider_failopen_repro_test.go`
- `internal/upstream/protocol/chat/anthropic_test.go`

Validation command run:

```bash
go test ./internal/capabilityprofile ./internal/model ./internal/ingress ./internal/convert ./internal/response ./internal/routing ./internal/upstream/protocol/chat ./internal/conformance
```

Result: passed.

Broader validation:

```bash
go test ./...
```

The sandboxed run reached the repository-wide suite and failed only in
`internal/distributed` because `httptest` could not bind a local listener
(`socket: operation not permitted`). The affected package was rerun outside the
sandbox:

```bash
go test ./internal/distributed
```

Result: passed.

### 15.3 Remaining protocol-wide work

Still not complete:

1. Fill the full official field matrix for OpenAI Chat, OpenAI Responses,
   Anthropic, Gemini, GLM/Zhipu, Azure OpenAI, Doubao Ark, Cohere V2, embeddings,
   and rerank.
2. Compare each matrix row against LiteLLM provider/protocol transformations and
   document `same mapping`, `gateway stricter reject`, or `intentional divergence`.
3. Add negative conformance fixtures for unsupported Anthropic parallel-tool
   control and for MiniMax/Kimi/GLM profile behavior.
4. Add FieldDisposition evidence for metadata stripping and cross-protocol native
   thinking drops when the selected target protocol cannot represent the field.
5. Run broader `go test ./...` after the remaining protocol audit patches are
   batched.

## 16. 2026-06-03 evidence and negative-conformance follow-up

This follow-up closes the first evidence gap introduced by the Anthropic
contract slice.

Implemented:

- Request-side FieldDisposition now records Anthropic metadata adaptation:
  - `$.user` -> `$.metadata.user_id` when OpenAI-style `user` is mapped to
    Anthropic Messages metadata.
  - `$.metadata.user_id` -> `$.metadata.user_id` when an Anthropic-compatible
    inbound metadata user id is the source.
  - `$.metadata` is recorded as dropped only when non-official metadata keys are
    present, or when `StandardRequest.User` wins over a fallback metadata user id.
- Request-side FieldDisposition now records `parallel_tool_calls` adaptation to
  `$.tool_choice.disable_parallel_tool_use` for Anthropic outbound.
- Added a negative admission fixture proving an Anthropic binding without the
  `anthropic.messages.tools` profile rejects explicit `parallel_tool_calls`.

Added/updated tests:

- `internal/upstream/convert_strip_disposition_test.go`
- `internal/conformance/testdata/admission_anthropic_parallel_tool_calls_requires_profile.json`
- `internal/conformance/capability_admission_fixture_test.go`

Validation commands run:

```bash
go test ./internal/upstream
```

The sandboxed upstream run needs local `httptest` listeners and fails with
`socket: operation not permitted`; rerun outside the sandbox passed.

```bash
go test ./internal/conformance ./internal/capabilityprofile ./internal/model ./internal/convert ./internal/ingress ./internal/response ./internal/routing ./internal/upstream/protocol/chat
git diff --check
```

Result: passed.

## 17. 2026-06-03 MiniMax/Kimi/GLM profile-conformance slice

This slice addresses the class of incidents where OpenAI-compatible providers
were treated as if they supported the full OpenAI Chat surface.

### 17.1 MiniMax M3/M2.7 profile

Added built-in profile:

- `minimax.openai_chat.m3_m27`

Semantics:

- It includes `openai.chat_completions.base`, so basic chat and `stream=true`
  are supported through the existing OpenAI-compatible adapter.
- It explicitly removes unsupported OpenAI-full params/features observed for
  MiniMax-M3 and MiniMax-M2.7:
  - `stream_options`
  - `response_format`
  - `tools`
  - `tool_choice`
  - `parallel_tool_calls`
  - `reasoning_effort`
  - `thinking`
  - `reasoning_split`
  - related tools / structured-output / reasoning features

This is intentionally a profile delta, not a MiniMax-specific converter branch.
If MiniMax later enables any of these fields for a model, the fix is to change
that model's profile/binding, not to patch the OpenAI adapter.

### 17.2 Added admission conformance fixtures

MiniMax M3/M2.7:

- `admission_minimax_m3_stream_only_allowed.json`
- `admission_minimax_m3_stream_options_reject.json`
- `admission_minimax_m3_response_format_reject.json`
- `admission_minimax_m3_tools_reject.json`
- `admission_minimax_m3_reasoning_effort_reject.json`
- `admission_minimax_m27_stream_only_allowed.json`
- `admission_minimax_m27_stream_options_reject.json`
- `admission_minimax_m27_response_format_reject.json`
- `admission_minimax_m27_tools_reject.json`
- `admission_minimax_m27_reasoning_effort_reject.json`

Kimi/GLM tools:

- `admission_kimi_tools_allowed.json`
- `admission_glm_tools_allowed.json`
- `admission_kimi_tools_requires_profile.json`

These fixtures pin the intended behavior:

- Kimi and GLM can use the existing OpenAI-compatible tools adapter when their
  binding declares `openai.chat_completions.tools` and the route declares tools.
- A Kimi binding that only declares base chat rejects tools instead of silently
  forwarding a broken request.
- MiniMax M3/M2.7 allows stream-only chat but rejects unsupported OpenAI-full
  params before upstream returns 422.

Validation command run:

```bash
go test ./internal/conformance ./internal/capabilityprofile ./internal/model ./internal/convert ./internal/ingress ./internal/response ./internal/routing ./internal/upstream/protocol/chat ./internal/upstream
git diff --check
```

Result: passed.


## 18. 2026-06-03 full-suite validation

After the MiniMax-M2.7 fixtures were added, the repository-wide suite was run
outside the sandbox so packages using `httptest` local listeners could bind
ports.

```bash
go test ./...
```

Result: passed.
