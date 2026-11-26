# 2026-05-21 External Smoke Runbook

核对日期：2026-05-21

目的：把 `test/` 目录的外部 smoke 跑法固定下来，避免再依赖硬编码 URL、硬编码 Key、硬编码模型名。

## 1. 配置优先级

`test/` 脚本统一按以下优先级取配置：

1. 脚本 / pytest 命令行参数
2. 环境变量
3. 内置默认值（仅 `base_url=http://127.0.0.1:8080`、`timeout=90` 这类无风险默认）

统一环境变量：

- `GATEWAY_BASE_URL`
- `GATEWAY_API_KEY`
- `GATEWAY_OPENAI_MODEL`
- `GATEWAY_ANTHROPIC_MODEL`
- `GATEWAY_EMBEDDING_MODEL`
- `GATEWAY_GEMINI_MODEL`
- `GATEWAY_ZHIPU_MODEL`
- `GATEWAY_ZHIPU_CODING_MODEL`
- `GATEWAY_ZHIPU_EMBEDDING_MODEL`
- `GATEWAY_MODELS`
- `GATEWAY_TIMEOUT`
- `GATEWAY_ANTHROPIC_VERSION`
- `GATEWAY_EXPECT_LOGPROBS`
- `GATEWAY_EXPECT_TOP_LOGPROBS`

依赖：

```bash
pip install pytest requests
```

## 2. 外部 smoke：全量合同巡检

文件：`test/test_gateway_api.py`

覆盖目标：

- `POST /v1/chat/completions`
- `POST /v1/responses`
- `POST /v1/messages`
- `POST /v1/messages/count_tokens`
- `POST /v1/embeddings`
- `POST /v1/rerank`
- `GET /v1/models`
- `GET /live`
- `GET /ready`
- `GET /health`
- 可选：`POST /v1beta/models/{model}:generateContent`
- 可选：`POST /api/paas/v4/chat/completions`
- 可选：`POST /api/coding/paas/v4/chat/completions`
- 可选：`POST /api/paas/v4/embeddings`

全量跑：

```bash
python3 test/test_gateway_api.py -v \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --openai-model your-openai-alias \
  --anthropic-model your-anthropic-alias \
  --embedding-model your-embedding-alias
```

只跑 OpenAI 合同：

```bash
python3 test/test_gateway_api.py -v -k openai \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --openai-model your-openai-alias
```

只跑“合同优先、尽量排除模型能力因素”的检查：

```bash
python3 test/test_gateway_api.py -v -m "contract and not capability" \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --openai-model your-openai-alias \
  --anthropic-model your-anthropic-alias \
  --embedding-model your-openai-embedding-alias
```

只跑 Anthropic 合同：

```bash
python3 test/test_gateway_api.py -v -k anthropic \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --anthropic-model your-anthropic-alias
```

只跑 probes / models / rerank：

```bash
python3 test/test_gateway_api.py -v -k surface \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx
```

可选原生入口：

```bash
python3 test/test_gateway_api.py -v -k gemini \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --gemini-model your-gemini-alias

python3 test/test_gateway_api.py -v -k zhipu \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --zhipu-model your-zhipu-alias

python3 test/test_gateway_api.py -v -k coding \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --zhipu-coding-model your-zhipu-coding-alias

python3 test/test_gateway_api.py -v -k embeddings \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --embedding-model your-openai-embedding-alias \
  --zhipu-embedding-model your-zhipu-embedding-alias

python3 test/test_gateway_api.py -v -k stream \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --openai-model your-openai-alias \
  --anthropic-model your-anthropic-alias \
  --gemini-model your-gemini-alias \
  --zhipu-model your-zhipu-chat-alias \
  --zhipu-coding-model your-zhipu-coding-alias
```

环境变量方式等价，例如：

```bash
export GATEWAY_BASE_URL=http://127.0.0.1:8080
export GATEWAY_API_KEY=rk-xxx
export GATEWAY_OPENAI_MODEL=your-openai-alias
export GATEWAY_ANTHROPIC_MODEL=your-anthropic-alias
export GATEWAY_EMBEDDING_MODEL=your-openai-embedding-alias
python3 test/test_gateway_api.py -v
```

### 2.1 skipped 的语义

这里的 skip 不再表示“作者偷懒没写”，而是明确区分以下几类环境性因素：

- 上游无可用 provider：`no_available_provider`
- 熔断：`provider_circuit_open`
- 上游不可达：`upstream_unavailable`
- 上游超时：`upstream_timeout`
- 配额 / 余额 / 限流：`quota_exceeded` / `balance_depleted` / `rate_limit_exceeded`
- 当前模型未配置：如未提供 `--embedding-model`
- 当前模型能力不支持：如 `logprobs`、`top_logprobs`

也就是说：

- `failed` 更偏向网关合同问题或返回合同异常
- `skipped` 更偏向环境问题、模型能力问题或本轮未配置该入口所需模型

补充：

- `contract` 标记表示该用例主要在看 gateway 合同
- `capability` 标记表示该用例明显受真实模型能力影响
- 若你想先看“纯合同”信号，优先跑 `-m "contract and not capability"`
- 若你想连能力相关行为一起摸一遍，再跑完整全量
- 对 streaming 用例，外部 smoke 现在会实际解析 SSE `data:` 帧，而不只是做字符串 contains

## 3. 模型连通性巡检

文件：`test/connectivity_test.py`

用途：

- 按模型批量巡检 `/v1/chat/completions` 可用性
- 输出每个模型的 JSON 结果文件
- 适合确认“哪些模型现在能通，哪些是鉴权 / 超时 / 限流 / 配额问题”

跑多个模型：

```bash
python3 test/connectivity_test.py \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --models gpt-4.1,claude-3-5-sonnet
```

只跑一个模型：

```bash
python3 test/connectivity_test.py \
  --base-url http://127.0.0.1:8080 \
  --api-key rk-xxx \
  --models gpt-4.1
```

结果文件：

- `connectivity_result_<model>.json`

也支持环境变量方式：

```bash
export GATEWAY_BASE_URL=http://127.0.0.1:8080
export GATEWAY_API_KEY=rk-xxx
export GATEWAY_MODELS=gpt-4.1,claude-3-5-sonnet
python3 test/connectivity_test.py
```

## 4. Go 合同测试

外部 smoke 之前，建议先跑 Go 核心合同：

```bash
go test -count=1 ./internal/upstream ./internal/e2e
```

作用：

- 先确认 gateway 的路径、Header、Request body、Response body、Streaming event 合同没有本地回归
- 再用 `test/` 外部 smoke 区分真实环境问题与纯代码回归
