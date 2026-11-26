# 协议适配：契约矩阵（单一生成源）架构设计

日期：2026-06-04
范围：tokenplatform-gateway 协议接入 / 协议间适配 / 请求·响应·流式字段保真的**结构性根治**。
定位：本方案是 `2026-06-03-protocol-contract-full-audit-and-conformance-plan.md`（字段矩阵 audit，散文态）
与 `2026-06-03-deep-protocol-rigor-todo.md`（PR11 evidence / conformance / stream session）的**架构封顶**——
把那张被动矩阵升级成**主动生成源**，并把现有 hub + convert + formatter + profile + conformance 全部收为它的投影面。

---

## 0. 架构一句话

> **一张机器可读的协议契约矩阵是唯一真值源。converter / formatter / sse、conformance 测试、能力准入、错误诊断，全部要么从它派生、要么对它穷举受检。覆盖由 build 计算而非人记忆——任意一个未定义的 cell = build 红。**

这根脊梁杀死"测试发现一个补一个"的原理只有一句：**欠哪些格子，由 build 数给你，人不可能"忘"。** 改矩阵即列全债。

---

## 1. 根因（为什么现状会反复漏）

框架在每一层都是 **open-world**：缺失被解释成"放行 / 忽略"，而非"错误"。逐层代码为证：

1. `internal/capabilityspec/spec.go` —— `params`/`features` 扁平开放集，官方字段没人加进来就不存在。
2. `internal/capabilityprofile/profile.go` —— `Contract.RequestFields/ResponseFields` 只含有人写过的字段；`Merge→freeze` 声明什么是什么。
3. `internal/routing/capability_admission.go:DecideBindingCapability` —— 无契约 binding 对 plain chat 放行；只校验请求恰好带了的 `RequiredParams`。
4. `internal/routing/policy_filter.go:supportsInboundProtocol` —— fail-closed 对，但**沉默拒绝**（claude 在 `/v1/chat/completions` 的"协议不支持"即此）。
5. `internal/conformance/{runner,validator}.go` —— release gate 的 `RequiredProviders/Scenarios/ProfileCoverage` 是**手维护白名单**，新字段/新配对不会自动进必查列表。

后果：框架分不清"有意不支持"与"还没做到"——两者都长成"缺失"。closed-world 的本职就是消灭这个歧义：**缺失即错误，除非被显式处置过。**

---

## 2. 架构：协议契约矩阵（单一生成源）

新增脊梁包 `internal/protocolcontract`（文件：`pairs.go` / `manifest.go` / `cell.go` / `disposition.go` / `coverage_test.go`）。

### 2.1 Cell —— 把请求/非流式/流式/错误/传输全框进同一坐标系

```go
// internal/protocolcontract/cell.go
package protocolcontract

// Cell 是契约矩阵的最小单元：一个 (配对, 通道, 字段) 在某 binding 下的完整处置约定。
type Cell struct {
    Pair        Pair          // inbound→outbound（见 2.2 Pair / pairs.go）
    Channel     Channel       // 见 2.2
    Field       string        // JSON path，如 "$.tools" / "$.usage.cache_creation_input_tokens"
    Disposition Disposition   // 见 2.3
    Default     DefaultPolicy // 见 2.4（仅 synthesize / 必现字段相关）
    Reversible  bool          // 见 2.5：request↔response 往返必须自洽（tool name/id）
    OracleRef   OracleKind    // 见 §5：证明本 cell 正确的独立真值源
}
```

矩阵 = `map[Pair]map[Channel]map[Field]Cell`。**完整性、正确性、可达性、流式≡非流式自洽，全部是这张 map 上的派生计算。**

### 2.2 Channel（6 类，含 B/C 节补的两类）

```go
type Channel string
const (
    ChannelDecode           Channel = "decode"             // client wire → StandardRequest 的解析+校验义务
    ChannelRequest          Channel = "request"            // StandardRequest → upstream wire（convert）
    ChannelResponseNonstream Channel = "response_nonstream" // upstream → StandardResponse → client（format）
    ChannelResponseStream   Channel = "response_stream"     // SSE 事件双向适配
    ChannelResponseError    Channel = "response_error"      // 错误信封 parse/format（错误也是响应）
    ChannelTransport        Channel = "transport"           // body 外：auth scheme / path / query / version header
)
```

`ChannelResponseStream` 这一维把"流式/非流式返回字段"框进**同一矩阵的两列**——它们天然受同一约束 + 一条跨列自洽不变量（§4），消灭"非流式有、流式漏"的整类 bug。

### 2.3 Disposition 词汇（新增一等动作 `synthesize`）

```go
// internal/protocolcontract/disposition.go
type Disposition string
const (
    DispPreserve      Disposition = "preserve"             // 原样保留（同协议/同义字段）
    DispAdapt         Disposition = "adapt"                // 改写已有字段（重命名/重组/单位/inverse boolean）
    DispSynthesize    Disposition = "synthesize"           // ★新增：源无此字段，目标侧无中生有（补默认/补必现 null）
    DispDrop          Disposition = "drop"                 // 丢弃，必带 FieldDisposition evidence
    DispReject        Disposition = "reject"               // 拒绝整个请求（不支持且不可降级）
    DispPassthroughRaw Disposition = "passthrough_raw"     // 不解析、原样透传（native passthrough）
    DispPreserveVendor Disposition = "preserve_vendor_extra" // 厂商扩展，留 wire 原名进 vendor extras
)
```

**为什么必须加 `synthesize`**：你问的"缺失参数补默认值"既非 preserve（源没这字段）、非 adapt（不是改已有字段）、非 drop——是**目标侧合成**。现有 `capabilityprofile.FieldAction{preserve,adapt,drop,reject,preserve_vendor_extra,passthrough_raw}` 没有这个动作，导致补默认现在只以 ad-hoc "synthesized" 散落在 SSE usage fallback / formatter 里，**矩阵无法枚举"哪些目标必填字段在缺失时被合成"——这条义务现在落在框外**。升为一等 Disposition 后，每个合成都必须挂 `Default` 来源 + evidence。

> 落地注：`protocolcontract.Disposition` 是矩阵词汇（设计期/CI 期）；运行时证据继续用 `model.FieldDisposition` + `model.FieldAction*`。新增 `model.FieldActionSynthesized` 作为运行时对应，证据记录默认值来源。

### 2.4 DefaultPolicy（补默认的三态——不能一刀切"补"）

```go
type DefaultPolicy string
const (
    DefaultNone           DefaultPolicy = ""                    // 非 synthesize cell
    DefaultRequiredInject DefaultPolicy = "required_inject"     // 目标协议必填（Anthropic max_tokens）→ 必须合成，值来自 profile
    DefaultPresentNull    DefaultPolicy = "present_inject_null" // SDK 要 key 必现（OpenAI created/refusal:null/logprobs:null、Anthropic stop_sequence:null）
    DefaultNeverInvent    DefaultPolicy = "never_invent"        // 目标选填且源未给（temperature 没设就别造）→ 禁止注入
)
```

`DefaultNeverInvent` 是**显式反向约束**：凭空补一个选填字段会改模型行为，是 bug 不是兼容。矩阵把"该不该补"变成每字段一个属性，不再是 converter 的隐性判断。

### 2.5 Reversible（跨阶段往返约束）

`Reversible=true` 的 cell（典型：tool name / tool call id 的 sanitization）要求：`ChannelRequest` 的改写与 `ChannelResponseNonstream/Stream` 的还原**必须配对自洽**。这是连接阶段 2↔4 的不变量，由 §4 往返测试覆盖。

### 2.6 Pair（配对注册表，原 M1）

```go
// internal/protocolcontract/pairs.go
type Pair struct{ Inbound, Outbound string } // bindingspec.Inbound* / Outbound*

type PairImpl struct {
    RequestTranslator string // bindingspec.Translator*（StandardRequest → outbound wire）
    // ResponseFormatter 由 Inbound 决定；UpstreamParser 由 Outbound 决定（各自 registry 解析）
}

// SupportedPairs 是网关能端到端执行的 inbound→outbound 翻译路径全集（closed）。
var SupportedPairs = map[Pair]PairImpl{
    {bindingspec.InboundOpenAI,    bindingspec.OutboundOpenAI}:    {bindingspec.TranslatorStandardToOpenAI},
    {bindingspec.InboundOpenAI,    bindingspec.OutboundAnthropic}: {bindingspec.TranslatorStandardToAnthropic}, // claude via /v1/chat/completions
    {bindingspec.InboundOpenAI,    bindingspec.OutboundGemini}:    {bindingspec.TranslatorStandardToGemini},
    {bindingspec.InboundAnthropic, bindingspec.OutboundAnthropic}: {bindingspec.TranslatorStandardToAnthropic},
    {bindingspec.InboundAnthropic, bindingspec.OutboundOpenAI}:    {bindingspec.TranslatorStandardToOpenAI},
    {bindingspec.InboundGemini,    bindingspec.OutboundGemini}:    {bindingspec.TranslatorStandardToGemini},
    // ...逐对显式登记；未登记 = 不可达（fail-closed + 精确诊断）
}
```

> **不另起平行表**：`bindingspec.LookupTranslator(inbound, outbound, capability, contract)` 今天已是事实上的
> 配对/翻译器注册表——`configsync.ValidateProviderProtocolBindingsRegistry` 启动期已用它校验每个 binding 的
> translator 存在且与 `TranslatorKey` 一致，并用 `bindingspec.PathTemplate` 校验 outbound 端点存在。
> `SupportedPairs` 应**与 `LookupTranslator` 统一/派生**，只**补它今天不查的两件**：响应 formatter 对称存在、
> 该配对有 round-trip fixture。绝不与 `LookupTranslator` 构成第二真值源。

---

## 3. 闭世界全集（Manifest）与全集权威化

矩阵只对**已登记全集**闭合，所以全集的真值源必须独立于人脑记忆。

```go
// internal/protocolcontract/manifest.go
type Kind string
const (
    KindSemantic  Kind = "semantic"  // 影响模型行为 —— 必须有 Disposition
    KindBilling   Kind = "billing"   // 计费相关 usage/cache token —— 必须有 Disposition
    KindStateful  Kind = "stateful"  // 多轮状态载体 previous_response_id / signature
    KindTransport Kind = "transport" // 纯传输标志位 —— 可豁免
    KindVendor    Kind = "vendor"    // 厂商扩展 —— preserve_vendor_extra 或豁免
)

type FieldDef struct {
    Path     string // JSON path
    Official string // 唯一真相来源 doc URL（每字段必挂）
    Kind     Kind
    Channels []Channel // 该字段出现在哪些通道（request / response_nonstream / response_stream / error）
}

// Manifest[协议] = 该协议的官方字段闭集。
var Manifest = map[string][]FieldDef{
    bindingspec.InboundOpenAI:     { /* messages/tools/tool_choice/parallel_tool_calls/response_format/...（请求）+ choices/finish_reason/usage/...（响应）*/ },
    bindingspec.OutboundAnthropic: { /* messages/system/thinking/tool_choice.disable_parallel_tool_use/stop_sequence/usage.cache_*/... */ },
    // ...每协议逐字段，每字段挂官方 URL + Kind + Channels
}
```

**全集权威化（治"全集本身漏列"）：**
1. **官方 schema diff**：有 OpenAPI/JSON schema 的（OpenAI/Anthropic/Gemini），manifest 从官方 schema 抽取/核对；官方新增字段 → CI 自动报"manifest 未登记"。
2. **生产流量补全**：无官方 schema 的厂商，挖观测层（`FieldDisposition` + `RawBodyEvent` 已记录 wire bytes）里"线上见过、manifest 没登记"的字段 → 告警。
3. **只增不减 ratchet**：manifest 字段删除必须显式标 deprecated + 理由，禁止默默缩集。

---

## 4. 派生不变量（build 自动穷举，不再手写、不再遗漏）

矩阵 + 全集 + 配对集，自动派生以下断言。任一违反 = CI 红，逐条打印 `(pair, channel, field)`。

1. **完整性（治"漏配/漏字段"）**
   ```
   ∀ Pair∈SupportedPairs, ∀ Channel, ∀ FieldDef∈Manifest(该协议)（该 Channel 适用且 Kind∈{Semantic,Billing}）：
     存在 Cell 且 Cell.Disposition≠"" 且 Cell.OracleRef≠""    // 否则红
   ```
2. **配对组件完整（治"半接通"）**：`∀ Pair∈SupportedPairs`，translator/formatter/upstream-parser/inbound-decoder 四组件均在各自 registry 解析成功（`TestPairRegistryComplete`）。
3. **流式≡非流式自洽（治"流式漏字段/漏内容"）**：`∀ Pair`，`fold(ChannelResponseStream events)` 产出的字段集与值 == `ChannelResponseNonstream` 产出。**为每个 pair 自动生成**。
4. **往返自洽（治"可逆映射错配"）**：同协议 `format(parse(x))==x`、`parse(convert(std))≡std`；`Reversible` cell 的 request 改写 ↔ response 还原必须配对。
5. **准入==实现一致（治"声明了但没实现"）**：`DecideBindingCapability` 判 allow 的每个 feature/param，矩阵里必须有对应非 reject 的 Cell（`AdapterImplementsFeature` 升级成矩阵派生）。
6. **每对必有 round-trip fixture（闭环）**：`internal/conformance` release gate 的 `RequiredPairCoverage` **从 `SupportedPairs` 自动生成**——登记一对配对，自动产生"必须有 `roundtrip_<in>_<out>` fixture"的义务。

---

## 5. 独立 oracle 全集（治"错配"——每个 cell 的正确性真值源）

正确性的铁律：**判定真值源必须独立于被判定的代码**。自产 oracle 只能证"代码符合作者意图"，而 bug 就在作者意图里（litellm 读再多没用、`b0bb46a` tool_use 漏网都是 oracle 不独立）。`Cell.OracleRef` 指向以下之一：

```go
type OracleKind string
const (
    OracleRoundtrip   OracleKind = "roundtrip"     // 往返自洽 property（同协议，零外部依赖，抓可逆映射错）
    OracleEnumTable   OracleKind = "enum_table"    // 集中的值映射表 + 双向完整性（finish_reason↔stop_reason↔finishReason）
    OracleInvariant   OracleKind = "invariant"     // 语义不变量（tool/message 数量、role 序列、max_tokens 语义、stop 集合守恒）
    OracleCapture     OracleKind = "capture_replay" // 真实上游往返抓包 golden（跨协议，真值=上游本身）
    OracleReference   OracleKind = "litellm_diff"   // 参考实现差分（litellm/官方 SDK），不一致人工裁决
)
```

优先级（可得性/可逆性）：`roundtrip` > `enum_table` / `invariant` > `capture_replay` > `litellm_diff`。
枚举映射表（`enum_table`）必须**集中成一张表**（不散落各 formatter），其双向完整性本身是一个穷举测试——`finish_reason` 那类回归就因散落而生。

---

## 6. 代码形态（Go-native）+ coverage computer + go generate

- **矩阵 = Go-native typed data**（像 `bindingspec` 的 code-bound enum、`capabilityprofile.builtins`），**不引外部 DSL**——外部 schema 会制造第二真值源、重新引入漂移。
- **穷举 = `go test` 里的 coverage computer**：遍历 `SupportedPairs × Channel × Manifest`，对每个应存在的 cell 查 `Disposition + OracleRef + Default(若 synthesize)`，缺则 fail，打印精确坐标。Go 无原生 exhaustiveness，用 closed-enum 叉乘测试模拟（等价 Rust match 穷举）。
- **`go generate`（可选但推荐）**：从矩阵生成 converter/formatter 的 **cell 骨架**与 **fixture stub**，让"该处理的字段"在编码时就摆在面前，而非上线后被测试发现。同时把 `transport.go` 那 5 张手抄 disposition 镜像表改为从矩阵派生（元层面消解 §11.1 双真相源）。

```
internal/protocolcontract/
  pairs.go            // SupportedPairs（§2.6）
  manifest.go         // Manifest + FieldDef（§3）
  cell.go             // Cell + Channel（§2.1/2.2）
  disposition.go      // Disposition + DefaultPolicy + OracleKind（§2.3/2.4/§5）
  matrix.go           // map[Pair]map[Channel]map[Field]Cell + 查询/合并
  coverage_test.go    // §4 全部派生不变量的穷举测试（CI 门禁）
```

---

## 7. M1/M2/M3 是这张矩阵的三张投影面（不是三个独立机制）

| 之前的说法 | 其实是矩阵的 |
|---|---|
| M1 配对注册表 | Pair 维封顶 + 不可达即红 + 启动期校验 + 精确诊断 |
| M2 字段清单 + 穷举 | Field 维 × Disposition 的完整性投影（§4.1）|
| M3 round-trip oracle | 每个 cell 的 `OracleRef` 正确性证明（§5）+ 流式≡非流式自洽（§4.3）|
| audit doc §11 矩阵 | 从散文毕业成本矩阵生成源本身 |

---

## 8. 落地次序（每个独立可交付、可回滚）

| PR | 内容 | 依赖 | 价值 |
|---|---|---|---|
| **PR-1（脊梁 + Pair）** | `protocolcontract` 包骨架 + `SupportedPairs` + `Cell/Channel/Disposition/DefaultPolicy/OracleKind` 类型 + `TestPairRegistryComplete` + 启动期配对校验（接 `provider_validate.go`）+ `policy_filter` 精确诊断 + claude 配对登记 | 无 | 最快治"整模型不可达"，独立交付 |
| **PR-2（运行时 synthesize）** | `model.FieldActionSynthesized` + 补默认走 `DefaultPolicy` 三态 + evidence 记默认来源；把现有 ad-hoc synthesized 收口到统一动作 | PR-1 | 把"补默认"从框外收进框内 |
| **PR-3（oracle：往返 + 枚举表）** | `OracleRoundtrip` property（扩 `convert/reasoning_roundtrip_test.go` 模式到每协议每向）+ 集中 `enum_table`（finish_reason/stop_reason）+ 双向完整性测试 | PR-1 | 零外部依赖即抓一大类错配 |
| **PR-4（Manifest + 完整性穷举，report 模式）** | `Manifest`（官方 URL 标注）+ `coverage_test` 完整性不变量（先列 gap 不 fail）+ 同协议 baseline=preserve | 可与 PR-3 并行 | 暴露全部 gap 清单 |
| **PR-5（流式自洽 + 配对覆盖闭环）** | 嵌套+响应方向 diff、`roundtrip_<in>_<out>` scenario、流式≡非流式自洽、`RequiredPairCoverage` 从 SupportedPairs 生成 | PR-4 | 流式/非流式同框，闭环 |
| **PR-6（收紧 + capture/diff oracle + go generate）** | 跨协议 baseline 补完 → 完整性穷举翻 **CI-fail**；接 `capture_replay` / `litellm_diff` oracle；`go generate` cell 骨架 + 消解 transport 手抄表 | PR-2..5 | closed-world 真正落 CI |

次序理由：脊梁与 Pair 先行（治 incident、独立）；`synthesize` 紧跟（补框外缺口）；零依赖 oracle 早做；Manifest 量最大放后并 report→fail 渐进。

---

## 9. 保证 与 不保证（校准，避免误判覆盖面）

closed-world 保证**完整性**（没有未定义 cell）与**自洽性**（往返/跨 channel），**不保证正确性**（处置写对）。

**结构性封死（CI/启动期确定性拦截，不靠运气）：**
- 漏配 / 漏字段 / 漏内容映射（§4.1 完整性 + §4.3 流式自洽）
- 错配-缺失型：整模型/配对不可达（§4.2 + 启动诊断）
- 补默认无处安放（§2.3 synthesize + §2.4 三态）
- 新协议半接通溜进 main（§4.2 组件 + §4.6 配对必有 fixture）
- 可逆映射错配（§4.4 往返）、枚举值映射错（§5 enum_table）

**不能自动封死（收敛到有界、集中、可系统补强的点）：**
- 非可逆 adapt 规则写对没有 → 靠 `OracleRef`（`capture_replay` 真值=上游 / `litellm_diff`），上限=oracle 保真度。
- Manifest 等不等于官方真实全集 → 官方 schema diff + 生产流量补全（§3）；无官方 schema 厂商只能流量盯防。
- 上游不遵守自己 spec → 真实抓包 fixture 兜。

> 这两类是"人对官方 wire 的保真度工程"，机制无法自举——但矩阵把它们逼到 §3（全集）与 §5（oracle）两个集中点，不再散落全代码库。

---

## 10. 验收（对齐 CLAUDE.md "完成的定义"）

```bash
go test -race -count=1 ./internal/protocolcontract/... ./internal/conformance/... \
  ./internal/routing/... ./internal/capabilityprofile/... ./internal/convert/... ./internal/response/...
bash scripts/local/run-gateway.sh -b                       # 启动期配对校验不 panic（含未封顶配对负例 → warn-skip）
bash scripts/integration_e2e/publisher_gateway_e2e.sh      # 主链路端到端
make test && make lint
```

每个机制正例+负例：Pair（封顶 allow / 未封顶 startup-skip）、完整性（全声明 pass / 漏一字段 red）、synthesize（required_inject 合成 pass / never_invent 注入 red）、流式自洽（fold==nonstream pass / 流式漏字段 fail）、往返（自洽 pass / inverse boolean 搞反 fail）。

---

## 11. claude 即时修复（PR-1 顺带）

> 2026-06-11 更新：该即时修复路线已被 explicit bridge whitelist 收敛取代。
> 当前 prod 只允许 `anthropic_to_openai_chat` 与 `responses_to_chat` 两个跨协议
> bridge；`openai -> anthropic` 没有注册 bridge，provider 样例必须作为负例或后续设计，
> 不能作为可投产 binding 发布。

- **gateway（历史方案，已不作为当前 prod 正例）**：`SupportedPairs` 登记 `{InboundOpenAI, OutboundAnthropic}`（translator=`standard_to_anthropic`，formatter=openai，upstream parser=anthropic——4 组件均已存在）；加 `roundtrip_openai_anthropic` fixture；接精确诊断。
- **publisher（历史方案，已不作为当前 prod 正例）**：承载 claude 的 anthropic provider 增 binding accept `{Protocol: openai, OutboundProtocol: anthropic, Translator: standard_to_anthropic, CapabilityProfiles: [anthropic.messages.base, anthropic.messages.tools]}`。推送前，PR-1 的精确诊断明确告诉运维"差这条 accept"。

---

## 12. 对当前架构的冲击评估（结论：顺架构增量，无主链路/热路径改造）

本节逐元素结合现网代码判定：**是否对当前架构有冲击 / 能否仅靠"增加"接住。**

### 12.1 当前架构已具备"半张矩阵"——本方案是补全，不是异构引入

当前已是"声明驱动 + 责任链 + registry + 启动期闭集校验"形态，且**配对/字段校验骨架已存在**：

- `configsync.ValidateProviderProtocolBindingsRegistry`（启动期、closed-enum 校验）对每个 binding 已校验：
  - 入站协议 / 能力 / request_contract ∈ 闭集（`bindingspec.Is*`）；
  - `bindingspec.PathTemplate(outbound, capability, contract)` 存在 —— **outbound 端点完整性，已是配对完整性的一半**；
  - `bindingspec.LookupTranslator(inbound, outbound, capability, contract)` 存在且与 `TranslatorKey` 一致
    —— **这就是事实上的"SupportedPairs 请求翻译器"校验**；
  - capability contract（profiles / features / params / constraints / request_param_policy /
    **field_disposition via `IsFieldDispositionAction`**，行 200/208）全部对闭集校验。
- `cmd/gateway/provider_validate.go` 已是 warn-skip 流程（BUG-15）：失败 provider 不进路由集、surface 到 admindebug。

→ 结论：**矩阵脊梁与现有 `bindingspec` + `ValidateProviderProtocolBindingsRegistry` 同构**；本方案把"已存在的配对/字段闭集校验"补全到"完整"，不是另造一套。

### 12.2 逐元素冲击分级

| 元素 | 落点 | 冲击 | 依据现网代码 |
|---|---|---|---|
| `protocolcontract` 新包（cell/disposition/oracle 类型） | 新增 | **无** | 全新声明类型，不碰现有 |
| `Manifest` 闭集字段全集 | 新增 | **无（唯一全新数据）** | 今天无等价物——填空白 |
| `SupportedPairs` | 与 `bindingspec.LookupTranslator` 统一 | **无** | 不另起表，派生自现有（§2.6 note）|
| 配对完整性：补"formatter 对称 + fixture 覆盖" | 接进 `ValidateProviderProtocolBindingsRegistry` | **极小** | 同函数已做 translator/PathTemplate 校验，追加两条断言 |
| 完整性 / 流式自洽 / 往返 穷举 | 新增 `coverage_test` | **无** | 只读现有 registry/profile/convert/formatter |
| 启动期配对校验 | `provider_validate.go` | **极小** | 沿用 warn-skip 同模式 |
| `policy_filter` 精确诊断 | 充实现有 `FailureAttrs` | **极小** | `FailureAttrs` 已存在，加"可达协议并集" |
| `conformance` `RequiredPairCoverage` | `ValidationOptions` 扩字段 | **极小** | 加字段，向后兼容（仿 `RequiredProfileCoverage`）|
| round-trip oracle（嵌套/响应方向 diff） | `conformance/fixture.go` 加函数 | **小** | 在 `UnexplainedRemovedTopLevelFields` 旁加；嵌套 path 已有 `combinationFieldKnown` 先例 |
| `synthesize` Disposition + `DefaultPolicy` | 枚举追加 + 校验 | **小，含跨仓 ratchet** | 见 12.3 |
| `enum_table` 集中（finish_reason/stop_reason） | 收散落映射 | **中（机械重构）** | 触现有 formatter/sse；独立 PR，非阻塞 |
| converter 返回 `(body, dispositions)` / `go generate`（§11.1）| 热路径重构 | **大，但本方案不依赖** | 见 12.4 |

### 12.3 需协调/留意的两点（不是 break）

1. **`synthesize` 是跨仓 wire ratchet**：`binding.field_disposition.{request,response}` 的 action 值由
   `IsFieldDispositionAction` 校验、由 publisher 推送。新增 `synthesize` 需 gateway 先认、publisher 后推
   （旧配置不用该值 → 向后兼容的单向 ratchet，非破坏）。
2. **不与 `capabilityprofile` 构成第二字段存储**：矩阵作 **lens**——读 merged
   `EffectiveCapability.RequestFields/ResponseFields` + binding `FieldDisposition` 判完整性，**不另存一份** dispositions。
   仅"跨协议字段处置"（如 `parallel_tool_calls→disable_parallel_tool_use`，今天是 `convert/anthropic.go` 命令式代码、
   无声明存储）由矩阵新填——属填空白，非复制。

### 12.4 唯一真正的架构冲击——本方案刻意不依赖

§11.1（converter 返回 `(body, []FieldDisposition)`、消灭 `transport.go` 5 张手抄镜像表）是唯一动热路径、
爆炸半径大的重构，项目已决定"保留待排期"。**本方案用"声明态 disposition"判完整性（§4.1）、用 oracle 校验
"声明 == 实际字节"（§5），刻意绕开它。** `go generate` 骨架是其温和可选版，非必须、非阻塞。

### 12.5 结论

**在当前架构下，仅靠"增加 / 补全"即可接住，无主链路与热路径改造：**
① `protocolcontract` 新包（`Manifest` 是唯一全新数据；配对/字段处置闭集是**补全** `bindingspec`/`ValidateProviderProtocolBindingsRegistry` 既有校验）
② 三类穷举测试（纯只读）
③ `ValidateProviderProtocolBindingsRegistry` 追加两条断言（formatter 对称 + fixture 覆盖）
④ `policy_filter` 诊断充实
⑤ `conformance` 扩 `RequiredPairCoverage`
⑥ `IsFieldDispositionAction` 加 `synthesize`（跨仓 ratchet）。

唯一动热路径的重构（§11.1）本方案不依赖、且项目已缓做。**所以这是顺架构的增量接入，而非架构改造。**

---

## 附录 A. 适配义务全集（矩阵每个 cell 要背负的义务来源）

矩阵的 Channel × Disposition × Default × Oracle 必须覆盖以下全部义务，否则框不住。

**阶段 0 端点/可达**：端点→协议+contract 精确识别；配对可达性 + 精确诊断。
**阶段 1 decode（ChannelDecode）**：①不漏解析 ②结构/类型校验(malformed→400) ③值域校验 ④别名归一(max_tokens/max_completion_tokens) ⑤多态嵌套(content/tool_choice/system) ⑥未知字段处置(preserve-raw/reject/drop) ⑦协议私有字段保留(signature/native tools) ⑧身份边界(model bare-name、X-Session-ID vs body)。
**阶段 2 convert（ChannelRequest）**：①不错映射 ②重命名 ③结构重组(parts→blocks、system 提取) ④不无依据丢(必带 evidence) ⑤缺失补默认(synthesize+三态) ⑥不支持则拒 ⑦值约束/规整(param_policy、Kimi fixed) ⑧条件映射(parallel_tool_calls→disable_parallel_tool_use) ⑨工具名/ID sanitization 且可逆。
**阶段 3 parse（ChannelResponseNonstream/Error）**：①不漏解析 ②计费字段全取(cache/reasoning/vendor token extras) ③错误信封解析 ④vendor extras 保留 ⑤多态内容块 ⑥上游缺字段处置(usage fallback/finish_reason 推断) ⑦native 状态载体保留。
**阶段 4 format（ChannelResponseNonstream/Error）**：①不漏字段 ②不错反投影(stop_reason→finish_reason) ③不无依据丢 ④SDK 必现字段补默认(created/refusal:null/logprobs:null/stop_sequence) ⑤值域合法 ⑥结构重组 ⑦计费反投影 ⑧错误信封格式化 ⑨合成元字段(object/created/id/model)。
**阶段 5 stream（ChannelResponseStream）**：①事件类型映射 ②delta 累积 ③tool_call lifecycle ④final usage(保留/合成) ⑤终止帧映射 ⑥中断/断连分类 ⑦顺序保真 ⑧native passthrough 不二次封装 ⑨流式≡非流式自洽。
**横切（anywhere）**：证据可观测；可逆性(跨 stage 2↔4)；幂等/确定性；安全(不漏 key)；默认值来源合法(profile 驱动+evidence)；协议演进(version header);计费贯穿(parse 与 format 两端不丢/不重算);错误路径同等对待;多 binding 同 provider 各配对独立完整;准入==实现一致。
