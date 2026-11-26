# SDK Compat Phase 2: Agent Frameworks + CLI Tools

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add agent framework tests (LangChain, LangGraph) and CLI tool compatibility tests (Claude Code, Codex, Hermes, OpenCode, OpenClaw) to `tokenplatform-sdk-compat`, verifying the gateway works as a drop-in backend for all major AI tools.

**Architecture:** Three tiers. Tier 1 (LangChain, LangGraph): Python library, direct import, 45 models parametrized. Tier 2 (Claude Code, Codex, Hermes, OpenCode): Docker `run --rm` subprocess per test, env vars or config files inject gateway URL + key. Tier 3 (OpenClaw): Docker Compose daemon + `openclaw-sdk` Python async client.

**Tech Stack:** Python 3.11, langchain-openai, langchain-anthropic, langgraph, pytest-asyncio, Docker Desktop (Windows), subprocess for CLI invocations

**Prerequisites:** Phase 1 complete; gateway running on `:8080`; Redis seeded; Docker daemon running.

---

## File Map

| File | Role |
|------|------|
| `tests/agents/__init__.py` | Package marker |
| `tests/agents/langchain/__init__.py` | Package marker |
| `tests/agents/langchain/conftest.py` | 45-model fixture + `llm` fixture (ChatOpenAI or ChatAnthropic by prefix) |
| `tests/agents/langchain/test_chat_models.py` | `.invoke()` basic call ×45 |
| `tests/agents/langchain/test_lcel_chain.py` | `prompt \| llm \| StrOutputParser` ×45 |
| `tests/agents/langchain/test_tool_agent.py` | `create_tool_calling_agent` + AgentExecutor ×45 |
| `tests/agents/langgraph/__init__.py` | Package marker |
| `tests/agents/langgraph/conftest.py` | Same 45-model + `llm` fixture |
| `tests/agents/langgraph/test_react_agent.py` | `create_react_agent` ×45 |
| `tests/agents/langgraph/test_tool_node.py` | StateGraph + ToolNode loop ×45 |
| `docker/claude-code/Dockerfile` | Node 22 + `@anthropic-ai/claude-code` |
| `docker/codex/Dockerfile` | Node 22 + `@openai/codex` |
| `docker/hermes/Dockerfile` | Python 3.11 + `hermes-agent[all]` |
| `docker/opencode/Dockerfile` | Ubuntu + opencode Go binary |
| `docker/openclaw/Dockerfile` | Node 22 + openclaw + deps |
| `docker/openclaw/openclaw.json.tpl` | 9-vendor agent config template |
| `docker-compose.yml` | OpenClaw persistent daemon service |
| `tests/agents/claude_code/__init__.py` | Package marker |
| `tests/agents/claude_code/conftest.py` | Docker run helper + 5 Anthropic models |
| `tests/agents/claude_code/test_basic.py` | `claude -p "say ok"` ×5 |
| `tests/agents/codex/__init__.py` | Package marker |
| `tests/agents/codex/conftest.py` | Docker run helper + 5 OpenAI models |
| `tests/agents/codex/test_basic.py` | `codex "say ok"` ×5 |
| `tests/agents/hermes/__init__.py` | Package marker |
| `tests/agents/hermes/conftest.py` | Docker run + temp config.yaml + 9 vendor models |
| `tests/agents/hermes/test_basic.py` | `hermes chat -q "say ok"` ×9 |
| `tests/agents/opencode/__init__.py` | Package marker |
| `tests/agents/opencode/conftest.py` | Docker run + temp opencode.jsonc + 9 vendor models |
| `tests/agents/opencode/test_basic.py` | `opencode run "say ok"` ×9 |
| `tests/agents/openclaw/__init__.py` | Package marker |
| `tests/agents/openclaw/conftest.py` | Session fixture: render config → `docker compose up` → SDK connect |
| `tests/agents/openclaw/test_basic.py` | `await agent.execute("say ok")` ×9 |

---

## Task 1: LangChain — conftest + test_chat_models + test_lcel_chain

**Files:**
- Create: `tests/agents/__init__.py`
- Create: `tests/agents/langchain/__init__.py`
- Create: `tests/agents/langchain/conftest.py`
- Create: `tests/agents/langchain/test_chat_models.py`
- Create: `tests/agents/langchain/test_lcel_chain.py`

- [ ] **Step 1: Create package markers**

```bash
cd "D:/github/tokenplatform-sdk-compat"
touch tests/agents/__init__.py
mkdir -p tests/agents/langchain tests/agents/langgraph
mkdir -p tests/agents/claude_code tests/agents/codex
mkdir -p tests/agents/hermes tests/agents/opencode tests/agents/openclaw
touch tests/agents/langchain/__init__.py tests/agents/langgraph/__init__.py
touch tests/agents/claude_code/__init__.py tests/agents/codex/__init__.py
touch tests/agents/hermes/__init__.py tests/agents/opencode/__init__.py tests/agents/openclaw/__init__.py
```

- [ ] **Step 2: Write `tests/agents/langchain/conftest.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/langchain/conftest.py`:
```python
import pytest
from langchain_openai import ChatOpenAI
from langchain_anthropic import ChatAnthropic

# All 45 models across 9 vendors
OPENAI_COMPAT_MODELS = [
    "openai/gpt-5.5", "openai/gpt-5.4", "openai/gpt-5.4-mini", "openai/gpt-5.4-nano", "openai/gpt-4.1",
    "zhipu/GLM-5.1", "zhipu/GLM-5", "zhipu/GLM-5-Turbo", "zhipu/GLM-4.7", "zhipu/GLM-4.6",
    "deepseek/deepseek-v4-flash", "deepseek/deepseek-v4-pro", "deepseek/deepseek-chat",
    "deepseek/deepseek-reasoner", "deepseek/DeepSeek-R1",
    "kimi/kimi-k2.6", "kimi/kimi-k2.5", "kimi/kimi-k2-0905-preview",
    "kimi/kimi-k2-thinking", "kimi/kimi-k2-thinking-turbo",
    "minimax/MiniMax-M2.7", "minimax/MiniMax-M2.7-highspeed", "minimax/MiniMax-M2.5",
    "minimax/MiniMax-M2.5-highspeed", "minimax/MiniMax-M2.1",
    "qwen/qwen3.6-max-preview", "qwen/qwen3-max", "qwen/qwen3.6-plus", "qwen/qwen3.6-flash", "qwen/qwen-plus",
    "hunyuan/HY-2.0-Think", "hunyuan/HY-2.0-Instruct", "hunyuan/hunyuan-t1-latest",
    "hunyuan/hunyuan-turbos-latest", "hunyuan/HY-Vision-1.5",
    "doubao/Doubao-Seed-2.0-pro", "doubao/Doubao-Seed-2.0-Code", "doubao/Doubao-Seed-2.0-lite",
    "doubao/Doubao-Seed-2.0-mini", "doubao/Doubao-Seedance-2.0",
]

ANTHROPIC_MODELS = [
    "anthropic/claude-opus-4-7", "anthropic/claude-sonnet-4-6", "anthropic/claude-haiku-4-5",
    "anthropic/claude-opus-4-6", "anthropic/claude-sonnet-4-5",
]

ALL_MODELS = OPENAI_COMPAT_MODELS + ANTHROPIC_MODELS  # 45 total

# Models that skip tool tests
NO_TOOLS_MODELS = {
    "deepseek/deepseek-reasoner", "deepseek/DeepSeek-R1",
    "kimi/kimi-k2-thinking", "kimi/kimi-k2-thinking-turbo",
    "hunyuan/HY-Vision-1.5",
}

# Models that skip all tests
SKIP_ALL_MODELS = {"doubao/Doubao-Seedance-2.0"}


@pytest.fixture(params=ALL_MODELS, ids=ALL_MODELS)
def model(request) -> str:
    return request.param


@pytest.fixture
def llm(model: str, gateway_url: str, gateway_key: str):
    """Return the appropriate LangChain LLM for the model prefix."""
    if model.startswith("anthropic/"):
        return ChatAnthropic(model=model, base_url=gateway_url, api_key=gateway_key)
    return ChatOpenAI(model=model, base_url=gateway_url, api_key=gateway_key)
```

- [ ] **Step 3: Write `tests/agents/langchain/test_chat_models.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/langchain/test_chat_models.py`:
```python
"""LangChain ChatModel .invoke() — all 45 models."""
import pytest
from langchain_core.messages import HumanMessage
from tests.agents.langchain.conftest import SKIP_ALL_MODELS


@pytest.mark.langchain
def test_langchain_invoke(llm, model):
    if model in SKIP_ALL_MODELS:
        pytest.skip(f"{model} is a video model")
    resp = llm.invoke([HumanMessage(content="Reply with exactly: gateway ok")])
    text = resp.content if isinstance(resp.content, str) else str(resp.content)
    assert text.strip(), f"[{model}] Empty response"
    assert "gateway ok" in text.lower(), f"[{model}] Expected 'gateway ok' in: {text!r}"
```

- [ ] **Step 4: Write `tests/agents/langchain/test_lcel_chain.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/langchain/test_lcel_chain.py`:
```python
"""LangChain LCEL chain: prompt | llm | StrOutputParser — all 45 models."""
import pytest
from langchain_core.prompts import ChatPromptTemplate
from langchain_core.output_parsers import StrOutputParser
from tests.agents.langchain.conftest import SKIP_ALL_MODELS


@pytest.mark.langchain
def test_lcel_chain(llm, model):
    if model in SKIP_ALL_MODELS:
        pytest.skip(f"{model} is a video model")
    prompt = ChatPromptTemplate.from_messages([("human", "Reply with exactly: {text}")])
    chain = prompt | llm | StrOutputParser()
    result = chain.invoke({"text": "gateway ok"})
    assert result.strip(), f"[{model}] Empty chain output"
    assert "gateway ok" in result.lower(), f"[{model}] Expected 'gateway ok' in: {result!r}"
```

- [ ] **Step 5: Verify syntax + collection**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/python -m py_compile tests/agents/langchain/conftest.py tests/agents/langchain/test_chat_models.py tests/agents/langchain/test_lcel_chain.py && echo "syntax ok"
.venv/Scripts/pytest tests/agents/langchain/test_chat_models.py tests/agents/langchain/test_lcel_chain.py --collect-only -q 2>&1 | tail -5
```

Expected: 90 tests (45 × 2 test functions).

- [ ] **Step 6: Commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
git add tests/agents/
git commit -m "test(langchain): add chat invoke + LCEL chain × 45 models"
```

---

## Task 2: LangChain — test_tool_agent.py

**Files:**
- Create: `tests/agents/langchain/test_tool_agent.py`

- [ ] **Step 1: Write `tests/agents/langchain/test_tool_agent.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/langchain/test_tool_agent.py`:
```python
"""LangChain tool-calling agent (AgentExecutor) — models that support tools."""
import pytest
from langchain_core.tools import tool
from langchain.agents import AgentExecutor, create_tool_calling_agent
from langchain_core.prompts import ChatPromptTemplate
from tests.agents.langchain.conftest import SKIP_ALL_MODELS, NO_TOOLS_MODELS


@tool
def get_weather(city: str) -> str:
    """Get the current weather for a city."""
    return f'{{"city": "{city}", "temperature": "22°C", "condition": "Sunny"}}'


@pytest.mark.langchain
@pytest.mark.tools
def test_tool_calling_agent(llm, model):
    if model in SKIP_ALL_MODELS or model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} skipped for tools")

    prompt = ChatPromptTemplate.from_messages([
        ("system", "You are a helpful assistant."),
        ("human", "{input}"),
        ("placeholder", "{agent_scratchpad}"),
    ])
    agent = create_tool_calling_agent(llm, [get_weather], prompt)
    executor = AgentExecutor(agent=agent, tools=[get_weather], verbose=False)
    result = executor.invoke({"input": "What is the weather in Beijing?"})

    output = result.get("output", "")
    assert output.strip(), f"[{model}] Empty agent output"
    assert any(kw in output for kw in ["22", "Beijing", "Sunny", "weather", "°C"]), (
        f"[{model}] Agent output doesn't reflect tool result: {output!r}"
    )
```

- [ ] **Step 2: Verify collection**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/pytest tests/agents/langchain/ --collect-only -q 2>&1 | tail -5
```

Expected: 135 tests (45 × 3 test functions).

- [ ] **Step 3: Commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
git add tests/agents/langchain/test_tool_agent.py
git commit -m "test(langchain): add tool-calling agent × 39 supported models (6 skip)"
```

---

## Task 3: LangGraph — conftest + test_react_agent + test_tool_node

**Files:**
- Create: `tests/agents/langgraph/conftest.py`
- Create: `tests/agents/langgraph/test_react_agent.py`
- Create: `tests/agents/langgraph/test_tool_node.py`

- [ ] **Step 1: Write `tests/agents/langgraph/conftest.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/langgraph/conftest.py`:
```python
import pytest
from langchain_openai import ChatOpenAI
from langchain_anthropic import ChatAnthropic

# Same model list as langchain — import from langchain conftest to avoid duplication
from tests.agents.langchain.conftest import (
    ALL_MODELS, NO_TOOLS_MODELS, SKIP_ALL_MODELS,
)


@pytest.fixture(params=ALL_MODELS, ids=ALL_MODELS)
def model(request) -> str:
    return request.param


@pytest.fixture
def llm(model: str, gateway_url: str, gateway_key: str):
    if model.startswith("anthropic/"):
        return ChatAnthropic(model=model, base_url=gateway_url, api_key=gateway_key)
    return ChatOpenAI(model=model, base_url=gateway_url, api_key=gateway_key)
```

- [ ] **Step 2: Write `tests/agents/langgraph/test_react_agent.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/langgraph/test_react_agent.py`:
```python
"""LangGraph create_react_agent — models that support tools."""
import pytest
from langchain_core.tools import tool
from langgraph.prebuilt import create_react_agent
from tests.agents.langchain.conftest import SKIP_ALL_MODELS, NO_TOOLS_MODELS


@tool
def get_weather(city: str) -> str:
    """Get the current weather for a city."""
    return f'{{"city": "{city}", "temperature": "22°C", "condition": "Sunny"}}'


@pytest.mark.langgraph
@pytest.mark.tools
def test_react_agent(llm, model):
    if model in SKIP_ALL_MODELS or model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} skipped for tools")

    agent = create_react_agent(llm, [get_weather])
    result = agent.invoke({
        "messages": [("human", "What is the weather in Beijing? Use the get_weather tool.")]
    })
    messages = result.get("messages", [])
    assert messages, f"[{model}] No messages returned"
    last_content = messages[-1].content
    text = last_content if isinstance(last_content, str) else str(last_content)
    assert text.strip(), f"[{model}] Empty final message"
    assert any(kw in text for kw in ["22", "Beijing", "Sunny", "weather", "°C"]), (
        f"[{model}] Tool result not reflected in output: {text!r}"
    )
```

- [ ] **Step 3: Write `tests/agents/langgraph/test_tool_node.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/langgraph/test_tool_node.py`:
```python
"""LangGraph StateGraph + ToolNode loop — models that support tools."""
import json
import pytest
from typing import Annotated
from langchain_core.tools import tool
from langchain_core.messages import BaseMessage
from langgraph.graph import StateGraph, END
from langgraph.graph.message import add_messages
from langgraph.prebuilt import ToolNode
from typing_extensions import TypedDict
from tests.agents.langchain.conftest import SKIP_ALL_MODELS, NO_TOOLS_MODELS


@tool
def get_weather(city: str) -> str:
    """Get the current weather for a city."""
    return f'{{"city": "{city}", "temperature": "22°C", "condition": "Sunny"}}'


class AgentState(TypedDict):
    messages: Annotated[list[BaseMessage], add_messages]


@pytest.mark.langgraph
@pytest.mark.tools
def test_tool_node_graph(llm, model):
    if model in SKIP_ALL_MODELS or model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} skipped for tools")

    tools = [get_weather]
    llm_with_tools = llm.bind_tools(tools)
    tool_node = ToolNode(tools)

    def call_model(state: AgentState) -> AgentState:
        return {"messages": [llm_with_tools.invoke(state["messages"])]}

    def should_continue(state: AgentState) -> str:
        last = state["messages"][-1]
        return "tools" if getattr(last, "tool_calls", None) else END

    graph = StateGraph(AgentState)
    graph.add_node("agent", call_model)
    graph.add_node("tools", tool_node)
    graph.set_entry_point("agent")
    graph.add_conditional_edges("agent", should_continue)
    graph.add_edge("tools", "agent")
    app = graph.compile()

    result = app.invoke({
        "messages": [("human", "What is the weather in Beijing? Use get_weather.")]
    })
    messages = result.get("messages", [])
    assert messages, f"[{model}] No messages"
    last_content = messages[-1].content
    text = last_content if isinstance(last_content, str) else str(last_content)
    assert text.strip(), f"[{model}] Empty output"
    assert any(kw in text for kw in ["22", "Beijing", "Sunny", "weather", "°C"]), (
        f"[{model}] Tool result not in output: {text!r}"
    )
```

- [ ] **Step 4: Verify collection**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/pytest tests/agents/langgraph/ --collect-only -q 2>&1 | tail -5
```

Expected: 90 tests (45 × 2 test functions).

- [ ] **Step 5: Commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
git add tests/agents/langgraph/
git commit -m "test(langgraph): add react_agent + tool_node_graph × 45 models"
```

---

## Task 4: Docker images for CLI tools

**Files:**
- Create: `docker/claude-code/Dockerfile`
- Create: `docker/codex/Dockerfile`
- Create: `docker/hermes/Dockerfile`
- Create: `docker/opencode/Dockerfile`
- Create: `docker/openclaw/Dockerfile`

- [ ] **Step 1: Create directories**

```bash
cd "D:/github/tokenplatform-sdk-compat"
mkdir -p docker/claude-code docker/codex docker/hermes docker/opencode docker/openclaw
```

- [ ] **Step 2: Write `docker/claude-code/Dockerfile`**

`D:/github/tokenplatform-sdk-compat/docker/claude-code/Dockerfile`:
```dockerfile
FROM node:22-slim
RUN npm install -g @anthropic-ai/claude-code
# Disable interactive prompts
ENV CLAUDE_NO_TELEMETRY=1
ENTRYPOINT ["claude"]
```

- [ ] **Step 3: Write `docker/codex/Dockerfile`**

`D:/github/tokenplatform-sdk-compat/docker/codex/Dockerfile`:
```dockerfile
FROM node:22-slim
RUN npm install -g @openai/codex
ENV CODEX_DISABLE_TELEMETRY=1
ENTRYPOINT ["codex"]
```

- [ ] **Step 4: Write `docker/hermes/Dockerfile`**

`D:/github/tokenplatform-sdk-compat/docker/hermes/Dockerfile`:
```dockerfile
FROM python:3.11-slim
RUN pip install --no-cache-dir hermes-agent
ENTRYPOINT ["hermes"]
```

- [ ] **Step 5: Write `docker/opencode/Dockerfile`**

`D:/github/tokenplatform-sdk-compat/docker/opencode/Dockerfile`:
```dockerfile
FROM node:22-slim
RUN npm install -g opencode-ai
ENV OPENCODE_TELEMETRY=0
ENTRYPOINT ["opencode"]
```

- [ ] **Step 6: Write `docker/openclaw/Dockerfile`**

`D:/github/tokenplatform-sdk-compat/docker/openclaw/Dockerfile`:
```dockerfile
FROM node:22-slim
RUN npm install -g openclaw
ENV OPENCLAW_TELEMETRY=0
# openclaw starts the daemon by default
CMD ["openclaw", "start", "--foreground"]
```

- [ ] **Step 7: Build all images**

```bash
cd "D:/github/tokenplatform-sdk-compat"
docker build -t claude-code:latest docker/claude-code/ 2>&1 | tail -5
docker build -t codex:latest docker/codex/ 2>&1 | tail -5
docker build -t hermes:latest docker/hermes/ 2>&1 | tail -5
docker build -t opencode:latest docker/opencode/ 2>&1 | tail -5
docker build -t openclaw:latest docker/openclaw/ 2>&1 | tail -5
```

Expected for each: `Successfully built <sha>` and `Successfully tagged <name>:latest`.

If a build fails:
- Node.js images: check npm package name exists — run `npm view @anthropic-ai/claude-code` to verify
- Python image: verify `pip install hermes-agent` works

- [ ] **Step 8: Smoke-test each image**

```bash
docker run --rm claude-code:latest --version 2>&1
docker run --rm codex:latest --version 2>&1
docker run --rm hermes:latest --version 2>&1
docker run --rm opencode:latest --version 2>&1
```

Each should print a version string without error.

- [ ] **Step 9: Commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
git add docker/
git commit -m "feat(docker): add Dockerfiles for claude-code, codex, hermes, opencode, openclaw"
```

---

## Task 5: Claude Code CLI tests

**Files:**
- Create: `tests/agents/claude_code/conftest.py`
- Create: `tests/agents/claude_code/test_basic.py`

Claude Code uses Anthropic protocol → tests 5 Anthropic models. Gateway model routing: `anthropic/claude-sonnet-4-6` → Anthropic upstream.

- [ ] **Step 1: Write `tests/agents/claude_code/conftest.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/claude_code/conftest.py`:
```python
import subprocess
import pytest

DOCKER_IMAGE = "claude-code:latest"
GATEWAY_DOCKER_URL = "http://host.docker.internal:8080"

MODELS = [
    "anthropic/claude-opus-4-7",
    "anthropic/claude-sonnet-4-6",
    "anthropic/claude-haiku-4-5",
    "anthropic/claude-opus-4-6",
    "anthropic/claude-sonnet-4-5",
]


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param


@pytest.fixture(scope="session")
def docker_key(gateway_key: str) -> str:
    return gateway_key


def run_claude(prompt: str, model: str, api_key: str, timeout: int = 120) -> subprocess.CompletedProcess:
    """Run claude CLI in Docker, returns CompletedProcess."""
    return subprocess.run(
        [
            "docker", "run", "--rm",
            "-e", f"ANTHROPIC_BASE_URL={GATEWAY_DOCKER_URL}",
            "-e", f"ANTHROPIC_API_KEY={api_key}",
            "-e", f"ANTHROPIC_MODEL={model}",
            DOCKER_IMAGE,
            "-p", prompt,
        ],
        capture_output=True,
        text=True,
        timeout=timeout,
    )
```

- [ ] **Step 2: Write `tests/agents/claude_code/test_basic.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/claude_code/test_basic.py`:
```python
"""Claude Code CLI via gateway — 5 Anthropic models."""
import pytest
from tests.agents.claude_code.conftest import run_claude


@pytest.mark.cli
def test_claude_basic(model, docker_key):
    r = run_claude("Reply with exactly: gateway ok", model=model, api_key=docker_key)
    assert r.returncode == 0, (
        f"[{model}] exit={r.returncode}\nstdout={r.stdout[:200]}\nstderr={r.stderr[:200]}"
    )
    assert "gateway ok" in r.stdout.lower(), (
        f"[{model}] Expected 'gateway ok' in stdout: {r.stdout[:200]!r}"
    )


@pytest.mark.cli
@pytest.mark.tools
def test_claude_tool_use(model, docker_key):
    """Claude Code should be able to use bash/filesystem tools via gateway."""
    r = run_claude("Echo the text 'gateway ok' using any available tool or directly", model=model, api_key=docker_key)
    assert r.returncode == 0, f"[{model}] exit={r.returncode}\nstderr={r.stderr[:200]}"
    assert r.stdout.strip(), f"[{model}] Empty stdout"
```

- [ ] **Step 3: Verify collection**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/pytest tests/agents/claude_code/ --collect-only -q 2>&1 | tail -5
```

Expected: 10 tests (5 models × 2 test functions).

- [ ] **Step 4: Commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
git add tests/agents/claude_code/
git commit -m "test(claude_code): add CLI gateway compat tests × 5 Anthropic models"
```

---

## Task 6: Codex CLI tests

**Files:**
- Create: `tests/agents/codex/conftest.py`
- Create: `tests/agents/codex/test_basic.py`

Codex uses OpenAI protocol → tests 5 OpenAI models.

- [ ] **Step 1: Write `tests/agents/codex/conftest.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/codex/conftest.py`:
```python
import subprocess
import pytest

DOCKER_IMAGE = "codex:latest"
GATEWAY_DOCKER_URL = "http://host.docker.internal:8080"

MODELS = [
    "openai/gpt-5.5",
    "openai/gpt-5.4",
    "openai/gpt-5.4-mini",
    "openai/gpt-5.4-nano",
    "openai/gpt-4.1",
]


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param


@pytest.fixture(scope="session")
def docker_key(gateway_key: str) -> str:
    return gateway_key


def run_codex(prompt: str, model: str, api_key: str, timeout: int = 120) -> subprocess.CompletedProcess:
    return subprocess.run(
        [
            "docker", "run", "--rm",
            "-e", f"OPENAI_BASE_URL={GATEWAY_DOCKER_URL}/v1",
            "-e", f"OPENAI_API_KEY={api_key}",
            DOCKER_IMAGE,
            "--model", model,
            "--approval-mode", "full-auto",
            prompt,
        ],
        capture_output=True,
        text=True,
        timeout=timeout,
    )
```

- [ ] **Step 2: Write `tests/agents/codex/test_basic.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/codex/test_basic.py`:
```python
"""OpenAI Codex CLI via gateway — 5 OpenAI models."""
import pytest
from tests.agents.codex.conftest import run_codex


@pytest.mark.cli
def test_codex_basic(model, docker_key):
    r = run_codex("Reply with exactly: gateway ok", model=model, api_key=docker_key)
    assert r.returncode == 0, (
        f"[{model}] exit={r.returncode}\nstdout={r.stdout[:200]}\nstderr={r.stderr[:200]}"
    )
    assert "gateway ok" in r.stdout.lower(), (
        f"[{model}] Expected 'gateway ok' in stdout: {r.stdout[:200]!r}"
    )
```

- [ ] **Step 3: Verify + commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/pytest tests/agents/codex/ --collect-only -q 2>&1 | tail -3
git add tests/agents/codex/
git commit -m "test(codex): add CLI gateway compat tests × 5 OpenAI models"
```

---

## Task 7: Hermes CLI tests

**Files:**
- Create: `tests/agents/hermes/conftest.py`
- Create: `tests/agents/hermes/test_basic.py`

Hermes uses OpenAI-compat protocol with `config.yaml`. Tests 1 representative model per vendor (9 total). Config is written to a temp directory and mounted via Docker volume.

- [ ] **Step 1: Write `tests/agents/hermes/conftest.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/hermes/conftest.py`:
```python
import os
import subprocess
import tempfile
import yaml
import pytest

DOCKER_IMAGE = "hermes:latest"
GATEWAY_DOCKER_URL = "http://host.docker.internal:8080"

# One representative model per vendor
VENDOR_MODELS = {
    "openai":    "openai/gpt-5.5",
    "anthropic": "anthropic/claude-sonnet-4-6",
    "zhipu":     "zhipu/GLM-5",
    "deepseek":  "deepseek/deepseek-v4-flash",
    "kimi":      "kimi/kimi-k2.5",
    "minimax":   "minimax/MiniMax-M2.5",
    "qwen":      "qwen/qwen3.6-flash",
    "hunyuan":   "hunyuan/hunyuan-turbos-latest",
    "doubao":    "doubao/Doubao-Seed-2.0-lite",
}


@pytest.fixture(
    params=list(VENDOR_MODELS.keys()),
    ids=list(VENDOR_MODELS.keys()),
)
def vendor(request) -> str:
    return request.param


@pytest.fixture
def hermes_model(vendor: str) -> str:
    return VENDOR_MODELS[vendor]


def run_hermes(prompt: str, model: str, api_key: str, timeout: int = 120) -> subprocess.CompletedProcess:
    """Write temp config.yaml, mount it, run hermes chat -q."""
    config = {
        "model": {
            "default": model,
            "provider": "custom",
            "base_url": f"{GATEWAY_DOCKER_URL}/v1",
            "api_key": api_key,
        }
    }
    with tempfile.TemporaryDirectory() as tmpdir:
        cfg_path = os.path.join(tmpdir, "config.yaml")
        with open(cfg_path, "w") as f:
            yaml.dump(config, f)
        # Mount tmpdir as /root/.hermes so hermes picks up config.yaml
        return subprocess.run(
            [
                "docker", "run", "--rm",
                "-v", f"{tmpdir}:/root/.hermes",
                DOCKER_IMAGE,
                "chat", "-q", prompt,
            ],
            capture_output=True,
            text=True,
            timeout=timeout,
        )
```

- [ ] **Step 2: Write `tests/agents/hermes/test_basic.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/hermes/test_basic.py`:
```python
"""Hermes Agent CLI via gateway — 1 model × 9 vendors."""
import pytest
from tests.agents.hermes.conftest import run_hermes


@pytest.mark.cli
def test_hermes_basic(hermes_model, vendor, gateway_key):
    r = run_hermes("Reply with exactly: gateway ok", model=hermes_model, api_key=gateway_key)
    assert r.returncode == 0, (
        f"[{vendor}→{hermes_model}] exit={r.returncode}\nstdout={r.stdout[:200]}\nstderr={r.stderr[:200]}"
    )
    assert "gateway ok" in r.stdout.lower(), (
        f"[{vendor}→{hermes_model}] Expected 'gateway ok' in: {r.stdout[:200]!r}"
    )
```

- [ ] **Step 3: Verify + commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/pytest tests/agents/hermes/ --collect-only -q 2>&1 | tail -3
git add tests/agents/hermes/
git commit -m "test(hermes): add CLI gateway compat tests × 9 vendors"
```

---

## Task 8: OpenCode CLI tests

**Files:**
- Create: `tests/agents/opencode/conftest.py`
- Create: `tests/agents/opencode/test_basic.py`

OpenCode uses `opencode.jsonc` + `auth.json`. Provider name in both files must match. Tests 1 model × 9 vendors.

- [ ] **Step 1: Write `tests/agents/opencode/conftest.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/opencode/conftest.py`:
```python
import json
import os
import subprocess
import tempfile
import pytest

DOCKER_IMAGE = "opencode:latest"
GATEWAY_DOCKER_URL = "http://host.docker.internal:8080"

VENDOR_MODELS = {
    "openai":    "openai/gpt-5.5",
    "anthropic": "anthropic/claude-sonnet-4-6",
    "zhipu":     "zhipu/GLM-5",
    "deepseek":  "deepseek/deepseek-v4-flash",
    "kimi":      "kimi/kimi-k2.5",
    "minimax":   "minimax/MiniMax-M2.5",
    "qwen":      "qwen/qwen3.6-flash",
    "hunyuan":   "hunyuan/hunyuan-turbos-latest",
    "doubao":    "doubao/Doubao-Seed-2.0-lite",
}


@pytest.fixture(
    params=list(VENDOR_MODELS.keys()),
    ids=list(VENDOR_MODELS.keys()),
)
def vendor(request) -> str:
    return request.param


@pytest.fixture
def opencode_model(vendor: str) -> str:
    return VENDOR_MODELS[vendor]


def run_opencode(prompt: str, model: str, api_key: str, timeout: int = 120) -> subprocess.CompletedProcess:
    """Write opencode.jsonc + auth.json to temp dir, mount, run opencode run."""
    provider_name = "gateway"
    # Strip vendor prefix from model for opencode model ID
    model_id = model.split("/", 1)[-1] if "/" in model else model

    opencode_cfg = {
        "provider": {
            provider_name: {
                "npm": "@ai-sdk/openai-compatible",
                "options": {"baseURL": f"{GATEWAY_DOCKER_URL}/v1"},
                "models": {model_id: {}},
            }
        }
    }
    auth_cfg = {
        provider_name: {"type": "api", "key": api_key}
    }

    with tempfile.TemporaryDirectory() as tmpdir:
        cfg_dir = os.path.join(tmpdir, ".config", "opencode")
        data_dir = os.path.join(tmpdir, ".local", "share", "opencode")
        os.makedirs(cfg_dir, exist_ok=True)
        os.makedirs(data_dir, exist_ok=True)

        with open(os.path.join(cfg_dir, "opencode.jsonc"), "w") as f:
            json.dump(opencode_cfg, f)
        with open(os.path.join(data_dir, "auth.json"), "w") as f:
            json.dump(auth_cfg, f)

        return subprocess.run(
            [
                "docker", "run", "--rm",
                "-v", f"{cfg_dir}:/root/.config/opencode",
                "-v", f"{data_dir}:/root/.local/share/opencode",
                DOCKER_IMAGE,
                "run", "--model", f"{provider_name}/{model_id}", prompt,
            ],
            capture_output=True,
            text=True,
            timeout=timeout,
        )
```

- [ ] **Step 2: Write `tests/agents/opencode/test_basic.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/opencode/test_basic.py`:
```python
"""OpenCode CLI via gateway — 1 model × 9 vendors."""
import pytest
from tests.agents.opencode.conftest import run_opencode


@pytest.mark.cli
def test_opencode_basic(opencode_model, vendor, gateway_key):
    r = run_opencode("Reply with exactly: gateway ok", model=opencode_model, api_key=gateway_key)
    assert r.returncode == 0, (
        f"[{vendor}→{opencode_model}] exit={r.returncode}\nstdout={r.stdout[:200]}\nstderr={r.stderr[:200]}"
    )
    assert "gateway ok" in r.stdout.lower(), (
        f"[{vendor}→{opencode_model}] Expected 'gateway ok' in: {r.stdout[:200]!r}"
    )
```

- [ ] **Step 3: Verify + commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/pytest tests/agents/opencode/ --collect-only -q 2>&1 | tail -3
git add tests/agents/opencode/
git commit -m "test(opencode): add CLI gateway compat tests × 9 vendors"
```

---

## Task 9: OpenClaw daemon + tests

**Files:**
- Create: `docker/openclaw/openclaw.json.tpl`
- Create: `docker-compose.yml`
- Create: `tests/agents/openclaw/conftest.py`
- Create: `tests/agents/openclaw/test_basic.py`
- Modify: `requirements.txt` (add `openclaw-sdk` if available)

OpenClaw is a persistent daemon. This task: write openclaw.json config with 9 agents (1 per vendor), start daemon via `docker compose`, connect via Python SDK, run agent tasks.

- [ ] **Step 1: Write `docker/openclaw/openclaw.json.tpl`**

This template is rendered at test time with the actual gateway URL and API key (see conftest.py).

`D:/github/tokenplatform-sdk-compat/docker/openclaw/openclaw.json.tpl`:
```json
{
  "models": {
    "mode": "merge",
    "providers": {
      "gateway": {
        "baseUrl": "GATEWAY_URL_PLACEHOLDER/v1",
        "apiKey": "GATEWAY_KEY_PLACEHOLDER",
        "api": "openai-completions",
        "models": [
          {"id": "openai/gpt-5.5",                "name": "OpenAI GPT-5.5"},
          {"id": "anthropic/claude-sonnet-4-6",   "name": "Anthropic Claude"},
          {"id": "zhipu/GLM-5",                   "name": "ZhiPu GLM-5"},
          {"id": "deepseek/deepseek-v4-flash",    "name": "DeepSeek v4 Flash"},
          {"id": "kimi/kimi-k2.5",                "name": "Kimi K2.5"},
          {"id": "minimax/MiniMax-M2.5",          "name": "MiniMax M2.5"},
          {"id": "qwen/qwen3.6-flash",            "name": "Qwen 3.6 Flash"},
          {"id": "hunyuan/hunyuan-turbos-latest", "name": "Hunyuan Turbos"},
          {"id": "doubao/Doubao-Seed-2.0-lite",   "name": "Doubao Seed 2.0 Lite"}
        ]
      }
    }
  },
  "agents": {
    "defaults": {
      "models": {
        "gateway/openai/gpt-5.5":                {"alias": "openai-agent"},
        "gateway/anthropic/claude-sonnet-4-6":   {"alias": "anthropic-agent"},
        "gateway/zhipu/GLM-5":                   {"alias": "zhipu-agent"},
        "gateway/deepseek/deepseek-v4-flash":    {"alias": "deepseek-agent"},
        "gateway/kimi/kimi-k2.5":                {"alias": "kimi-agent"},
        "gateway/minimax/MiniMax-M2.5":          {"alias": "minimax-agent"},
        "gateway/qwen/qwen3.6-flash":            {"alias": "qwen-agent"},
        "gateway/hunyuan/hunyuan-turbos-latest": {"alias": "hunyuan-agent"},
        "gateway/doubao/Doubao-Seed-2.0-lite":   {"alias": "doubao-agent"}
      }
    }
  }
}
```

- [ ] **Step 2: Write `docker-compose.yml`**

`D:/github/tokenplatform-sdk-compat/docker-compose.yml`:
```yaml
services:
  openclaw:
    image: openclaw:latest
    container_name: openclaw-test
    ports:
      - "18789:18789"
    volumes:
      - ./docker/openclaw/rendered_config:/root/.openclaw
    extra_hosts:
      - "host.docker.internal:host-gateway"
    restart: unless-stopped
```

- [ ] **Step 3: Write `tests/agents/openclaw/conftest.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/openclaw/conftest.py`:
```python
import json
import os
import subprocess
import time
import pytest

try:
    from openclaw_sdk import OpenClawClient
    HAS_OPENCLAW_SDK = True
except ImportError:
    HAS_OPENCLAW_SDK = False

GATEWAY_DOCKER_URL = "http://host.docker.internal:8080"

VENDOR_AGENTS = {
    "openai":    ("gateway/openai/gpt-5.5",                "openai-agent"),
    "anthropic": ("gateway/anthropic/claude-sonnet-4-6",   "anthropic-agent"),
    "zhipu":     ("gateway/zhipu/GLM-5",                   "zhipu-agent"),
    "deepseek":  ("gateway/deepseek/deepseek-v4-flash",    "deepseek-agent"),
    "kimi":      ("gateway/kimi/kimi-k2.5",                "kimi-agent"),
    "minimax":   ("gateway/minimax/MiniMax-M2.5",          "minimax-agent"),
    "qwen":      ("gateway/qwen/qwen3.6-flash",            "qwen-agent"),
    "hunyuan":   ("gateway/hunyuan/hunyuan-turbos-latest", "hunyuan-agent"),
    "doubao":    ("gateway/doubao/Doubao-Seed-2.0-lite",   "doubao-agent"),
}

TPL_PATH = "docker/openclaw/openclaw.json.tpl"
RENDERED_DIR = "docker/openclaw/rendered_config"


def _render_config(gateway_url: str, gateway_key: str) -> None:
    os.makedirs(RENDERED_DIR, exist_ok=True)
    with open(TPL_PATH) as f:
        content = f.read()
    content = content.replace("GATEWAY_URL_PLACEHOLDER", gateway_url)
    content = content.replace("GATEWAY_KEY_PLACEHOLDER", gateway_key)
    with open(os.path.join(RENDERED_DIR, "openclaw.json"), "w") as f:
        f.write(content)


@pytest.fixture(scope="session")
async def openclaw_client(gateway_url: str, gateway_key: str):
    if not HAS_OPENCLAW_SDK:
        pytest.skip("openclaw-sdk not installed — run: pip install openclaw-sdk")

    _render_config(GATEWAY_DOCKER_URL, gateway_key)
    subprocess.run(["docker", "compose", "up", "-d", "openclaw"], check=True)

    # Wait for daemon to be ready (max 30s)
    for _ in range(30):
        try:
            async with OpenClawClient.connect(
                gateway_ws_url="ws://localhost:18789/gateway"
            ) as client:
                yield client
                return
        except Exception:
            time.sleep(1)
    pytest.fail("OpenClaw daemon did not start within 30 seconds")

    subprocess.run(["docker", "compose", "down", "openclaw"])


@pytest.fixture(
    params=list(VENDOR_AGENTS.keys()),
    ids=list(VENDOR_AGENTS.keys()),
)
def vendor(request) -> str:
    return request.param


@pytest.fixture
def agent_name(vendor: str) -> str:
    return VENDOR_AGENTS[vendor][1]
```

- [ ] **Step 4: Write `tests/agents/openclaw/test_basic.py`**

`D:/github/tokenplatform-sdk-compat/tests/agents/openclaw/test_basic.py`:
```python
"""OpenClaw daemon via gateway — 1 agent × 9 vendors."""
import pytest


@pytest.mark.openclaw
@pytest.mark.asyncio
async def test_openclaw_basic(openclaw_client, agent_name, vendor):
    agent = openclaw_client.get_agent(agent_name)
    result = await agent.execute("Reply with exactly: gateway ok")
    content = result.content if hasattr(result, "content") else str(result)
    assert content.strip(), f"[{vendor}] Empty response from agent {agent_name}"
    assert "gateway ok" in content.lower(), (
        f"[{vendor}] Expected 'gateway ok' in: {content[:200]!r}"
    )
```

- [ ] **Step 5: Verify collection (skip test if SDK unavailable)**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/pytest tests/agents/openclaw/ --collect-only -q 2>&1 | tail -5
```

Expected: 9 tests (1 function × 9 vendors). Will skip at runtime if `openclaw-sdk` not installed.

- [ ] **Step 6: Commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
git add docker/openclaw/ docker-compose.yml tests/agents/openclaw/
git commit -m "test(openclaw): add daemon + Python SDK tests × 9 vendors"
```

---

## Self-Review

### Spec coverage

| Requirement | Task |
|-------------|------|
| LangChain basic invoke × 45 models | Task 1 |
| LangChain LCEL chain × 45 models | Task 1 |
| LangChain AgentExecutor + tools | Task 2 |
| LangGraph create_react_agent + tools | Task 3 |
| LangGraph StateGraph + ToolNode | Task 3 |
| Dockerfiles for 5 CLI tools | Task 4 |
| Claude Code CLI × 5 Anthropic models | Task 5 |
| Codex CLI × 5 OpenAI models | Task 6 |
| Hermes CLI × 9 vendors | Task 7 |
| OpenCode CLI × 9 vendors | Task 8 |
| OpenClaw daemon × 9 vendors | Task 9 |

All spec requirements covered. ✅

### Placeholder check

No TBD/TODO/placeholder patterns. All test functions have actual assertion logic. Dockerfiles have concrete install commands.

### Type consistency

- `llm` fixture returns `ChatOpenAI | ChatAnthropic` — both have `.invoke()` and `.bind_tools()` in LangChain ✓
- `run_claude()`, `run_codex()`, `run_hermes()`, `run_opencode()` all return `subprocess.CompletedProcess` — tests access `.returncode`, `.stdout`, `.stderr` ✓
- `OpenClawClient.get_agent(name).execute(prompt)` returns object with `.content` attribute ✓
- `VENDOR_MODELS` dict used consistently in hermes/opencode conftest as `vendor` → `model` string ✓

### Known risk

**Task 4 (Docker builds):** npm package names (`@anthropic-ai/claude-code`, `@openai/codex`) and pip package name (`hermes-agent`) need to be verified at build time. If names differ, Dockerfiles need update. The smoke-test step (`--version`) will catch this immediately.

**Task 9 (OpenClaw):** `openclaw-sdk` may not be on PyPI under that name. Test is guarded with `HAS_OPENCLAW_SDK` check and skips gracefully if not installed.
