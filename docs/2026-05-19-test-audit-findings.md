# 2026-05-19 Test Audit Findings

## Scope

This note records findings from reviewing high-risk test coverage around:

- protocol adaptation
- upstream error normalization/classification
- fallback / circuit breaker / degradation behavior

The review method is:

1. read the test
2. identify the intended feature
3. read the corresponding production code
4. judge the test on correctness / completeness / robustness /
   observability / operability

## Findings

### 1. High: many high-risk "E2E" tests bypass production provider wiring

- Affected tests:
  - `internal/e2e/cross_protocol_e2e_test.go`
  - `internal/e2e/fallback_e2e_test.go`
  - `internal/upstream/transport_test.go`
- Production path actually relies on:
  - `cmd/gateway/wire_dispatch.go`
  - `internal/upstream/adapter.go`
  - provider profile precheck and bundle resolution
- Problem:
  - tests build `AdapterRegistry` manually and register adapters directly
  - they do not exercise `api_type -> profile -> bundle -> capability`
    resolution, alias refresh, or startup precheck behavior
- Risk:
  - provider misconfiguration can pass all these tests while failing in
    production wiring

### 2. High: `/v1/responses` native mode is only tested at decoder flag level

- Affected test:
  - `internal/ingress/decoder_responses_test.go`
- Production path:
  - `internal/ingress/decoder_responses.go`
  - `internal/upstream/protocol/chat/openai_responses.go`
- Problem:
  - current test only proves the header sets
    `ResponsesModeNativePassthrough` and `AdapterOverride`
  - there is no end-to-end test that sends
    `X-Gateway-Responses-Mode: native` and asserts the request really hits
    upstream `/v1/responses`
  - there is also no test for unsupported-provider behavior in native mode
- Risk:
  - native requests can silently degrade into compatible mode and lose
    `previous_response_id` / `store` / `reasoning` semantics while tests stay green

### 3. Medium: compatibility matrix tests validate the table, not real coverage

- Affected test:
  - `internal/e2e/compat_matrix_test.go`
- Problem:
  - tests only check that every matrix cell has a string test name
  - they do not prove the named test exists, runs, is not skipped, or really
    asserts the intended capability
- Risk:
  - the repo can claim "compatibility coverage" while the protection is only
    documentary

### 4. Medium: circuit breaker "E2E" is not end-to-end

- Affected test:
  - `internal/e2e/circuit_breaker_e2e_test.go`
- Production path:
  - `cmd/gateway/wire_dispatch.go`
  - `internal/runtime/scoped_cb.go`
- Problem:
  - tests operate directly on `runtime.NewScopedCB()` and `RecordResult()`
  - they do not exercise planner filtering, executor probe leases,
    `HandleResultWithContext`, or remote health sync
- Risk:
  - real integration regressions in half-open / probe / sync behavior can slip
    through while this file still passes

### 5. Medium: fallback tests do not cover production disclosure-driven
cross-provider restriction

- Affected test:
  - `internal/e2e/fallback_e2e_test.go`
- Production path:
  - `cmd/gateway/wire_dispatch.go`
  - `internal/routing/planner.go`
- Problem:
  - helper gateways often force debug disclosure or bypass startup wiring
  - there is no coverage for production behavior where anonymized mode disables
    cross-provider fallback
- Risk:
  - fallback policy can behave differently in production than in tests

### 6. Medium: response fast path has config-setter coverage but no behavior coverage

- Affected test:
  - `internal/response/responder_test.go`
- Production path:
  - `internal/response/responder.go`
- Problem:
  - tests verify `SetResponseFastPath(true)` updates runtime state, but do not
    exercise the actual fast-path write branch
  - no test proves same-wire success really bypasses transform safely, keeps
    disclosure filtering, or preserves headers/usage semantics
- Risk:
  - a regression in the fast-path branch can ship while tests still pass

### 7. Medium: session-affinity feature flag behavior is not covered end-to-end

- Affected tests:
  - `internal/e2e/responses_stateful_e2e_test.go`
  - `cmd/gateway/platform_applier_test.go`
- Production path:
  - `internal/routing/planner.go`
- Problem:
  - stateful tests cover write-back / hit / miss / store=false, but do not
    cover `SetSessionAffinityEnabled(false)` behavior
  - platform applier test only checks the setter receives the value, not that
    routing behavior changes
- Risk:
  - the operational kill-switch for affinity can silently stop working or
    invert semantics without a failing behavior test

### 8. Medium: partial-stream E2E bypasses the real SSE transport path

- Affected test:
  - `internal/e2e/streaming_e2e_test.go`
- Production path:
  - `internal/upstream/sse_transport.go`
  - `internal/dispatch/executor.go`
- Problem:
  - the partial-stream test injects a custom `partialStreamTransport`
  - it does not exercise real upstream SSE parsing, real write deadlines, or
    real disconnect accounting in `sse_transport`
- Risk:
  - regressions in the actual streaming transport can slip through while the
    E2E suite still reports partial-stream handling as covered

### 9. Low/Medium: several network-failure tests depend on local closed ports

- Affected tests:
  - `internal/upstream/transport_test.go`
  - `internal/upstream/transport_errors_test.go`
  - similar pattern appears in several other packages
- Problem:
  - tests simulate failure with `localhost:1` / `127.0.0.1:1`
  - this is usually closed, but it is still an environment-dependent contract
    with the host network stack rather than a deterministic in-process fake
- Risk:
  - tests can become flaky or semantically drift across environments; they also
    validate "kernel/socket behavior" more than gateway logic

### 10. High: scoped-CB context-aware path is effectively unprotected, and production still uses the older call

- Affected tests:
  - `internal/runtime/scoped_cb_classify_test.go`
  - `internal/e2e/circuit_breaker_e2e_test.go`
- Production path:
  - `internal/runtime/scoped_cb.go`
  - `internal/dispatch/executor.go`
- Problem:
  - runtime now exposes `HandleResultWithContext` /
    `RecordResultWithContext` for `DisconnectStage`-aware classification, but
    tests mostly exercise `RecordResult()` / `HandleResult()` directly
  - production executor still calls `HandleResult(plan, result, probeLease)`
    instead of the RC-aware variant
- Risk:
  - streamed mid-abort / disconnect classification can drift from intended
    design without any test tripping; this is both a test gap and a likely
    production integration bug

### 11. Medium: Responses session-affinity tests bypass the real Redis store completely

- Affected tests:
  - `internal/e2e/responses_stateful_e2e_test.go`
- Production path:
  - `internal/runtime/response_store.go`
- Problem:
  - the E2E file uses an in-memory `memSessionStore` test double for both
    `Put` and `Get`
  - there is no test for `RedisResponseStore` default TTL, corrupt JSON
    fail-open behavior, Redis `Get` error handling, or incomplete affinity
    rejection on `Put`
- Risk:
  - stateful `/v1/responses` can pass all tests while failing on the real
    persistence layer that production depends on

### 12. High: session-affinity tests and production comments encode conflicting semantics

- Affected test:
  - `internal/routing/routing_test.go`
- Production path:
  - `internal/routing/planner.go`
- Problem:
  - planner comments say a lookup hit with no surviving matching plan should
    "fall through" to normal routing because rejecting is over-correct
  - but `TestDefaultPlanner_SessionAffinityUnavailableFailsClosed` asserts the
    opposite behavior: return `ReasonSessionAffinityLost`
- Risk:
  - the suite currently protects a behavior contract that disagrees with the
    code comments/design intent; future changes can look like "test fixed" or
    "bug fixed" depending on which source a developer trusts

### 13. Medium: Anthropic `count_tokens` response path has request coverage but no response coverage

- Affected tests:
  - `internal/ingress/decoder_anthropic_count_tokens_test.go`
  - `internal/upstream/count_tokens_test.go`
- Production path:
  - `internal/response/responder.go`
- Problem:
  - current tests prove route registration, request decode, upstream URL, and
    request-body passthrough
  - there is no behavior test for the responder's
    `ResponseContractCountTokens` branch that must return raw
    `{"input_tokens": N}` instead of falling into adapter formatting
- Risk:
  - a regression can silently turn count-tokens responses into malformed chat
    payloads while all existing tests remain green

### 14. Medium: Responses JSON-mode tests explicitly validate plumbing, not JSON-mode semantics

- Affected tests:
  - `internal/e2e/responses_e2e_test.go`
- Production path:
  - `internal/ingress/decoder_responses.go`
  - `internal/response/formatter_responses.go`
- Problem:
  - the Gemini JSON-mode test comments explicitly say structured-output
    translation is "not implemented yet" and only verify E2E flow
  - OpenAI/other JSON-mode assertions only check that a JSON string appears in
    `output_text`; they do not verify schema guarantees, refusal behavior, or
    protocol-specific structured-output semantics
- Risk:
  - the suite can claim JSON-mode compatibility while only protecting
    "some JSON-looking text came back", not the feature customers believe they
    are using

### 15. Medium: empty-body upstream error anonymization path is effectively untested

- Affected tests:
  - `internal/response/protocol_error_test.go`
  - `internal/response/responder_test.go`
- Production path:
  - `internal/response/responder.go`
  - `internal/response/disclosure_filter.go`
- Problem:
  - current tests cover provider error bodies that already contain JSON
    payloads, plus normal protocol envelopes
  - there is no test for the `len(result.Body) == 0 && result.StatusCode >= 400`
    branch that anonymizes raw `net/http` errors, stamps
    `empty_error_body`, and builds metadata without leaking upstream URL / IP
- Risk:
  - network failures or empty 5xx responses can regress into supply-chain
    leakage or incorrect client-facing error codes without a failing test

### 16. Medium: cross-provider fallback kill-switch still has wiring coverage, not behavior coverage

- Affected tests:
  - `internal/routing/planner_runtime_test.go`
  - `cmd/gateway/platform_applier_test.go`
- Production path:
  - `cmd/gateway/platform_applier.go`
  - `internal/routing/planner.go`
- Problem:
  - current tests prove the runtime snapshot stores
    `SetCrossProviderFallbackAllowed(false)` and that debug disclosure keeps
    the flag enabled
  - there is no planner behavior test that actually shows fallback plans are
    restricted to the primary provider when disclosure is anonymized
  - there is also no negative platform-applier case asserting anonymized mode
    flips the gate off
- Risk:
  - the operational anti-fingerprinting guard for cross-provider degradation
    can silently stop working while setter-level tests still pass

### 17. Medium: IP blocklist has only skipped placeholders on a security-sensitive pre-auth surface

- Affected tests:
  - `internal/auth/ip_blocklist_test.go`
- Production path:
  - `internal/auth/ip_blocklist.go`
- Problem:
  - the only blocklist tests are `t.Skip(...)` placeholders
  - there is no executable coverage for exact-IP blocks, CIDR blocks,
    `UpdateBlocklist` parsing behavior, `RemoteAddr` fallback, or
    X-Forwarded-For spoof resistance
  - contrast: the adjacent whitelist path has substantive security tests, so
    the asymmetry is visible
- Risk:
  - regressions in a pre-auth deny control can ship undetected, especially the
    kinds of bypasses that only show up under proxy / client-IP edge cases

### 18. Low/Medium: upstream-key RPM tests miss fail-open and key-materialization semantics

- Affected tests:
  - `internal/providerctl/model_rpm_gate_test.go`
  - `internal/providerctl/upstream_key_rpm_gate_test.go`
- Production path:
  - `internal/providerctl/upstream_key_rpm_gate.go`
- Problem:
  - runnable tests only cover allow / reject / no-limit
  - the gate's limiter-error fail-open behavior is not asserted
  - no test checks the generated window key shape
    `gw2:rl:upstream_key:{key_id}:rpm:1m:{window_id}`
  - a separate dedicated test file still contains only skipped TODO cases,
    which hides the fact that the intended matrix is not really present
- Risk:
  - operators can believe upstream-key throttling is comprehensively covered
    while important production semantics remain unprotected

### 19. Medium: tenant limiter tests now certify no-op compatibility shells, not real enforcement

- Affected tests:
  - `internal/auth/tenant_limiter_test.go`
- Production path:
  - `internal/auth/tenant_limiter.go`
  - `cmd/gateway/wire_auth.go`
  - `internal/auth/unified_policy_gate.go`
- Problem:
  - both `TenantRPMChecker` and `TenantTPMChecker` are explicitly implemented
    as no-op shells
  - the auth chain no longer wires tenant limiters at all; tenant/workspace
    controls now flow through `PolicyResolver + UnifiedPolicyGate`
  - the test file still spends many cases exercising constructor names and
    "returns nil" behavior, which can read like active limiter coverage
- Risk:
  - readers can mistake a deprecated compatibility surface for real tenant
    rate-limit protection, while regressions in the actual policy-gate path
    live elsewhere

### 20. Medium: platform apply path for Responses affinity has schema coverage but no runtime-apply assertion

- Affected tests:
  - `internal/configsync/publisher_schema_test.go`
  - `cmd/gateway/platform_applier_test.go`
- Production path:
  - `cmd/gateway/platform_applier.go`
- Problem:
  - schema tests correctly prove `responses_affinity_enabled=false` parses and
    `ResponsesAffinityOn()` flips off
  - `PlatformApplier.Apply()` does call `SetSessionAffinityEnabled(...)`, but
    the planner fake's `sessionAffinityEnabled` field is never asserted in the
    applier tests
- Risk:
  - a wiring regression can break the operational kill-switch for stateful
    `/v1/responses` routing even though config parsing tests still pass

### 21. Medium: several providerctl tests protect standalone gates that production no longer wires

- Affected tests:
  - `internal/providerctl/provider_cc_gate_test.go`
  - upstream-key RPM portion of `internal/providerctl/model_rpm_gate_test.go`
- Production path:
  - `cmd/gateway/wire_dispatch.go`
  - `internal/providerctl/combined_gate.go`
- Problem:
  - production registers only `CombinedProviderGate`
  - the test suite still spends meaningful coverage on standalone
    `ProviderConcurrencyGate`, `AccountConcurrencyGate`, and
    `UpstreamKeyRPMGate` implementations that are not what the dispatcher uses
    on the hot path
- Risk:
  - these tests can create false confidence around provider/account
    concurrency and upstream-key RPM behavior while the real production logic
    lives in a different, separately evolving code path

### 22. Medium: auth policy-gate integration mostly uses fakes, leaving the real rate/concurrency evaluators lightly protected

- Affected tests:
  - `internal/auth/policy_evaluators_smoke_test.go`
  - `internal/auth/unified_policy_gate_test.go`
  - `internal/auth/e2e_consume_test.go`
- Production path:
  - `internal/auth/rate_limit_policy_evaluator.go`
  - `internal/auth/concurrency_policy_evaluator.go`
  - `internal/auth/quota_policy_evaluator.go`
  - `cmd/gateway/wire_auth.go`
- Problem:
  - the real Redis-backed rate-limit and concurrency evaluators only get
    smoke-level tests (`Supports` / empty-request no-op)
  - `UnifiedPolicyGate` tests use recording fakes, and the consume-side E2E
    test also swaps in fake evaluators instead of the default registry
  - quota has more concrete evaluator tests, but rate-limit and concurrency do
    not get comparable behavior-level protection
- Risk:
  - Redis argument shape, pass/reject mapping, fail-open semantics, lease
    heartbeat behavior, or decision metadata can regress in the production
    auth policy path without a focused test failing

### 23. Medium: built auth-chain E2E only proves RPM rejection, not real concurrency/quota enforcement

- Affected tests:
  - `cmd/gateway/wire_auth_test.go`
- Production path:
  - `cmd/gateway/wire_auth.go`
  - `internal/auth/unified_policy_gate.go`
  - `internal/auth/concurrency_policy_evaluator.go`
  - `internal/auth/quota_policy_evaluator.go`
- Problem:
  - `TestBuildAuthChain_DrivesIngressAuthFlow` exercises the real ingress/auth
    chain for missing key, expired key, and one key-scoped RPM policy
  - there is no equivalent chain-level test showing published concurrency or
    quota policies actually reject/shape traffic when wired through the default
    evaluator registry
  - the other auth-chain E2E currently focuses on BalanceGate and auth-format
    parsing, not policy-gate enforcement breadth
- Risk:
  - real gateway wiring can drift so concurrency/quota policies stop taking
    effect on live requests, while unit tests and fake-evaluator tests still
    stay green

### 24. Medium: platform limiter tests only cover RPM branch, leaving global concurrency path unprotected

- Affected tests:
  - `internal/auth/platform_limiter_test.go`
- Production path:
  - `internal/auth/platform_limiter.go`
- Problem:
  - current tests only exercise platform RPM behavior and runtime setter swap
  - there is no test for the `ccLimiter` branch: acquire success, acquire
    reject, lease-based path, or `rc.ConcurrencyLeases` write-back
- Risk:
  - the gateway-wide concurrency guard can regress or silently stop recording
    leases while the test suite still reports platform limiting as covered

### 25. Medium: idempotency checker tests cover replay formats but miss operational fail-open and runtime knobs

- Affected tests:
  - `internal/auth/idempotency_checker_test.go`
  - `cmd/gateway/wire_auth_test.go`
- Production path:
  - `internal/auth/idempotency_checker.go`
- Problem:
  - unit tests validate processing marker, replay body, and done/hash conflict
  - there is no test for Redis `Eval` failure fail-open behavior, nil-redis
    bypass, `SetTTL`, `SetScopeAttr`, empty cached value retry, or legacy raw
    replay path
  - there is also no auth-chain E2E proving replay short-circuits before
    `UnifiedPolicyGate` / dispatcher side effects
- Risk:
  - operational idempotency controls can drift in production while the suite
    only protects the happy-path replay encoding details

### 26. Low/Medium: legacy per-key RPM/TPM checker tests now protect an unwired path

- Affected tests:
  - `internal/auth/rpm_checker_test.go`
  - `internal/auth/tpm_checker_test.go`
- Production path:
  - `cmd/gateway/wire_auth.go`
  - `internal/auth/unified_policy_gate.go`
- Problem:
  - these tests exercise `RPMChecker` and `TPMChecker`
  - but the built auth chain no longer registers either checker; production
    request admission now routes through `PolicyResolver` and
    `UnifiedPolicyGate` instead
- Risk:
  - maintainers can overestimate real auth-path rate-limit coverage because a
    well-tested legacy checker remains in the tree even though live traffic no
    longer uses it

### 27. Medium：`ResponsesFormatter` 的有状态流式 tool-call 路径几乎没有单测保护

- 受影响测试：
  - `internal/response/formatter_test.go`
- 生产路径：
  - `internal/response/formatter_responses.go`
- 问题：
  - 现有 `ResponsesFormatter` 测试基本只覆盖 `FormatResponse()`，没有直接覆盖
    `FormatEventWithState()` 这条真实流式路径
  - `handleToolDeltas()` 里负责发出
    `response.output_item.added` /
    `response.function_call_arguments.delta`
  - `emitToolDoneFrames()` 里负责补
    `response.function_call_arguments.done`
  - `buildCompleted()` 里负责把累积出的 function_call 项拼进
    `response.completed.output`
  - 这几段恰好是 `/v1/responses` 在跨协议、tool call、partial JSON 参数流式输出时最容易回归的状态机逻辑，但当前包级测试没有直接断言事件顺序、参数拼接、重复 done 防重、以及多 tool index 排序
- 风险：
  - 复杂的 Responses 流式 tool-call 组帧只能依赖更高层间接兜底；一旦事件顺序、累积状态或 completed 封包回归，测试很可能仍然全绿

### 28. Medium：`SSETransformWriter` 为 Responses formatter 特加的分支没有被本地测试直接保护

- 受影响测试：
  - `internal/response/sse_transform_test.go`
- 生产路径：
  - `internal/response/sse_transform.go`
- 问题：
  - `formatEvents()` 对 `*ResponsesFormatter` 做了专门分支，只有命中该分支才会把 `SSEState.Responses` 传给 `FormatEventWithState()`
  - 但现有 `sse_transform_test.go` 主要覆盖 OpenAI / Anthropic formatter，未看到用 `NewResponsesFormatter()` 驱动该分支的测试
  - 这意味着生产里专门为 Responses 流式状态机加的“有状态 transform”路径，没有验证：
    - writer 是否真的走到 special-case
    - 多 chunk 之间状态是否被同一条流复用
    - tool-call delta / done / completed 是否通过 transform 层按顺序吐给下游
- 风险：
  - 即使 `ResponsesFormatter` 自身未来补了单测，transform 层一旦回退到无状态调用、状态被重置、或 passthrough/fallback 条件写错，当前测试也抓不住

### 29. Medium：`SSEConverter` 的 multi-event 批量解析分支没有测试，`n>1` 场景覆盖断层

- 受影响测试：
  - `internal/response/sse_converter_test.go`
- 生产路径：
  - `internal/response/sse_converter.go`
- 对照测试：
  - `internal/upstream/protocol/chat/openai_test.go`
- 问题：
  - `SSEConverter.parseChunk()` 对实现了 `SSEMultiEventParser` 的 parser 会走 `ParseEvents()`，这是处理单个 SSE chunk fan-out 出多个 `StandardStreamEvent` 的正式路径
  - 但当前 converter 测试使用的是只实现 `ParseEvent()` 的 `fakeParser`，没有任何 case 覆盖 `ParseEvents()` / `SSEMultiEventParser`
  - 上游 adapter 层虽然已有 `ParseSSEEvents` 的测试，但那只能证明 parser 能拆分事件，不能证明 converter 这一层会：
    - 对 batch 内每个 event 连续做 state stitch
    - 正确累计 `OutputText` / `LastID` / `SawUsage` / `SawDone`
    - 在 anthropic expansion 或 responses stateful formatter 前保住多事件顺序
- 风险：
  - 多 choice、单 chunk 多事件、或未来 parser fan-out 扩展时，converter 层可能只处理首个事件、状态串错、或顺序漂移，而现有测试无法发现

### 30. Low：`IdempotencyChecker` 测试命名/注释与生产状态码语义不一致，容易误导后续维护

- 受影响测试：
  - `internal/auth/idempotency_checker_test.go`
- 生产路径：
  - `internal/auth/idempotency_checker.go`
  - `internal/model/errors.go`
- 问题：
  - `TestIdempotency_SuccessReplay_DoneFormat_HashMismatch_Returns422` 的测试名和断言文案都写成了 “Returns422”
  - 但它实际比较的是 `model.ErrIdempotencyConflict`
  - 而 `model.ErrIdempotencyConflict` 在生产定义里是 HTTP `409 Conflict`，不是 `422`
- 风险：
  - 这类测试文案漂移不会直接导致功能 bug，但会把后续排障、错误码适配、以及测试失败解读往错误方向带，尤其当前项目又把“模型错误码适配”列为高关注项

### 31. Medium：`openai_responses` 流式适配几乎没覆盖 tool 事件，现有测试还把真实事件当成“未知事件”跳过

- 受影响测试：
  - `internal/upstream/protocol/chat/openai_responses_test.go`
- 生产路径：
  - `internal/upstream/protocol/chat/openai_responses.go`
  - `internal/dispatch/executor.go`
- 问题：
  - 当前 `openai_responses` 流式测试只覆盖：
    - `response.output_text.delta`
    - `response.completed`
    - `response.created` / `response.in_progress`
    - `response.failed`
  - 没有覆盖 Responses 原生 tool 流里的
    `response.output_item.added` /
    `response.function_call_arguments.delta` /
    `response.function_call_arguments.done`
  - 更关键的是，`TestOpenAIResponses_ParseSSEEvent_UnknownEventSkipped`
    直接拿 `response.output_item.added` 当“unknown future event”来断言应被忽略
  - 但生产流式链路里 `openai_responses` 仍会经过 `SSETransformWriter`
    和 outbound formatter；一旦 native `/v1/responses` 不能走纯原样透传，这类 tool 事件是否被正确保留就非常关键
- 风险：
  - 测试现在不仅没保护 native Responses tool streaming，反而在为“丢掉真实事件也算对”背书；后续一旦走到 transform 路径，tool-call 语义可能直接蒸发而测试不报错

### 32. Medium：错误归一化测试没有覆盖 `openai_responses` / Azure / Doubao / GLM / CohereV2 等 alias bundle，错误码适配存在盲区

- 受影响测试：
  - `internal/response/error_normalize_test.go`
- 生产路径：
  - `internal/response/error_normalize.go`
- 问题：
  - 生产代码把同一套 OpenAI 风格 decoder 注册到了多个 bundle key：
    `openai`、`openai_responses`、`azure`、`doubao`、`zhipu`、`glm`、`cohere_v2`
  - 但现有测试只直接覆盖了 `openai` / `anthropic` / `gemini` / `future_bundle`
  - 没有任何 case 验证：
    - `openai_responses` 这种你们当前重点关心的协议路径，确实走到了 OpenAI 错误解码器
    - 这些 alias bundle 没被拼写改坏、注册漏掉、或被后续重构误删
    - OpenAI 风格 `error.code` 的非字符串形态在这些 alias 下仍能稳定归一化
- 风险：
  - 一旦 alias 注册表出问题，某些 provider/bundle 的 4xx/429 会悄悄退回模糊兜底分类；对外表现就是错误码归一化漂移，但核心单测仍然全绿

### 33. Medium：provider 协议预检只测 helper，不测 `buildDispatcher` 的真实启动接线与 strict 策略

- 受影响测试：
  - `cmd/gateway/provider_validate_test.go`
  - `cmd/gateway/provider_precheck_test.go`
- 生产路径：
  - `cmd/gateway/wire_dispatch.go`
- 问题：
  - 当前测试把协议预检拆成了 `validateAndRegisterProviderProfiles()` 和 `precheckProviderBundles()` 两层 helper 来测
  - 但真正生产启动走的是 `buildDispatcher()`，里面还叠加了：
    - `resolveProviderStrict()` 的环境默认值逻辑
    - strict 模式下的 `panic` fail-close
    - `NewDefaultAdapterRegistry(profiles)` 后再做 bundle precheck 的接线顺序
  - 现有测试没有直接验证：
    - 空环境/默认 production 时 strict 是否真的开启
    - 无效 provider 是否真的在构建后的 dispatcher / adapter registry 中消失
    - helper 级别的错误在 `buildDispatcher()` 里是否真的被 fail-close，而不是被某个后续重构吞掉
- 风险：
  - 测试现在更多是在证明“校验函数本身没写错”，而不是“网关真实启动时一定会按预期拦住错误协议配置”；一旦 wiring、环境判断或 panic 路径回归，helper 单测仍可能全部通过

### 34. Medium：上游错误协议解析测试没有覆盖 `ParseProviderErrorBody` 的关键分支，错误码/参数适配保护偏薄

- 受影响测试：
  - `internal/response/protocol_error_test.go`
- 生产路径：
  - `internal/response/protocol_error.go`
- 问题：
  - 生产里的 `ParseProviderErrorBody()` 会分别解析：
    - Anthropic `request_id`
    - OpenAI `message/type/code/param`
    - Gemini `status/message`
  - 但当前测试只覆盖了：
    - 匿名化/透明模式下 message 是否透出
    - `RetryAfter` 是否写回
    - Anthropic `request_id` 是否捕获
  - 没有 case 直接保护：
    - OpenAI `param` 是否透传到 `APIError.Param`
    - OpenAI `code/type` 在 disclosure 打开时是否真正覆盖标准化错误
    - Gemini 分支在 `BuildProtocolAwareUpstreamError*` 里是否真的生效
    - 解析分支对非标准 `code` 形态的健壮性
- 风险：
  - 对外最容易被客户看到的“错误码/错误参数适配”现在只测到了 message 层；一旦 provider 错误字段映射漂移，测试很可能仍是绿的，但客户端 SDK/调用方拿到的 `code`、`type`、`param` 已经不对

### 35. High：provider 热更新链路几乎没有测试，而且运行时 post-load 只做了半套预检

- 受影响测试：
  - `internal/runtime/config_subscriber_test.go`
  - `cmd/gateway/*` 中未见针对该链路的专项测试
- 生产路径：
  - `internal/runtime/config_subscriber.go`
  - `cmd/gateway/wire_runtime.go`
- 问题：
  - `ConfigSubscriber` 对 `provider_update` / `provider_delete` 事件会走
    `ReloadProviders()` → `applyPostLoadHook()` → `commitTopology()`，关键路径在
    `internal/runtime/config_subscriber.go:400`
  - 但当前没有搜索到任何覆盖 `provider_update` / `provider_delete`
    的测试，`config_subscriber_test.go` 主要覆盖的是
    `platform_update` / `security_update` / full reload
  - 更关键的是，运行时 post-load hook 在
    `cmd/gateway/wire_runtime.go:50` 之后只调用了
    `validateAndRegisterProviderProfiles(profiles, next.Providers, false)`
    和 `ds.adapters.SetProviderProfiles(profiles)`
  - 它没有像启动期 `buildDispatcher()` 那样再走一次
    `precheckProviderBundles()`；也就是说“启动期协议预检”与“热更新期协议预检”不是同一条链路
- 风险：
  - provider 配置在运行中被控制面更新后，协议 profile / bundle 接线可能进入和冷启动不同的状态；由于这条热更新链路几乎没有测试，一旦回归，线上只会在配置变更后暴露，而日常测试仍可能全部通过

### 36. Medium：`/v1/responses` 的协议错误回包契约没有专门测试，路径推断与错误 envelope 存在盲区

- 受影响测试：
  - `internal/response/protocol_error_test.go`
  - `internal/response/responder_test.go`
- 生产路径：
  - `internal/response/protocol_error.go`
- 问题：
  - 生产代码在 `internal/response/protocol_error.go:86` 用
    `InferResponseContractFromPath()` 把 `/v1/responses` 映射到
    `ResponseContractResponses`
  - 但 `WriteProtocolError()` 的 switch 只显式分了 Anthropic / Gemini，
    Responses 走的是 default 分支
  - 当前测试只覆盖了：
    - Anthropic 错误 envelope
    - Gemini 错误 envelope
    - 一条 Anthropic inbound 的 responder 错误恢复
  - 没有任何 case 直接保护：
    - `/v1/responses` 路径是否被正确推断到 responses contract
    - `WriteProtocolErrorForPath("/v1/responses", ...)` 是否回出期望的 OpenAI/Responses 风格错误体
    - responses inbound 在上游失败时，responder 是否真的按该契约恢复错误，而不是误走 chat-completions 或其他协议分支
- 风险：
  - `/v1/responses` 现在在成功路径上已有大量测试，但失败路径的协议契约几乎裸奔；一旦错误 envelope、状态码字段或路径分发回归，最先暴露的就是客户侧错误处理/SDK 兼容性问题

### 37. Medium：`SingleCallCapChecker` 只有孤立单测，没有真实 auth 链路验证它和请求解码的协作

- 受影响测试：
  - `internal/auth/single_call_cap_checker_test.go`
  - `cmd/gateway/wire_auth_test.go`
- 生产路径：
  - `internal/auth/single_call_cap_checker.go`
  - `cmd/gateway/wire_auth.go`
- 问题：
  - 生产 auth 链会真实注册 `single_call_cap`，顺序上位于
    `policy_resolver` 之后、`balance_gate` 之前
  - 但现有测试只有：
    - `internal/auth/single_call_cap_checker_test.go` 里的纯单元测试
    - `cmd/gateway/wire_auth_test.go` 里仅检查它出现在 checker 名单中
  - 没有任何链路级测试证明：
    - ingress 解码后 `rc.MaxTokens` 真的在 auth 前被正确填充
    - 超限请求会在真实 auth 链里返回 413 / `single_call_too_large`
    - 不同 inbound 协议（尤其 `/v1/responses` 这类 max_tokens 语义不同的入口）在真实请求下不会误杀或漏拦
- 风险：
  - 这是一个直接影响单次请求成本上限的安全阀，但当前测试只证明“函数本身会比较两个数字”，没有证明“真实网关链路里它一定能拦住该拦的请求”

### 38. Medium：`responses_native_unsupported` 只有 binding helper 测试，没有 executor/真实请求链路验证

- 受影响测试：
  - `internal/upstream/binding_override_test.go`
- 生产路径：
  - `internal/dispatch/executor.go`
  - `internal/upstream/binding_override.go`
- 问题：
  - 当前只看到 helper 级测试在验证 `RequireFulfilledOverride()`：
    - native 模式下 override 未满足时返回 400
    - compatible 模式下放行
  - 但真实生产行为发生在 `internal/dispatch/executor.go:361`：
    - executor 会把这个错误包装成 `UpstreamResult`
    - 写入 `rc.FallbackReason = "responses_native_unsupported"`
    - 发出 `responses_native_gate` 决策事件
    - 然后继续尝试下一个 plan，或者在循环末尾把 synthesized 400 返回客户端
  - 目前没看到任何 dispatch/E2E 测试直接验证：
    - `X-Gateway-Responses-Mode: native` 走到真实 executor gate
    - 多 provider 候选下会不会错误地继续 fallback 到兼容协议
    - 客户端最终拿到的状态码/错误体/事件原因是否真是 `responses_native_unsupported`
- 风险：
  - 现在测试只证明“判定函数本身会返回 error”，没有证明“网关真实调度链会把这个 error 处理成正确的客户端行为”；一旦 executor 集成回归，最容易伤到的就是你当前最关心的协议适配

### 39. Medium：`AbuseDetector` 的“鉴权失败反馈回 ban”闭环没有链路测试，生产接线未被保护

- 受影响测试：
  - `internal/auth/abuse_detector_test.go`
  - `cmd/gateway/wire_auth_test.go`
  - `internal/ingress/server_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `internal/auth/abuse_detector.go`
- 问题：
  - `AbuseDetector` 本身有较完整单测，证明了：
    - ban 检查
    - 计数累积
    - 阈值后 auto-ban
    - 本地缓存
  - 但真正把它串成闭环的是 `internal/ingress/server.go:461`：
    auth 401/403 后，server 才会调用 `abuseDetector.RecordAuthFailure(...)`
  - 当前没有看到任何 server/auth E2E 测试去证明：
    - 某类真实鉴权失败会触发 `RecordAuthFailure`
    - 连续失败后下一次请求真的会被 `abuse_detector` 拦住
    - 429、4xx 业务错误、或其他非 auth 失败不会错误地把 IP 打进 ban 流程
- 风险：
  - 这类“前半段单测很全、但真实回路没测”的问题最容易在重构时悄悄失效；结果就是 abuse detector 看起来覆盖很好，但线上其实根本没被喂到失败事件

### 40. Medium：`PreAuthIPLimiter` 只有单测，没有真实 ingress/auth 链路验证

- 受影响测试：
  - `internal/auth/preauth_limiter_test.go`
  - `cmd/gateway/wire_auth_test.go`
  - `internal/ingress/server_test.go`
- 生产路径：
  - `internal/auth/preauth_limiter.go`
  - `cmd/gateway/wire_auth.go`
  - `internal/ingress/server.go`
- 问题：
  - `PreAuthIPLimiter` 本体单测覆盖了 allow / reject / fail-open / empty IP
  - 但现有测试没有真实链路 case 去证明：
    - 该 limiter 在 auth 链中的位置真的早于 KeyValidator 生效
    - 无 Authorization / 随机 Bearer 的未认证流量会先被 pre-auth IP limiter 拦，而不是直接走到后面的 key 校验错误
    - 真实返回码/错误码会落成 `429` / `ip_rate_limited`
  - `cmd/gateway/wire_auth_test.go` 目前只确认它在 checker 名单中；`internal/ingress/server_test.go` 也没看到 `ip_rate_limited` 的链路断言
- 风险：
  - 这是抗 key scanning / 未认证洪泛的第一道门，但当前测试只证明“组件单独工作正常”，没有证明“挂到真实网关链路上仍然工作正常”

### 41. Medium：配置增量加载测试明显偏向 `ReloadModel` / `ReloadKeyPool` / `ReloadSecurity`，`ReloadProviders` 与 `ReloadPlatform` 基本裸奔

- 受影响测试：
  - `internal/configsync/catalog_loader_test.go`
  - `internal/runtime/config_subscriber_test.go`
- 生产路径：
  - `internal/configsync/catalog_loader.go`
  - `internal/runtime/config_subscriber.go`
- 问题：
  - `catalog_loader_test.go` 里能看到直接覆盖：
    - `ReloadModel`
    - `ReloadKeyPool`
    - `ReloadSecurity`
  - 但没有对应覆盖：
    - `ReloadProviders()`，见 `internal/configsync/catalog_loader.go:347`
    - `ReloadPlatform()`，见 `internal/configsync/catalog_loader.go:480`
  - 同时 `config_subscriber_test.go` 只实打实测了 `platform_update`，没测
    `provider_update` / `provider_delete`
  - 这导致 provider / platform 两个高影响增量更新面，在 loader 层和 subscriber 层都缺少成对保护
- 风险：
  - 一旦增量更新逻辑在 provider/platform 这两类配置上回归，测试矩阵不会像 model/keypool/security 那样及时报警；线上表现会是“热更新不生效/部分生效/覆盖错对象”，而已有测试仍大面积通过

### 42. Medium：`RevokedKeysChecker` 几乎没有行为测试，安全关键的 HMAC/提取逻辑没有被保护

- 受影响测试：
  - `cmd/gateway/wire_auth_test.go`
  - `internal/auth/names_test.go`
- 生产路径：
  - `internal/auth/revoked_keys.go`
- 问题：
  - `RevokedKeysChecker` 承担的是非常前置的安全拒绝面：
    - 读取 `gw:revoked_keys`
    - 用 HMAC-SHA256 重新计算 token hash
    - 在 `Authorization` / `x-api-key` / `x-goog-api-key` / `?key=` 多种入口里提取 key
  - 而当前我能搜到的覆盖基本只有：
    - auth chain 顺序检查，见 `cmd/gateway/wire_auth_test.go:197`
    - name 覆盖，见 `internal/auth/names_test.go`
  - 没有任何行为测试直接保护：
    - HMAC hash 命中真的会返回 `401` / `key_revoked`
    - header/query 多入口的提取优先级
    - `UpdateRevokedSet()` 的 lower/trim 规范化
    - 空 secret fail-open 分支
  - 这块生产代码还带着“此前 plain SHA256 / HMAC 不匹配导致撤销永久失效”的真实 bug 注释，说明它不是低风险纯样板逻辑
- 风险：
  - 撤销 key 是高敏安全面，但当前测试几乎没有保护真实行为；一旦 hash 算法、提取顺序或集合刷新回归，最坏情况是被撤销的 key 重新被放行而测试仍然全绿

### 43. Medium：`/v1/models` 的鉴权失败路径只测“返回 401”，没测与主请求路径的安全副作用一致性

- 受影响测试：
  - `internal/e2e/models_e2e_test.go`
  - `internal/ingress/server_test.go`
- 生产路径：
  - `internal/ingress/server.go`
- 问题：
  - `/v1/models` 的 auth 逻辑走的是 `handleModels()`，见
    `internal/ingress/server.go:286`
  - 普通聊天/响应入口走的是 `authAndDispatch()`，这里在 auth 401/403 后会调用
    `abuseDetector.RecordAuthFailure(...)`，见
    `internal/ingress/server.go:457`
  - 但 `/v1/models` 失败路径在 `handleModels()` 中直接回错返回，没有对应的 abuse feedback 逻辑
  - 现有 `internal/e2e/models_e2e_test.go:66` 只验证了“invalid key 返回 401”，而且只拼了
    `KeyValidator + StatusChecker` 的简化链，没有验证它与主请求入口在安全副作用上保持一致
- 风险：
  - 测试看起来证明了 `/v1/models` 的 auth 行为“没问题”，但实际上它可能和主流入口在安全闭环上不一致；这类差异很容易在探测/扫描面被利用，而现有测试完全不会报警

### 44. High：`/v1/models` 的 auth 路径没有填充 `ClientIP`，实际会绕过/扭曲多种基于 IP 的安全检查，而现有测试没暴露出来

- 受影响测试：
  - `internal/e2e/models_e2e_test.go`
  - `internal/ingress/server_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `internal/auth/preauth_limiter.go`
  - `internal/auth/abuse_detector.go`
  - `internal/auth/ip_whitelist.go`
  - `internal/auth/ip_blocklist.go`
- 问题：
  - 普通请求入口会先经过 decoder，并通过 `populateClientContext(...)` 把真实客户端 IP 写进 `rc.ClientIP`
  - 但 `/v1/models` 走的是专门的 `handleModels()` 路径，见
    `internal/ingress/server.go:295`，这里只新建了 `RequestContext` 并设置 `RequestID`，没有填充 `ClientIP`
  - 这会导致多个生产 checker 行为和主链路不一致：
    - `PreAuthIPLimiter` 直接读 `rc.ClientIP`，为空就跳过
    - `AbuseDetector.Check` 直接读 `rc.ClientIP`，为空就跳过
    - `IPWhitelistChecker` 会退回 `RemoteAddr`，在代理/LB 后可能拿到的是中间层地址而不是真实客户端
    - `IPBlocklistChecker` 也会退回 `RemoteAddr`
  - 现有 `internal/e2e/models_e2e_test.go:79` 只挂了
    `KeyValidator + StatusChecker` 的简化链，恰好绕开了这些生产差异，所以测试看不出问题
- 风险：
  - `/v1/models` 虽然看起来只是只读接口，但它实际处在一条与主业务入口不同的安全路径上；结果可能是未认证扫描流量绕过 pre-auth IP 限流、abuse detector 不累计、或白名单/黑名单在代理场景下判错，而当前测试完全不会报警

### 45. Medium：多种基础 auth checker 只有单测，没有真实 ingress/auth 链路覆盖，顺序存在不等于行为受保护

- 受影响测试：
  - `internal/auth/status_checker_test.go`
  - `internal/auth/expiry_checker_test.go`
  - `internal/auth/ip_whitelist_test.go`
  - `internal/auth/model_permission_test.go`
  - `cmd/gateway/wire_auth_test.go`
- 生产路径：
  - `cmd/gateway/wire_auth.go`
  - `internal/ingress/server.go`
- 问题：
  - 这些 checker 各自都有不错的单元测试：
    - `StatusChecker`
    - `ExpiryChecker`
    - `IPWhitelistChecker`
    - `ModelPermissionChecker`
  - 但真正的 auth 链路级测试 `cmd/gateway/wire_auth_test.go:223` 只覆盖了：
    - missing key
    - valid key
    - expired key
    - RPM exceeded
  - 没有任何真实 ingress/auth case 去证明：
    - `status=suspended` / `status=revoked` 会在完整链路上返回预期错误
    - IP 白名单在真实请求上下文里会按 `ClientIP` 生效
    - 模型白名单会在真实 decoder 填充 `rc.Model` 后拦住不允许模型
    - 这些 checker 与前后链路（KeyValidator、PolicyResolver、dispatcher side effects）的交互没有被后续改坏
- 风险：
  - 当前测试更多是在证明“每个 checker 函数单独看是对的”，而不是“挂到真实网关链路后依然是对的”；一旦请求上下文字段、链路顺序、副作用释放或协议解码协作回归，测试未必会报

### 46. High：`RevokedKeysChecker` 在完整 auth 链里几乎没有行为覆盖，撤销 key 这一高敏安全面保护不足

- 受影响测试：
  - `cmd/gateway/wire_auth_test.go`
  - `internal/auth/names_test.go`
- 生产路径：
  - `internal/auth/revoked_keys.go`
  - `cmd/gateway/wire_auth.go`
- 问题：
  - 生产里 `RevokedKeysChecker` 是非常靠前的链路步骤，见
    `cmd/gateway/wire_auth_test.go:197`
  - 它要完成的是真实安全行为，而不是简单配置读取：
    - 从多个 header/query 入口抽取 token
    - 用 HMAC-SHA256 重算 hash
    - 对比 `gw:revoked_keys` 刷新的集合
    - 命中后返回 `401` / `key_revoked`
  - 但当前没有任何行为级测试去证明这些事情在真实链路里成立；我能搜到的覆盖基本只有：
    - checker 顺序存在
    - `Name()` 覆盖
  - 这块尤其不能轻视，因为生产注释明确记录过一次“plain SHA256 与 HMAC 不匹配导致撤销永久失效”的真实事故背景
- 风险：
  - key 撤销是直接关联安全与合规的高敏控制面，但当前测试几乎没有保护真实运行行为；一旦 hash 算法、提取优先级或集合刷新再出问题，最坏情况就是被撤销 key 被重新放行而测试仍然全绿

### 47. Medium：`GuardrailChecker` 只测孤立逻辑，没有验证它与 decoder 填充字段的真实协作

- 受影响测试：
  - `internal/auth/guardrail_checker_test.go`
  - `cmd/gateway/wire_auth_test.go`
- 生产路径：
  - `internal/auth/guardrail_checker.go`
  - `internal/ingress/decoder_test.go`
  - `internal/ingress/decoder_responses_test.go`
  - `cmd/gateway/wire_auth.go`
- 问题：
  - `GuardrailChecker` 拦截依赖的不是静态配置，而是 decoder 先填好的运行时字段：
    - `rc.MessageCount`
    - `rc.MaxTokens`
    - `rc.HasToolCalls`
    - `rc.HasVision`
  - 这些字段在 decoder 侧虽然各自有单测，例如：
    - `internal/ingress/decoder_test.go` 对 `MessageCount` / `HasToolCalls`
    - `internal/ingress/decoder_responses_test.go` 对 `HasVision`
  - 同时 `GuardrailChecker` 自己也有单测
  - 但没有任何真实 ingress/auth 链路测试去证明“decoder 填值 + guardrail 拒绝”这条协作路径在完整请求里真的成立，尤其是 tool/vision 这类跨协议字段
- 风险：
  - 现在测试把“字段会被填”和“checker 会读这些字段”分开证明了，却没有证明它们在真实链路里接上了；一旦某个协议 decoder 漏填、字段语义变更、或链路顺序回归，guardrail 可能静默失效

### 48. High：`RevokedKeysChecker` 的取 key 逻辑已经和 `KeyValidator` 漂移，lowercase/带空格的 Bearer 可能绕过撤销校验

- 受影响测试：
  - `cmd/gateway/wire_auth_test.go`
  - `internal/auth/key_validator_test.go`
- 生产路径：
  - `internal/auth/revoked_keys.go`
  - `internal/auth/key_validator.go`
- 问题：
  - `KeyValidator` 明确支持大小写不敏感的 `Bearer` scheme，并且会先 `TrimSpace`，见
    `internal/auth/key_validator.go:89`
  - 这一点还有专门单测保护：
    - `internal/auth/key_validator_test.go:138`
    - `internal/auth/key_validator_test.go:152`
  - 但 `RevokedKeysChecker` 自己复制了一份取 key 逻辑，只接受精确的
    `Bearer ` 前缀，而且不会先 trim 整个 header，见
    `internal/auth/revoked_keys.go:108`
  - 真实链路测试虽然新增了 4 种客户端鉴权入口的 happy path，见
    `cmd/gateway/wire_auth_test.go:501`，但它只验证“能放行到 dispatcher”，没有验证撤销集合命中时，这些 header 变体是否仍会被前置撤销检查拦住
- 风险：
  - 被撤销的 key 如果通过 `authorization: bearer ...` 或带前后空格的
    Bearer 头进入，`revoked_keys` 这一步可能直接 miss，随后
    `key_validator` 又会继续接受该 key；这会把“协议兼容性差异”直接放大成真实的安全旁路

### 49. Medium：撤销/封禁类快速拒绝的错误 envelope 没有和标准错误常量对齐，现有测试也没校验一致性

- 受影响测试：
  - `internal/ingress/contracts_test.go`
  - `cmd/gateway/wire_auth_test.go`
  - `internal/model/errors_test.go`
- 生产路径：
  - `internal/auth/revoked_keys.go`
  - `internal/auth/ip_blocklist.go`
  - `internal/auth/abuse_detector.go`
  - `internal/model/errors.go`
- 问题：
  - 标准错误常量里，撤销 key 的协议契约是
    `authentication_error + api_key_revoked`，见
    `internal/model/errors.go:166`
  - 但 `RevokedKeysChecker` 真实返回的是
    `auth_error + key_revoked`，见
    `internal/auth/revoked_keys.go:96`
  - 同类的快速拒绝路径里，`IPBlocklistChecker` 和 `AbuseDetector` 也都在直接返回
    `auth_error + ip_blocked`，见
    - `internal/auth/ip_blocklist.go:76`
    - `internal/auth/abuse_detector.go:130`
  - 现有测试没有把这些路径和标准错误常量做一致性比对：
    - `internal/model/errors_test.go` 只校验标准常量本身，见
      `internal/model/errors_test.go:72`
    - `internal/ingress/contracts_test.go` 只测了 `missing_api_key` 这类基础 401 envelope，见
      `internal/ingress/contracts_test.go:21`
    - `cmd/gateway/wire_auth_test.go` 也没有覆盖 revoked/ip_blocked 这些真实快速拒绝路径
- 风险：
  - 同样是“key 被撤销”或“IP 被封禁”，不同链路可能吐出不同的 `type/code`；客户端重试逻辑、错误码适配、告警聚合、报表分桶都会被拆散，而当前测试套件不会提示这种协议漂移

### 50. Medium：`blacklist first` 的关键运维承诺只测了 checker 顺序，没有测“坏流量不吃限流预算”的真实行为

- 受影响测试：
  - `cmd/gateway/wire_auth_test.go`
  - `internal/auth/preauth_limiter_test.go`
  - `internal/auth/platform_limiter_test.go`
- 生产路径：
  - `cmd/gateway/wire_auth.go`
  - `internal/auth/preauth_limiter.go`
  - `internal/auth/platform_limiter.go`
- 问题：
  - 生产接线里明确写了一个很关键的运维承诺：`ip_blocklist` /
    `revoked_keys` 必须先于 `preauth_ip_limiter` 和 `platform_limiter`
    执行，这样坏流量不会消耗合法用户共享的 RPM / CC 预算，见
    `cmd/gateway/wire_auth.go:56`
  - 但现有测试对此只做了“名字顺序”校验，见
    `cmd/gateway/wire_auth_test.go:191`
  - `internal/auth/preauth_limiter_test.go` 和
    `internal/auth/platform_limiter_test.go` 也都只是孤立地验证各自 checker
    被调用后会怎么返回，没有任何链路级 case 去证明：
    - 黑名单 IP 命中后，`PreAuthIPLimiter.Check()` 根本不会被触发
    - revoked key 命中后，不会继续消耗 platform RPM bucket
    - platform CC 不会错误拿到 lease、也不会把共享预算占住
- 风险：
  - 这类问题不会直接表现成“请求返回错了”，而是会表现成坏流量偷偷消耗全局预算、把合法请求挤爆；一旦未来有人改了链路顺序或短路语义，当前测试很可能仍然全绿

### 51. Medium：协议错误契约测试只覆盖了 OpenAI 风格 auth reject，没有保护 Anthropic / Gemini 的鉴权失败回包

- 受影响测试：
  - `internal/ingress/contracts_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `internal/response/protocol_error.go`
- 问题：
  - 真实生产里，auth 链拒绝后会根据入口协议走
    `WriteProtocolError(...)`，见 `internal/ingress/server.go:465`
  - `WriteProtocolError()` 又会按 contract 分流到：
    - Anthropic 错误体
    - Gemini `google.rpc.Status` 风格错误体
    - 默认 OpenAI 风格错误体
    见 `internal/response/protocol_error.go:103`
  - 但当前 `internal/ingress/contracts_test.go` 的 auth reject 只覆盖了
    `/v1/chat/completions` 上的 `missing_api_key`，见
    `internal/ingress/contracts_test.go:21`
  - 我没找到任何针对以下场景的测试：
    - `/v1/messages` 上 auth 拒绝时是否返回 Anthropic 预期的
      `type:error/error:{type,code,message}` 结构
    - `/v1beta/models/...:generateContent` 上 auth 拒绝时是否返回 Gemini
      预期的 `google.rpc.Status` 结构，并把 gateway code/type 放进 metadata
- 风险：
  - 现在成功路径和 `payload_too_large` 这类错误路径有部分协议测试，但最常见的 auth 失败路径在 Anthropic/Gemini 上几乎裸奔；一旦协议封装、状态码映射或 metadata 填充回归，SDK 兼容性问题会直接漏到线上

### 52. Medium：Zhipu/GLM native E2E 大量绕过真实 auth/security 链路，原生入口的协议适配没有经过完整网关热路径

- 受影响测试：
  - `internal/e2e/zhipu_e2e_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `cmd/gateway/wire_auth.go`
- 问题：
  - `newZhipuGateway()` 和 `newZhipuEmbeddingGateway()` 都是直接
    `ingress.NewServer(..., dispatcher, nil)`，见
    - `internal/e2e/zhipu_e2e_test.go:48`
    - `internal/e2e/zhipu_e2e_test.go:77`
  - 这意味着整组 Zhipu / GLM native E2E 虽然覆盖了：
    - `/api/paas/v4/chat/completions`
    - `/api/paas/v4/embeddings`
    - tool / stream / json / vision
    这些协议适配 happy path
  - 但完全没有经过真实生产里会执行的 auth/security 热路径：
    `authAndDispatch()` → `authChain.Check(...)`，见
    `internal/ingress/server.go:401`
  - 因此它们无法保护 native 入口在以下真实问题上的行为：
    - Bearer / 其他取 key 入口与 native 路径是否兼容
    - pre-auth limiter / revoked key / abuse detector 是否会误伤或漏放 native 流量
    - native 入口上的 auth 拒绝是否还能保持正确协议错误体
- 风险：
  - 这组测试看起来把 Zhipu native 入口测得很全，但它实际上只证明“无鉴权的协议转换能跑通”；一旦真实 auth/security 链和 native 路径拼接处回归，现有 E2E 不会报警

### 53. Medium：Zhipu 的“invalid key”E2E 实际测的是闭端口网络失败，不是密钥协议适配或上游鉴权错误

- 受影响测试：
  - `internal/e2e/zhipu_e2e_test.go`
- 生产路径：
  - `internal/upstream/protocol/chat/zhipu.go`
  - `internal/response/responder.go`
- 问题：
  - 两个测试都叫 `InvalidKeyReturnsStructuredError`，见
    - `internal/e2e/zhipu_e2e_test.go:558`
    - `internal/e2e/zhipu_e2e_test.go:584`
  - 但它们做的并不是“拿一把坏 key 去打可用上游，再验证 provider 返回鉴权错误如何被网关适配”：
    - upstream URL 被故意设成 `http://127.0.0.1:1`
    - key 被设成 `invalid-key`
  - 对 Zhipu 适配器来说，`invalid-key` 因为不含一个点号，不会触发 JWT 生成失败，而是直接走 Bearer passthrough，见
    `internal/upstream/protocol/chat/zhipu.go:109`
  - 所以这两个测试最终证明的只是：
    - 网络连不上时网关会返回 `503/upstream_error`
  - 它没有保护任何真正和“invalid key”有关的高风险契约：
    - `id.secret` 形态是否会生成 JWT
    - 错误形态的 dotted key 是否会在 JWT 生成处报错
    - 上游真实 401/鉴权错误 body 是否会被标准化为预期错误码
- 风险：
  - 测试名会给人一种“Zhipu key 错误处理已经 E2E 覆盖”的错觉，但真正高风险的协议适配与错误码适配几乎没测；后续如果 JWT 生成、Bearer 判型或上游 401 归一化回归，这组测试依然可能全绿

### 54. Medium：`/v1/models` 这条旁路 auth 测试只覆盖 Bearer，没保护 4 种取 key 契约在专用路径上的真实行为

- 受影响测试：
  - `internal/e2e/models_e2e_test.go`
  - `cmd/gateway/wire_auth_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `internal/auth/key_validator.go`
- 问题：
  - `/v1/models` 走的是单独的 `handleModels()`，直接在这条分支里调用
    `authChain.Check(r, rc)`，见 `internal/ingress/server.go:286`
  - 这条路径和普通 `authAndDispatch()` 不是同一个入口，因此不能拿
    chat/completions 的链路测试替代
  - 当前 `internal/e2e/models_e2e_test.go` 里关于鉴权只覆盖了：
    - 无 `Authorization`
    - `Authorization: Bearer not-in-store`
    - `Authorization: Bearer models-key`
    见 `internal/e2e/models_e2e_test.go:66`、`internal/e2e/models_e2e_test.go:109`
  - 但 `KeyValidator` 明确支持 4 种客户端取 key 入口：
    `Authorization` / `x-api-key` / `x-goog-api-key` / `?key=`
    ，见 `internal/auth/key_validator.go:89`
  - 虽然主请求路径已经补了 4 种入口的 happy path，见
    `cmd/gateway/wire_auth_test.go:501`，但 `/v1/models` 这个专用旁路没有任何等价覆盖
- 风险：
  - 一旦 `/v1/models` 路径在 GET 请求、query 参数、header 透传或专用 handler 重构时出现差异，Anthropic/Gemini 风格客户端可能只在 models 列表接口上鉴权失败，而现有测试不会报

### 55. Medium：`/api/paas/v4/embeddings` 只测通路，不测 `zhipu_embedding` 上下文标记，native 路径的策略/观测语义没有保护

- 受影响测试：
  - `internal/e2e/zhipu_e2e_test.go`
  - `internal/ingress/server_test.go`
  - `internal/ingress/decoder_embedding_test.go`
- 生产路径：
  - `internal/ingress/decoder_registry.go`
  - `internal/ingress/decoder_embedding.go`
  - `internal/auth/quota_policy_runtime.go`
- 问题：
  - 生产为了把 `/api/paas/v4/embeddings` 和普通 `/v1/embeddings`
    区分开，专门在 decoder registry 里给它覆盖了
    `CallType=zhipu_embedding`，见 `internal/ingress/decoder_registry.go:138`
  - 这不是纯日志字段；策略匹配会真实读取 `rc.CallType`，见
    `internal/auth/quota_policy_runtime.go:134`
  - 但当前测试只覆盖了：
    - `/api/paas/v4/embeddings` happy path 能打通，见
      `internal/e2e/zhipu_e2e_test.go:498`
    - route 已注册，不是 404，见
      `internal/ingress/server_test.go:209`
    - 通用 `/v1/embeddings` decoder 行为，见
      `internal/ingress/decoder_embedding_test.go:10`
  - 我没有找到任何测试直接证明 native embeddings 路径在真实 decode 后，
    `rc.CallType` 真的会从默认的 `embedding` 改成 `zhipu_embedding`
- 风险：
  - 一旦这个覆盖在重构时丢掉，GLM native embeddings 会静默退化成普通
    embedding 流量；基于 `call_types` 的策略、计费维度、审计看板都会被打平，而现有测试不会提示

### 56. Medium：Zhipu embeddings 的鉴权协议适配只测了 `id.secret` 和纯 Bearer，缺少 pre-issued JWT 这条关键兼容分支

- 受影响测试：
  - `internal/upstream/protocol/embed/zhipu_test.go`
  - `internal/e2e/zhipu_e2e_test.go`
- 生产路径：
  - `internal/upstream/protocol/embed/zhipu.go`
- 问题：
  - chat 适配器已经专门保护了一个关键兼容分支：当 API key 本身就是
    3 段 JWT 时，必须原样 Bearer passthrough，不能再次签发，见
    `internal/upstream/protocol/chat/zhipu_test.go:70`
  - 但 embeddings 侧虽然实现了同样的“exactly one dot 才重签，其余 passthrough”逻辑，见
    `internal/upstream/protocol/embed/zhipu.go:52`
  - 测试却只覆盖了：
    - `id.secret` → 生成 JWT，见
      `internal/upstream/protocol/embed/zhipu_test.go:29`
    - 无点 Bearer → 透传，见
      `internal/upstream/protocol/embed/zhipu_test.go:50`
    - native embeddings E2E 也只用了 `testid.testsecret`，见
      `internal/e2e/zhipu_e2e_test.go:523`
  - 没有任何 embeddings 测试去证明：
    - pre-issued JWT（三段 token）会被原样透传
    - 不会在 embeddings 路径上被误当成要重签的 key
- 风险：
  - chat 与 embeddings 两条 Zhipu native 路径的鉴权兼容性可能悄悄分叉；一旦 embeddings 侧把现成 JWT 处理错，GLM SDK 的一类真实凭证只会在 embeddings 接口上失效，而当前测试集抓不住

### 57. Medium：`/api/paas/v4/embeddings` 几乎没有失败路径测试，native embeddings 的错误码适配基本裸奔

- 受影响测试：
  - `internal/e2e/zhipu_e2e_test.go`
  - `internal/ingress/server_test.go`
- 生产路径：
  - `internal/ingress/decoder_embedding.go`
  - `internal/response/responder.go`
- 问题：
  - 当前和 `/api/paas/v4/embeddings` 直接相关的测试，基本只有：
    - happy path 成功转发，见 `internal/e2e/zhipu_e2e_test.go:498`
    - route 已注册，不是 404，见 `internal/ingress/server_test.go:209`
  - 我没有找到任何 native embeddings 专属的失败路径覆盖，例如：
    - 请求体缺 `input` 时是否返回预期错误码
    - 上游 4xx/5xx 时是否回出稳定的结构化错误
    - 鉴权/配额类错误在这个 native path 上是否仍按 embeddings 契约返回
  - 对比普通 `/v1/embeddings`，至少还有
    `internal/e2e/embeddings_e2e_test.go:221` 这类错误路径测试
- 风险：
  - `/api/paas/v4/embeddings` 现在更像是“能通”的证明，而不是“出错时也对”的证明；一旦 native embeddings 的错误 envelope、状态码映射或失败恢复回归，最容易先在 SDK 错误处理层爆出来，但当前测试不会预警

### 58. Medium：Gemini native inbound E2E 几乎全是成功路径，`generateContent`/`streamGenerateContent` 的失败契约没有被保护

- 受影响测试：
  - `internal/e2e/gemini_e2e_test.go`
  - `internal/ingress/contracts_test.go`
  - `internal/ingress/integration_test.go`
- 生产路径：
  - `internal/ingress/decoder_gemini.go`
  - `internal/response/protocol_error.go`
  - `internal/ingress/server.go`
- 问题：
  - `internal/e2e/gemini_e2e_test.go` 当前覆盖面看起来很广：
    - chat
    - function call
    - streaming tools
    - json mode
    - vision
    - streaming
    见 `internal/e2e/gemini_e2e_test.go:24`
  - 但这些 case 基本都是 200 happy path，我没有找到它直接保护以下高风险失败契约：
    - auth reject 在 Gemini native 路径上是否回 `google.rpc.Status`
    - 上游 4xx/5xx 时 `gateway_code` / `gateway_type` 是否还在 `details.metadata`
    - `streamGenerateContent` 失败时是否仍返回 Gemini 预期错误 envelope
  - 现有补充测试也不够：
    - `internal/ingress/contracts_test.go` 对 Gemini 只测了 `payload_too_large`
    - `internal/ingress/integration_test.go` 的 auth reject 只测 chat/completions
- 风险：
  - 现在 Gemini native 套件更像“功能展示集”，不是“失败契约保护网”；一旦 401/403/429/5xx 在 native 路径上的协议封装回归，SDK 和调用方错误处理会先出问题，但测试仍可能全绿

### 59. Medium：Zhipu 的本地 key 格式错误只在通用 broken-adapter 测过，真实 JWT 构建失败与 `NoRetry` 语义没有专门保护

- 受影响测试：
  - `internal/upstream/protocol/chat/zhipu_test.go`
  - `internal/upstream/protocol/embed/zhipu_test.go`
  - `internal/upstream/transport_errors_test.go`
  - `internal/e2e/zhipu_e2e_test.go`
- 生产路径：
  - `internal/upstream/protocol/util.go`
  - `internal/upstream/protocol/chat/zhipu.go`
  - `internal/upstream/protocol/embed/zhipu.go`
  - `internal/model/attempt.go`
- 问题：
  - 生产语义非常明确：
    - Zhipu `id.secret` 需要本地生成 JWT，见
      `internal/upstream/protocol/util.go:67`
    - 这类本地 build/config 错误不应 fallback，`NoRetry` 必须为 true，见
      `internal/model/attempt.go:80`
  - 但当前测试是割裂的：
    - Zhipu chat/embed 适配器测试只测成功分支和 passthrough 分支，见
      - `internal/upstream/protocol/chat/zhipu_test.go:31`
      - `internal/upstream/protocol/embed/zhipu_test.go:29`
    - `internal/upstream/transport_errors_test.go` 虽然测了 build-request failure → `NoRetry=true`，但用的是通用 `brokenRequestAdapter`，不是 Zhipu 真实 JWT 构建路径，见
      `internal/upstream/transport_errors_test.go:77`
    - Zhipu E2E 里的“invalid key”又退化成了闭端口网络错误，见
      `internal/e2e/zhipu_e2e_test.go:558`
  - 我没有找到任何测试直接证明：
    - Zhipu chat/embed 在真实 malformed dotted key 下会走本地 build 失败
    - 失败结果会被 transport 标成 `NoRetry=true`
    - executor 不会把这种本地配置错当成可继续 fallback 的上游错误
- 风险：
  - 一旦 JWT 构建失败分支、错误包装或 fallback 语义回归，网关可能把“本地 key 配置坏了”误当成上游短暂失败继续兜底；这类问题现有测试覆盖是断开的，未形成闭环保护

### 60. Medium：`/v1/messages/count_tokens` 仍停留在“decoder + request builder”层，没有完整链路证明专用 passthrough 分支真的生效

- 受影响测试：
  - `internal/ingress/decoder_anthropic_count_tokens_test.go`
  - `internal/upstream/count_tokens_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `internal/response/responder.go`
- 问题：
  - 现有测试已经把两个局部件测得不错：
    - decoder 会把 `CountTokensBody` / `ResponseContractCountTokens` 填好，见
      `internal/ingress/decoder_anthropic_count_tokens_test.go:10`
    - upstream request 会打到 `/v1/messages/count_tokens` 且 body 原样透传，见
      `internal/upstream/count_tokens_test.go:10`
  - 但真正的生产行为要经过整条链：
    `handleViaDecoder()` → `authAndDispatch()` → transport → responder 的
    `passthrough_count_tokens` 短路分支，见
    - `internal/ingress/server.go:201`
    - `internal/response/responder.go:260`
  - 我没有找到任何 E2E / integration 级测试去直接证明：
    - `/v1/messages/count_tokens` 成功请求真的会走 raw passthrough，而不是误落到 chat formatter
    - 这条专用路由挂上 auth chain 后仍能正常工作
    - 失败路径在 count_tokens contract 下不会被误包装成普通 chat 错误
- 风险：
  - 现在测试把“零件都各自对”证明了，但没有证明“零件拼起来后仍对”；一旦 route、response contract 或 responder 分支接线回归，最可能出现的是 count_tokens 返回空 `choices` 或错误 envelope，而当前测试抓不住

### 61. Medium：`/v1/rerank` 的测试只证明“路由存在”，没有保护真实 501 契约和 auth 链接线

- 受影响测试：
  - `internal/ingress/decoder_rerank_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `internal/ingress/decoder_rerank.go`
- 问题：
  - 生产里 `/v1/rerank` 和其他协议入口一样，先走
    `handleViaDecoder()` / `authAndDispatch()`，只是当前 dispatch 尚未接通，所以会专门返回
    `501 + rerank_dispatch_unwired`，见
    `internal/ingress/server.go:531`
  - 但现有测试只覆盖了：
    - request decode 各字段
    - route 已注册、不是 404
    见 `internal/ingress/decoder_rerank_test.go:10` 与
    `internal/ingress/decoder_rerank_test.go:116`
  - 没有任何测试直接保护：
    - 真实 handler 是否稳定返回 `501/not_implemented/rerank_dispatch_unwired`
    - rerank 在 auth chain 拒绝时是否和其他入口一样走统一协议错误体
    - 未来 dispatch 接通前后，是否有人误把 rerank 请求送进 chat/embed 路径
- 风险：
  - `/v1/rerank` 现在是一个明确的过渡态接口，但测试并没有把这个过渡态契约钉住；后续无论是错误码漂移、auth 旁路还是误接错分支，都可能在用户侧先暴露，而测试只会继续显示“路由存在”

### 62. Medium：Gemini 与大量跨协议 E2E 仍然整体绕过 auth/security 链，协议适配测试和真实入口接线是分离的

- 受影响测试：
  - `internal/e2e/gemini_e2e_test.go`
  - `internal/e2e/cross_protocol_e2e_test.go`
  - `internal/e2e/responses_e2e_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `cmd/gateway/wire_auth.go`
- 问题：
  - 这些协议适配测试共享的 gateway helper 是
    `newCrossProtocolGateway()`，它最终直接
    `ingress.NewServer(testGatewayConfig(), dispatcher, nil)`，见
    `internal/e2e/cross_protocol_e2e_test.go:43`
  - 结果是：
    - Gemini native inbound
    - OpenAI ↔ Anthropic/Gemini cross-protocol
    - 一批 `/v1/responses` 协议转换
    这些“最像真实客户流量”的 E2E，其实都没有挂真实 auth chain
  - 因而它们无法保护与真实入口拼接时的关键行为：
    - `x-api-key` / `x-goog-api-key` / `?key=` 在不同 inbound path 上是否都能被正确取出
    - pre-auth limiter / revoked key / status / model permission 会不会和协议 decoder 填充字段打架
    - auth reject 时是否还能保住各协议自己的错误体
- 风险：
  - 这批测试对“协议转换正确”很有价值，但它们并不等于“真实网关入口正确”；一旦协议 decoder 和 auth/security 链的接缝回归，最复杂、最关键的一组 E2E 反而可能完全不报警

### 63. Medium：入口级 request event / auth reject 观测测试几乎只覆盖 chat/completions，协议专属入口的拒绝观测没有保护

- 受影响测试：
  - `internal/ingress/integration_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `internal/observe/request_event_builder.go`
- 问题：
  - 现有 integration 测试已经开始保护“拒绝时是否发出 request event”这类可观测性契约，但覆盖面几乎只在
    `/v1/chat/completions`：
    - `TestHandler_ChatCompletions_AuthRejects`
    - `TestHandler_AuthReject_EmitsRequestEvent`
    见 `internal/ingress/integration_test.go:155`、`internal/ingress/integration_test.go:196`
  - 其他协议专属入口我没找到等价覆盖：
    - `/v1/responses`
    - `/v1/messages`
    - `/v1beta/models/...:generateContent`
    - `/api/paas/v4/...`
    - `/v1/rerank`
    - `/v1/messages/count_tokens`
  - 这些入口虽然都复用 `handleViaDecoder()` / `authAndDispatch()`，但它们的
    `InboundProtocol`、`CallType`、`ResponseContract` 都不同，见
    `internal/ingress/server.go:201`
- 风险：
  - 一旦协议专属入口在拒绝路径上漏发 request event、打错 `protocol/call_type`、或 decision step 组件名漂移，SRE 侧会直接丢观测，而当前测试因为只盯 chat/completions 很可能不会提示

### 64. Low/Medium：多处“route registered”测试接受 `400 or 500` 的宽松断言，无法有效保护 decoder/handler 契约

- 受影响测试：
  - `internal/ingress/server_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - 各 decoder 实现
- 问题：
  - 当前有几处测试的目标只是证明“路由存在”，但断言非常宽松，例如：
    - `/api/paas/v4/chat/completions`：`internal/ingress/server_test.go:195`
    - `/api/paas/v4/embeddings`：`internal/ingress/server_test.go:211`
    - `/v1/responses`：`internal/ingress/server_test.go:225`
  - 这些 case 都允许结果是 `400 或 500`
  - 但这会把两类完全不同的行为混在一起：
    - decoder 正常接到请求并按协议拒绝非法空体
    - handler/dispatcher 接线出错，直接掉进内部错误
  - 结果就是即使某条协议入口从“协议性 400”退化成“内部 500”，测试也仍会通过
- 风险：
  - 这种测试能挡住 404，却挡不住更隐蔽也更危险的回归：decoder 被绕过、错误契约漂移、或 handler 错接到错误分支；表面上路由还在，实际上用户已经拿到错误的故障模式

### 65. High：`/v1/responses` native mode 严格门禁只停留在 decoder / helper 单测，没有真实入口保护“禁止静默降回 compatible”

- 受影响测试：
  - `internal/ingress/decoder_responses_test.go`
  - `internal/upstream/binding_override_test.go`
  - `internal/e2e/responses_e2e_test.go`
- 生产路径：
  - `internal/ingress/decoder_responses.go:140`
  - `internal/dispatch/executor.go:393`
  - `internal/response/protocol_error.go:92`
- 问题：
  - 目前关于 `X-Gateway-Responses-Mode: native` 的测试只覆盖两层：
    - decoder 是否把请求标成 `ResponsesModeNativePassthrough`
    - `RequireFulfilledOverride()` 这个 helper 在 override 未满足时是否返回 `400`
  - 但我没找到任何 integration / E2E 真的从 `/v1/responses` 发起请求，命中
    `executor` 里的 `RequireFulfilledOverride` 分支，再校验客户端最终看到的是：
    - `400`
    - Responses 协议错误体
    - 没有被静默降回 compatible mode 的 `200`
  - 相反，`internal/e2e/responses_e2e_test.go` 里所有 case 都只走 happy path，且没有一个请求带
    `X-Gateway-Responses-Mode: native`
- 风险：
  - 这是 `/v1/responses` 最关键的一条状态语义保护线：一旦回归，native 客户端可能在自己以为拿到“真实 Responses 上游能力”时，实际上被悄悄降成 chat-compatible 结果；`previous_response_id`、`store`、`reasoning` 等状态字段语义都会失真，而现有测试不会报警

### 66. High：`responses_e2e_test.go` 几乎全是成功路径，`/v1/responses` 的错误码适配与流式失败契约基本没有端到端保护

- 受影响测试：
  - `internal/e2e/responses_e2e_test.go`
- 生产路径：
  - `internal/response/responder.go:223`
  - `internal/response/protocol_error.go:92`
  - `internal/response/sse_transform.go:74`
  - `internal/upstream/protocol/chat/openai_responses.go:256`
- 问题：
  - 这份文件覆盖面看起来很大，但几乎全部断言都是 `200 OK` / 正常 SSE：
    - 例如 `internal/e2e/responses_e2e_test.go:56`
    - `internal/e2e/responses_e2e_test.go:125`
    - `internal/e2e/responses_e2e_test.go:261`
    - `internal/e2e/responses_e2e_test.go:649`
  - 我没有看到它直接保护下面这些高风险失败语义：
    - 上游 `401/403/429/500` 返回后，gateway 是否仍输出稳定的 Responses 错误 envelope
    - 上游 SSE 出现 `response.failed` 时，gateway 是否给客户端正确终止语义
    - SSE parse / formatter 失败时，`SSETransformWriter` 的 fallback/passthrough 是否会把错误格式暴露给 `/v1/responses` 客户端
    - 限流 / 鉴权 / provider error 在 `/v1/responses` 下的错误码是否和 chat/completions 一样被统一适配
- 风险：
  - `/v1/responses` 正在承载最复杂的一批协议转换；如果错误码映射、SSE 终止事件或 upstream_error 写回回归，现有 E2E 很可能继续全绿，但真实客户会先撞到错误体漂移

### 67. Medium：熔断 / fallback / quota degrade 的 E2E 基本只测 `/v1/chat/completions`，没有保护协议专属入口在降级后的契约稳定性

- 受影响测试：
  - `internal/e2e/fallback_e2e_test.go`
  - `internal/e2e/rate_limit_e2e_test.go`
- 生产路径：
  - `internal/routing/planner.go:268`
  - `internal/ingress/server.go:465`
  - `internal/response/responder.go:331`
- 问题：
  - 现有 fallback / degrade / provider-budget 测试的入口几乎全部都是
    `/v1/chat/completions`，例如：
    - `internal/e2e/fallback_e2e_test.go:173`
    - `internal/e2e/fallback_e2e_test.go:223`
    - `internal/e2e/fallback_e2e_test.go:456`
    - `internal/e2e/rate_limit_e2e_test.go:449`
  - 我没有找到等价 case 去保护：
    - `/v1/responses` 在 fallback 到别的 provider 后，是否仍保持 Responses 形状
    - `/v1/messages` 在降级 / fallback 后，是否仍保持 Anthropic 错误体与内容块结构
    - `/v1beta/models/...` 在 provider 切换 / budget fallback 后，是否仍保持 Gemini `google.rpc.Status` / candidates 结构
  - 也就是说，当前“熔断降级链路可用”的信心，基本只建立在 OpenAI chat contract 上
- 风险：
  - 一旦 fallback 把请求切到另一个 provider，最容易出问题的正是“结果还能不能按原入站协议写回”；这正好是协议适配 + 降级策略的交叉缝，而当前测试几乎没有覆盖

### 68. Medium：Responses session affinity 只测命中/未命中成功路径，没有保护 `session_affinity_unavailable` 的真实对外契约

- 受影响测试：
  - `internal/e2e/responses_stateful_e2e_test.go`
  - `internal/routing/routing_test.go:237`
- 生产路径：
  - `internal/routing/planner.go:276`
  - `internal/dispatch/dispatch.go:285`
- 问题：
  - unit test 已经明确说明：如果 `previous_response_id` 绑定到的 key 不再可用，planner 会返回
    `ReasonSessionAffinityLost`，见 `internal/routing/routing_test.go:237`
  - dispatch 又把它翻成对外的 `503/gateway_error/session_affinity_unavailable`，见
    `internal/dispatch/dispatch.go:285`
  - 但 E2E 侧的 `internal/e2e/responses_stateful_e2e_test.go` 只覆盖了：
    - 命中原 key
    - affinity 覆盖优先级
    - miss 时正常放行
    - `store=false` 不写回
  - 没有任何真实入口测试去断言：当已存的 affinity 记录指向“已删除 / 已冷却 / 不再匹配”的 key 时，`/v1/responses` 最终返回给客户端的到底是不是预期的 `503` 和对应错误体
- 风险：
  - 这是 Responses stateful 能力里最容易在生产出现的故障态之一；如果 planner/dispatch 接缝、错误码、或协议 envelope 漂移，现有测试集不会告诉你“状态会话已不可继续”这件事是否还被正确表达给客户

### 69. Medium：`responses_affinity_enabled` 这个运行时开关几乎只有 schema / setter 级覆盖，没有行为测试证明“关掉后真的不生效”

- 受影响测试：
  - `internal/configsync/publisher_schema_test.go:278`
  - `cmd/gateway/platform_applier_test.go`
  - `internal/e2e/responses_stateful_e2e_test.go`
- 生产路径：
  - `internal/configsync/types.go:307`
  - `cmd/gateway/platform_applier.go:112`
  - `internal/routing/planner.go:142`
- 问题：
  - 代码里已经把 Responses affinity 做成了平台运行时开关：
    - `PlatformConfig.ResponsesAffinityEnabled`
    - `planner.SetSessionAffinityEnabled(...)`
  - 但测试覆盖停留在很浅的层级：
    - schema 只验证字段可解析，见 `internal/configsync/publisher_schema_test.go:278`
    - `platform_applier_test.go` 里虽然 fake planner 有 `sessionAffinityEnabled` 字段和 setter，见 `cmd/gateway/platform_applier_test.go:16`、`cmd/gateway/platform_applier_test.go:31`，但我没看到任何断言真的检查 `Apply()` 后这个值是否被正确传递
    - `internal/e2e/responses_stateful_e2e_test.go` 只测“开关默认生效”下的命中/未命中行为，没有一个 case 真的把开关关掉后再验证 `previous_response_id` 是否被忽略
  - 我也没找到任何测试直接调用 `SetSessionAffinityEnabled(false)` 去验证 planner 行为
- 风险：
  - 这个开关如果出现“热更新没传到 planner / 布尔语义反了 / nil 默认值处理错了”，线上会表现成非常隐蔽的状态路由异常，但现有测试很可能仍然全绿

### 70. High：planner/dispatch 生成的 `503 gateway_error` 只在 dispatcher 单测里看状态码，没有协议专属错误体保护

- 受影响测试：
  - `internal/dispatch/dispatch_test.go`
  - `internal/ingress/contracts_test.go`
- 生产路径：
  - `internal/dispatch/dispatch.go:263`
  - `internal/dispatch/dispatch.go:285`
  - `internal/response/protocol_error.go:92`
- 问题：
  - 现有 dispatcher 单测已经覆盖了部分 planner/runtime 故障：
    - `TestDispatch_NoAvailableProvider`，见 `internal/dispatch/dispatch_test.go:158`
    - `TestDispatch_SessionAffinityUnavailable`，见 `internal/dispatch/dispatch_test.go:180`
  - 但这些测试都是直接：
    - `httptest.NewRequest("POST", "/", nil)`
    - 手工 new 一个 `RequestContext`
    - 断言 `503` 或 body 里包含一段字符串
  - 也就是说，它们没有经过真实入口 path 去保护：
    - `/v1/messages` 是否还是 Anthropic error envelope
    - `/v1/responses` 是否还是 Responses/OpenAI 风格 error envelope
    - `/v1beta/models/...` 是否还是 Gemini `google.rpc.Status`
  - 与此同时，`internal/ingress/contracts_test.go` 当前只覆盖了 decode/auth/body-too-large 这类入口错误，并没有覆盖 `no_available_provider`、`provider_circuit_open`、`session_affinity_unavailable` 这类 dispatch 期故障
- 风险：
  - 一旦 planner/dispatch 侧的 503 错误通过协议 adapter 写回时发生 envelope 漂移，OpenAI chat 之外的客户端可能先出问题，而现有测试只会告诉你“确实返回了 503”，不会告诉你“返回体还是不是这个协议该有的样子”

### 71. High：限流/准入拒绝的错误码适配几乎只验证 OpenAI chat contract，非 OpenAI 入口的 `429` 契约基本没测试

- 受影响测试：
  - `internal/e2e/rate_limit_e2e_test.go`
  - `internal/ingress/integration_test.go`
- 生产路径：
  - `internal/ingress/server.go:401`
  - `internal/response/protocol_error.go:92`
- 问题：
  - `rate_limit_e2e_test.go` 里的错误码解析 helper 明确只按 OpenAI 风格读 `error.code`，见
    `internal/e2e/rate_limit_e2e_test.go:282`
  - 对应测试请求入口也全部是 `/v1/chat/completions`，例如：
    - `internal/e2e/rate_limit_e2e_test.go:333`
    - `internal/e2e/rate_limit_e2e_test.go:352`
    - `internal/e2e/rate_limit_e2e_test.go:397`
    - `internal/e2e/rate_limit_e2e_test.go:449`
  - 我没找到等价覆盖去保护：
    - `/v1/messages` 的 `429` 是否仍是 Anthropic 错误体
    - `/v1/responses` 的 `429` 是否仍带稳定的 Responses/OpenAI 风格 code
    - `/v1beta/models/...` 的 `429` 是否仍走 Gemini `google.rpc.Status + details.metadata.gateway_code`
  - `integration_test` 目前也主要盯 auth reject / request event，并没有把限流类拒绝在多协议入口上的错误体钉住
- 风险：
  - 限流/配额拒绝是高频真实故障；如果某个非 OpenAI 入口把 `429` 写成了错误的 envelope、丢了 gateway_code、或 type/code 映射漂移，当前测试很可能完全感知不到

### 72. Medium：`ResponsesFormatter` 的 stateful 流式协议改写几乎没有单元测试，复杂行为主要靠 happy-path E2E“间接覆盖”

- 受影响测试：
  - `internal/response/formatter_test.go`
  - `internal/e2e/responses_e2e_test.go`
- 生产路径：
  - `internal/response/formatter_responses.go:160`
  - `internal/response/formatter_responses.go:236`
  - `internal/response/formatter_responses.go:299`
  - `internal/response/formatter_responses.go:335`
- 问题：
  - `ResponsesFormatter` 现在已经承载了一大段复杂的 stateful 流式逻辑：
    - `response.output_item.added`
    - `response.function_call_arguments.delta`
    - `response.function_call_arguments.done`
    - `response.completed`
    - 多 tool call 的稳定排序与累积
  - 但 `internal/response/formatter_test.go` 里我只找到
    `TestResponsesFormatter_FormatResponse` 这一个非流式单测，见
    `internal/response/formatter_test.go:141`
  - 我没找到任何直接单测去钉住：
    - tool call 首次出现时何时发 `output_item.added`
    - partial JSON args 如何跨 chunk 累积
    - 多 tool call 是否按 index 稳定排序
    - `function_call_arguments.done` 是否幂等、不重复发
    - `response.completed` 在“纯 tool call / 纯文本 / 混合输出”下的 output[] 形状
  - 当前对这些行为的保护，几乎都落在 `internal/e2e/responses_e2e_test.go` 的成功路径上，出了问题排障粒度会很粗
- 风险：
  - 这是协议适配里最容易因为一次小改动而悄悄漂移的部分；没有细粒度单测时，很多排序、幂等、边界状态错误要么只能靠大型 E2E 才暴露，要么根本不暴露

### 73. Medium：流式异常中断/无终止帧的协议契约只对 OpenAI/Anthropic client 做了保护，`/v1/responses` 没有等价回归测试

- 受影响测试：
  - `internal/e2e/streaming_e2e_test.go`
  - `internal/e2e/gemini_streaming_done_e2e_test.go`
  - `internal/e2e/responses_e2e_test.go`
- 生产路径：
  - `internal/upstream/sse_transport.go:250`
  - `internal/response/formatter_responses.go:164`
  - `internal/response/formatter_responses.go:196`
- 问题：
  - 现在针对“上游流式没有标准终止帧 / 中途断流”的回归保护主要有两类：
    - OpenAI client 要看到 `data: [DONE]`，见 `internal/e2e/gemini_streaming_done_e2e_test.go:25`
    - Anthropic client 要看到 `message_stop`，见 `internal/e2e/gemini_streaming_done_e2e_test.go:90`
    - 中途断流只验证 `/v1/chat/completions` 还能吐出 partial chunk，见 `internal/e2e/streaming_e2e_test.go:302`
  - 但我没找到 `/v1/responses` 的等价保护：
    - Gemini / Anthropic / OpenAI 上游在无显式终止帧、靠 EOF 结束时，Responses client 是否仍稳定拿到 `response.completed`
    - 中途断流时 `/v1/responses` 是否应该明确“不发 completed，只保留 partial delta”，当前也没有测试把这个契约钉住
  - 这点尤其敏感，因为 `ResponsesFormatter` 自己对 `event.Done` 直接忽略，真正的 `response.completed` 依赖 usage/completed 路径触发，见
    `internal/response/formatter_responses.go:164` 与
    `internal/response/formatter_responses.go:196`
- 风险：
  - `/v1/responses` 客户端往往依赖 `response.completed` 作为完整结束信号；一旦 EOF/断流路径上少发、误发、或重复发 completed，SDK 侧可能出现挂起、误判成功、或丢最后一段 tool/output 的问题，而当前测试没有直接保护这一层契约

### 74. Medium：`/v1/responses` 的 synthetic-usage 收尾只对 OpenAI upstream 有保护，Anthropic/Gemini 缺少“无 usage 也能完成收尾”的回归测试

- 受影响测试：
  - `internal/e2e/responses_e2e_test.go`
  - `internal/e2e/cross_protocol_e2e_test.go`
- 生产路径：
  - `internal/response/formatter_responses.go:196`
  - `internal/upstream/sse_transport.go:250`
  - `internal/response/sse_disclosure_writer_inject_test.go:17`
- 问题：
  - `ResponsesFormatter` 发 `response.completed` 的关键触发条件是“拿到 usage 事件”，见
    `internal/response/formatter_responses.go:196`
  - 现有 `/v1/responses` E2E 确实有一个很关键的 synthetic usage 回归测试，但只覆盖 OpenAI upstream：
    `TestE2E_ResponsesStream_InjectsSyntheticUsageWhenUpstreamOmitsIt`，见
    `internal/e2e/responses_e2e_test.go:148`
  - 对于 Anthropic / Gemini upstream，我看到的 Responses streaming case 都是“末帧自带 usage / usageMetadata”：
    - Gemini：`internal/e2e/responses_e2e_test.go:293`
    - Anthropic：`internal/e2e/responses_e2e_test.go:950`
  - 我没找到等价用例去保护：
    - Gemini 只靠 EOF 结束、没有 `usageMetadata` 时，Responses client 是否仍能拿到 `response.completed`
    - Anthropic 只有 `message_stop`、没有 `message_delta.usage` 时，Responses client 是否仍能正常收尾
- 风险：
  - 这条链路一旦回归，最直接的表象就是 Responses stream 已经把文本 delta 发出去了，但迟迟不发 `response.completed`；客户端会把它当作“未完整完成”，而当前测试只对 OpenAI upstream 有足够保护

### 75. Medium：协议专属入口缺少“成功解码后真的带着正确上下文进入 dispatcher”的集成测试，当前多依赖 decoder 单测或 route-registered 测试

- 受影响测试：
  - `internal/ingress/integration_test.go`
  - `internal/ingress/server_test.go`
- 生产路径：
  - `internal/ingress/server.go:201`
  - `internal/ingress/server.go:465`
  - `internal/ingress/decoder_registry.go`
- 问题：
  - 现有 ingress integration 成功路径几乎只覆盖 `/v1/chat/completions`：
    - `TestHandler_ChatCompletions_WithDispatcher`，见 `internal/ingress/integration_test.go:72`
  - 对协议专属入口，我没看到等价的“成功解码后进入 dispatcher”集成测试去保护：
    - `/v1/messages`
    - `/v1/responses`
    - `/v1beta/models/...`
  - 目前这几类入口更多是靠：
    - decoder 单测
    - `route registered` 测试
    - 个别 decode reject / missing-model reject 测试
  - 例如：
    - `/v1/responses` 只有 `400 or 500` 风格入口测试，见 `internal/ingress/server_test.go:227`
    - Gemini integration 只验证 missing model 的 request event，见 `internal/ingress/integration_test.go:173`
  - 因而没有测试直接钉住：这些入口进入 dispatcher 前，`InboundProtocol`、`ResponseContract`、`CallType`、`Hints` 是否都按预期装配完成
- 风险：
  - 一旦某个 decoder registry/wiring 回归，最可能出现的是“路由还在、decoder 也能单测通过，但真正交给 dispatcher 的上下文错了”；这类问题会影响后续 auth、路由、观测和 response contract，而当前测试体系不容易第一时间指出接缝断在入口到 dispatcher 之间

### 76. Medium：dispatch 阶段失败的 request event 观测覆盖很窄，没有保护 `gateway_error` 类故障是否被稳定打点

- 受影响测试：
  - `internal/dispatch/dispatch_test.go`
- 生产路径：
  - `internal/dispatch/dispatch.go:540`
  - `internal/dispatch/dispatch.go:399`
- 问题：
  - dispatch 层已经把 RequestEvent/UsageEvent/ErrorEvent 的终态发射集中到
    `postProcess()`，见 `internal/dispatch/dispatch.go:540`
  - 但现有 request event 测试覆盖范围比较窄，我只看到：
    - 成功路径：`TestDispatch_EmitsRequestEvent`，见 `internal/dispatch/dispatch_test.go:295`
    - `model_not_found`：`TestDispatch_ModelNotFound_EmitsFailureRequestEvent`，见 `internal/dispatch/dispatch_test.go:329`
    - usage/settlement 正常写入：`internal/dispatch/dispatch_test.go:364`
  - 我没找到等价测试去保护这些更关键也更常见的 dispatch 失败：
    - `no_available_provider`
    - `session_affinity_unavailable`
    - `provider_circuit_open`
    - `keys_rate_limited`
    - 以及 upstream 4xx/5xx 最终回写时，request event 的 `Error/Decision.Attempts/Usage.Status` 是否仍完整
  - 例如虽然有 `TestDispatch_NoAvailableProvider` 和
    `TestDispatch_SessionAffinityUnavailable`，但它们只看 HTTP 结果，不看 emitter
- 风险：
  - 一旦 dispatch 失败路径漏发 request event、错误码写错、或 attempt/decision 结构漂移，SRE 侧会先丢掉关键故障观测，而当前测试大概率只会告诉你“HTTP 还返回了 503”

### 77. High：协议级错误契约测试对“invalid json / auth reject”几乎只覆盖 chat 路径，`/v1/messages`、`/v1/responses`、Gemini 的同类拒绝没有被钉住

- 受影响测试：
  - `internal/ingress/contracts_test.go`
  - `internal/response/protocol_error_test.go`
- 生产路径：
  - `internal/ingress/server.go:553`
  - `internal/ingress/server.go:575`
  - `internal/response/protocol_error.go:92`
- 问题：
  - `contracts_test` 里统一错误契约当前只测了两个 case：
    - `/v1/chat/completions` invalid JSON
    - `/v1/chat/completions` auth reject
    见 `internal/ingress/contracts_test.go:29` 与
    `internal/ingress/contracts_test.go:37`
  - 跨协议目前只有 `413 payload_too_large` 被系统性覆盖到：
    - `/v1/responses`
    - `/v1/messages`
    - `/v1beta/models/...`
    见 `internal/ingress/contracts_test.go:86`
  - 也就是说，我没看到测试直接保护：
    - `/v1/messages` invalid JSON 时是否还是 Anthropic error envelope
    - `/v1/responses` invalid JSON / auth reject 时是否还是 Responses/OpenAI 风格错误体
    - `/v1beta/models/...` invalid JSON / auth reject 时是否还是 Gemini `google.rpc.Status`
  - `internal/response/protocol_error_test.go` 虽然有 Anthropic / Gemini unit test，见
    `internal/response/protocol_error_test.go:14`、`internal/response/protocol_error_test.go:44`，但那是写 error writer 的单测，不是走真实 ingress 拒绝链路
- 风险：
  - decode reject / auth reject 是每个协议入口最基础、最高频的失败语义；如果哪条入口把 envelope、type/code、request_id、Gemini details metadata 写错，现有测试很可能只在 chat 路径报警，其他协议会静默漂移

### 78. Medium：Anthropic native inbound E2E 基本也只覆盖成功路径，而且同样绕过 auth/security 链

- 受影响测试：
  - `internal/e2e/anthropic_e2e_test.go`
  - `internal/e2e/streaming_e2e_test.go`
- 生产路径：
  - `internal/ingress/server.go`
  - `cmd/gateway/wire_auth.go`
- 问题：
  - Anthropic native inbound 的 E2E 目前主要只有三类成功路径：
    - 普通 `/v1/messages`，见 `internal/e2e/anthropic_e2e_test.go:13`
    - tool_use，见 `internal/e2e/anthropic_e2e_test.go:72`
    - streaming，见 `internal/e2e/anthropic_e2e_test.go:118`
  - 它们使用的 gateway helper 是 `newAnthropicGateway()`，而这个 helper 最终也是
    `ingress.NewServer(testGatewayConfig(), dispatcher, nil)`，见
    `internal/e2e/streaming_e2e_test.go:62` 与
    `internal/e2e/streaming_e2e_test.go:77`
  - 结果是：
    - `/v1/messages` 上最真实的一组 native inbound E2E 同样没有挂 auth chain
    - 我也没看到与之配套的失败契约覆盖：auth reject、rate limit、upstream 4xx/5xx、provider circuit、no provider 等都没有
- 风险：
  - 这意味着 Anthropic native 路径虽然“成功转发”有信心，但协议适配和真实 auth/security/失败契约仍然是分离验证；一旦 `/v1/messages` 在拒绝路径或安全接缝上回归，测试可能完全不提示

### 79. Medium：OpenAI Responses 原生 SSE 生命周期事件只在 adapter 单测被解析，缺少 transform/formatter 级测试证明 `response.failed / in_progress / completed` 的最终客户端语义

- 受影响测试：
  - `internal/upstream/protocol/chat/openai_responses_test.go`
  - `internal/e2e/responses_e2e_test.go`
  - `internal/response/formatter_test.go`
- 生产路径：
  - `internal/upstream/protocol/chat/openai_responses.go:256`
  - `internal/response/formatter_responses.go:164`
  - `internal/response/formatter_responses.go:196`
- 问题：
  - OpenAI Responses 原生 adapter 已经单测了几类关键 lifecycle 事件：
    - `response.completed`，见 `internal/upstream/protocol/chat/openai_responses_test.go:174`
    - `response.failed`，见 `internal/upstream/protocol/chat/openai_responses_test.go:212`
    - `response.created / response.in_progress`，见 `internal/upstream/protocol/chat/openai_responses_test.go:195`
  - 但这些测试只证明“adapter 能把 wire event 解析成 StandardStreamEvent”
  - 我没找到更上一层的测试去保护：
    - 这些 event 经过 `SSETransformWriter` + `ResponsesFormatter` 后，客户端最终会看到什么
    - 尤其 `ResponsesFormatter` 对 `event.Done` 是直接忽略的，见 `internal/response/formatter_responses.go:164`
    - 真正的 `response.completed` 又依赖 usage/completed 路径单独生成，见 `internal/response/formatter_responses.go:196`
  - 换句话说，现在“native Responses 上游 lifecycle event 被正确消费”的信心主要停在 adapter 层，没有闭环到 formatter/output 层
- 风险：
  - 一旦 native Responses lifecycle 事件在 transform/formatter 接缝上被漏掉、重复、或错误映射，最先坏掉的会是 SDK 对流状态机的判断；而现有测试可能只会告诉你“adapter 解析没坏”，不会告诉你“客户端看到的流式语义已经坏了”

### 80. Medium：观测事件 builder 测试里的协议字段几乎只用 OpenAI chat 样本，`/v1/messages`、`/v1/responses`、Gemini 的 protocol/call_type/contract 组合没有被钉住

- 受影响测试：
  - `internal/observe/event_builders_test.go`
  - `internal/observe/request_event_builder_test.go`
  - `internal/observe/process_event_builder_test.go`
- 生产路径：
  - `internal/observe/request_event_builder.go`
  - `internal/observe/process_event_builder.go`
- 问题：
  - 当前观测 builder 测试里涉及协议字段的样本基本都是 OpenAI chat：
    - `rc.APIPath = "/v1/chat/completions"`，见 `internal/observe/event_builders_test.go:204`
    - `rc.InboundProtocol = "openai"`，见 `internal/observe/event_builders_test.go:208`
    - `rc.ResponseContract = model.ResponseContractChatCompletions`，见 `internal/observe/process_event_builder_test.go:40`
  - 我没看到等价测试去保护下面这些高价值组合在事件里是否被正确投影：
    - `/v1/messages` + `InboundProtocol=anthropic` + `ResponseContract=anthropic`
    - `/v1/responses` + `InboundProtocol=responses` + `ResponseContract=responses`
    - `/v1beta/models/...` + `InboundProtocol=gemini` + `CallType=chat`/对应 contract
  - 同样，failure case 里我也只看到较通用的 `quota_exceeded` / `upstream_http_error`，见
    `internal/observe/request_event_builder_test.go:179` 与
    `internal/observe/terminal_emit_test.go:66`，没有把 `gateway_error` 家族故障映射单独钉住
- 风险：
  - 一旦协议入口在事件字段投影上发生漂移，SRE/审计侧最先看到的是 protocol、path、contract、error code 不一致；但当前 builder 层测试因为样本过于单一，未必能及时发现

### 81. Medium：Responder 层的协议恢复/跨协议失败保护主要只覆盖 Anthropic，Gemini 与 `/v1/responses` 的等价安全网几乎没有

- 受影响测试：
  - `internal/response/responder_test.go`
- 生产路径：
  - `internal/response/responder.go:223`
  - `internal/response/responder.go:331`
  - `internal/response/protocol_error.go:92`
- 问题：
  - responder 侧确实已经有一些关键保护测试：
    - upstream error 恢复到 Anthropic envelope，见 `internal/response/responder_test.go:261`
    - cross-protocol formatter failure 不把 OpenAI raw body 误发给 Anthropic client，见 `internal/response/responder_test.go:409`
  - 但我没找到 Gemini 与 `/v1/responses` 的等价 case 去保护：
    - cross-protocol format failure 时，Gemini client 是否稳定拿到 `google.rpc.Status`
    - `/v1/responses` client 在 format failure / upstream_error / empty_error_body 场景下是否仍拿到正确 Responses/OpenAI 风格错误体
    - 同样的 safety guard 是否也阻止 raw upstream body 误泄漏到 Gemini / Responses client
  - 目前 responder 测试在“协议恢复”和“跨协议失败安全兜底”上，明显更偏向 OpenAI/Anthropic 这一组组合
- 风险：
  - 一旦 Gemini 或 `/v1/responses` 的 response-contract 恢复逻辑漂移，最坏情况是把错误协议的 raw upstream payload 直接暴露给客户端；而现有 responder 测试未必能在这些协议组合上第一时间报警

### 82. High：错误码归一化对真实 bundle alias 的覆盖几乎为空，`openai_responses` / `zhipu` / `glm` / `azure` 等实际入口没有测试保护

- 受影响测试：
  - `internal/response/error_normalize_test.go`
- 生产路径：
  - `internal/response/error_normalize.go:80`
  - `internal/response/error_normalize.go:117`
- 问题：
  - 生产代码在 `init()` 里把一组真实 bundle alias 都注册到了 OpenAI 风格 decoder：
    - `openai_responses`
    - `azure`
    - `doubao`
    - `zhipu`
    - `glm`
    - `cohere_v2`
    见 `internal/response/error_normalize.go:80`
  - 但测试里我只看到 canonical bundle 的覆盖：
    - `Normalize("openai", ...)`
    - `Normalize("anthropic", ...)`
    - `Normalize("gemini", ...)`
    - `Normalize("future_bundle", ...)`
  - 我没找到任何 case 直接保护这些 alias 的注册和行为，例如：
    - `Normalize("openai_responses", ...)`
    - `Normalize("zhipu", ...)`
    - `Normalize("glm", ...)`
    - `Normalize("azure", ...)`
  - 这意味着 alias 注册一旦丢了、拼错了、或未来有人把某个 alias 挪到别的 decoder，测试不会报警
- 风险：
  - 用户真正打到网关的往往不是 `openai` 这个理想 bundle，而是这些 alias/provider-specific bundle；错误码适配一旦在 alias 层失联，fallback、熔断、重试与错误 envelope 都可能整体跑偏，而现有测试没有直接守住这层接线

### 83. Medium：Anthropic/Gemini 的错误归一化覆盖深度明显弱于 OpenAI，关键失败语义的 provider-scope / malformed-body / auth-disabled 细节没有被钉住

- 受影响测试：
  - `internal/response/error_normalize_test.go`
- 生产路径：
  - `internal/response/error_normalize.go:147`
  - `internal/response/error_normalize.go:173`
  - `internal/response/error_normalize.go:184`
- 问题：
  - OpenAI normalizer 已经覆盖了比较细的错误分类：
    - invalid key
    - account deactivated
    - 429 key/account/provider 语义
    - context/content policy
    - 5xx transient
  - 但 Anthropic/Gemini 这两组测试明显更薄，只覆盖了少数点：
    - Anthropic：200 / 401 / 429 / context length
    - Gemini：200 / 429 / 400
  - 我没看到测试直接保护这些同样重要的情形：
    - Anthropic/Gemini 的 403 / auth-disabled 类错误是否会被稳定归到 provider scope
    - malformed body / 非 JSON body 时是否仍能落到预期分类
    - 5xx / transient 在这两组 bundle 上是否保持与 OpenAI 一样的 retryable 语义
    - provider-specific wording 变化时，`ProviderCode/ProviderType/Scope` 是否仍可用
- 风险：
  - 这会让“模型错误码适配”的信心很不均衡：OpenAI 路线较强，但 Anthropic/Gemini 在真实故障上的分类语义并没有被充分钉住；一旦分类漂移，最直接受影响的是 fallback、熔断和 key/account 级别的错误处置决策

### 84. High：`gateway_error` 这个错误类型在生产代码里仍有明显存量，planner/本地内部异常还在直接对外发它

- 受影响代码：
  - `internal/dispatch/dispatch.go`
  - `internal/model/errors.go`
- 关键位置：
  - `internal/dispatch/dispatch.go:260`
  - `internal/dispatch/dispatch.go:269`
  - `internal/dispatch/dispatch.go:279`
  - `internal/dispatch/dispatch.go:288`
  - `internal/dispatch/dispatch.go:308`
  - `internal/model/errors.go:296`
  - `internal/model/errors.go:302`
- 问题：
  - 我顺着你这条反馈回头看，发现 `gateway_error` 不只是“测试没覆盖”，而是生产代码里现在还在真实使用：
    - planner 的 `keys_rate_limited`
    - `provider_circuit_open`
    - `session_affinity_unavailable`
    - `no_available_provider`
    - `ErrInternal`
    - `ErrLocalRateLimited`
  - 这些路径现在仍然会构造 `Type: "gateway_error"` 的 `APIError`
  - 也就是说，如果目标状态是“理论上应该去掉 `gateway_error`”，那当前实现本身就还没有完成迁移
- 风险：
  - 这会让客户端、上游观测、错误统计和后续协议适配继续看到一个本不该存在的错误类型；即使其他错误码适配做对了，这个遗留 taxonomy 也会持续污染真实流量

### 85. High：即使不看对外响应，`gateway_error` 仍会被写进 RequestEvent/ErrorEvent 链路，观测面也还没完成迁移

- 受影响代码：
  - `internal/dispatch/dispatch.go`
  - `internal/observe/terminal_emit.go`
  - `internal/observe/request_event_builder.go`
  - `internal/observe/event_builders.go`
- 关键位置：
  - `internal/dispatch/dispatch.go:399`
  - `internal/observe/terminal_emit.go:40`
  - `internal/observe/request_event_builder.go:139`
  - `internal/observe/event_builders.go:190`
- 问题：
  - dispatch 在 planner reject 时会直接
    `rc.MarkFailure("routing", "gateway_error", ...)`，见
    `internal/dispatch/dispatch.go:399`
  - 后面 `EmitTerminalFacts()` 会把这个 `FailureType` 原样灌进：
    - `RequestEvent.Error.Type`，见 `internal/observe/request_event_builder.go:139`
    - `ErrorEvent.ErrorType`，见 `internal/observe/event_builders.go:190`
  - 也就是说，就算以后某些 HTTP error envelope 改掉了，只要这里还在写
    `gateway_error`，观测/审计链路里这个类型就依旧存在
  - 目前我也没看到任何测试是按“`gateway_error` 应该消失”这个目标在保护迁移完成态
- 风险：
  - 这会造成一个很隐蔽的双轨问题：对外响应可能逐步迁移了，但事件流里仍然保留旧 taxonomy；后续告警、报表、SLO 分桶、错误归因都会继续受旧字段污染

### 86. High：planner reject 相关测试几乎只看 HTTP 状态/文案，没有守住 `gateway_error` 迁移后的错误 envelope 与事件链路

- 受影响测试：
  - `internal/dispatch/dispatch_test.go`
- 生产路径：
  - `internal/dispatch/dispatch.go:260`
  - `internal/dispatch/dispatch.go:269`
  - `internal/dispatch/dispatch.go:279`
  - `internal/dispatch/dispatch.go:288`
  - `internal/dispatch/dispatch.go:308`
  - `internal/dispatch/dispatch.go:399`
- 关键位置：
  - `internal/dispatch/dispatch_test.go:157`
  - `internal/dispatch/dispatch_test.go:181`
  - `internal/dispatch/dispatch_test.go:294`
  - `internal/dispatch/dispatch_test.go:333`
- 问题：
  - `TestDispatch_NoAvailableProvider` 现在只断言 `503`，完全不检查响应体里的 `error.type / error.code`
  - `TestDispatch_SessionAffinityUnavailable` 也只是检查 `503` 加一段 message substring，没有钉住结构化错误类型
  - 同一个文件里虽然开始验证 `RequestEvent`，但覆盖点仍然集中在成功路径和 `model_not_found`；我没有看到任何测试把 `no_available_provider`、`provider_circuit_open`、`session_affinity_unavailable` 这几类 planner reject 走到 `RequestEvent/ErrorEvent`
  - 这意味着即使生产代码继续对外/对内写 `gateway_error`，或者未来迁移时把 code/type 改坏了，当前测试也不会报警
- 风险：
  - 这是你最担心的“错误码适配 + 熔断降级”结合处：路由拒绝、熔断打开、会话亲和失效这些真实降级场景没有被测试守住最终契约，旧 taxonomy 和错误 envelope 都可能静默漂移

### 87. Medium：观测 builder/terminal emit 的测试样本大量使用“手写错误类型”，没有真实保护旧 taxonomy 迁移完成态

- 受影响测试：
  - `internal/observe/terminal_emit_test.go`
  - `internal/observe/event_builders_test.go`
  - `internal/observe/request_event_builder_test.go`
  - `internal/observe/process_event_builder_test.go`
- 生产路径：
  - `internal/observe/terminal_emit.go:79`
  - `internal/observe/request_event_builder.go:139`
  - `internal/observe/event_builders.go:190`
- 关键位置：
  - `internal/observe/terminal_emit_test.go:59`
  - `internal/observe/event_builders_test.go:420`
  - `internal/observe/request_event_builder_test.go:177`
  - `internal/observe/process_event_builder_test.go:203`
- 问题：
  - 这些测试大多直接手工往 `RequestContext` 里塞：
    - `FailureType = "upstream_error"`
    - `FailureType = "quota_exceeded"`
    - `errType = "rate_limited"`
  - 但这些值并不是当前生产代码里 planner/internal failure 的真实来源样本，尤其不能代表你刚指出的 `gateway_error` 遗留问题
  - 因为测试输入本身就是“理想化字符串”，所以它只能证明 builder 会复制字段，证明不了：
    - 真正 dispatch/reject 产出的 failure type 是不是还带着旧 taxonomy
    - `RequestEvent.Error.Type` / `ErrorEvent.ErrorType` / `ProcessEvent.attributes.error_type` 是否完成迁移
  - 也就是说，现在的 observability 测试更像“字段搬运测试”，不是“真实错误分类回归测试”
- 风险：
  - 这会让事件链路最容易出现一种假安全感：schema 没坏、字段也有值，但值域可能仍旧是错的；等到报表、告警、SLO 分桶异常时，测试套件并不会提前发现

### 88. Medium：错误目录测试没有钉住 canonical `Type`，`gateway_error` 残留在 catalog 层几乎不会被测试看见

- 受影响测试：
  - `internal/model/errors_test.go`
- 生产路径：
  - `internal/model/errors.go:296`
  - `internal/model/errors.go:302`
- 关键位置：
  - `internal/model/errors_test.go:110`
  - `internal/model/errors_test.go:123`
  - `internal/model/errors_test.go:148`
- 问题：
  - `TestAllDesignErrorCodes` 把 `ErrInternal` 当成标准错误目录的一部分来校验，但只检查：
    - `Code` 是否匹配
    - `Type` 是否非空
    - `HTTPStatus` 是否存在
  - 它并没有断言 `ErrInternal.Type`、`ErrLocalRateLimited.Type` 这些 canonical type 到底应该是什么
  - 所以当前生产代码里 `ErrInternal` / `ErrLocalRateLimited` 继续使用 `gateway_error` 时，测试完全不会失败
  - 更进一步，`ErrLocalRateLimited` 甚至没有被这个目录测试直接覆盖，过载降级这条线基本没有 taxonomy 级回归网
- 风险：
  - 一旦团队目标是“干掉 `gateway_error`”，那最基础的错误目录测试现在并没有扮演守门员角色；catalog 层的旧类型可以长期留存而不触发任何红灯

### 89. High：middleware 级失败路径缺少跨协议错误契约测试，panic/过载/draining 这些非 dispatch 降级场景并没有被守住

- 受影响测试：
  - `internal/ingress/middleware_test.go`
- 生产路径：
  - `internal/ingress/middleware.go:60`
  - `internal/ingress/middleware.go:143`
  - `internal/ingress/middleware.go:282`
  - `internal/response/protocol_error.go:86`
  - `internal/response/protocol_error.go:99`
- 关键位置：
  - `internal/ingress/middleware_test.go:69`
  - `internal/ingress/middleware_test.go:151`
  - `internal/ingress/middleware_test.go:182`
- 问题：
  - `RecoverMiddleware` 测试只在 `/` 上看 `500` 且 body 里包含 `internal_error`，没有验证 `/v1/messages`、`/v1/responses`、Gemini 路径是否返回各自正确的协议错误体
  - `MaxConnectionsMiddleware` 只验证 inflight 计数，根本没有触发 `current > maxConns` 的拒绝路径，所以 `ErrLocalRateLimited` 的真实对外契约完全没测
  - `ReadinessMiddleware` 只看 `503`，没有验证 `Retry-After`、`type/code`，也没验证不同协议入口在 draining 时的 envelope
  - 这些路径都发生在 dispatch 之前，之前很多 E2E/集成测试其实覆盖不到；一旦这里写错协议体，用户会第一时间看到，但当前测试网几乎守不住
- 风险：
  - 这直接打到“熔断降级/错误码适配”的外圈防线：真实流量在 panic、过载、draining 这类非业务失败上，可能对 OpenAI chat 以外的入口返回错误 shape，但现有测试不会及时暴露

### 90. Medium：`BuildProtocolAwareUpstreamErrorWithDisclosure` 的测试仍明显偏 OpenAI，Gemini/Anthropic 的最终错误构造链没有闭环保护

- 受影响测试：
  - `internal/response/protocol_error_test.go`
- 生产路径：
  - `internal/response/protocol_error.go:232`
  - `internal/response/protocol_error.go:309`
  - `internal/response/protocol_error.go:346`
  - `internal/response/protocol_error.go:353`
- 关键位置：
  - `internal/response/protocol_error_test.go:89`
  - `internal/response/protocol_error_test.go:111`
  - `internal/response/protocol_error_test.go:126`
  - `internal/response/protocol_error_test.go:143`
- 问题：
  - 现在这组测试虽然覆盖了：
    - OpenAI 风格 429 匿名化
    - OpenAI 风格 400 debug 透传
    - Anthropic `request_id` 捕获
  - 但我没有看到任何测试直接保护：
    - Gemini error body 解析后，`message/type/code` 在 disclosure 开关下如何进入最终 `APIError`
    - Anthropic / Gemini 的 `401/403` 是否仍然保持“标准化 gateway message，不透传上游 auth 文案”
    - `5xx` 或 malformed body 时，`BuildProtocolAwareUpstreamErrorWithDisclosure` 是否仍然稳定落到预期的标准错误
  - 这条链路已经不只是 normalizer，而是“最终写回客户端之前的错误构造器”；当前覆盖明显不够
- 风险：
  - 即使前面的错误归一化做对了，最后一步 client-facing `APIError` 仍可能在 Gemini/Anthropic 上泄漏上游文案、丢失标准 code/type，或者把 disclosure 规则跑偏；这会直接影响多协议错误体验的一致性

### 91. Medium：协议错误 writer 的映射表与 path 推断几乎没有测试，Anthropic/Gemini/Responses 的状态映射很容易静默漂移

- 受影响测试：
  - `internal/response/protocol_error_test.go`
- 生产路径：
  - `internal/response/protocol_error.go:86`
  - `internal/response/protocol_error.go:99`
  - `internal/response/protocol_error.go:180`
  - `internal/response/protocol_error.go:200`
- 关键位置：
  - `internal/response/protocol_error_test.go:14`
  - `internal/response/protocol_error_test.go:44`
- 问题：
  - `WriteProtocolError` 的单测现在只有两个样本：
    - Anthropic `400 invalid_request_error`
    - Gemini `429 RESOURCE_EXHAUSTED`
  - 但生产代码真正有一整套映射逻辑：
    - `InferResponseContractFromPath()` 要把 `/v1/messages`、`/v1beta/models/*`、`/v1/responses` 分到不同 contract
    - `mapAnthropicErrorType()` 要处理 `401/403/429/503/5xx`
    - `mapGeminiErrorStatus()` 要处理 `401/403/404/409/429/503/5xx`
  - 我没看到任何测试直接钉住这些关键状态，也没看到测试证明 `/v1/responses` 通过 `WriteProtocolErrorForPath()` 一定会走到预期 contract
  - 这意味着只要有人改了 path 判断顺序、Anthropic/Gemini 状态映射、或未来给 `responses` 单独 contract 时发生漂移，当前测试很可能感知不到
- 风险：
  - 这会让多协议错误码适配出现“看似有单测、实际只守住两个样本”的假覆盖；协议 writer 一旦漂移，最先出问题的就是客户端 SDK 兼容性

### 92. High：`Responder.WriteResult` 的错误恢复测试只钉住一个 Anthropic 429 样本，Gemini/Responses 与空 body/5xx/鉴权失败几乎没有回归网

- 受影响测试：
  - `internal/response/responder_test.go`
- 生产路径：
  - `internal/response/responder.go:172`
  - `internal/response/responder.go:199`
  - `internal/response/responder.go:221`
  - `internal/response/responder.go:239`
- 关键位置：
  - `internal/response/responder_test.go:261`
  - `internal/response/responder_test.go:409`
  - `internal/response/responder_test.go:552`
- 问题：
  - `TestResponderWriteResult_UpstreamErrorRestoredToInboundProtocol` 只测了一个 Anthropic inbound + `429` 的例子，而且只确认最外层是 Anthropic envelope，并没有进一步钉住 `error.type / error.code`
  - `TestResponderWriteResult_EmptyErrorBodyStandardizesResponse` 只覆盖默认 OpenAI-style error body；没有同类测试证明：
    - Gemini inbound 遇到空 error body 时仍然会写 `google.rpc.Status`
    - `/v1/responses` 遇到上游空 body / 5xx 时仍保持预期错误体
    - `401/403` 这类需要标准化处理的错误不会在不同协议下泄漏 provider wording
  - cross-protocol transform failure 目前也只保护了 Anthropic inbound，没有看到 Gemini 或 `/v1/responses` 的等价安全网
- 风险：
  - responder 是“最终写回客户端”的最后一站；这里如果某个协议在异常路径写错 envelope、丢掉标准 code/type、或 disclosure 漏管，前面 normalizer/dispatch 再正确也救不回来

### 93. High：Gemini 原生入口 E2E 基本全是 happy path，而且整个测试搭建直接绕过 auth/security，真实失败契约没有被端到端保护

- 受影响测试：
  - `internal/e2e/gemini_e2e_test.go`
  - `internal/e2e/cross_protocol_e2e_test.go`
- 生产路径：
  - `internal/ingress/server.go:476`
  - `internal/ingress/server.go:590`
  - `internal/response/protocol_error.go:150`
  - `internal/response/responder.go:221`
- 关键位置：
  - `internal/e2e/gemini_e2e_test.go:24`
  - `internal/e2e/gemini_e2e_test.go:86`
  - `internal/e2e/gemini_e2e_test.go:143`
  - `internal/e2e/gemini_e2e_test.go:189`
  - `internal/e2e/gemini_e2e_test.go:255`
  - `internal/e2e/gemini_e2e_test.go:314`
  - `internal/e2e/cross_protocol_e2e_test.go:43`
  - `internal/e2e/cross_protocol_e2e_test.go:56`
- 问题：
  - 这组 Gemini E2E 基本全部是成功路径：
    - generate
    - function call
    - streaming tools
    - json mode
    - vision
    - streaming
  - 我没有看到任何 Gemini 原生入口的 E2E 去钉住：
    - invalid json
    - auth reject
    - upstream 401/403/429/5xx
    - 空 error body / 流式异常中断
  - 更关键的是，这组网关构造统一用 `ingress.NewServer(..., nil)`，auth chain 直接是空，等于把真实入口最敏感的 auth/security/error 连接线整个绕开了
- 风险：
  - 对 Gemini 这种协议差异很大的入口来说，只测 happy path 远远不够；一旦真实线上在 auth、限流、上游失败时返回了错误 shape 或错误状态映射，当前 E2E 套件不会提前发现

### 94. Medium：多条 ingress/server 测试接受“400 或 500”这类宽松结果，关键入口的失败语义没有被钉死

- 受影响测试：
  - `internal/ingress/server_test.go`
- 生产路径：
  - `internal/ingress/server.go:531`
  - `internal/ingress/server.go:590`
- 关键位置：
  - `internal/ingress/server_test.go:178`
  - `internal/ingress/server_test.go:195`
  - `internal/ingress/server_test.go:211`
  - `internal/ingress/server_test.go:225`
- 问题：
  - 这里多条测试都接受宽松结果：
    - `TestChatCompletions_NoDispatcher_Returns500` 实际允许 `400 or 500`
    - GLM native chat / embeddings route registration 只要求“不是 404”，并接受 `400 or 500`
    - `TestResponses_NoDispatcher_Returns400Or500` 同样允许 `400 or 500`
  - 这种写法在“验证路由已接通”上能工作，但在“验证失败语义稳定”上几乎没有约束力
  - 尤其 `/v1/responses` 这种你现在重点关注的入口，如果未来行为从 decode reject 变成 internal failure、或者反过来，测试仍会绿
- 风险：
  - 这会把真正重要的回归信号吞掉：行为已经变化了，但测试因为允许多个结果而不报警；对错误码适配和降级策略来说，这类宽松断言非常危险

### 95. Medium：Zhipu “invalid key” E2E 实际测到的是本地不可达/通用上游错误，不是真正的 provider auth 错误适配

- 受影响测试：
  - `internal/e2e/zhipu_e2e_test.go`
- 生产路径：
  - `internal/e2e/zhipu_e2e_test.go:558`
  - `internal/e2e/zhipu_e2e_test.go:584`
  - `internal/upstream/protocol/chat/zhipu.go:109`
  - `internal/upstream/protocol/chat/zhipu.go:122`
- 关键位置：
  - `internal/e2e/zhipu_e2e_test.go:559`
  - `internal/e2e/zhipu_e2e_test.go:565`
  - `internal/e2e/zhipu_e2e_test.go:579`
  - `internal/e2e/zhipu_e2e_test.go:585`
  - `internal/e2e/zhipu_e2e_test.go:591`
  - `internal/e2e/zhipu_e2e_test.go:605`
- 问题：
  - 这两个用例名字都叫 “InvalidKeyReturnsStructuredError”，但构造方式其实是：
    - baseURL 指向 `http://127.0.0.1:1`
    - key 明文是 `invalid-key`
  - 对 Zhipu adapter 来说，`invalid-key` 因为不满足 `id.secret` 形态，不会走 JWT 生成，而是直接 Bearer 透传
  - 但由于上游地址本身就是不可达，这里最终观测到的是“本地连接失败/上游不可用”的通用 `503 upstream_error`，并不是“供应商返回 401/403 后被正确适配”的真实 invalid key 语义
  - 测试断言也只看了 `error.code == upstream_error`，没有验证更细的 provider-auth 分类
- 风险：
  - 这类命名会制造一种覆盖错觉：看起来像是已经测了 Zhipu 的 invalid key 适配，实际上只测了离线/不可达场景；真正的 provider auth error taxonomy 仍然没有被端到端钉住

### 96. High：兼容矩阵把 3 个根本不存在的 Anthropic E2E 用例当成覆盖证据，矩阵绿灯并不代表能力真的被测试了

- 受影响测试：
  - `internal/e2e/compat_matrix_test.go`
  - `internal/e2e/anthropic_e2e_test.go`
- 生产路径：
  - `internal/e2e/compat_matrix_test.go:84`
  - `internal/e2e/compat_matrix_test.go:87`
  - `internal/e2e/compat_matrix_test.go:88`
  - `internal/e2e/compat_matrix_test.go:89`
  - `internal/e2e/compat_matrix_test.go:203`
- 关键位置：
  - `internal/e2e/compat_matrix_test.go:87`
  - `internal/e2e/compat_matrix_test.go:88`
  - `internal/e2e/compat_matrix_test.go:89`
  - `internal/e2e/compat_matrix_test.go:218`
  - `internal/e2e/anthropic_e2e_test.go:14`
  - `internal/e2e/anthropic_e2e_test.go:76`
  - `internal/e2e/anthropic_e2e_test.go:126`
- 问题：
  - 兼容矩阵里把 Anthropic same-protocol 的这 3 个能力标成“已有 E2E 证据”：
    - `TestE2E_AnthropicInboundStreamingTools`
    - `TestE2E_AnthropicInboundJSONMode`
    - `TestE2E_AnthropicInboundVision`
  - 但我核对代码后，这 3 个测试函数在仓库里根本不存在；`internal/e2e/anthropic_e2e_test.go` 目前只有：
    - `TestE2E_AnthropicInboundToAnthropic`
    - `TestE2E_AnthropicInboundToolUse`
    - `TestE2E_AnthropicInboundStreaming`
  - 更糟的是，矩阵自检只验证：
    - coverage entry 有没有填字符串
    - 测试名是否以 `TestE2E_` 开头
    - 每个 cell 有没有一个映射项
  - 它并不会验证 `TestName` 真的对应一个实际存在的测试函数，所以这 3 个“幽灵用例”不会让矩阵失败
- 风险：
  - 这会直接破坏兼容矩阵的可信度：团队看到 matrix 全绿，会以为 Anthropic native 的 streaming_tools / json_mode / vision 已经有 E2E 保护，但实际上完全没有

### 97. High：协议兼容 E2E 主干几乎都绕过 auth chain，矩阵覆盖并不包含真实的 auth/security/error 连接线

- 受影响测试：
  - `internal/e2e/cross_protocol_e2e_test.go`
  - `internal/e2e/gemini_e2e_test.go`
  - `internal/e2e/anthropic_e2e_test.go`
  - `internal/e2e/responses_stateful_e2e_test.go`
  - `internal/e2e/models_e2e_test.go`
  - `internal/e2e/rate_limit_e2e_test.go`
- 生产路径：
  - `internal/e2e/cross_protocol_e2e_test.go:56`
  - `internal/e2e/responses_stateful_e2e_test.go:74`
  - `internal/e2e/rate_limit_e2e_test.go:232`
  - `internal/e2e/models_e2e_test.go:13`
- 关键位置：
  - `internal/e2e/cross_protocol_e2e_test.go:43`
  - `internal/e2e/cross_protocol_e2e_test.go:56`
  - `internal/e2e/models_e2e_test.go:13`
  - `internal/e2e/models_e2e_test.go:79`
  - `internal/e2e/rate_limit_e2e_test.go:232`
  - `internal/e2e/rate_limit_e2e_test.go:252`
- 问题：
  - 兼容矩阵主干 gateway helper `newCrossProtocolGateway()` 直接 `ingress.NewServer(..., nil)`，也就是 auth chain 为空
  - `responses_stateful`、Gemini native、Anthropic native 这些协议型 E2E 也沿用同样模式，绝大多数都不经过真实 auth/security 链
  - 反过来看，仓库其实已经有“带 auth chain 的 E2E 模板”：
    - `/v1/models` 走 `newModelsGateway(catalog, chain)`
    - rate limit 走 `newAuthenticatedGateway(..., admission, ...)`
  - 说明不是项目没有能力测 auth，而是协议兼容主线测试根本没把 auth/security 接进去
- 风险：
  - 这会让协议适配测试和真实入口行为脱节：happy path 看起来都通了，但一到真实线上最常见的 auth reject、model permission、rate limit、状态校验失败，这些协议入口的最终错误契约仍然缺少 E2E 保护

### 98. Medium：disclosure 回归 E2E 只盯成功响应头，不盯错误路径；匿名化模式下错误体泄漏基本没有端到端保护

- 受影响测试：
  - `internal/e2e/disclosure_regression_e2e_test.go`
  - `internal/response/protocol_error_test.go`
- 生产路径：
  - `internal/response/responder.go:172`
  - `internal/response/responder.go:221`
  - `internal/response/protocol_error.go:309`
- 关键位置：
  - `internal/e2e/disclosure_regression_e2e_test.go:13`
  - `internal/e2e/disclosure_regression_e2e_test.go:59`
  - `internal/response/protocol_error_test.go:89`
  - `internal/response/protocol_error_test.go:111`
- 问题：
  - 现有 disclosure E2E 只有一个成功路径回归：
    - `X-Model-ID` 不泄漏 upstream wire model
    - `X-Upstream-Request-ID` 不在 anonymized 模式暴露
  - 但我没有看到任何 E2E 去钉住匿名化模式下的错误响应，例如：
    - upstream `429/400` 的 provider 文案是否真的被 scrub
    - Gemini / Anthropic 错误 envelope 里的 metadata 是否不会泄漏 provider_name / upstream_raw
    - 空 error body / 连接失败路径是否也遵守 anonymized 规则
  - 目前这些只在 `protocol_error_test.go` 的少量单测里，用 OpenAI-style body 间接覆盖了一部分；缺少真实端到端保障
- 风险：
  - disclosure 问题往往出在“错误路径”和“异常短路路径”；如果没有 E2E 守住，协议 writer / responder 某个分支一旦泄漏 provider 文案、request id 指纹或 raw body，线上才会首次暴露

### 99. Medium：现有带 auth/rate-limit 的 E2E 测试基座被硬编码成 OpenAI chat，导致非 chat 协议很难复用这套失败路径验证

- 受影响测试：
  - `internal/e2e/rate_limit_e2e_test.go`
  - `internal/e2e/models_e2e_test.go`
- 生产路径：
  - `internal/e2e/rate_limit_e2e_test.go:232`
  - `internal/e2e/rate_limit_e2e_test.go:240`
  - `internal/e2e/rate_limit_e2e_test.go:246`
  - `internal/e2e/rate_limit_e2e_test.go:252`
- 关键位置：
  - `internal/e2e/rate_limit_e2e_test.go:232`
  - `internal/e2e/rate_limit_e2e_test.go:242`
  - `internal/e2e/rate_limit_e2e_test.go:246`
  - `internal/e2e/rate_limit_e2e_test.go:335`
  - `internal/e2e/models_e2e_test.go:13`
  - `internal/e2e/models_e2e_test.go:79`
- 问题：
  - 仓库里不是没有“挂 auth chain 的 E2E”，但目前这套基座高度绑定 OpenAI chat：
    - `newAuthenticatedGateway()` 只注册 `gpt-4o`
    - provider/key pool 只配 `openai`
    - 测试请求也都走 `/v1/chat/completions`
  - 这让现有 auth / rate limit / permission / status-check 失败路径 E2E 很难自然复用到：
    - `/v1/messages`
    - `/v1/responses`
    - Gemini 原生 `/v1beta/models/*`
  - 结果就是“有 auth E2E 能力”，但能力被封装在 OpenAI chat 专用基座里，协议专属入口的失败验证仍然空着
- 风险：
  - 这会让项目在扩协议时不断复制 happy path，却很难系统补齐失败路径；长期看，auth、限流、权限、状态机这些高风险场景会继续只在 OpenAI chat 路线上最可靠

### 100. Medium：部分 same-protocol “tools” E2E 只验证响应里出现 tool/functionCall，并没有验证请求侧工具声明真的被正确发送

- 受影响测试：
  - `internal/e2e/gemini_e2e_test.go`
  - `internal/e2e/anthropic_e2e_test.go`
  - `internal/e2e/compat_matrix_test.go`
- 生产路径：
  - `internal/e2e/gemini_e2e_test.go:86`
  - `internal/e2e/anthropic_e2e_test.go:76`
  - `internal/e2e/compat_matrix_test.go:86`
  - `internal/e2e/compat_matrix_test.go:107`
- 关键位置：
  - `internal/e2e/gemini_e2e_test.go:86`
  - `internal/e2e/gemini_e2e_test.go:117`
  - `internal/e2e/anthropic_e2e_test.go:76`
  - `internal/e2e/anthropic_e2e_test.go:98`
- 问题：
  - `TestE2E_GeminiInboundFunctionCall` 被兼容矩阵当作 `gemini -> gemini tools` 的覆盖证据，但请求 body 里根本没有 `tools.functionDeclarations`
  - 这个测试实际上只是伪造 upstream 返回一个 `functionCall`，然后检查客户端响应里能看到它，属于“响应解析验证”，不是“工具声明请求接线验证”
  - `TestE2E_AnthropicInboundToolUse` 也有同样问题：请求里没有 `tools` / `input_schema`，只是让 upstream 直接回一个 `tool_use`
  - 也就是说，这两条 same-protocol `tools` 证据并没有真正守住“客户端发 tools → gateway 正确转发”的关键半程
- 风险：
  - 这会让 capability 矩阵出现一种很隐蔽的误判：响应侧看起来支持 tools，但请求侧工具 schema / tool choice 一旦接错，测试不一定会报红；真实线上最容易坏的恰恰是这一段

### 101. High：兼容矩阵把多条“仅验证 JSON 文本流通”的用例记成 `json_mode` 能力证据，能力标签明显高估

- 受影响测试：
  - `internal/e2e/cross_protocol_e2e_test.go`
  - `internal/e2e/responses_e2e_test.go`
  - `internal/e2e/compat_matrix_test.go`
- 生产路径：
  - `internal/e2e/cross_protocol_e2e_test.go:1848`
  - `internal/e2e/cross_protocol_e2e_test.go:2247`
  - `internal/e2e/cross_protocol_e2e_test.go:2661`
  - `internal/e2e/responses_e2e_test.go:480`
  - `internal/e2e/compat_matrix_test.go:116`
  - `internal/e2e/compat_matrix_test.go:123`
  - `internal/e2e/compat_matrix_test.go:144`
  - `internal/e2e/compat_matrix_test.go:151`
- 问题：
  - 多个测试的注释已经明确写了“跨协议翻译尚未实装 / 只验证 e2e 流通”：
    - `TestE2E_GeminiInboundJSONModeToOpenAICompatUpstream`
    - `TestE2E_AnthropicInboundJSONModeToGeminiUpstream`
    - `TestE2E_GeminiInboundJSONModeToAnthropicUpstream`
    - `TestE2E_ResponsesInboundJSONModeToGeminiUpstream`
  - 这些用例本质上只是验证：
    - 客户端发了结构化输出诉求
    - 上游回了一段 JSON 字符串
    - gateway 把这段字符串塞回 text / output_text
  - 但兼容矩阵却把它们登记成 `json_mode` 能力的正式覆盖证据
  - 这会把“真正支持结构化 JSON 契约”与“只是把 JSON 文本透过去”混为一谈
- 风险：
  - 对外如果按矩阵理解成“这些协议对已经支持 json_mode”，就会高估实际能力；一旦客户端依赖 schema 级语义、严格结构化返回或 provider-specific JSON mode 行为，现有测试并没有真正兜底

### 102. High：熔断链路没有守住“某个 provider 的 key-route Open 后，其他 provider 仍可继续路由”这个关键隔离场景

- 受影响测试：
  - `internal/runtime/scoped_cb_test.go`
  - `internal/routing/routing_test.go`
  - `internal/routing/scoped_health_filter_test.go`
- 生产路径：
  - `internal/runtime/scoped_cb.go:325`
  - `internal/runtime/scoped_cb.go:335`
  - `internal/routing/planner.go:482`
  - `internal/routing/planner.go:489`
  - `internal/routing/planner.go:545`
- 关键位置：
  - `internal/runtime/scoped_cb_test.go:54`
  - `internal/runtime/scoped_cb_test.go:113`
  - `internal/runtime/scoped_cb_test.go:130`
  - `internal/routing/routing_test.go:193`
  - `internal/routing/scoped_health_filter_test.go:45`
- 问题：
  - 现有 Scoped CB 测试主要证明两件事：
    - 同一 provider 下，熔断不会误伤“其他 account”
    - 同一 provider 下，熔断不会误伤“其他 upstream model”
  - planner 侧测试则主要覆盖：
    - 单 provider 场景下，all keys cooling 时应无 plan
    - route unhealthy 时应把该 route 去掉
  - 但没有一条回归测试真正把用户现在担心的链路钉死：
    - provider A 的某个 key-route 因 5xx/网络错误进入 Open
    - provider A 因此没有可用 key
    - provider B 仍然应该继续产出 plan，而不是整个请求直接走到 503
  - 也就是说，`IsKeyHealthy -> buildPlansForModel -> PlannerError` 这一整段“跨 provider 隔离”目前几乎没有专门保护
- 风险：
  - 只要后续有人在 scope key、promotion、planner 过滤顺序或 selector 接线里引入一点点回归，就可能把“单 provider 的 key 熔断”放大成“全局无 plan / 直接 503”；而现有测试大概率不会第一时间报红

### 103. High：scoped health 相关测试桩把 BaseURL 这一真实隔离维度抹掉了，无法发现多 endpoint / mirror 路由的串扰

- 受影响测试：
  - `internal/routing/scoped_health_filter_test.go`
  - `internal/routing/routing_test.go`
- 生产路径：
  - `internal/runtime/scoped_cb.go:320`
  - `internal/runtime/scoped_cb.go:327`
  - `internal/runtime/scoped_cb.go:436`
  - `internal/runtime/scoped_cb.go:447`
  - `internal/runtime/scoped_cb.go:452`
- 关键位置：
  - `internal/routing/scoped_health_filter_test.go:15`
  - `internal/routing/scoped_health_filter_test.go:19`
  - `internal/routing/routing_test.go:566`
  - `internal/runtime/scoped_cb.go:437`
  - `internal/runtime/scoped_cb.go:448`
  - `internal/runtime/scoped_cb.go:453`
- 问题：
  - 生产代码里的 CB 作用域明确带了 `BaseURL`：
    - key-route：`provider + account + key + baseURL + upstreamModel`
    - provider-model：`provider + baseURL + upstreamModel`
    - provider-endpoint：`provider + baseURL`
  - 但测试里的 `mockScopedChecker` 只用：
    - route：`providerID + upstreamName`
    - key：`providerID + upstreamName + accountID + keyID`
  - 这意味着一类非常现实的部署形态根本没被模拟出来：
    - 同一 provider / 同一 model，挂多个 baseURL
    - 或者同一厂商下做 region / mirror / proxy 拆分
  - 一旦真实代码在 `BaseURL` 维度上出串扰，现有测试桩因为先天丢失该维度，仍然可能全部绿灯
- 风险：
  - 对多 endpoint 部署来说，这会把“某一路 endpoint 熔断后不应拖死另一条健康路由”的隔离保障变成盲区；用户看到的现象就会很像“一个 provider 出问题，其他 provider / 其他镜像也一起 503”

### 104. Medium：planner / dispatch 把 key-route 熔断和 provider-model 熔断都压成同一个 503 面，相关映射几乎没测试，排障信息严重不够

- 受影响测试：
  - `internal/routing/scoped_health_filter_test.go`
  - `internal/routing/routing_test.go`
  - `internal/dispatch`（未看到对应 planner error 映射测试）
- 生产路径：
  - `internal/routing/planner.go:489`
  - `internal/routing/planner.go:545`
  - `internal/routing/planner.go:576`
  - `internal/dispatch/dispatch.go:245`
  - `internal/dispatch/dispatch.go:275`
- 关键位置：
  - `internal/routing/scoped_health_filter_test.go:81`
  - `internal/routing/routing_test.go:614`
  - `internal/dispatch/dispatch.go:275`
  - `internal/dispatch/dispatch.go:280`
- 问题：
  - planner 在 key 级健康检查失败时会返回 `ReasonKeyRouteCBOpen`，route 级健康过滤失败时会返回 `ReasonProviderModelCBOpen`
  - 但 dispatch 最终把这两类情况都压成同一个 HTTP 503：`provider_circuit_open`
  - 当前测试基本只证明：
    - 这些 reason 能落到 `ErrNoAvailableProvider`
    - runtime explain 某条 route 会显示 `ReasonProviderModelCBOpen`
  - 没有测试去钉：
    - 最终对外错误 envelope 是否保留了足够的 provider / key / keys_unhealthy / filtered_by 线索
    - key-route 级故障与 provider-model 级故障在事件/响应层是否还能被稳定区分
  - 结果就是一旦线上出现“一个 key 熔断后请求全 503”，从客户端错误面和现有测试保护看，很难快速判断到底是：
    - 单 key 耗尽
    - 单 provider-model 被打开
    - 还是 planner 真的把所有候选都误过滤掉了
- 风险：
  - 这会把本该几分钟定位的问题，变成需要翻 RequestEvent、Breaker 状态、配置快照一起拼图的排障事故；而且一旦响应契约继续漂移，现有测试也很难及时把这种“错误面过粗”挡下来

### 105. High：生产装配已经把 `account_id` 维度基本清空，但大量熔断 / fallback 测试仍假设它真实存在，account-model 隔离很可能是“测出来有、线上其实没有”

- 受影响测试：
  - `internal/runtime/scoped_cb_test.go`
  - `internal/runtime/scoped_cb_classify_test.go`
  - `internal/routing/routing_test.go`
  - `internal/model/fallback_matrix_test.go`
- 生产路径：
  - `internal/configsync/types.go:148`
  - `internal/configsync/catalog_loader.go:285`
  - `internal/runtime/scoped_cb.go:327`
  - `internal/runtime/scoped_cb.go:443`
  - `internal/model/fallback_matrix.go:166`
- 关键位置：
  - `internal/configsync/types.go:148`
  - `internal/configsync/catalog_loader.go:285`
  - `internal/configsync/catalog_loader.go:330`
  - `internal/runtime/scoped_cb_test.go:113`
  - `internal/runtime/scoped_cb_classify_test.go:45`
  - `internal/routing/routing_test.go:548`
- 问题：
  - 现在生产侧 `KeyPoolEntry` 已经没有 `account_id` 字段，`BuildKeyPool()` 组装 `model.PoolKey` 时也没有给 `AccountID` 赋值
  - 这意味着真实运行时大多数 `PoolKey.AccountID` 都会是空串，连带导致：
    - `accountModel` scope 实际上会塌成 `am:{provider}::{base_url}:{model}`
    - fallback matrix 里的 `DimChangeAccount` 在生产流量上几乎不可能成立
    - executor 的 provider-account concurrency 也拿不到真实 account 维度
  - 但大量测试却是手工塞入非空 `AccountID` 来验证：
    - “不同 account 不互相影响”
    - “可以 change_account”
    - “account-model scope 能正确隔离”
  - 这会产生一种非常危险的假象：测试验证的是“理想中的多 account 设计”，不是当前真实装配出来的运行时行为
- 风险：
  - 一旦某个 provider 下的 key 触发 account-scope 429 / 403，或 key-route promotion 进入 accountModel，影响面很可能直接扩大到该 provider+baseURL+model 下的全部 key；而现有测试因为人为补了 `AccountID`，很难把这类放大及时打出来

### 106. High：`ReasonNoKeys` 只存在于 explain / dispatch 映射里，真实 planner 根本不会产出，导致“没配 key”和“被熔断/过滤光”在正式路由面上混成一类

- 受影响测试：
  - `internal/dispatch/dispatch_test.go`
  - `internal/routing/runtime_explain.go`
- 生产路径：
  - `internal/routing/planner.go:482`
  - `internal/routing/planner.go:545`
  - `internal/routing/runtime_explain.go:136`
  - `internal/dispatch/dispatch.go:266`
- 关键位置：
  - `internal/dispatch/dispatch_test.go:156`
  - `internal/routing/planner.go:545`
  - `internal/routing/runtime_explain.go:136`
  - `internal/dispatch/dispatch.go:266`
- 问题：
  - 代码表面上看，系统是区分 `ReasonNoKeys` 的：
    - `runtime_explain` 会给路由打 `no_keys_configured`
    - `dispatch.handlePlannerError()` 也专门给它准备了 `no_keys_configured` 分支
  - 但真实 `planner.Plan()` 里，当某条 route 一个 key 都拿不到时，并不会返回 `ReasonNoKeys`，最终只会在 `len(plans)==0` 时落成：
    - `ReasonAllFiltered`
    - 或 `ReasonKeyRouteCBOpen` / `ReasonAllKeysCooling`
  - 现有 `TestDispatch_NoAvailableProvider` 用的就是“根本没 key”的场景，但只校验了 HTTP 503，没有暴露这个 reason 漂移
  - 结果是：
    - explain 视图看到的是 `no_keys_configured`
    - 正式 dispatch/响应链路看到的却可能是通用 503
  - 同一类真实故障在“解释面”和“执行面”已经不一致了
- 风险：
  - 当线上出现“某个 provider 被熔断后全站像没 provider 一样”时，运维很难第一时间判断到底是：
    - 真没配 key
    - key 被过滤光
    - 还是 CB / cooling / policy 把 plan 切空了
  - 这类 reason 漂移还会让后续错误码治理越来越乱，测试绿灯也不代表对外语义一致

### 107. High：当所有 plan 都在执行前被 CB probe / matrix 等逻辑跳过时，dispatch 会回退成通用 502 `upstream_unavailable`，熔断失败面被错误改写

- 受影响测试：
  - `internal/dispatch/executor_test.go`
  - `internal/dispatch/executor_exhaust_test.go`
  - `internal/dispatch/dispatch_test.go`
- 生产路径：
  - `internal/dispatch/executor.go:469`
  - `internal/dispatch/executor.go:700`
  - `internal/dispatch/dispatch.go:437`
  - `internal/dispatch/dispatch.go:449`
- 关键位置：
  - `internal/dispatch/executor_test.go:742`
  - `internal/dispatch/executor_test.go:764`
  - `internal/dispatch/executor.go:478`
  - `internal/dispatch/executor.go:719`
  - `internal/dispatch/dispatch.go:449`
- 问题：
  - `Executor.TryPlans()` 在以下场景会直接返回 `nil`：
    - half-open probe slot 被占满
    - 所有 plan 都在真正发请求前被跳过，导致 `lastResult == nil`
  - dispatch 收到这个 `nil` 后，不会按 CB / planner 语义继续细分，而是统一返回：
    - `502 upstream_unavailable`
  - 现有测试只覆盖到了很浅的一层：
    - `TestExecutor_HalfOpenProbeLimit_SkipsConcurrentAttempt` 只断言 `result == nil`
    - `executor_exhaust_test.go` 只看 observability 字段 shape
    - 没有 dispatch 级测试去钉“CB 跳过耗尽后客户端到底收到什么错误”
  - 这意味着某些本质上是熔断/探测限流的问题，会在对外错误面上被改写成“上游不可用 502”
- 风险：
  - 这会直接干扰线上排障：
    - 同样是 CB 导致无可用 plan，有时你看到 503 `provider_circuit_open`
    - 有时却会看到 502 `upstream_unavailable`
  - 一旦用户反馈“某个 provider 熔断后别的 provider 也被带挂”，这类错误面不一致会极大增加定位难度，因为你甚至不能从最终状态码判断失败发生在 planner 前还是 executor 中

### 108. High：现有“健康 provider 兜底”回归只覆盖 route 级 `provider-model Open`，没有覆盖真实更常见的“先被 5xx 打开 key-route，再由下一次请求切到其他 provider”闭环

- 受影响测试：
  - `internal/dispatch/dispatch_test.go`
  - `internal/dispatch/executor_test.go`
  - `internal/runtime/scoped_cb_test.go`
- 生产路径：
  - `internal/dispatch/executor.go:572`
  - `internal/runtime/scoped_cb.go:191`
  - `internal/routing/planner.go:489`
  - `internal/dispatch/dispatch.go:437`
- 关键位置：
  - `internal/dispatch/dispatch_test.go:520`
  - `internal/dispatch/dispatch_test.go:549`
  - `internal/dispatch/executor_test.go:793`
  - `internal/runtime/scoped_cb_test.go:54`
- 问题：
  - 仓库里确实有一条“健康 backup 兜底”测试：`TestDispatch_HealthFilterSkipsOpenProvider`
  - 但它用的是非常理想化的前置条件：
    - 直接把 `provider-model` 远程状态设成 Open
    - 然后验证 planner 会跳过 primary、走 backup
  - 与之相对，真实线上更常见的链路是：
    - 某个 key 连续 5xx / network
    - executor 先把 `key-route` 打开
    - 下一次请求 planner 再经由 `IsKeyHealthy()` 跳过这个 key
    - 若该 provider 没别的健康 key，再落到其他 provider
  - 现在这些环节分别有人测一点：
    - `executor_test` 测 5xx 会 trip key-route
    - `dispatch_test` 测 provider-model Open 时 backup 可接手
  - 但没有一条测试把这条完整闭环串起来
- 风险：
  - 只要 `executor -> scopedCB -> planner` 这段接线里有任何一处退化，线上就可能出现“某个 provider 的 key 被熔断后，请求没有正确切去其他 provider，反而直接失败”的现象；而当前测试很可能仍然全部通过
