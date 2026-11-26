# SDK 兼容性测试项目设计文档

**日期**：2026-04-28  
**项目**：`tokenplatform-sdk-compat`（新独立 repo）  
**目标**：验证企业网关对各主流模型厂商 SDK、Agent 框架、CLI 工具的协议兼容性  
**测试性质**：功能兼容性验证，非压测

---

## 1. 背景与目标

企业网关统一代理 9 家模型厂商的 API，对外暴露三种入站协议（OpenAI 兼容 / Anthropic / Gemini）。本测试项目验证：

1. **SDK 兼容**：各厂商官方 SDK 以网关地址 + `tk-xxx` Key 调用，行为与直连厂商一致
2. **Agent 框架兼容**：LangChain、LangGraph 等框架通过网关正常运行
3. **CLI 工具兼容**：用户将 Claude Code、Codex、Hermes 底层 URL/Key 替换为网关后可正常使用
4. **OpenClaw 兼容**：OpenClaw daemon 以网关为 LLM 后端，45 个模型全部可用

---

## 2. 厂商与模型矩阵（9 家 × 5 模型 = 45 个）

| 厂商 | 逻辑模型 ID（网关路由用） | 入站协议 |
|------|--------------------------|---------|
| **OpenAI** | `openai/gpt-5.5` `openai/gpt-5.4` `openai/gpt-5.4-mini` `openai/gpt-5.4-nano` `openai/gpt-4.1` | OpenAI compat |
| **Anthropic** | `anthropic/claude-opus-4-7` `anthropic/claude-sonnet-4-6` `anthropic/claude-haiku-4-5` `anthropic/claude-opus-4-6` `anthropic/claude-sonnet-4-5` | Anthropic Messages |
| **DeepSeek** | `deepseek/deepseek-v4-flash` `deepseek/deepseek-v4-pro` `deepseek/deepseek-chat` `deepseek/deepseek-reasoner` `deepseek/DeepSeek-R1` | OpenAI compat |
| **Kimi / Moonshot** | `kimi/kimi-k2.6` `kimi/kimi-k2.5` `kimi/kimi-k2-0905-preview` `kimi/kimi-k2-thinking` `kimi/kimi-k2-thinking-turbo` | OpenAI compat |
| **ZhiPu GLM** | `zhipu/GLM-5.1` `zhipu/GLM-5` `zhipu/GLM-5-Turbo` `zhipu/GLM-4.7` `zhipu/GLM-4.6` | OpenAI compat |
| **MiniMax** | `minimax/MiniMax-M2.7` `minimax/MiniMax-M2.7-highspeed` `minimax/MiniMax-M2.5` `minimax/MiniMax-M2.5-highspeed` `minimax/MiniMax-M2.1` | OpenAI compat |
| **Qwen / 阿里** | `qwen/qwen3.6-max-preview` `qwen/qwen3-max` `qwen/qwen3.6-plus` `qwen/qwen3.6-flash` `qwen/qwen-plus` | OpenAI compat |
| **Hunyuan / 腾讯** | `hunyuan/HY-2.0-Think` `hunyuan/HY-2.0-Instruct` `hunyuan/hunyuan-t1-latest` `hunyuan/hunyuan-turbos-latest` `hunyuan/HY-Vision-1.5` | OpenAI compat |
| **Doubao / 字节** | `doubao/Doubao-Seed-2.0-pro` `doubao/Doubao-Seed-2.0-Code` `doubao/Doubao-Seed-2.0-lite` `doubao/Doubao-Seed-2.0-mini` `doubao/Doubao-Seedance-2.0`★ | OpenAI compat |

> Anthropic 使用 `/v1/messages` 入站；其余 8 家均通过 `/v1/chat/completions` 入站。  
> ★ Doubao-Seedance-2.0 为视频生成模型，接口形式不同，seed_redis.py 写入配置但所有 chat 类测试自动 skip。

---

## 3. 部署架构（三层分离）

```
宿主机 (Windows 11)
├── pytest runner + virtualenv          ← 所有测试的调度入口
├── Python 库（openai/anthropic/langchain/langgraph）
├── 网关 :8080                          ← make run，开发期热重启
└── Redis :6379                         ← docker compose（网关项目已有）

Docker 容器（仅 CLI 工具和 Daemon）
├── claude-code:latest    docker run --rm，每次测试独立容器
├── codex:latest          docker run --rm
├── hermes:latest         docker run --rm
└── openclaw（compose service，持久）    ← 暴露 :18789
        openclaw.json 通过 volume 挂载注入 45 个 provider + agent 配置
```

**网关地址约定**：Docker 容器内使用 `http://host.docker.internal:8080`；宿主机 pytest 使用 `http://localhost:8080`。

---

## 4. 项目目录结构

```
tokenplatform-sdk-compat/
│
├── setup/
│   ├── seed_redis.py          # 一键写入 Redis（读 .env，写全部 9 家 × 5 模型数据）
│   └── seed_config.yaml       # 厂商静态参数（base_url、upstream_model、auth_type）
│
├── docker/
│   ├── claude-code/
│   │   └── Dockerfile         # Claude Code CLI 镜像
│   ├── codex/
│   │   └── Dockerfile         # OpenAI Codex CLI 镜像
│   ├── hermes/
│   │   └── Dockerfile         # Hermes Agent CLI 镜像
│   └── openclaw/
│       ├── Dockerfile         # OpenClaw daemon 镜像
│       └── openclaw.json.tpl  # 45 provider/agent 配置模板（seed 时渲染）
│
├── docker-compose.yml         # 仅 OpenClaw daemon（Redis 由网关项目提供）
│
├── tests/
│   ├── conftest.py            # 全局 fixture：GATEWAY_URL、GATEWAY_API_KEY
│   │
│   │  ── Tier 1：Python SDK（直接 import）─────────────────────────────
│   ├── openai/
│   │   ├── conftest.py        # client fixture + models 参数化（5 个）
│   │   ├── test_chat.py       # 非流式 + 流式
│   │   ├── test_tools.py      # Function Calling 两轮
│   │   ├── test_json_mode.py  # response_format=json_object
│   │   └── test_streaming_tools.py
│   ├── anthropic/
│   │   ├── conftest.py        # anthropic.Anthropic(base_url=gw)，5 个模型
│   │   ├── test_chat.py
│   │   ├── test_tools.py
│   │   └── test_streaming_tools.py
│   ├── deepseek/
│   ├── kimi/
│   ├── zhipu/
│   ├── minimax/
│   ├── qwen/
│   ├── hunyuan/
│   └── doubao/
│       # 以上 7 家：同 openai 结构，openai SDK 调网关，model="vendor/model-name"
│       # 按厂商能力在 conftest.py 中声明 SKIP_TOOLS / SKIP_JSON_MODE 标志
│   │
│   │  ── Tier 1：Agent 框架（Python 库直接 import）──────────────────────
│   └── agents/
│       ├── langchain/
│       │   ├── conftest.py        # ChatOpenAI/ChatAnthropic(base_url=gw)，全 45 模型参数化
│       │   ├── test_chat_models.py    # .invoke() 基础调用  ×45
│       │   ├── test_lcel_chain.py     # prompt | llm | parser  ×45
│       │   └── test_tool_agent.py     # AgentExecutor + tools  ×45
│       ├── langgraph/
│       │   ├── conftest.py            # 全 45 模型
│       │   ├── test_react_agent.py    # create_react_agent  ×45
│       │   └── test_tool_node.py      # ToolNode + LLM loop  ×45
│       │
│       │  ── Tier 2：CLI 工具（docker run --rm subprocess）──────────────
│       ├── claude_code/
│       │   ├── conftest.py        # docker_run helper + ANTHROPIC_BASE_URL=host.docker.internal:8080
│       │   │                      # 仅 5 个 Anthropic 模型
│       │   ├── test_basic.py      # claude -p "reply: gateway ok"  ×5
│       │   └── test_tool_use.py   # claude -p "用 tool 查天气"  ×5
│       ├── codex/
│       │   ├── conftest.py        # OPENAI_BASE_URL=host.docker.internal:8080，5 个 OpenAI 模型
│       │   ├── test_basic.py      # codex "say: gateway ok"  ×5
│       │   └── test_code_task.py  # codex coding task  ×5
│       ├── hermes/
│       │   ├── conftest.py        # docker run --rm，挂载临时 config.yaml
│       │   │                      # 全 45 模型（provider: custom, base_url: gw）
│       │   ├── test_basic.py      # hermes chat -q "say ok" --model custom/<m>  ×45
│       │   └── test_tool_use.py   # hermes chat -q "用 tool 查天气"  ×45
│       │
│       │  ── Tier 3：OpenClaw Daemon（Docker Compose + Python SDK）──────
│       └── openclaw/
│           ├── conftest.py        # session fixture:
│           │                      #   1. 渲染 openclaw.json（45 agents）
│           │                      #   2. docker compose up openclaw
│           │                      #   3. OpenClawClient.connect() → 注入 client
│           │                      #   4. teardown: docker compose down
│           ├── test_basic.py      # await agent.execute("say ok")  ×45
│           └── test_tool_use.py   # await agent.execute("用 tool 查天气")  ×45
│
├── .env.example
├── requirements.txt
├── pytest.ini
└── README.md
```

---

## 5. 前置数据准备（seed_redis.py）

测试前必须运行一次，向网关 Redis 写入：

| Redis Key | 内容 | 条数 |
|-----------|------|-----|
| `gw:providers` | 9 家厂商 base_url / auth_type | 9 |
| `gw:model_catalog` | 模型元信息（capabilities / context_window） | 45 |
| `gw:routes` | 逻辑模型 → provider 路由 | 45 |
| `gw:keypool` | 厂商真实 API Key（field=`{account}:{model}`） | 45 |
| `gw:keymeta` | 测试用网关 Key hash（HMAC(tk-test-001)） | 1 |
| `gw:platform:config` | 超时 / 限流默认值 | 1 |
| `gw:security:policy` | 空（允许全部） | 1 |

`seed_redis.py` 读取 `.env` 里的厂商 API Key，写入 `gw:keypool`；测试文件本身只用 `GATEWAY_API_KEY`，不接触厂商 Key。

---

## 6. 环境变量（.env.example）

```bash
# ── 网关 ──────────────────────────────────────────────────────
GATEWAY_BASE_URL=http://localhost:8080
GATEWAY_API_KEY=tk-test-001
GATEWAY_HMAC_SECRET=<与网关 GATEWAY_HMAC_SECRET 一致，seed 时算 hash 用>
REDIS_ADDR=127.0.0.1:6379

# ── 厂商上游 Key（仅 seed_redis.py 使用，写入 gw:keypool 后测试不再需要）──
OPENAI_API_KEY=sk-...
ANTHROPIC_API_KEY=sk-ant-...
DEEPSEEK_API_KEY=sk-...
KIMI_API_KEY=sk-...
QWEN_API_KEY=sk-...
HUNYUAN_API_KEY=...
DOUBAO_API_KEY=...
ZHIPU_API_KEY=...
MINIMAX_API_KEY=...
```

---

## 7. 各层测试详情

### 7.1 SDK 测试（Tier 1，9 厂商）

每个厂商目录的 `conftest.py` 声明：
- `client` fixture：openai SDK（`base_url=gw, api_key=tk-xxx`）或 anthropic SDK
- `model` fixture：`pytest.fixture(params=[...5 个模型...])`
- 能力标志：`SUPPORTS_TOOLS`、`SUPPORTS_JSON_MODE`、`SUPPORTS_STREAMING_TOOLS`（False 则 `pytest.mark.skip`）

**各厂商能力矩阵（基于各厂商官方文档，2026-04-28 查证）**：

| 厂商 | Tools | JSON Mode | Streaming Tools | 特殊模型例外 |
|------|-------|-----------|----------------|-------------|
| OpenAI | ✅ | ✅ | ✅ | 无 |
| Anthropic | ✅ | ✅ | ✅ | JSON mode 用 `betas=["json-mode"]` |
| DeepSeek | ✅ | ✅ | ✅ | `deepseek-reasoner` / `DeepSeek-R1` SKIP_TOOLS（推理模型不支持） |
| Kimi | ✅ | ✅ | ✅ | `kimi-k2-thinking` / `kimi-k2-thinking-turbo` SKIP_TOOLS（推理模型） |
| ZhiPu | ✅ | ✅ | ✅ | 工具调用准确率 86.7%，全功能 |
| MiniMax | ✅ | ✅ | ✅ | JSON 格式正确率 98.6%，全功能 |
| Qwen | ✅ | ✅ | ✅ | 无 |
| Hunyuan | ✅ | ⚠️ | ⚠️ | `HY-Vision-1.5` SKIP_TOOLS；JSON Mode 官方文档未明确列出，实测后补 |
| Doubao | ✅ | ✅ | ✅ | `Doubao-Seedance-2.0` SKIP_ALL（视频模型） |

> ⚠️ 仅剩 Hunyuan JSON Mode / Streaming Tools 两项需实测验证。其余均来自官方文档明确说明。

**test_chat.py**：非流式断言 `choices[0].message.content` 非空；流式逐 chunk 收集，断言最终文本非空。

**test_tools.py**（Function Calling 两轮）：
1. Turn 1：发"北京今天天气？"，断言 `finish_reason=="tool_calls"`，`tool_calls[0].function.name=="get_weather"`
2. Turn 2：注入 tool result，断言 `finish_reason=="stop"`，回复含温度信息

**test_json_mode.py**：`response_format={"type":"json_object"}`，断言 `json.loads(content)` 不报错，含预期字段。

**test_streaming_tools.py**：`stream=True` + tools，收集所有 delta，拼装 `tool_calls`，断言 name/arguments 完整。

### 7.2 LangChain / LangGraph（Tier 1，全 45 模型）

`conftest.py` 中：
- OpenAI 兼容 8 家：`ChatOpenAI(base_url=gw, api_key=tk-xxx, model="vendor/model")`
- Anthropic：`ChatAnthropic(base_url=gw, api_key=tk-xxx, model="...")`

**test_tool_agent.py**：定义 `get_weather` tool，AgentExecutor 跑两轮，断言返回含城市温度。

**test_react_agent.py**（LangGraph）：`create_react_agent(llm, [weather_tool])`，`graph.invoke({"messages": [...]})`，断言最终 message 含答案。

### 7.3 Claude Code / Codex CLI（Tier 2）

```python
# tests/agents/claude_code/conftest.py
DOCKER_IMAGE = "claude-code:latest"
GATEWAY_DOCKER_URL = "http://host.docker.internal:8080"

@pytest.fixture
def run_claude(gateway_key):
    def _run(prompt, model):
        return subprocess.run([
            "docker", "run", "--rm",
            "-e", f"ANTHROPIC_BASE_URL={GATEWAY_DOCKER_URL}",
            "-e", f"ANTHROPIC_API_KEY={gateway_key}",
            "-e", f"ANTHROPIC_MODEL={model}",
            DOCKER_IMAGE,
            "claude", "-p", prompt
        ], capture_output=True, text=True, timeout=120)
    return _run
```

断言：`returncode == 0`，`stdout` 含预期关键词。

### 7.4 Hermes（Tier 2，全 45 模型）

每次测试用临时目录隔离配置：

```python
@pytest.fixture
def run_hermes(tmp_path, gateway_key, model):
    config = {
        "model": {
            "default": model,
            "provider": "custom",
            "base_url": f"{GATEWAY_DOCKER_URL}/v1",
            "api_key": gateway_key
        }
    }
    cfg_file = tmp_path / "config.yaml"
    cfg_file.write_text(yaml.dump(config))
    
    def _run(prompt):
        return subprocess.run([
            "docker", "run", "--rm",
            "-v", f"{tmp_path}:/root/.hermes",
            DOCKER_IMAGE,
            "hermes", "chat", "-q", prompt
        ], capture_output=True, text=True, timeout=120)
    return _run
```

### 7.5 OpenClaw（Tier 3，全 45 模型）

```python
# tests/agents/openclaw/conftest.py
@pytest.fixture(scope="session")
async def openclaw_client(tmp_path_factory):
    cfg_dir = tmp_path_factory.mktemp("openclaw")
    # 渲染 openclaw.json：45 个 provider + 45 个 named agent
    render_openclaw_config(cfg_dir, GATEWAY_DOCKER_URL, GATEWAY_KEY, ALL_MODELS)
    
    subprocess.run(["docker", "compose", "up", "-d", "openclaw"], check=True)
    time.sleep(5)  # 等待 daemon 就绪
    
    async with OpenClawClient.connect(
        gateway_ws_url="ws://localhost:18789/gateway"
    ) as client:
        yield client
    
    subprocess.run(["docker", "compose", "down", "openclaw"])
```

每个模型对应一个 named agent（如 `deepseek-v4-flash-agent`），测试：
```python
async def test_basic(openclaw_client, model):
    agent_name = model.replace("/", "-") + "-agent"
    agent = openclaw_client.get_agent(agent_name)
    result = await agent.execute("Reply with exactly: gateway ok")
    assert "gateway ok" in result.content.lower()
```

---

## 8. Docker 镜像说明

| 镜像 | 基础 | 安装内容 |
|------|------|---------|
| `claude-code:latest` | node:22-slim | `npm install -g @anthropic-ai/claude-code` |
| `codex:latest` | node:22-slim | `npm install -g @openai/codex` |
| `hermes:latest` | python:3.11-slim | `pip install hermes-agent[all]` |
| `openclaw:latest` | node:22-slim | openclaw + 依赖 |

---

## 9. 测试规模汇总

| 测试层 | 工具 | 模型覆盖 | 用例数（估算） |
|--------|------|---------|--------------|
| SDK | openai / anthropic / 7 家 OpenAI compat | 9 × 5 | ~160 |
| Python 框架 | LangChain + LangGraph | 45 | ~225 |
| CLI | Claude Code + Codex | 5 + 5 | ~20 |
| CLI | Hermes | 45 | ~90 |
| Daemon+SDK | OpenClaw | 45 | ~90 |
| **合计** | | | **~585** |

---

## 10. 运行流程

```bash
# 1. 前置：启动网关和 Redis
cd D:/github/tokenplatform-gateway
docker compose up -d          # Redis
make run                       # 网关 :8080

# 2. 初始化 Redis 测试数据（一次）
cd D:/github/tokenplatform-sdk-compat
cp .env.example .env           # 填入各厂商 API Key 和网关参数
python setup/seed_redis.py

# 3. 构建 Docker 镜像（一次）
docker build -t claude-code:latest docker/claude-code/
docker build -t codex:latest       docker/codex/
docker build -t hermes:latest      docker/hermes/
docker build -t openclaw:latest    docker/openclaw/

# 4. 运行测试
pytest tests/openai/              # 单家厂商
pytest tests/agents/langchain/    # 单个框架
pytest tests/ -m "not openclaw"   # 跳过 daemon 层
pytest tests/                     # 全量
```

---

## 11. 不在本项目范围内

- Gemini 协议入站测试（网关已有 e2e test 覆盖）
- 性能 / 压力测试
- Doubao Seedance-2.0（视频生成模型，接口形式不同）
- 自动化 CI 流水线（Phase 2，本项目先跑通本地验证）
