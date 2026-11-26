主要发现



&#x20; 1. dispatch 到 forwarder 的契约设计有根问题，当前并不满足实施计划里“可扩展 + 易测试 + Fallback 可演进”的要求。

&#x20;    Dispatcher.Dispatch 在调用一次转发后直接 return，自己也明确注释“无法判断 success vs failure”，这意味着后续真正做换 Key、换 Provider、换模型时，主流程没

&#x20;    有一个可判断的结果对象，Fallback 很难做对，也很难单测失败分支。

&#x20;    参考：/mnt/d/github/tokenplatform-gateway/internal/dispatch/dispatch.go:139 /mnt/d/github/tokenplatform-gateway/internal/dispatch/dispatch.go:149 /mnt/

&#x20;    d/github/tokenplatform-gateway/internal/dispatch/forwarder.go:31

&#x20; 2. 请求 ID 在接入层和业务上下文里生成了两套，破坏了全链路追踪，这不符合你计划里“全链路 ID + Access Log + 可观测性”的设计目标。

&#x20;    中间件生成一个 X-Request-ID，而 DecodeCompletionRequest 又新建了一个 RequestContext.RequestID。结果是客户端看到的 ID、日志里的 ID、上游转发带过去的 ID

&#x20;    可能不是同一个。

&#x20;    参考：/mnt/d/github/tokenplatform-gateway/internal/ingress/middleware.go:15 /mnt/d/github/tokenplatform-gateway/internal/ingress/middleware.go:21 /mnt/

&#x20;    d/github/tokenplatform-gateway/internal/ingress/decoder.go:42 /mnt/d/github/tokenplatform-gateway/internal/dispatch/forwarder.go:43 /mnt/d/github/

&#x20;    tokenplatform-gateway/internal/dispatch/forwarder.go:61

&#x20; 3. 请求体大小控制的实现不满足接口契约，chunked 或未知 Content-Length 的超大请求会被误判成 400 invalid\_json，而不是 413 payload\_too\_large。

&#x20;    中间件虽然包了 MaxBytesReader，但解码时把 io.ReadAll 的所有错误都统一映射成了 ErrInvalidJSON。这会直接影响压测、恶意流量防护和接口对接体验。

&#x20;    参考：/mnt/d/github/tokenplatform-gateway/internal/ingress/middleware.go:46 /mnt/d/github/tokenplatform-gateway/internal/ingress/middleware.go:50 /mnt/

&#x20;    d/github/tokenplatform-gateway/internal/ingress/decoder.go:19 /mnt/d/github/tokenplatform-gateway/internal/ingress/decoder.go:21

&#x20; 4. 当前包边界不符合编码实施计划里的单一职责、职责内聚和依赖倒置要求。

&#x20;    dispatch 里混了路由选择、转发、SSE、预算检查；同时上层业务包直接依赖 infra.Config / infra.RedisClient。这和你计划里要求的“按职责拆包”“上层依赖接口、不

&#x20;    依赖具体基础设施”是冲突的。

&#x20;    参考：/mnt/d/github/tokenplatform-gateway/internal/dispatch/dispatch.go:1 /mnt/d/github/tokenplatform-gateway/internal/dispatch/forwarder.go:10 /mnt/d/

&#x20;    github/tokenplatform-gateway/internal/dispatch/budget\_checker.go:9 /mnt/d/github/tokenplatform-gateway/internal/ingress/server.go:8 /mnt/d/github/

&#x20;    tokenplatform-gateway/cmd/gateway/main.go:47

&#x20; 5. 面向高并发的并发安全还不够，HealthFilter 未来一旦接上健康探测协程，会有竞态风险。

&#x20;    当前 unhealthy map 没有任何同步保护。只要后面 runtime health prober 在后台改状态，dispatch 并发读写就会出 race。

&#x20;    参考：/mnt/d/github/tokenplatform-gateway/internal/dispatch/dispatch.go:207 /mnt/d/github/tokenplatform-gateway/internal/dispatch/dispatch.go:217 /mnt/

&#x20;    d/github/tokenplatform-gateway/internal/dispatch/dispatch.go:228

&#x20; 6. SSE 实现离“高性能/高并发正式支持”还有距离。

&#x20;    问题包括：先 WriteHeader 再检查 Flusher，出错时无法再正确返回标准错误；Scanner 有 token 上限，且循环结束后没检查 scanner.Err()；first\_token\_timeout\_ms

&#x20;    配置存在但未使用。

&#x20;    参考：/mnt/d/github/tokenplatform-gateway/internal/dispatch/sse.go:44 /mnt/d/github/tokenplatform-gateway/internal/dispatch/sse.go:46 /mnt/d/github/

&#x20;    tokenplatform-gateway/internal/dispatch/sse.go:52 /mnt/d/github/tokenplatform-gateway/internal/infra/config.go:32



&#x20; 对照编码实施计划的结论



&#x20; 结论是：部分符合，但还不能说达到实施计划里的编码规范和设计原则门槛。



&#x20; 符合的部分：



&#x20; - 有接口意识，AdmissionChecker、CandidateFilter、ModelSelector、KeySelector 这些点是对的。

&#x20; 不符合或只做到一半的部分：



&#x20; - 单一职责/职责内聚：不符合，dispatch 仍然是大杂烩。

&#x20; - 依赖倒置：不符合，业务层直接依赖 infra。

&#x20; - 开闭原则：部分符合，选择器/检查器可扩展，但主调度和转发结果契约不可扩展。

&#x20; - 高性能/高并发：目前只够“迭代 1 最小链路验证”，还谈不上高并发就绪。

&#x20; - 易测试：中等，单元测试有基础，但由于直接写 ResponseWriter，失败分支和 fallback 分支很难做干净测试。



&#x20; 架构判断



&#x20; 如果只问“迭代 1 最小转发链路能不能作为起步代码”，可以。

&#x20; 如果问“这版是否已经是后续多 Provider、多协议、Fallback、SSE、预算联动的合格基线”，答案是否定的。



&#x20; 最核心的原因有两个：



&#x20; - 主调度没有稳定的结果对象，后续能力会越来越难接。

&#x20; - 包边界还没按你冻结过的设计拆开，后面迭代会持续互相污染。



&#x20; 建议的下一步



&#x20; 1. 先重构 dispatch -> routing/providerctrl/upstream/dispatch 的边界，再继续叠功能。

&#x20; 2. 把 Forward/ForwardSSE 改成返回结构化结果，不要直接让调度层失明。

&#x20; 3. 统一 request id 来源，只保留一套。

&#x20; 4. 修正 body size 和 SSE 的协议边界问题，再做后续压测。

&#x20; 5. 把 infra.Config 从业务包依赖里拿掉，改成 bootstrap 注入。



&#x20; 这次审查没有跑 go test ./...，因为当前环境里没有 go 命令，结论基于静态代码审查。

&#x20; 如果你要，我下一步可以直接给你出一版“网关迭代 2 前必须完成的重构清单”，按优先级列成可执行事项。



────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────





› 问题4 中如果是你去设计，你打算怎么设计？你知道他为啥这么写么





• 知道个大概，但这是基于代码的推断，不是他本人确认。



&#x20; 他现在这么写，通常是这几个原因：



&#x20; - 先求跑通纵向切片。你们的迭代 1 目标本来就是“最小转发链路”，所以把路由、转发、SSE、预算检查先堆在一个包里，开发最快。

&#x20; - 当前真实复杂度还没 fully 落地。现在 /mnt/d/github/tokenplatform-gateway/cmd/gateway/main.go:27 里还是单 Provider、单模型、单 Key，dispatch 看起来复杂，

&#x20;   但实际上很多分支还没真的接起来。

&#x20; - 他在避免“过早抽象”。如果一开始就拆很多包、很多接口，容易把迭代 1 写成框架工程，而不是能跑的网关。

&#x20; - 还有一个很现实的原因：ResponseWriter 直写模型，会天然把调度、转发、SSE 绑在一起，所以代码就容易收敛到一个 dispatch 包。



&#x20; 所以，这种写法我能理解，但它只适合“起跑阶段”。

&#x20; 问题不在于他现在这么写，而在于如果接下来还沿着这个结构继续叠多 Provider、多协议、Fallback、预算联动，就会很快失控。



&#x20; 如果是我来设计，我会这样拆



&#x20; 核心原则不是“按技术点拆”，而是“按变化原因拆”。



&#x20; 1. dispatch

&#x20;    作用：只做调度编排和 fallback 状态机。

&#x20;    它只负责：



&#x20; - 拿到候选尝试计划

&#x20; - 循环尝试

&#x20; - 判断是否需要 fallback

&#x20; - 汇总最终结果



&#x20; 它不负责：



&#x20; - 选路细节

&#x20; - 预算判断细节

&#x20; - HTTP 转发细节

&#x20; - 协议转换细节



&#x20; 2. routing

&#x20;    作用：解决“发给谁”。

&#x20;    包含：



&#x20; - model normalize

&#x20; - candidate filter

&#x20; - provider/model/key selection

&#x20; - attempt plan 生成



&#x20; 3. providerctrl

&#x20;    作用：解决“当前能不能发”。

&#x20;    包含：



&#x20; - provider 限流

&#x20; - budget gate

&#x20; - health gate

&#x20; - circuit breaker



&#x20; 4. upstream/adapter

&#x20;    作用：解决“怎么把平台标准请求转成各上游协议”。

&#x20;    包含：



&#x20; - OpenAI adapter

&#x20; - Anthropic adapter

&#x20; - Gemini adapter



&#x20; 5. upstream/transport

&#x20;    作用：解决“怎么发出去、怎么收回来”。

&#x20;    包含：



&#x20; - HTTP forwarder

&#x20; - SSE streaming

&#x20; - retry

&#x20; - timeout control



&#x20; 我会定的最小接口



&#x20; type Planner interface {

&#x20;     Plan(ctx context.Context, rc \*model.RequestContext) (\[]AttemptPlan, error)

&#x20; }



&#x20; type ProviderGate interface {

&#x20;     Check(ctx context.Context, attempt AttemptPlan, rc \*model.RequestContext) error

&#x20; }



&#x20; type Adapter interface {

&#x20;     BuildRequest(ctx context.Context, attempt AttemptPlan, rc \*model.RequestContext) (\*http.Request, error)

&#x20;     ParseError(resp \*http.Response) error

&#x20;     Name() string

&#x20; }



&#x20; type Transport interface {

&#x20;     Do(ctx context.Context, req \*http.Request) (\*UpstreamResult, error)

&#x20;     Stream(ctx context.Context, req \*http.Request, w http.ResponseWriter) (\*UpstreamResult, error)

&#x20; }



&#x20; type Dispatcher interface {

&#x20;     Dispatch(w http.ResponseWriter, r \*http.Request, rc \*model.RequestContext)

&#x20; }



&#x20; 其中 AttemptPlan 是关键，建议长这样：



&#x20; type AttemptPlan struct {

&#x20;     ProviderID    string

&#x20;     KeyID         string

&#x20;     BaseURL       string

&#x20;     UpstreamModel string

&#x20;     Protocol      string

&#x20;     Priority      int

&#x20; }



&#x20; 这样好处很直接：



&#x20; - 路由层只产出 AttemptPlan

&#x20; - 供应商控制层只判断这个 plan 能不能发

&#x20; - adapter 只关心这个 plan 怎么转协议

&#x20; - transport 只关心怎么发

&#x20; - dispatch 只关心失败后切下一个



&#x20; 依赖方向我会强制锁死



&#x20; 只能这样依赖：



&#x20; - main/bootstrap -> ingress/auth/dispatch/routing/providerctrl/upstream/response

&#x20; - dispatch -> routing/providerctrl/upstream

&#x20; - upstream -> model

&#x20; - routing -> model

&#x20; - providerctrl -> model

&#x20; - 业务层不直接 import infra 的具体实现



&#x20; 你现在的问题是像 /mnt/d/github/tokenplatform-gateway/internal/dispatch/dispatch.go:8、/mnt/d/github/tokenplatform-gateway/internal/dispatch/

&#x20; forwarder.go:10、/mnt/d/github/tokenplatform-gateway/internal/dispatch/budget\_checker.go:9 这种，业务包直接咬了 infra。

&#x20; 这会导致以后你换 Redis/Kafka/配置来源时，业务层被一起拖着改。



&#x20; 我会怎么处理配置注入



&#x20; 不是让每个包拿 \*infra.Config，而是启动时就拆干净：



&#x20; type ForwarderOptions struct {

&#x20;     TimeoutMs           int

&#x20;     StreamTimeoutMs     int

&#x20;     FirstTokenTimeoutMs int

&#x20; }



&#x20; type BudgetOptions struct {

&#x20;     AlertThreshold float64

&#x20; }



&#x20; main 负责把 YAML 配置转成这些 options，然后注入给各模块。

&#x20; 这样业务层依赖的是稳定的业务配置，不是基础设施包。



&#x20; 为什么我不建议他继续按当前方式写



&#x20; 因为当前结构有一个很危险的信号：

&#x20; 后续能力已经提前长进 dispatch 里了，比如 /mnt/d/github/tokenplatform-gateway/internal/dispatch/budget\_checker.go:1，但真正的调度主流程还没把这些能力编排成

&#x20; 一个稳定协议。

&#x20; 这说明他现在不是“故意做一个收敛的最小实现”，而是在“边写最小链路，边把未来能力往一个包里加”。这种方式最容易把 dispatch 写成总垃圾桶。



&#x20; 所以我对他写法的判断



&#x20; - 对“迭代 1 快速跑通”来说，这个写法可以理解。

&#x20; - 对“作为后续正式架构基线”来说，不合格。

&#x20; - 不是他写错了，而是他停留在“起步结构”太久了。



&#x20; 如果你现在要我给建议



&#x20; 最合适的做法不是大重写，而是做一次“受控拆包”：



&#x20; 1. 先把 budget\_checker.go、forwarder.go、sse.go 从 dispatch 挪出去。

&#x20; 2. 再把 dispatch 改成只消费 AttemptPlan 和 UpstreamResult。

&#x20; 3. 最后再引入真正的 fallback 结果判定。



&#x20; 这样改动最小，但收益最大。



