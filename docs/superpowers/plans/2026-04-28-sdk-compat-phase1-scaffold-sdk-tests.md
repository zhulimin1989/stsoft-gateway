# SDK Compat Phase 1: Scaffold + All-Vendor SDK Tests

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Create `D:/github/tokenplatform-sdk-compat/` project with Redis seed script and SDK compatibility tests for all 9 vendors × 5 models each. Core focus (stricter assertions): OpenAI, Anthropic, ZhiPu GLM. Remaining 6 vendors (DeepSeek, Kimi, MiniMax, Qwen, Hunyuan, Doubao) follow the same structure.

**Architecture:** New standalone Python project. `setup/seed_redis.py` seeds the gateway's Redis with 45 models across 9 vendors. Tests in `tests/{openai,anthropic,zhipu,deepseek,kimi,minimax,qwen,hunyuan,doubao}/` use OpenAI SDK (8 vendors) or Anthropic SDK (Anthropic) pointed at `http://localhost:8080` with a shared `tk-test-001` key. pytest parametrize drives all 5 models per vendor automatically.

**Tech Stack:** Python 3.11, pytest, openai SDK, anthropic SDK, redis-py, python-dotenv, pyyaml

**Prerequisites before running any test:**
1. `docker compose up -d` in the gateway project (Redis :6379)
2. `make run` in the gateway project (gateway :8080)
3. `python setup/seed_redis.py` in this project (one-time)

---

## File Map

| File | Role |
|------|------|
| `setup/seed_config.yaml` | Static vendor params (base_url, models, capabilities) |
| `setup/seed_redis.py` | Writes all 7 Redis keys for 3 vendors × 5 models |
| `tests/conftest.py` | Global `gateway_url` + `gateway_key` fixtures |
| `tests/openai/conftest.py` | `openai_client` fixture + 5-model param + shared `WEATHER_TOOL` |
| `tests/openai/test_chat.py` | Non-stream + stream |
| `tests/openai/test_tools.py` | Function calling 2-turn |
| `tests/openai/test_json_mode.py` | `response_format=json_object` |
| `tests/openai/test_streaming_tools.py` | `stream=True` + tools |
| `tests/anthropic/conftest.py` | `anthropic_client` fixture + 5-model param + Anthropic `WEATHER_TOOL` |
| `tests/anthropic/test_chat.py` | Non-stream + stream |
| `tests/anthropic/test_tools.py` | Tool use 2-turn (Anthropic format) |
| `tests/anthropic/test_streaming_tools.py` | Streaming + tool use |
| `tests/zhipu/conftest.py` | OpenAI client w/ zhipu models + `WEATHER_TOOL` |
| `tests/zhipu/test_chat.py` | Non-stream + stream |
| `tests/zhipu/test_tools.py` | Function calling 2-turn |
| `tests/zhipu/test_json_mode.py` | JSON mode |
| `tests/zhipu/test_streaming_tools.py` | stream + tools |
| `.env.example` | Required env vars template |
| `requirements.txt` | Python deps |
| `pytest.ini` | Markers + asyncio config |

---

## Task 1: Project Scaffold

**Files:**
- Create: `D:/github/tokenplatform-sdk-compat/requirements.txt`
- Create: `D:/github/tokenplatform-sdk-compat/pytest.ini`
- Create: `D:/github/tokenplatform-sdk-compat/.env.example`
- Create: `D:/github/tokenplatform-sdk-compat/.gitignore`
- Create: `D:/github/tokenplatform-sdk-compat/tests/__init__.py`
- Create: `D:/github/tokenplatform-sdk-compat/tests/conftest.py`
- Create: `D:/github/tokenplatform-sdk-compat/setup/__init__.py`

- [ ] **Step 1: Create project directory and git init**

```bash
mkdir -p D:/github/tokenplatform-sdk-compat
cd D:/github/tokenplatform-sdk-compat
git init
mkdir -p setup tests/openai tests/anthropic tests/zhipu tests/agents
touch tests/__init__.py tests/openai/__init__.py tests/anthropic/__init__.py tests/zhipu/__init__.py setup/__init__.py
```

- [ ] **Step 2: Write requirements.txt**

`D:/github/tokenplatform-sdk-compat/requirements.txt`:
```
openai>=1.50.0
anthropic>=0.40.0
langchain>=0.3.0
langchain-openai>=0.2.0
langchain-anthropic>=0.2.0
langgraph>=0.2.0
pytest>=8.3.0
pytest-asyncio>=0.23.0
python-dotenv>=1.0.0
redis>=5.0.0
pyyaml>=6.0.1
openclaw-sdk>=0.5.0
```

- [ ] **Step 3: Write pytest.ini**

`D:/github/tokenplatform-sdk-compat/pytest.ini`:
```ini
[pytest]
asyncio_mode = auto
markers =
    tools: Function calling tests
    json_mode: JSON mode / structured output tests
    streaming: Streaming SSE tests
    streaming_tools: Streaming + function calling combined
    langchain: LangChain framework tests
    langgraph: LangGraph framework tests
    cli: CLI subprocess tests (require Docker)
    openclaw: OpenClaw daemon tests (require Docker)
```

- [ ] **Step 4: Write .env.example**

`D:/github/tokenplatform-sdk-compat/.env.example`:
```bash
# Gateway
GATEWAY_BASE_URL=http://localhost:8080
GATEWAY_API_KEY=tk-test-001
GATEWAY_HMAC_SECRET=your-64-char-hex-secret
REDIS_ADDR=127.0.0.1:6379

# Vendor upstream keys (used only by seed_redis.py)
OPENAI_API_KEY=sk-...
ANTHROPIC_API_KEY=sk-ant-...
ZHIPU_API_KEY=...
DEEPSEEK_API_KEY=sk-...
KIMI_API_KEY=sk-...
MINIMAX_API_KEY=...
QWEN_API_KEY=sk-...
HUNYUAN_API_KEY=...
DOUBAO_API_KEY=...
```

- [ ] **Step 5: Write .gitignore**

`D:/github/tokenplatform-sdk-compat/.gitignore`:
```
.env
__pycache__/
*.pyc
.pytest_cache/
.venv/
venv/
*.egg-info/
dist/
```

- [ ] **Step 6: Write tests/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/conftest.py`:
```python
import os
import pytest
from dotenv import load_dotenv

load_dotenv()


@pytest.fixture(scope="session")
def gateway_url() -> str:
    return os.getenv("GATEWAY_BASE_URL", "http://localhost:8080")


@pytest.fixture(scope="session")
def gateway_key() -> str:
    key = os.getenv("GATEWAY_API_KEY", "")
    assert key, "GATEWAY_API_KEY not set — copy .env.example to .env and fill in"
    return key
```

- [ ] **Step 7: Install deps and verify pytest runs**

```bash
cd D:/github/tokenplatform-sdk-compat
python -m venv .venv
.venv/Scripts/activate   # Windows
pip install -r requirements.txt
pytest --collect-only    # should show 0 tests, no errors
```

Expected output: `no tests ran` (no failures)

- [ ] **Step 8: Commit**

```bash
git add .
git commit -m "chore: project scaffold — requirements, pytest config, global fixtures"
```

---

## Task 2: seed_config.yaml

**Files:**
- Create: `D:/github/tokenplatform-sdk-compat/setup/seed_config.yaml`

- [ ] **Step 1: Write seed_config.yaml**

`D:/github/tokenplatform-sdk-compat/setup/seed_config.yaml`:
```yaml
vendors:
  openai:
    provider_id: openai
    name: OpenAI
    base_url: https://api.openai.com
    auth_type: bearer
    status: active
    account_id: openai-main
    models:
      gpt-5.5:
        upstream_model: gpt-5.5
        context_window: 1048576
        max_output: 16384
        capabilities: [chat, vision, tools]
      gpt-5.4:
        upstream_model: gpt-5.4
        context_window: 1048576
        max_output: 16384
        capabilities: [chat, vision, tools]
      gpt-5.4-mini:
        upstream_model: gpt-5.4-mini
        context_window: 409600
        max_output: 16384
        capabilities: [chat, vision, tools]
      gpt-5.4-nano:
        upstream_model: gpt-5.4-nano
        context_window: 409600
        max_output: 8192
        capabilities: [chat, tools]
      gpt-4.1:
        upstream_model: gpt-4.1
        context_window: 1048576
        max_output: 32768
        capabilities: [chat, vision, tools]

  anthropic:
    provider_id: anthropic
    name: Anthropic
    base_url: https://api.anthropic.com
    auth_type: x-api-key
    status: active
    account_id: anthropic-main
    models:
      claude-opus-4-7:
        upstream_model: claude-opus-4-7
        context_window: 1048576
        max_output: 32768
        capabilities: [chat, vision, tools]
      claude-sonnet-4-6:
        upstream_model: claude-sonnet-4-6
        context_window: 1048576
        max_output: 16384
        capabilities: [chat, vision, tools]
      claude-haiku-4-5:
        upstream_model: claude-haiku-4-5
        context_window: 204800
        max_output: 8192
        capabilities: [chat, vision, tools]
      claude-opus-4-6:
        upstream_model: claude-opus-4-6
        context_window: 1048576
        max_output: 32768
        capabilities: [chat, vision, tools]
      claude-sonnet-4-5:
        upstream_model: claude-sonnet-4-5
        context_window: 1048576
        max_output: 16384
        capabilities: [chat, vision, tools]

  zhipu:
    provider_id: zhipu
    name: ZhiPu GLM
    base_url: https://open.bigmodel.cn/api/paas/v4
    auth_type: jwt
    status: active
    account_id: zhipu-main
    models:
      GLM-5.1:
        upstream_model: glm-5.1
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]
      GLM-5:
        upstream_model: glm-5
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]
      GLM-5-Turbo:
        upstream_model: glm-5-turbo
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]
      GLM-4.7:
        upstream_model: glm-4.7
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]
      GLM-4.6:
        upstream_model: glm-4.6
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]

  deepseek:
    provider_id: deepseek
    name: DeepSeek
    base_url: https://api.deepseek.com
    auth_type: bearer
    status: active
    account_id: deepseek-main
    models:
      deepseek-v4-flash:
        upstream_model: deepseek-v4-flash
        context_window: 1048576
        max_output: 8192
        capabilities: [chat, tools]
      deepseek-v4-pro:
        upstream_model: deepseek-v4-pro
        context_window: 1048576
        max_output: 8192
        capabilities: [chat, tools]
      deepseek-chat:
        upstream_model: deepseek-chat
        context_window: 1048576
        max_output: 8192
        capabilities: [chat, tools]
      deepseek-reasoner:
        upstream_model: deepseek-reasoner
        context_window: 1048576
        max_output: 8192
        capabilities: [chat]        # reasoning model — no tools
      DeepSeek-R1:
        upstream_model: DeepSeek-R1
        context_window: 1048576
        max_output: 8192
        capabilities: [chat]        # reasoning model — no tools

  kimi:
    provider_id: kimi
    name: Kimi / Moonshot
    base_url: https://api.moonshot.cn/v1
    auth_type: bearer
    status: active
    account_id: kimi-main
    models:
      kimi-k2.6:
        upstream_model: kimi-k2.6
        context_window: 262144
        max_output: 8192
        capabilities: [chat, vision, tools]
      kimi-k2.5:
        upstream_model: kimi-k2.5
        context_window: 262144
        max_output: 8192
        capabilities: [chat, vision, tools]
      kimi-k2-0905-preview:
        upstream_model: kimi-k2-0905-preview
        context_window: 262144
        max_output: 8192
        capabilities: [chat, tools]
      kimi-k2-thinking:
        upstream_model: kimi-k2-thinking
        context_window: 262144
        max_output: 8192
        capabilities: [chat]        # thinking model — no tools
      kimi-k2-thinking-turbo:
        upstream_model: kimi-k2-thinking-turbo
        context_window: 262144
        max_output: 8192
        capabilities: [chat]        # thinking model — no tools

  minimax:
    provider_id: minimax
    name: MiniMax
    base_url: https://api.minimax.chat/v1
    auth_type: bearer
    status: active
    account_id: minimax-main
    models:
      MiniMax-M2.7:
        upstream_model: MiniMax-M2.7
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]
      MiniMax-M2.7-highspeed:
        upstream_model: MiniMax-M2.7-highspeed
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]
      MiniMax-M2.5:
        upstream_model: MiniMax-M2.5
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]
      MiniMax-M2.5-highspeed:
        upstream_model: MiniMax-M2.5-highspeed
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]
      MiniMax-M2.1:
        upstream_model: MiniMax-M2.1
        context_window: 204800
        max_output: 8192
        capabilities: [chat, tools]

  qwen:
    provider_id: qwen
    name: Qwen / Alibaba
    base_url: https://dashscope.aliyuncs.com/compatible-mode/v1
    auth_type: bearer
    status: active
    account_id: qwen-main
    models:
      qwen3.6-max-preview:
        upstream_model: qwen3.6-max-preview
        context_window: 1048576
        max_output: 8192
        capabilities: [chat, tools]
      qwen3-max:
        upstream_model: qwen3-max
        context_window: 1048576
        max_output: 8192
        capabilities: [chat, tools]
      qwen3.6-plus:
        upstream_model: qwen3.6-plus
        context_window: 1048576
        max_output: 8192
        capabilities: [chat, tools]
      qwen3.6-flash:
        upstream_model: qwen3.6-flash
        context_window: 1048576
        max_output: 8192
        capabilities: [chat, tools]
      qwen-plus:
        upstream_model: qwen-plus
        context_window: 1048576
        max_output: 8192
        capabilities: [chat, tools]

  hunyuan:
    provider_id: hunyuan
    name: Hunyuan / Tencent
    base_url: https://api.hunyuan.cloud.tencent.com/v1
    auth_type: bearer
    status: active
    account_id: hunyuan-main
    models:
      HY-2.0-Think:
        upstream_model: hunyuan-t1-latest
        context_window: 131072
        max_output: 4096
        capabilities: [chat, tools]
      HY-2.0-Instruct:
        upstream_model: hunyuan-turbos-latest
        context_window: 131072
        max_output: 4096
        capabilities: [chat, tools]
      hunyuan-t1-latest:
        upstream_model: hunyuan-t1-latest
        context_window: 131072
        max_output: 4096
        capabilities: [chat, tools]
      hunyuan-turbos-latest:
        upstream_model: hunyuan-turbos-latest
        context_window: 131072
        max_output: 4096
        capabilities: [chat, tools]
      HY-Vision-1.5:
        upstream_model: hunyuan-vision-v2
        context_window: 24576
        max_output: 2048
        capabilities: [chat, vision]  # vision model — no tools

  doubao:
    provider_id: doubao
    name: Doubao / ByteDance
    base_url: https://ark.cn-beijing.volces.com/api/v3
    auth_type: bearer
    status: active
    account_id: doubao-main
    models:
      Doubao-Seed-2.0-pro:
        upstream_model: doubao-seed-2.0-pro-250615
        context_window: 131072
        max_output: 4096
        capabilities: [chat, vision, tools]
      Doubao-Seed-2.0-Code:
        upstream_model: doubao-seed-2.0-code-250616
        context_window: 262144
        max_output: 4096
        capabilities: [chat, tools]
      Doubao-Seed-2.0-lite:
        upstream_model: doubao-seed-2.0-lite-250615
        context_window: 131072
        max_output: 4096
        capabilities: [chat, vision, tools]
      Doubao-Seed-2.0-mini:
        upstream_model: doubao-seed-2.0-mini-250615
        context_window: 131072
        max_output: 4096
        capabilities: [chat, vision, tools]
      Doubao-Seedance-2.0:
        upstream_model: doubao-seedance-2.0
        context_window: 0
        max_output: 0
        capabilities: [video]        # video model — skip all chat tests
```

- [ ] **Step 2: Commit**

```bash
git add setup/seed_config.yaml
git commit -m "chore: add seed_config.yaml for 3 vendors × 5 models"
```

---

## Task 3: seed_redis.py

**Files:**
- Create: `D:/github/tokenplatform-sdk-compat/setup/seed_redis.py`

- [ ] **Step 1: Write seed_redis.py**

`D:/github/tokenplatform-sdk-compat/setup/seed_redis.py`:
```python
#!/usr/bin/env python3
"""
Seed Redis with test data for tokenplatform-sdk-compat.

Usage:
    cp .env.example .env   # fill in your keys
    python setup/seed_redis.py

Writes:
    gw:providers (3 entries)     — vendor base_url / auth_type
    gw:model_catalog (15 entries)— model capabilities / context
    gw:routes (15 entries)       — model → provider routing
    gw:keypool (15 entries)      — upstream API keys per model
    gw:keymeta (1 entry)         — test client key HMAC hash
    gw:platform:config           — timeouts / rate limits
    gw:security:policy           — empty (allow all)
"""
import hashlib
import hmac
import json
import os
import sys
from pathlib import Path

import redis
import yaml
from dotenv import load_dotenv

load_dotenv()

REDIS_ADDR        = os.getenv("REDIS_ADDR", "127.0.0.1:6379")
HMAC_SECRET       = os.getenv("GATEWAY_HMAC_SECRET", "")
GATEWAY_API_KEY   = os.getenv("GATEWAY_API_KEY", "tk-test-001")
CLIENT_KEY_ID     = "key-test-001"
TENANT_ID         = "tenant-test-001"

VENDOR_KEYS = {
    "openai":    os.getenv("OPENAI_API_KEY", ""),
    "anthropic": os.getenv("ANTHROPIC_API_KEY", ""),
    "zhipu":     os.getenv("ZHIPU_API_KEY", ""),
    "deepseek":  os.getenv("DEEPSEEK_API_KEY", ""),
    "kimi":      os.getenv("KIMI_API_KEY", ""),
    "minimax":   os.getenv("MINIMAX_API_KEY", ""),
    "qwen":      os.getenv("QWEN_API_KEY", ""),
    "hunyuan":   os.getenv("HUNYUAN_API_KEY", ""),
    "doubao":    os.getenv("DOUBAO_API_KEY", ""),
}


def _hmac(raw_key: str, secret: str) -> str:
    return hmac.new(secret.encode(), raw_key.encode(), hashlib.sha256).hexdigest()


def _load_config() -> dict:
    path = Path(__file__).parent / "seed_config.yaml"
    with open(path, encoding="utf-8") as f:
        return yaml.safe_load(f)


def main() -> None:
    if not HMAC_SECRET:
        print("ERROR: GATEWAY_HMAC_SECRET not set in .env", file=sys.stderr)
        sys.exit(1)

    host, port = REDIS_ADDR.rsplit(":", 1)
    r = redis.Redis(host=host, port=int(port), decode_responses=True)
    r.ping()
    print(f"✅ Redis connected: {REDIS_ADDR}\n")

    cfg = _load_config()

    for vendor_id, vendor in cfg["vendors"].items():
        api_key    = VENDOR_KEYS.get(vendor_id, "")
        account_id = vendor["account_id"]

        # 1. gw:providers
        r.hset("gw:providers", vendor_id, json.dumps({
            "id":       vendor_id,
            "name":     vendor["name"],
            "base_url": vendor["base_url"],
            "auth_type":vendor["auth_type"],
            "status":   vendor["status"],
        }))
        print(f"gw:providers[{vendor_id}] ✓")

        for model_id, mc in vendor["models"].items():
            # 2. gw:model_catalog
            r.hset("gw:model_catalog", model_id, json.dumps({
                "model_id":       model_id,
                "display_name":   model_id,
                "capabilities":   mc["capabilities"],
                "context_window": mc["context_window"],
                "max_output":     mc["max_output"],
                "owned_by":       vendor_id,
            }))

            # 3. gw:routes
            r.hset("gw:routes", model_id, json.dumps({
                "model_id": model_id,
                "providers": [{
                    "provider_id":    vendor_id,
                    "account_id":     account_id,
                    "upstream_model": mc["upstream_model"],
                    "priority":       1,
                    "weight":         100,
                    "status":         "active",
                }],
                "fallback_model":   "",
                "default_strategy": "fixed_order",
            }))

            # 4. gw:keypool  field = "{account_id}:{model_id}"
            pool_field = f"{account_id}:{model_id}"
            if api_key:
                r.hset("gw:keypool", pool_field, json.dumps({
                    "account_id": account_id,
                    "model_id":   model_id,
                    "strategy":   "fixed_priority",
                    "keys": [{
                        "key_id":    f"{vendor_id}-key-001",
                        "plaintext": api_key,
                        "priority":  1,
                        "weight":    100,
                        "rpm_limit": 500,
                        "tpm_limit": 500000,
                        "status":    "enabled",
                    }],
                }))
            else:
                print(f"  ⚠️  {vendor_id}/{model_id}: VENDOR KEY not set, skipping keypool")
                continue

            print(f"  {model_id} ✓")

    # 5. gw:keymeta
    key_hash = _hmac(GATEWAY_API_KEY, HMAC_SECRET)
    r.hset("gw:keymeta", key_hash, json.dumps({
        "key_id":         CLIENT_KEY_ID,
        "workspace_id":   "ws-test-001",
        "tenant_id":      TENANT_ID,
        "status":         "active",
        "expires_at":     0,
        "ip_whitelist":   [],
        "allowed_models": [],
        "rpm_limit":      1000,
        "tpm_limit":      1000000,
        "cc_limit":       50,
        "sse_concurrency":20,
        "quota_refs":     [],
        "key_hash":       key_hash,
    }))
    print(f"\ngw:keymeta[{key_hash[:12]}...] ✓")

    # 6. gw:platform:config
    r.set("gw:platform:config", json.dumps({
        "platform_rpm":         10000,
        "platform_cc":          500,
        "default_strategy":     "fixed_order",
        "default_markup":       0.0,
        "default_timeout_ms":   60000,
        "stream_timeout_ms":    300000,
        "first_token_timeout_ms": 30000,
        "max_body_size":        10485760,
    }))
    print("gw:platform:config ✓")

    # 7. gw:security:policy
    r.set("gw:security:policy", json.dumps({
        "revoked_keys": [],
        "blocked_ips":  [],
        "updated_at":   0,
    }))
    print("gw:security:policy ✓")

    print(f"\n{'─'*50}")
    print("✅  Redis seeded. Gateway ready for compat tests.")
    print(f"    GATEWAY_API_KEY : {GATEWAY_API_KEY}")
    print(f"    Key hash        : {key_hash}")


if __name__ == "__main__":
    main()
```

- [ ] **Step 2: Verify seed script runs (dry-run with Redis up)**

```bash
# Ensure Redis is running: docker compose up -d (in gateway project)
cd D:/github/tokenplatform-sdk-compat
cp .env.example .env
# Fill in GATEWAY_HMAC_SECRET + vendor API keys in .env
python setup/seed_redis.py
```

Expected: `✅ Redis seeded.` with 15 model lines printed, no ERROR.

- [ ] **Step 3: Commit**

```bash
git add setup/seed_redis.py
git commit -m "feat(setup): add seed_redis.py — seeds 3 vendors × 5 models into Redis"
```

---

## Task 4: OpenAI — conftest + test_chat.py

**Files:**
- Create: `tests/openai/conftest.py`
- Create: `tests/openai/test_chat.py`

- [ ] **Step 1: Write tests/openai/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/openai/conftest.py`:
```python
import pytest
import openai

MODELS = [
    "openai/gpt-5.5",
    "openai/gpt-5.4",
    "openai/gpt-5.4-mini",
    "openai/gpt-5.4-nano",
    "openai/gpt-4.1",
]

WEATHER_TOOL = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {
                "city": {"type": "string", "description": "City name, e.g. Beijing"}
            },
            "required": ["city"],
        },
    },
}


@pytest.fixture(scope="session")
def openai_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write tests/openai/test_chat.py**

`D:/github/tokenplatform-sdk-compat/tests/openai/test_chat.py`:
```python
"""Non-streaming and streaming chat — all 5 OpenAI models."""
import pytest


def test_chat_nonstream(openai_client, model):
    resp = openai_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip(), f"Empty response for {model}"
    assert "gateway ok" in content.lower(), f"Expected 'gateway ok' in: {content!r}"
    assert resp.choices[0].finish_reason == "stop"


def test_chat_stream(openai_client, model):
    chunks = []
    stream = openai_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
        stream=True,
    )
    for chunk in stream:
        delta = chunk.choices[0].delta.content
        if delta:
            chunks.append(delta)
    text = "".join(chunks)
    assert text.strip(), f"Empty streamed response for {model}"
    assert "gateway ok" in text.lower(), f"Expected 'gateway ok' in streamed: {text!r}"
```

- [ ] **Step 3: Run and verify these tests fail with gateway not running (expected)**

```bash
pytest tests/openai/test_chat.py -v --no-header 2>&1 | head -20
```

Expected: connection refused errors (gateway not up) or PASSED if gateway is running.

- [ ] **Step 4: Commit**

```bash
git add tests/openai/conftest.py tests/openai/test_chat.py
git commit -m "test(openai): add chat tests — non-stream + stream × 5 models"
```

---

## Task 5: OpenAI — test_tools.py

**Files:**
- Create: `tests/openai/test_tools.py`

- [ ] **Step 1: Write tests/openai/test_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/openai/test_tools.py`:
```python
"""Function calling (2-turn) — all 5 OpenAI models."""
import json
import pytest
from tests.openai.conftest import WEATHER_TOOL


@pytest.mark.tools
def test_function_calling_two_turns(openai_client, model):
    # Turn 1: expect tool_calls
    messages = [{"role": "user", "content": "What is the weather in Beijing right now?"}]
    resp1 = openai_client.chat.completions.create(
        model=model,
        messages=messages,
        tools=[WEATHER_TOOL],
        max_tokens=200,
    )
    assert resp1.choices[0].finish_reason == "tool_calls", (
        f"[{model}] Expected finish_reason=tool_calls, got {resp1.choices[0].finish_reason}"
    )
    tool_calls = resp1.choices[0].message.tool_calls
    assert tool_calls, f"[{model}] No tool_calls in response"
    tc = tool_calls[0]
    assert tc.function.name == "get_weather", (
        f"[{model}] Expected get_weather, got {tc.function.name}"
    )
    args = json.loads(tc.function.arguments)
    assert "city" in args, f"[{model}] Missing 'city' in args: {args}"

    # Turn 2: inject tool result, expect final answer
    messages.append(resp1.choices[0].message)
    messages.append({
        "role": "tool",
        "tool_call_id": tc.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    })
    resp2 = openai_client.chat.completions.create(
        model=model,
        messages=messages,
        tools=[WEATHER_TOOL],
        max_tokens=200,
    )
    assert resp2.choices[0].finish_reason == "stop", (
        f"[{model}] Turn2 finish_reason={resp2.choices[0].finish_reason}"
    )
    content2 = resp2.choices[0].message.content or ""
    assert content2.strip(), f"[{model}] Empty content in turn 2"
    assert any(kw in content2 for kw in ["22", "Beijing", "Sunny", "sunny", "clear"]), (
        f"[{model}] Tool result not reflected in: {content2!r}"
    )
```

- [ ] **Step 2: Run test in isolation**

```bash
pytest tests/openai/test_tools.py -v -m tools
```

Expected: 5 PASSED (one per model) when gateway + Redis are running with valid keys.

- [ ] **Step 3: Commit**

```bash
git add tests/openai/test_tools.py
git commit -m "test(openai): add function calling 2-turn tests × 5 models"
```

---

## Task 6: OpenAI — test_json_mode.py

**Files:**
- Create: `tests/openai/test_json_mode.py`

- [ ] **Step 1: Write tests/openai/test_json_mode.py**

`D:/github/tokenplatform-sdk-compat/tests/openai/test_json_mode.py`:
```python
"""JSON mode (response_format=json_object) — all 5 OpenAI models."""
import json
import pytest


@pytest.mark.json_mode
def test_json_mode_response(openai_client, model):
    resp = openai_client.chat.completions.create(
        model=model,
        messages=[
            {"role": "system", "content": "You must respond only with valid JSON."},
            {
                "role": "user",
                "content": (
                    'Return a JSON object describing Shanghai with keys '
                    '"city" (string), "country" (string), "population_million" (number).'
                ),
            },
        ],
        response_format={"type": "json_object"},
        max_tokens=150,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip(), f"[{model}] Empty response"
    try:
        data = json.loads(content)
    except json.JSONDecodeError as e:
        pytest.fail(f"[{model}] Response is not valid JSON: {e}\nContent: {content!r}")
    assert isinstance(data, dict), f"[{model}] Expected JSON object, got: {type(data)}"
    # At least one expected key should be present
    assert any(k in data for k in ("city", "country", "population_million")), (
        f"[{model}] None of the expected keys found in: {data}"
    )
```

- [ ] **Step 2: Run**

```bash
pytest tests/openai/test_json_mode.py -v -m json_mode
```

Expected: 5 PASSED.

- [ ] **Step 3: Commit**

```bash
git add tests/openai/test_json_mode.py
git commit -m "test(openai): add JSON mode tests × 5 models"
```

---

## Task 7: OpenAI — test_streaming_tools.py

**Files:**
- Create: `tests/openai/test_streaming_tools.py`

- [ ] **Step 1: Write tests/openai/test_streaming_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/openai/test_streaming_tools.py`:
```python
"""Streaming + function calling combined — all 5 OpenAI models."""
import json
import pytest
from tests.openai.conftest import WEATHER_TOOL


@pytest.mark.streaming_tools
def test_streaming_tool_call(openai_client, model):
    accumulated_name = ""
    accumulated_args = ""
    tool_call_id     = None
    finish_reason    = None

    stream = openai_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL],
        stream=True,
        max_tokens=200,
    )
    for chunk in stream:
        choice = chunk.choices[0]
        if choice.finish_reason:
            finish_reason = choice.finish_reason
        delta = choice.delta
        if delta.tool_calls:
            tc_delta = delta.tool_calls[0]
            if tc_delta.id:
                tool_call_id = tc_delta.id
            if tc_delta.function and tc_delta.function.name:
                accumulated_name += tc_delta.function.name
            if tc_delta.function and tc_delta.function.arguments:
                accumulated_args += tc_delta.function.arguments

    assert finish_reason == "tool_calls", (
        f"[{model}] Expected finish_reason=tool_calls, got {finish_reason}"
    )
    assert accumulated_name == "get_weather", (
        f"[{model}] Expected get_weather, accumulated: {accumulated_name!r}"
    )
    assert tool_call_id, f"[{model}] No tool_call_id received in stream"
    try:
        parsed = json.loads(accumulated_args)
    except json.JSONDecodeError as e:
        pytest.fail(f"[{model}] Accumulated arguments not valid JSON: {e}\nRaw: {accumulated_args!r}")
    assert "city" in parsed, f"[{model}] 'city' not in parsed args: {parsed}"
```

- [ ] **Step 2: Run**

```bash
pytest tests/openai/test_streaming_tools.py -v -m streaming_tools
```

Expected: 5 PASSED.

- [ ] **Step 3: Commit**

```bash
git add tests/openai/test_streaming_tools.py
git commit -m "test(openai): add streaming + function calling tests × 5 models"
```

---

## Task 8: Anthropic — conftest + test_chat.py

**Files:**
- Create: `tests/anthropic/conftest.py`
- Create: `tests/anthropic/test_chat.py`

- [ ] **Step 1: Write tests/anthropic/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/anthropic/conftest.py`:
```python
import pytest
import anthropic

MODELS = [
    "anthropic/claude-opus-4-7",
    "anthropic/claude-sonnet-4-6",
    "anthropic/claude-haiku-4-5",
    "anthropic/claude-opus-4-6",
    "anthropic/claude-sonnet-4-5",
]

# Anthropic tool format (different from OpenAI)
WEATHER_TOOL = {
    "name": "get_weather",
    "description": "Get the current weather for a city.",
    "input_schema": {
        "type": "object",
        "properties": {
            "city": {"type": "string", "description": "City name, e.g. Beijing"}
        },
        "required": ["city"],
    },
}


@pytest.fixture(scope="session")
def anthropic_client(gateway_url: str, gateway_key: str) -> anthropic.Anthropic:
    # Anthropic SDK appends /v1/messages — gateway must handle POST /v1/messages
    return anthropic.Anthropic(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write tests/anthropic/test_chat.py**

`D:/github/tokenplatform-sdk-compat/tests/anthropic/test_chat.py`:
```python
"""Non-streaming and streaming chat — all 5 Anthropic models."""
import pytest


def test_chat_nonstream(anthropic_client, model):
    msg = anthropic_client.messages.create(
        model=model,
        max_tokens=30,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
    )
    content = msg.content[0].text if msg.content else ""
    assert content.strip(), f"[{model}] Empty response"
    assert "gateway ok" in content.lower(), f"[{model}] Expected 'gateway ok' in: {content!r}"
    assert msg.stop_reason == "end_turn"


def test_chat_stream(anthropic_client, model):
    chunks = []
    with anthropic_client.messages.stream(
        model=model,
        max_tokens=30,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
    ) as stream:
        for text in stream.text_stream:
            chunks.append(text)
    text = "".join(chunks)
    assert text.strip(), f"[{model}] Empty streamed response"
    assert "gateway ok" in text.lower(), f"[{model}] Expected 'gateway ok' in: {text!r}"
```

- [ ] **Step 3: Run**

```bash
pytest tests/anthropic/test_chat.py -v
```

Expected: 10 PASSED (5 models × 2 tests).

- [ ] **Step 4: Commit**

```bash
git add tests/anthropic/conftest.py tests/anthropic/test_chat.py
git commit -m "test(anthropic): add chat tests × 5 models"
```

---

## Task 9: Anthropic — test_tools.py

**Files:**
- Create: `tests/anthropic/test_tools.py`

- [ ] **Step 1: Write tests/anthropic/test_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/anthropic/test_tools.py`:
```python
"""Tool use 2-turn (Anthropic protocol) — all 5 models."""
import json
import pytest
from tests.anthropic.conftest import WEATHER_TOOL


@pytest.mark.tools
def test_tool_use_two_turns(anthropic_client, model):
    # Turn 1: expect tool_use stop_reason
    resp1 = anthropic_client.messages.create(
        model=model,
        max_tokens=300,
        tools=[WEATHER_TOOL],
        messages=[{"role": "user", "content": "What is the weather in Beijing right now?"}],
    )
    assert resp1.stop_reason == "tool_use", (
        f"[{model}] Expected stop_reason=tool_use, got {resp1.stop_reason}"
    )
    tool_use_block = next(
        (b for b in resp1.content if b.type == "tool_use"), None
    )
    assert tool_use_block, f"[{model}] No tool_use block in response"
    assert tool_use_block.name == "get_weather", (
        f"[{model}] Expected get_weather, got {tool_use_block.name}"
    )
    assert "city" in tool_use_block.input, (
        f"[{model}] Missing 'city' in input: {tool_use_block.input}"
    )

    # Turn 2: inject tool result
    tool_result = {
        "type": "tool_result",
        "tool_use_id": tool_use_block.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    }
    resp2 = anthropic_client.messages.create(
        model=model,
        max_tokens=300,
        tools=[WEATHER_TOOL],
        messages=[
            {"role": "user", "content": "What is the weather in Beijing right now?"},
            {"role": "assistant", "content": resp1.content},
            {"role": "user", "content": [tool_result]},
        ],
    )
    assert resp2.stop_reason == "end_turn", (
        f"[{model}] Turn2 stop_reason={resp2.stop_reason}"
    )
    content2 = resp2.content[0].text if resp2.content else ""
    assert content2.strip(), f"[{model}] Empty turn 2 response"
    assert any(kw in content2 for kw in ["22", "Beijing", "Sunny", "sunny"]), (
        f"[{model}] Tool result not reflected in: {content2!r}"
    )
```

- [ ] **Step 2: Run**

```bash
pytest tests/anthropic/test_tools.py -v -m tools
```

Expected: 5 PASSED.

- [ ] **Step 3: Commit**

```bash
git add tests/anthropic/test_tools.py
git commit -m "test(anthropic): add tool use 2-turn tests × 5 models"
```

---

## Task 10: Anthropic — test_streaming_tools.py

**Files:**
- Create: `tests/anthropic/test_streaming_tools.py`

- [ ] **Step 1: Write tests/anthropic/test_streaming_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/anthropic/test_streaming_tools.py`:
```python
"""Streaming + tool use (Anthropic protocol) — all 5 models."""
import json
import pytest
from tests.anthropic.conftest import WEATHER_TOOL


@pytest.mark.streaming_tools
def test_streaming_tool_use(anthropic_client, model):
    tool_use_id   = None
    tool_name     = None
    tool_args_raw = ""
    stop_reason   = None

    with anthropic_client.messages.stream(
        model=model,
        max_tokens=300,
        tools=[WEATHER_TOOL],
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
    ) as stream:
        for event in stream:
            etype = getattr(event, "type", None)
            if etype == "content_block_start":
                block = event.content_block
                if getattr(block, "type", None) == "tool_use":
                    tool_use_id = block.id
                    tool_name   = block.name
            elif etype == "content_block_delta":
                delta = event.delta
                if getattr(delta, "type", None) == "input_json_delta":
                    tool_args_raw += delta.partial_json
        msg = stream.get_final_message()
        stop_reason = msg.stop_reason

    assert stop_reason == "tool_use", (
        f"[{model}] Expected stop_reason=tool_use, got {stop_reason}"
    )
    assert tool_name == "get_weather", (
        f"[{model}] Expected get_weather, got {tool_name!r}"
    )
    assert tool_use_id, f"[{model}] No tool_use_id received"
    try:
        parsed = json.loads(tool_args_raw)
    except json.JSONDecodeError as e:
        pytest.fail(f"[{model}] Tool args not valid JSON: {e}\nRaw: {tool_args_raw!r}")
    assert "city" in parsed, f"[{model}] 'city' not in parsed args: {parsed}"
```

- [ ] **Step 2: Run**

```bash
pytest tests/anthropic/test_streaming_tools.py -v -m streaming_tools
```

Expected: 5 PASSED.

- [ ] **Step 3: Commit**

```bash
git add tests/anthropic/test_streaming_tools.py
git commit -m "test(anthropic): add streaming tool use tests × 5 models"
```

---

## Task 11: ZhiPu — conftest + all 4 test files

**Files:**
- Create: `tests/zhipu/conftest.py`
- Create: `tests/zhipu/test_chat.py`
- Create: `tests/zhipu/test_tools.py`
- Create: `tests/zhipu/test_json_mode.py`
- Create: `tests/zhipu/test_streaming_tools.py`

ZhiPu is accessed via OpenAI SDK (gateway's inbound is OpenAI compat), model names use `zhipu/` prefix. The gateway's ZhiPu adapter handles JWT HS256 signing outbound.

- [ ] **Step 1: Write tests/zhipu/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/zhipu/conftest.py`:
```python
import pytest
import openai

MODELS = [
    "zhipu/GLM-5.1",
    "zhipu/GLM-5",
    "zhipu/GLM-5-Turbo",
    "zhipu/GLM-4.7",
    "zhipu/GLM-4.6",
]

WEATHER_TOOL = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {
                "city": {"type": "string", "description": "City name"}
            },
            "required": ["city"],
        },
    },
}


@pytest.fixture(scope="session")
def zhipu_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    # ZhiPu is OpenAI-compat inbound; gateway handles JWT outbound
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write tests/zhipu/test_chat.py**

`D:/github/tokenplatform-sdk-compat/tests/zhipu/test_chat.py`:
```python
"""Non-streaming and streaming chat — all 5 ZhiPu GLM models."""


def test_chat_nonstream(zhipu_client, model):
    resp = zhipu_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip(), f"[{model}] Empty response"
    assert "gateway ok" in content.lower(), f"[{model}] Expected 'gateway ok' in: {content!r}"
    assert resp.choices[0].finish_reason == "stop"


def test_chat_stream(zhipu_client, model):
    chunks = []
    stream = zhipu_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
        stream=True,
    )
    for chunk in stream:
        delta = chunk.choices[0].delta.content
        if delta:
            chunks.append(delta)
    text = "".join(chunks)
    assert text.strip(), f"[{model}] Empty streamed response"
    assert "gateway ok" in text.lower(), f"[{model}] Expected 'gateway ok' in: {text!r}"
```

- [ ] **Step 3: Write tests/zhipu/test_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/zhipu/test_tools.py`:
```python
"""Function calling 2-turn — all 5 ZhiPu GLM models."""
import json
import pytest
from tests.zhipu.conftest import WEATHER_TOOL


@pytest.mark.tools
def test_function_calling_two_turns(zhipu_client, model):
    messages = [{"role": "user", "content": "What is the weather in Beijing right now?"}]
    resp1 = zhipu_client.chat.completions.create(
        model=model,
        messages=messages,
        tools=[WEATHER_TOOL],
        max_tokens=200,
    )
    assert resp1.choices[0].finish_reason == "tool_calls", (
        f"[{model}] Expected tool_calls, got {resp1.choices[0].finish_reason}"
    )
    tc = resp1.choices[0].message.tool_calls[0]
    assert tc.function.name == "get_weather"
    args = json.loads(tc.function.arguments)
    assert "city" in args

    messages.append(resp1.choices[0].message)
    messages.append({
        "role": "tool",
        "tool_call_id": tc.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    })
    resp2 = zhipu_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp2.choices[0].finish_reason == "stop"
    content2 = resp2.choices[0].message.content or ""
    assert content2.strip()
    assert any(kw in content2 for kw in ["22", "Beijing", "Sunny", "sunny"])
```

- [ ] **Step 4: Write tests/zhipu/test_json_mode.py**

`D:/github/tokenplatform-sdk-compat/tests/zhipu/test_json_mode.py`:
```python
"""JSON mode — all 5 ZhiPu GLM models."""
import json
import pytest


@pytest.mark.json_mode
def test_json_mode_response(zhipu_client, model):
    resp = zhipu_client.chat.completions.create(
        model=model,
        messages=[
            {"role": "system", "content": "You must respond only with valid JSON."},
            {
                "role": "user",
                "content": (
                    'Return a JSON object describing Shanghai with keys '
                    '"city" (string), "country" (string), "population_million" (number).'
                ),
            },
        ],
        response_format={"type": "json_object"},
        max_tokens=150,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip(), f"[{model}] Empty response"
    try:
        data = json.loads(content)
    except json.JSONDecodeError as e:
        pytest.fail(f"[{model}] Not valid JSON: {e}\nContent: {content!r}")
    assert isinstance(data, dict)
    assert any(k in data for k in ("city", "country", "population_million"))
```

- [ ] **Step 5: Write tests/zhipu/test_streaming_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/zhipu/test_streaming_tools.py`:
```python
"""Streaming + function calling — all 5 ZhiPu GLM models."""
import json
import pytest
from tests.zhipu.conftest import WEATHER_TOOL


@pytest.mark.streaming_tools
def test_streaming_tool_call(zhipu_client, model):
    accumulated_name = ""
    accumulated_args = ""
    tool_call_id     = None
    finish_reason    = None

    stream = zhipu_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL],
        stream=True,
        max_tokens=200,
    )
    for chunk in stream:
        choice = chunk.choices[0]
        if choice.finish_reason:
            finish_reason = choice.finish_reason
        delta = choice.delta
        if delta.tool_calls:
            tc_delta = delta.tool_calls[0]
            if tc_delta.id:
                tool_call_id = tc_delta.id
            if tc_delta.function and tc_delta.function.name:
                accumulated_name += tc_delta.function.name
            if tc_delta.function and tc_delta.function.arguments:
                accumulated_args += tc_delta.function.arguments

    assert finish_reason == "tool_calls", f"[{model}] finish_reason={finish_reason}"
    assert accumulated_name == "get_weather"
    assert tool_call_id
    parsed = json.loads(accumulated_args)
    assert "city" in parsed
```

- [ ] **Step 6: Run all ZhiPu tests**

```bash
pytest tests/zhipu/ -v
```

Expected: 25 PASSED (5 models × 5 tests).

- [ ] **Step 7: Commit**

```bash
git add tests/zhipu/
git commit -m "test(zhipu): add full test suite — chat/tools/json_mode/streaming × 5 GLM models"
```

---

## Task 11.5: Cross-Protocol Routing Tests

**Files:**
- Create: `tests/cross_protocol/__init__.py`
- Create: `tests/cross_protocol/conftest.py`
- Create: `tests/cross_protocol/test_openai_in_upstream.py`
- Create: `tests/cross_protocol/test_anthropic_in_upstream.py`

This task tests the gateway's **protocol translation layer**: client enters via protocol A, gateway routes to upstream B, response must be returned in protocol A format.

**Why this matters:** The gateway's core value is transparent protocol translation — a client using Anthropic SDK should be able to call any upstream (OpenAI, ZhiPu, DeepSeek, etc.) and always get a valid Anthropic-format response. If the translation layer breaks, clients get garbled responses.

**Prerequisite:** Tasks 4–11 must be complete (OpenAI + Anthropic + ZhiPu fixtures and Redis data ready).

- [ ] **Step 1: Create `tests/cross_protocol/__init__.py`**

```bash
mkdir -p "D:/github/tokenplatform-sdk-compat/tests/cross_protocol"
touch "D:/github/tokenplatform-sdk-compat/tests/cross_protocol/__init__.py"
```

- [ ] **Step 2: Write `tests/cross_protocol/conftest.py`**

`D:/github/tokenplatform-sdk-compat/tests/cross_protocol/conftest.py`:
```python
import pytest
import openai
import anthropic

# One representative model per upstream vendor for cross-protocol testing
UPSTREAM_MODELS = {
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

# Vendors confirmed to support function calling
TOOLS_VENDORS = {
    "openai", "anthropic", "zhipu", "deepseek", "kimi",
    "minimax", "qwen", "doubao",
}
# hunyuan excluded — JSON mode / streaming tools unconfirmed

WEATHER_TOOL_OPENAI = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {"city": {"type": "string"}},
            "required": ["city"],
        },
    },
}

WEATHER_TOOL_ANTHROPIC = {
    "name": "get_weather",
    "description": "Get the current weather for a city.",
    "input_schema": {
        "type": "object",
        "properties": {"city": {"type": "string"}},
        "required": ["city"],
    },
}


@pytest.fixture(scope="session")
def openai_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(scope="session")
def anthropic_client(gateway_url: str, gateway_key: str) -> anthropic.Anthropic:
    return anthropic.Anthropic(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(
    params=list(UPSTREAM_MODELS.keys()),
    ids=list(UPSTREAM_MODELS.keys()),
)
def upstream_vendor(request) -> str:
    return request.param


@pytest.fixture
def upstream_model(upstream_vendor: str) -> str:
    return UPSTREAM_MODELS[upstream_vendor]
```

- [ ] **Step 3: Write `tests/cross_protocol/test_openai_in_upstream.py`**

`D:/github/tokenplatform-sdk-compat/tests/cross_protocol/test_openai_in_upstream.py`:
```python
"""
OpenAI inbound protocol → any upstream vendor.

Client uses OpenAI SDK (POST /v1/chat/completions).
Gateway routes to the specified upstream.
Response MUST always be in OpenAI format regardless of which upstream was used.
"""
import json
import pytest
from tests.cross_protocol.conftest import WEATHER_TOOL_OPENAI, TOOLS_VENDORS


def test_openai_in_chat_nonstream(openai_client, upstream_model, upstream_vendor):
    resp = openai_client.chat.completions.create(
        model=upstream_model,
        messages=[{"role": "user", "content": "Reply with exactly: gateway ok"}],
        max_tokens=20,
    )
    # OpenAI format assertions — must pass regardless of upstream
    assert resp.choices, f"[→{upstream_vendor}] No choices in response"
    content = resp.choices[0].message.content or ""
    assert content.strip(), f"[→{upstream_vendor}] Empty content"
    assert "gateway ok" in content.lower(), (
        f"[→{upstream_vendor}] Expected 'gateway ok', got: {content!r}"
    )
    assert resp.choices[0].finish_reason == "stop", (
        f"[→{upstream_vendor}] finish_reason={resp.choices[0].finish_reason}"
    )
    assert resp.id, f"[→{upstream_vendor}] Missing id"
    assert resp.usage is not None, f"[→{upstream_vendor}] Missing usage"
    assert resp.usage.prompt_tokens > 0
    assert resp.usage.completion_tokens > 0


def test_openai_in_chat_stream(openai_client, upstream_model, upstream_vendor):
    chunks = []
    stream = openai_client.chat.completions.create(
        model=upstream_model,
        messages=[{"role": "user", "content": "Reply with exactly: gateway ok"}],
        max_tokens=20,
        stream=True,
    )
    for chunk in stream:
        # Every chunk must be OpenAI SSE format
        assert hasattr(chunk, "choices"), f"[→{upstream_vendor}] Chunk missing choices"
        assert chunk.choices, f"[→{upstream_vendor}] Empty choices in chunk"
        delta = chunk.choices[0].delta.content
        if delta:
            chunks.append(delta)
    text = "".join(chunks)
    assert text.strip(), f"[→{upstream_vendor}] Empty streamed response"
    assert "gateway ok" in text.lower(), (
        f"[→{upstream_vendor}] Expected 'gateway ok' in stream: {text!r}"
    )


@pytest.mark.tools
def test_openai_in_tools(openai_client, upstream_model, upstream_vendor):
    """OpenAI tools format → upstream → tool_calls MUST come back in OpenAI format."""
    if upstream_vendor not in TOOLS_VENDORS:
        pytest.skip(f"[→{upstream_vendor}] tools not confirmed for this vendor")

    messages = [{"role": "user", "content": "What is the weather in Beijing?"}]
    resp = openai_client.chat.completions.create(
        model=upstream_model,
        messages=messages,
        tools=[WEATHER_TOOL_OPENAI],
        max_tokens=200,
    )
    # Gateway MUST translate upstream tool response back to OpenAI tool_calls format
    assert resp.choices[0].finish_reason == "tool_calls", (
        f"[→{upstream_vendor}] Expected tool_calls, got {resp.choices[0].finish_reason}"
    )
    tool_calls = resp.choices[0].message.tool_calls
    assert tool_calls, f"[→{upstream_vendor}] No tool_calls field"
    tc = tool_calls[0]
    assert tc.id, f"[→{upstream_vendor}] tool_call missing id"
    assert tc.type == "function", f"[→{upstream_vendor}] tool_call type={tc.type}"
    assert tc.function.name == "get_weather", (
        f"[→{upstream_vendor}] Expected get_weather, got {tc.function.name}"
    )
    args = json.loads(tc.function.arguments)
    assert "city" in args, f"[→{upstream_vendor}] Missing city in args: {args}"


@pytest.mark.streaming_tools
def test_openai_in_streaming_tools(openai_client, upstream_model, upstream_vendor):
    """OpenAI streaming + tools → upstream → tool_call chunks in OpenAI SSE format."""
    if upstream_vendor not in TOOLS_VENDORS:
        pytest.skip(f"[→{upstream_vendor}] tools not confirmed for this vendor")

    name, args_raw, tid, fr = "", "", None, None
    stream = openai_client.chat.completions.create(
        model=upstream_model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL_OPENAI],
        stream=True,
        max_tokens=200,
    )
    for chunk in stream:
        choice = chunk.choices[0]
        if choice.finish_reason:
            fr = choice.finish_reason
        if choice.delta.tool_calls:
            tc = choice.delta.tool_calls[0]
            if tc.id:
                tid = tc.id
            if tc.function and tc.function.name:
                name += tc.function.name
            if tc.function and tc.function.arguments:
                args_raw += tc.function.arguments

    assert fr == "tool_calls", f"[→{upstream_vendor}] finish_reason={fr}"
    assert name == "get_weather", f"[→{upstream_vendor}] tool name={name!r}"
    assert tid, f"[→{upstream_vendor}] No tool_call_id in stream"
    parsed = json.loads(args_raw)
    assert "city" in parsed, f"[→{upstream_vendor}] Missing city: {parsed}"
```

- [ ] **Step 4: Write `tests/cross_protocol/test_anthropic_in_upstream.py`**

`D:/github/tokenplatform-sdk-compat/tests/cross_protocol/test_anthropic_in_upstream.py`:
```python
"""
Anthropic inbound protocol → any upstream vendor.

Client uses Anthropic SDK (POST /v1/messages).
Gateway routes to the specified upstream.
Response MUST always be in Anthropic format regardless of which upstream was used.
"""
import json
import pytest
from tests.cross_protocol.conftest import WEATHER_TOOL_ANTHROPIC, TOOLS_VENDORS


def test_anthropic_in_chat_nonstream(anthropic_client, upstream_model, upstream_vendor):
    msg = anthropic_client.messages.create(
        model=upstream_model,
        max_tokens=30,
        messages=[{"role": "user", "content": "Reply with exactly: gateway ok"}],
    )
    # Anthropic format assertions — must pass regardless of upstream
    assert msg.content, f"[→{upstream_vendor}] Empty content list"
    text = msg.content[0].text
    assert text.strip(), f"[→{upstream_vendor}] Empty text"
    assert "gateway ok" in text.lower(), (
        f"[→{upstream_vendor}] Expected 'gateway ok', got: {text!r}"
    )
    assert msg.stop_reason == "end_turn", (
        f"[→{upstream_vendor}] stop_reason={msg.stop_reason}"
    )
    assert msg.id, f"[→{upstream_vendor}] Missing id"
    assert msg.usage is not None, f"[→{upstream_vendor}] Missing usage"
    assert msg.usage.input_tokens > 0
    assert msg.usage.output_tokens > 0


def test_anthropic_in_chat_stream(anthropic_client, upstream_model, upstream_vendor):
    chunks = []
    with anthropic_client.messages.stream(
        model=upstream_model,
        max_tokens=30,
        messages=[{"role": "user", "content": "Reply with exactly: gateway ok"}],
    ) as stream:
        for text in stream.text_stream:
            chunks.append(text)
        final = stream.get_final_message()

    text = "".join(chunks)
    assert text.strip(), f"[→{upstream_vendor}] Empty streamed response"
    assert "gateway ok" in text.lower(), (
        f"[→{upstream_vendor}] Expected 'gateway ok' in stream: {text!r}"
    )
    # Final message must also be Anthropic format
    assert final.stop_reason == "end_turn", (
        f"[→{upstream_vendor}] stream final stop_reason={final.stop_reason}"
    )


@pytest.mark.tools
def test_anthropic_in_tools(anthropic_client, upstream_model, upstream_vendor):
    """Anthropic tools format → upstream → tool_use MUST come back in Anthropic format."""
    if upstream_vendor not in TOOLS_VENDORS:
        pytest.skip(f"[→{upstream_vendor}] tools not confirmed for this vendor")

    resp = anthropic_client.messages.create(
        model=upstream_model,
        max_tokens=300,
        tools=[WEATHER_TOOL_ANTHROPIC],
        messages=[{"role": "user", "content": "What is the weather in Beijing?"}],
    )
    # Gateway MUST translate upstream tool response back to Anthropic tool_use format
    assert resp.stop_reason == "tool_use", (
        f"[→{upstream_vendor}] Expected tool_use, got {resp.stop_reason}"
    )
    tool_block = next((b for b in resp.content if b.type == "tool_use"), None)
    assert tool_block is not None, f"[→{upstream_vendor}] No tool_use block in content"
    assert tool_block.id, f"[→{upstream_vendor}] tool_use block missing id"
    assert tool_block.name == "get_weather", (
        f"[→{upstream_vendor}] Expected get_weather, got {tool_block.name}"
    )
    assert "city" in tool_block.input, (
        f"[→{upstream_vendor}] Missing city in input: {tool_block.input}"
    )


@pytest.mark.streaming_tools
def test_anthropic_in_streaming_tools(anthropic_client, upstream_model, upstream_vendor):
    """Anthropic streaming + tools → upstream → tool_use events in Anthropic SSE format."""
    if upstream_vendor not in TOOLS_VENDORS:
        pytest.skip(f"[→{upstream_vendor}] tools not confirmed for this vendor")

    tool_id, tool_name, args_raw, stop_reason = None, None, "", None
    with anthropic_client.messages.stream(
        model=upstream_model,
        max_tokens=300,
        tools=[WEATHER_TOOL_ANTHROPIC],
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
    ) as stream:
        for event in stream:
            etype = getattr(event, "type", None)
            if etype == "content_block_start":
                block = event.content_block
                if getattr(block, "type", None) == "tool_use":
                    tool_id   = block.id
                    tool_name = block.name
            elif etype == "content_block_delta":
                delta = event.delta
                if getattr(delta, "type", None) == "input_json_delta":
                    args_raw += delta.partial_json
        final = stream.get_final_message()
        stop_reason = final.stop_reason

    assert stop_reason == "tool_use", f"[→{upstream_vendor}] stop_reason={stop_reason}"
    assert tool_name == "get_weather", f"[→{upstream_vendor}] tool_name={tool_name!r}"
    assert tool_id, f"[→{upstream_vendor}] No tool_id"
    parsed = json.loads(args_raw)
    assert "city" in parsed, f"[→{upstream_vendor}] Missing city: {parsed}"
```

- [ ] **Step 5: Verify collection**

```bash
cd "D:/github/tokenplatform-sdk-compat"
.venv/Scripts/pytest tests/cross_protocol/ --collect-only -q 2>&1 | tail -8
```

Expected: ~72 tests (4 functions × 9 vendors per file × 2 files = 72; tools tests skip hunyuan = 8 skip).

- [ ] **Step 6: Commit**

```bash
cd "D:/github/tokenplatform-sdk-compat"
git add tests/cross_protocol/
git commit -m "test(cross_protocol): add inbound A → upstream B tests — OpenAI + Anthropic × 9 upstreams"
```

---

## Task 12: DeepSeek — all 4 test files

**Files:**
- Create: `tests/deepseek/conftest.py`
- Create: `tests/deepseek/test_chat.py`
- Create: `tests/deepseek/test_tools.py`
- Create: `tests/deepseek/test_json_mode.py`
- Create: `tests/deepseek/test_streaming_tools.py`

DeepSeek uses OpenAI SDK. `deepseek-reasoner` and `DeepSeek-R1` (reasoning models) skip tools tests.

- [ ] **Step 1: Write tests/deepseek/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/deepseek/conftest.py`:
```python
import pytest
import openai

MODELS = [
    "deepseek/deepseek-v4-flash",
    "deepseek/deepseek-v4-pro",
    "deepseek/deepseek-chat",
    "deepseek/deepseek-reasoner",
    "deepseek/DeepSeek-R1",
]

# Reasoning models do not support function calling
NO_TOOLS_MODELS = {"deepseek/deepseek-reasoner", "deepseek/DeepSeek-R1"}

WEATHER_TOOL = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {"city": {"type": "string"}},
            "required": ["city"],
        },
    },
}


@pytest.fixture(scope="session")
def deepseek_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write tests/deepseek/test_chat.py**

`D:/github/tokenplatform-sdk-compat/tests/deepseek/test_chat.py`:
```python
def test_chat_nonstream(deepseek_client, model):
    resp = deepseek_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip()
    assert "gateway ok" in content.lower()
    assert resp.choices[0].finish_reason == "stop"


def test_chat_stream(deepseek_client, model):
    chunks = []
    stream = deepseek_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20, stream=True,
    )
    for chunk in stream:
        d = chunk.choices[0].delta.content
        if d:
            chunks.append(d)
    text = "".join(chunks)
    assert text.strip()
    assert "gateway ok" in text.lower()
```

- [ ] **Step 3: Write tests/deepseek/test_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/deepseek/test_tools.py`:
```python
import json
import pytest
from tests.deepseek.conftest import WEATHER_TOOL, NO_TOOLS_MODELS


@pytest.mark.tools
def test_function_calling_two_turns(deepseek_client, model):
    if model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} is a reasoning model — does not support tools")

    messages = [{"role": "user", "content": "What is the weather in Beijing right now?"}]
    resp1 = deepseek_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp1.choices[0].finish_reason == "tool_calls"
    tc = resp1.choices[0].message.tool_calls[0]
    assert tc.function.name == "get_weather"
    args = json.loads(tc.function.arguments)
    assert "city" in args

    messages.append(resp1.choices[0].message)
    messages.append({
        "role": "tool", "tool_call_id": tc.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    })
    resp2 = deepseek_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp2.choices[0].finish_reason == "stop"
    content2 = resp2.choices[0].message.content or ""
    assert any(kw in content2 for kw in ["22", "Beijing", "Sunny", "sunny"])
```

- [ ] **Step 4: Write tests/deepseek/test_json_mode.py**

`D:/github/tokenplatform-sdk-compat/tests/deepseek/test_json_mode.py`:
```python
import json
import pytest


@pytest.mark.json_mode
def test_json_mode_response(deepseek_client, model):
    resp = deepseek_client.chat.completions.create(
        model=model,
        messages=[
            {"role": "system", "content": "You must respond only with valid JSON."},
            {"role": "user", "content": 'Return JSON: {"city": str, "country": str, "population_million": num} for Shanghai.'},
        ],
        response_format={"type": "json_object"},
        max_tokens=150,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip()
    data = json.loads(content)
    assert isinstance(data, dict)
    assert any(k in data for k in ("city", "country", "population_million"))
```

- [ ] **Step 5: Write tests/deepseek/test_streaming_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/deepseek/test_streaming_tools.py`:
```python
import json
import pytest
from tests.deepseek.conftest import WEATHER_TOOL, NO_TOOLS_MODELS


@pytest.mark.streaming_tools
def test_streaming_tool_call(deepseek_client, model):
    if model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} is a reasoning model — does not support tools")

    accumulated_name, accumulated_args, tool_call_id, finish_reason = "", "", None, None
    stream = deepseek_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL], stream=True, max_tokens=200,
    )
    for chunk in stream:
        choice = chunk.choices[0]
        if choice.finish_reason:
            finish_reason = choice.finish_reason
        if choice.delta.tool_calls:
            tc = choice.delta.tool_calls[0]
            if tc.id: tool_call_id = tc.id
            if tc.function and tc.function.name: accumulated_name += tc.function.name
            if tc.function and tc.function.arguments: accumulated_args += tc.function.arguments

    assert finish_reason == "tool_calls"
    assert accumulated_name == "get_weather"
    assert tool_call_id
    assert "city" in json.loads(accumulated_args)
```

- [ ] **Step 6: Run + commit**

```bash
mkdir -p tests/deepseek && touch tests/deepseek/__init__.py
pytest tests/deepseek/ -v
git add tests/deepseek/
git commit -m "test(deepseek): add full test suite × 5 models (reasoner models skip tools)"
```

---

## Task 13: Kimi — all 4 test files

**Files:**
- Create: `tests/kimi/conftest.py`
- Create: `tests/kimi/test_chat.py`
- Create: `tests/kimi/test_tools.py`
- Create: `tests/kimi/test_json_mode.py`
- Create: `tests/kimi/test_streaming_tools.py`

`kimi-k2-thinking` and `kimi-k2-thinking-turbo` skip tools tests.

- [ ] **Step 1: Write tests/kimi/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/kimi/conftest.py`:
```python
import pytest
import openai

MODELS = [
    "kimi/kimi-k2.6",
    "kimi/kimi-k2.5",
    "kimi/kimi-k2-0905-preview",
    "kimi/kimi-k2-thinking",
    "kimi/kimi-k2-thinking-turbo",
]

NO_TOOLS_MODELS = {"kimi/kimi-k2-thinking", "kimi/kimi-k2-thinking-turbo"}

WEATHER_TOOL = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {"city": {"type": "string"}},
            "required": ["city"],
        },
    },
}


@pytest.fixture(scope="session")
def kimi_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write test_chat.py, test_tools.py, test_json_mode.py, test_streaming_tools.py**

`D:/github/tokenplatform-sdk-compat/tests/kimi/test_chat.py`:
```python
def test_chat_nonstream(kimi_client, model):
    resp = kimi_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip() and "gateway ok" in content.lower()
    assert resp.choices[0].finish_reason == "stop"

def test_chat_stream(kimi_client, model):
    chunks = []
    for chunk in kimi_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20, stream=True,
    ):
        d = chunk.choices[0].delta.content
        if d: chunks.append(d)
    text = "".join(chunks)
    assert text.strip() and "gateway ok" in text.lower()
```

`D:/github/tokenplatform-sdk-compat/tests/kimi/test_tools.py`:
```python
import json
import pytest
from tests.kimi.conftest import WEATHER_TOOL, NO_TOOLS_MODELS

@pytest.mark.tools
def test_function_calling_two_turns(kimi_client, model):
    if model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} is a thinking model — no tools")
    messages = [{"role": "user", "content": "What is the weather in Beijing right now?"}]
    resp1 = kimi_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp1.choices[0].finish_reason == "tool_calls"
    tc = resp1.choices[0].message.tool_calls[0]
    assert tc.function.name == "get_weather"
    assert "city" in json.loads(tc.function.arguments)
    messages.append(resp1.choices[0].message)
    messages.append({
        "role": "tool", "tool_call_id": tc.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    })
    resp2 = kimi_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp2.choices[0].finish_reason == "stop"
    assert any(kw in (resp2.choices[0].message.content or "") for kw in ["22", "Beijing", "Sunny"])
```

`D:/github/tokenplatform-sdk-compat/tests/kimi/test_json_mode.py`:
```python
import json, pytest

@pytest.mark.json_mode
def test_json_mode_response(kimi_client, model):
    resp = kimi_client.chat.completions.create(
        model=model,
        messages=[
            {"role": "system", "content": "Respond only with valid JSON."},
            {"role": "user", "content": 'Return JSON: {"city": str, "country": str, "population_million": num} for Shanghai.'},
        ],
        response_format={"type": "json_object"}, max_tokens=150,
    )
    data = json.loads(resp.choices[0].message.content or "")
    assert isinstance(data, dict)
    assert any(k in data for k in ("city", "country", "population_million"))
```

`D:/github/tokenplatform-sdk-compat/tests/kimi/test_streaming_tools.py`:
```python
import json, pytest
from tests.kimi.conftest import WEATHER_TOOL, NO_TOOLS_MODELS

@pytest.mark.streaming_tools
def test_streaming_tool_call(kimi_client, model):
    if model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} is a thinking model — no tools")
    name, args_raw, tid, fr = "", "", None, None
    for chunk in kimi_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL], stream=True, max_tokens=200,
    ):
        c = chunk.choices[0]
        if c.finish_reason: fr = c.finish_reason
        if c.delta.tool_calls:
            tc = c.delta.tool_calls[0]
            if tc.id: tid = tc.id
            if tc.function and tc.function.name: name += tc.function.name
            if tc.function and tc.function.arguments: args_raw += tc.function.arguments
    assert fr == "tool_calls" and name == "get_weather" and tid
    assert "city" in json.loads(args_raw)
```

- [ ] **Step 3: Run + commit**

```bash
mkdir -p tests/kimi && touch tests/kimi/__init__.py
pytest tests/kimi/ -v
git add tests/kimi/
git commit -m "test(kimi): add full test suite × 5 models (thinking models skip tools)"
```

---

## Task 14: MiniMax — all 4 test files

**Files:**
- Create: `tests/minimax/conftest.py`
- Create: `tests/minimax/test_chat.py`
- Create: `tests/minimax/test_tools.py`
- Create: `tests/minimax/test_json_mode.py`
- Create: `tests/minimax/test_streaming_tools.py`

All 5 MiniMax models support tools and JSON mode (confirmed from docs).

- [ ] **Step 1: Write tests/minimax/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/minimax/conftest.py`:
```python
import pytest
import openai

MODELS = [
    "minimax/MiniMax-M2.7",
    "minimax/MiniMax-M2.7-highspeed",
    "minimax/MiniMax-M2.5",
    "minimax/MiniMax-M2.5-highspeed",
    "minimax/MiniMax-M2.1",
]

WEATHER_TOOL = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {"city": {"type": "string"}},
            "required": ["city"],
        },
    },
}


@pytest.fixture(scope="session")
def minimax_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write test files (same pattern as zhipu)**

`D:/github/tokenplatform-sdk-compat/tests/minimax/test_chat.py`:
```python
def test_chat_nonstream(minimax_client, model):
    resp = minimax_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip() and "gateway ok" in content.lower()
    assert resp.choices[0].finish_reason == "stop"

def test_chat_stream(minimax_client, model):
    chunks = []
    for chunk in minimax_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20, stream=True,
    ):
        d = chunk.choices[0].delta.content
        if d: chunks.append(d)
    assert "gateway ok" in "".join(chunks).lower()
```

`D:/github/tokenplatform-sdk-compat/tests/minimax/test_tools.py`:
```python
import json, pytest
from tests.minimax.conftest import WEATHER_TOOL

@pytest.mark.tools
def test_function_calling_two_turns(minimax_client, model):
    messages = [{"role": "user", "content": "What is the weather in Beijing right now?"}]
    resp1 = minimax_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp1.choices[0].finish_reason == "tool_calls"
    tc = resp1.choices[0].message.tool_calls[0]
    assert tc.function.name == "get_weather"
    assert "city" in json.loads(tc.function.arguments)
    messages.append(resp1.choices[0].message)
    messages.append({
        "role": "tool", "tool_call_id": tc.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    })
    resp2 = minimax_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp2.choices[0].finish_reason == "stop"
    assert any(kw in (resp2.choices[0].message.content or "") for kw in ["22", "Beijing", "Sunny"])
```

`D:/github/tokenplatform-sdk-compat/tests/minimax/test_json_mode.py`:
```python
import json, pytest

@pytest.mark.json_mode
def test_json_mode_response(minimax_client, model):
    resp = minimax_client.chat.completions.create(
        model=model,
        messages=[
            {"role": "system", "content": "Respond only with valid JSON."},
            {"role": "user", "content": 'Return JSON: {"city": str, "country": str, "population_million": num} for Shanghai.'},
        ],
        response_format={"type": "json_object"}, max_tokens=150,
    )
    data = json.loads(resp.choices[0].message.content or "")
    assert isinstance(data, dict)
    assert any(k in data for k in ("city", "country", "population_million"))
```

`D:/github/tokenplatform-sdk-compat/tests/minimax/test_streaming_tools.py`:
```python
import json, pytest
from tests.minimax.conftest import WEATHER_TOOL

@pytest.mark.streaming_tools
def test_streaming_tool_call(minimax_client, model):
    name, args_raw, tid, fr = "", "", None, None
    for chunk in minimax_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL], stream=True, max_tokens=200,
    ):
        c = chunk.choices[0]
        if c.finish_reason: fr = c.finish_reason
        if c.delta.tool_calls:
            tc = c.delta.tool_calls[0]
            if tc.id: tid = tc.id
            if tc.function and tc.function.name: name += tc.function.name
            if tc.function and tc.function.arguments: args_raw += tc.function.arguments
    assert fr == "tool_calls" and name == "get_weather" and tid
    assert "city" in json.loads(args_raw)
```

- [ ] **Step 3: Run + commit**

```bash
mkdir -p tests/minimax && touch tests/minimax/__init__.py
pytest tests/minimax/ -v
git add tests/minimax/
git commit -m "test(minimax): add full test suite × 5 models"
```

---

## Task 15: Qwen — all 4 test files

**Files:**
- Create: `tests/qwen/conftest.py`
- Create: `tests/qwen/test_chat.py`
- Create: `tests/qwen/test_tools.py`
- Create: `tests/qwen/test_json_mode.py`
- Create: `tests/qwen/test_streaming_tools.py`

All 5 Qwen models support all features.

- [ ] **Step 1: Write tests/qwen/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/qwen/conftest.py`:
```python
import pytest
import openai

MODELS = [
    "qwen/qwen3.6-max-preview",
    "qwen/qwen3-max",
    "qwen/qwen3.6-plus",
    "qwen/qwen3.6-flash",
    "qwen/qwen-plus",
]

WEATHER_TOOL = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {"city": {"type": "string"}},
            "required": ["city"],
        },
    },
}


@pytest.fixture(scope="session")
def qwen_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write test files (same pattern)**

`D:/github/tokenplatform-sdk-compat/tests/qwen/test_chat.py`:
```python
def test_chat_nonstream(qwen_client, model):
    resp = qwen_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip() and "gateway ok" in content.lower()
    assert resp.choices[0].finish_reason == "stop"

def test_chat_stream(qwen_client, model):
    chunks = []
    for chunk in qwen_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20, stream=True,
    ):
        d = chunk.choices[0].delta.content
        if d: chunks.append(d)
    assert "gateway ok" in "".join(chunks).lower()
```

`D:/github/tokenplatform-sdk-compat/tests/qwen/test_tools.py`:
```python
import json, pytest
from tests.qwen.conftest import WEATHER_TOOL

@pytest.mark.tools
def test_function_calling_two_turns(qwen_client, model):
    messages = [{"role": "user", "content": "What is the weather in Beijing right now?"}]
    resp1 = qwen_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp1.choices[0].finish_reason == "tool_calls"
    tc = resp1.choices[0].message.tool_calls[0]
    assert tc.function.name == "get_weather"
    assert "city" in json.loads(tc.function.arguments)
    messages.append(resp1.choices[0].message)
    messages.append({
        "role": "tool", "tool_call_id": tc.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    })
    resp2 = qwen_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp2.choices[0].finish_reason == "stop"
    assert any(kw in (resp2.choices[0].message.content or "") for kw in ["22", "Beijing", "Sunny"])
```

`D:/github/tokenplatform-sdk-compat/tests/qwen/test_json_mode.py`:
```python
import json, pytest

@pytest.mark.json_mode
def test_json_mode_response(qwen_client, model):
    resp = qwen_client.chat.completions.create(
        model=model,
        messages=[
            {"role": "system", "content": "Respond only with valid JSON."},
            {"role": "user", "content": 'Return JSON: {"city": str, "country": str, "population_million": num} for Shanghai.'},
        ],
        response_format={"type": "json_object"}, max_tokens=150,
    )
    data = json.loads(resp.choices[0].message.content or "")
    assert isinstance(data, dict)
    assert any(k in data for k in ("city", "country", "population_million"))
```

`D:/github/tokenplatform-sdk-compat/tests/qwen/test_streaming_tools.py`:
```python
import json, pytest
from tests.qwen.conftest import WEATHER_TOOL

@pytest.mark.streaming_tools
def test_streaming_tool_call(qwen_client, model):
    name, args_raw, tid, fr = "", "", None, None
    for chunk in qwen_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL], stream=True, max_tokens=200,
    ):
        c = chunk.choices[0]
        if c.finish_reason: fr = c.finish_reason
        if c.delta.tool_calls:
            tc = c.delta.tool_calls[0]
            if tc.id: tid = tc.id
            if tc.function and tc.function.name: name += tc.function.name
            if tc.function and tc.function.arguments: args_raw += tc.function.arguments
    assert fr == "tool_calls" and name == "get_weather" and tid
    assert "city" in json.loads(args_raw)
```

- [ ] **Step 3: Run + commit**

```bash
mkdir -p tests/qwen && touch tests/qwen/__init__.py
pytest tests/qwen/ -v
git add tests/qwen/
git commit -m "test(qwen): add full test suite × 5 models"
```

---

## Task 16: Hunyuan — all 4 test files

**Files:**
- Create: `tests/hunyuan/conftest.py`
- Create: `tests/hunyuan/test_chat.py`
- Create: `tests/hunyuan/test_tools.py`
- Create: `tests/hunyuan/test_json_mode.py`
- Create: `tests/hunyuan/test_streaming_tools.py`

`HY-Vision-1.5` is a vision model — skip tools. JSON mode and streaming tools are ⚠️ (unconfirmed — mark with `xfail` so failures are noted but don't block CI).

- [ ] **Step 1: Write tests/hunyuan/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/hunyuan/conftest.py`:
```python
import pytest
import openai

MODELS = [
    "hunyuan/HY-2.0-Think",
    "hunyuan/HY-2.0-Instruct",
    "hunyuan/hunyuan-t1-latest",
    "hunyuan/hunyuan-turbos-latest",
    "hunyuan/HY-Vision-1.5",
]

NO_TOOLS_MODELS = {"hunyuan/HY-Vision-1.5"}   # vision-only model
UNCONFIRMED_JSON_MODELS = set(MODELS) - NO_TOOLS_MODELS  # JSON mode unconfirmed

WEATHER_TOOL = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {"city": {"type": "string"}},
            "required": ["city"],
        },
    },
}


@pytest.fixture(scope="session")
def hunyuan_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write test files**

`D:/github/tokenplatform-sdk-compat/tests/hunyuan/test_chat.py`:
```python
def test_chat_nonstream(hunyuan_client, model):
    resp = hunyuan_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip() and "gateway ok" in content.lower()
    assert resp.choices[0].finish_reason == "stop"

def test_chat_stream(hunyuan_client, model):
    chunks = []
    for chunk in hunyuan_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20, stream=True,
    ):
        d = chunk.choices[0].delta.content
        if d: chunks.append(d)
    assert "gateway ok" in "".join(chunks).lower()
```

`D:/github/tokenplatform-sdk-compat/tests/hunyuan/test_tools.py`:
```python
import json, pytest
from tests.hunyuan.conftest import WEATHER_TOOL, NO_TOOLS_MODELS

@pytest.mark.tools
def test_function_calling_two_turns(hunyuan_client, model):
    if model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} is a vision model — no tools")
    messages = [{"role": "user", "content": "What is the weather in Beijing right now?"}]
    resp1 = hunyuan_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp1.choices[0].finish_reason == "tool_calls"
    tc = resp1.choices[0].message.tool_calls[0]
    assert tc.function.name == "get_weather"
    assert "city" in json.loads(tc.function.arguments)
    messages.append(resp1.choices[0].message)
    messages.append({
        "role": "tool", "tool_call_id": tc.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    })
    resp2 = hunyuan_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp2.choices[0].finish_reason == "stop"
    assert any(kw in (resp2.choices[0].message.content or "") for kw in ["22", "Beijing", "Sunny"])
```

`D:/github/tokenplatform-sdk-compat/tests/hunyuan/test_json_mode.py`:
```python
import json, pytest

@pytest.mark.json_mode
@pytest.mark.xfail(reason="Hunyuan JSON mode unconfirmed in official docs — xfail until verified")
def test_json_mode_response(hunyuan_client, model):
    resp = hunyuan_client.chat.completions.create(
        model=model,
        messages=[
            {"role": "system", "content": "Respond only with valid JSON."},
            {"role": "user", "content": 'Return JSON: {"city": str, "country": str, "population_million": num} for Shanghai.'},
        ],
        response_format={"type": "json_object"}, max_tokens=150,
    )
    data = json.loads(resp.choices[0].message.content or "")
    assert isinstance(data, dict)
    assert any(k in data for k in ("city", "country", "population_million"))
```

`D:/github/tokenplatform-sdk-compat/tests/hunyuan/test_streaming_tools.py`:
```python
import json, pytest
from tests.hunyuan.conftest import WEATHER_TOOL, NO_TOOLS_MODELS

@pytest.mark.streaming_tools
@pytest.mark.xfail(reason="Hunyuan streaming tools unconfirmed — xfail until verified")
def test_streaming_tool_call(hunyuan_client, model):
    if model in NO_TOOLS_MODELS:
        pytest.skip(f"{model} is a vision model — no tools")
    name, args_raw, tid, fr = "", "", None, None
    for chunk in hunyuan_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL], stream=True, max_tokens=200,
    ):
        c = chunk.choices[0]
        if c.finish_reason: fr = c.finish_reason
        if c.delta.tool_calls:
            tc = c.delta.tool_calls[0]
            if tc.id: tid = tc.id
            if tc.function and tc.function.name: name += tc.function.name
            if tc.function and tc.function.arguments: args_raw += tc.function.arguments
    assert fr == "tool_calls" and name == "get_weather" and tid
    assert "city" in json.loads(args_raw)
```

- [ ] **Step 3: Run + commit**

```bash
mkdir -p tests/hunyuan && touch tests/hunyuan/__init__.py
pytest tests/hunyuan/ -v
git add tests/hunyuan/
git commit -m "test(hunyuan): add test suite × 5 models (vision skip tools; json_mode+stream_tools xfail pending verification)"
```

---

## Task 17: Doubao — all 4 test files

**Files:**
- Create: `tests/doubao/conftest.py`
- Create: `tests/doubao/test_chat.py`
- Create: `tests/doubao/test_tools.py`
- Create: `tests/doubao/test_json_mode.py`
- Create: `tests/doubao/test_streaming_tools.py`

`Doubao-Seedance-2.0` is a video model — skip all tests.

- [ ] **Step 1: Write tests/doubao/conftest.py**

`D:/github/tokenplatform-sdk-compat/tests/doubao/conftest.py`:
```python
import pytest
import openai

MODELS = [
    "doubao/Doubao-Seed-2.0-pro",
    "doubao/Doubao-Seed-2.0-Code",
    "doubao/Doubao-Seed-2.0-lite",
    "doubao/Doubao-Seed-2.0-mini",
    "doubao/Doubao-Seedance-2.0",
]

SKIP_ALL_MODELS = {"doubao/Doubao-Seedance-2.0"}  # video generation model

WEATHER_TOOL = {
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get the current weather for a city.",
        "parameters": {
            "type": "object",
            "properties": {"city": {"type": "string"}},
            "required": ["city"],
        },
    },
}


@pytest.fixture(scope="session")
def doubao_client(gateway_url: str, gateway_key: str) -> openai.OpenAI:
    return openai.OpenAI(base_url=gateway_url, api_key=gateway_key)


@pytest.fixture(params=MODELS, ids=MODELS)
def model(request) -> str:
    return request.param
```

- [ ] **Step 2: Write test files**

`D:/github/tokenplatform-sdk-compat/tests/doubao/test_chat.py`:
```python
import pytest
from tests.doubao.conftest import SKIP_ALL_MODELS

def test_chat_nonstream(doubao_client, model):
    if model in SKIP_ALL_MODELS:
        pytest.skip(f"{model} is a video model — not a chat model")
    resp = doubao_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20,
    )
    content = resp.choices[0].message.content or ""
    assert content.strip() and "gateway ok" in content.lower()
    assert resp.choices[0].finish_reason == "stop"

def test_chat_stream(doubao_client, model):
    if model in SKIP_ALL_MODELS:
        pytest.skip(f"{model} is a video model — not a chat model")
    chunks = []
    for chunk in doubao_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "Reply with exactly the text: gateway ok"}],
        max_tokens=20, stream=True,
    ):
        d = chunk.choices[0].delta.content
        if d: chunks.append(d)
    assert "gateway ok" in "".join(chunks).lower()
```

`D:/github/tokenplatform-sdk-compat/tests/doubao/test_tools.py`:
```python
import json, pytest
from tests.doubao.conftest import WEATHER_TOOL, SKIP_ALL_MODELS

@pytest.mark.tools
def test_function_calling_two_turns(doubao_client, model):
    if model in SKIP_ALL_MODELS:
        pytest.skip(f"{model} is a video model")
    messages = [{"role": "user", "content": "What is the weather in Beijing right now?"}]
    resp1 = doubao_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp1.choices[0].finish_reason == "tool_calls"
    tc = resp1.choices[0].message.tool_calls[0]
    assert tc.function.name == "get_weather"
    assert "city" in json.loads(tc.function.arguments)
    messages.append(resp1.choices[0].message)
    messages.append({
        "role": "tool", "tool_call_id": tc.id,
        "content": json.dumps({"city": "Beijing", "temperature": "22°C", "condition": "Sunny"}),
    })
    resp2 = doubao_client.chat.completions.create(
        model=model, messages=messages, tools=[WEATHER_TOOL], max_tokens=200,
    )
    assert resp2.choices[0].finish_reason == "stop"
    assert any(kw in (resp2.choices[0].message.content or "") for kw in ["22", "Beijing", "Sunny"])
```

`D:/github/tokenplatform-sdk-compat/tests/doubao/test_json_mode.py`:
```python
import json, pytest
from tests.doubao.conftest import SKIP_ALL_MODELS

@pytest.mark.json_mode
def test_json_mode_response(doubao_client, model):
    if model in SKIP_ALL_MODELS:
        pytest.skip(f"{model} is a video model")
    resp = doubao_client.chat.completions.create(
        model=model,
        messages=[
            {"role": "system", "content": "Respond only with valid JSON."},
            {"role": "user", "content": 'Return JSON: {"city": str, "country": str, "population_million": num} for Shanghai.'},
        ],
        response_format={"type": "json_object"}, max_tokens=150,
    )
    data = json.loads(resp.choices[0].message.content or "")
    assert isinstance(data, dict)
    assert any(k in data for k in ("city", "country", "population_million"))
```

`D:/github/tokenplatform-sdk-compat/tests/doubao/test_streaming_tools.py`:
```python
import json, pytest
from tests.doubao.conftest import WEATHER_TOOL, SKIP_ALL_MODELS

@pytest.mark.streaming_tools
def test_streaming_tool_call(doubao_client, model):
    if model in SKIP_ALL_MODELS:
        pytest.skip(f"{model} is a video model")
    name, args_raw, tid, fr = "", "", None, None
    for chunk in doubao_client.chat.completions.create(
        model=model,
        messages=[{"role": "user", "content": "What is the weather in Tokyo?"}],
        tools=[WEATHER_TOOL], stream=True, max_tokens=200,
    ):
        c = chunk.choices[0]
        if c.finish_reason: fr = c.finish_reason
        if c.delta.tool_calls:
            tc = c.delta.tool_calls[0]
            if tc.id: tid = tc.id
            if tc.function and tc.function.name: name += tc.function.name
            if tc.function and tc.function.arguments: args_raw += tc.function.arguments
    assert fr == "tool_calls" and name == "get_weather" and tid
    assert "city" in json.loads(args_raw)
```

- [ ] **Step 3: Run + commit**

```bash
mkdir -p tests/doubao && touch tests/doubao/__init__.py
pytest tests/doubao/ -v
git add tests/doubao/
git commit -m "test(doubao): add test suite × 5 models (Seedance-2.0 skipped — video model)"
```

---

## Task 18: Full run + README

**Files:**
- Create: `README.md`

- [ ] **Step 1: Run the complete SDK test suite**

```bash
# Ensure prerequisites:
#   1. Redis running (docker compose up -d in gateway project)
#   2. Gateway running (make run in gateway project)
#   3. Redis seeded (python setup/seed_redis.py)

pytest tests/ --ignore=tests/agents -v --tb=short -q
```

Expected: ~230 tests. Hunyuan json_mode + streaming_tools are `xfail`. Reasoning/thinking models and Doubao-Seedance-2.0 are `skip`.

- [ ] **Step 2: Write README.md**

`D:/github/tokenplatform-sdk-compat/README.md`:
```markdown
# tokenplatform-sdk-compat

SDK and agent framework compatibility tests for the tokenplatform gateway.

## Phase 1: SDK Tests (9 vendors × 5 models = 45 models)

Core focus (strictest assertions): OpenAI, Anthropic, ZhiPu GLM

## Quick Start

### 1. Prerequisites

```bash
# In tokenplatform-gateway project:
docker compose up -d   # Redis :6379
make run               # Gateway :8080
```

### 2. Setup

```bash
cd D:/github/tokenplatform-sdk-compat
python -m venv .venv && .venv/Scripts/activate
pip install -r requirements.txt
cp .env.example .env
# Edit .env: GATEWAY_HMAC_SECRET + all 9 vendor API keys
python setup/seed_redis.py
```

### 3. Run tests

```bash
pytest tests/openai/     # OpenAI (core)
pytest tests/anthropic/  # Anthropic (core)
pytest tests/zhipu/      # ZhiPu GLM (core)
pytest tests/ --ignore=tests/agents -q   # All 9 vendors
pytest -m tools          # Function calling only
pytest -m json_mode      # JSON mode only
pytest -m streaming_tools
```

## Test Matrix

| Vendor | chat×5 | tools | json_mode | stream_tools | Notes |
|--------|--------|-------|-----------|-------------|-------|
| OpenAI | ✅ | ✅ | ✅ | ✅ | |
| Anthropic | ✅ | ✅ | — | ✅ | |
| ZhiPu GLM | ✅ | ✅ | ✅ | ✅ | |
| DeepSeek | ✅ | ✅ | ✅ | ✅ | reasoner/R1 skip tools |
| Kimi | ✅ | ✅ | ✅ | ✅ | thinking models skip tools |
| MiniMax | ✅ | ✅ | ✅ | ✅ | |
| Qwen | ✅ | ✅ | ✅ | ✅ | |
| Hunyuan | ✅ | ✅ | ⚠️xfail | ⚠️xfail | Vision skip tools |
| Doubao | ✅ | ✅ | ✅ | ✅ | Seedance skip all |
```

- [ ] **Step 3: Final commit**

```bash
git add README.md
git commit -m "docs: add README with quick start and 9-vendor test matrix"
```

---

## Self-Review

### Spec coverage check

| Spec requirement | Covered by |
|-----------------|-----------|
| 9 vendors × 5 models seeded in Redis | Task 2+3 |
| OpenAI SDK: chat + tools + json_mode + streaming_tools | Tasks 4–7 |
| Anthropic SDK: chat + tools + streaming_tools | Tasks 8–10 |
| ZhiPu: all 4 types | Task 11 |
| DeepSeek: all 4 types, reasoner skip | Task 12 |
| Kimi: all 4 types, thinking skip | Task 13 |
| MiniMax: all 4 types | Task 14 |
| Qwen: all 4 types | Task 15 |
| Hunyuan: all 4 types (json/stream xfail), vision skip | Task 16 |
| Doubao: all 4 types, Seedance skip | Task 17 |
| README + run instructions | Task 18 |

All spec requirements for Phase 1 are covered. No gaps.

### Placeholder check

No TBD/TODO/placeholder patterns. All test functions have actual assertion logic with concrete expected values.

### Type consistency check

- All OpenAI-compat vendor clients (`openai_client`, `zhipu_client`, `deepseek_client`, etc.) return `openai.OpenAI` — all use `.chat.completions.create()` ✓
- `anthropic_client` returns `anthropic.Anthropic` — uses `.messages.create()` and `.messages.stream()` ✓
- `WEATHER_TOOL` defined in each vendor's `conftest.py`, imported via `from tests.<vendor>.conftest import WEATHER_TOOL` ✓
- `model` fixture is `str` in every conftest.py, used directly as `model=model` ✓
- `NO_TOOLS_MODELS` / `SKIP_ALL_MODELS` are `set` in conftest, checked with `model in NO_TOOLS_MODELS` ✓

---

> **Phase 2 (agent frameworks):** LangChain/LangGraph + Docker CLI tools (Claude Code, Codex, Hermes) + OpenClaw daemon — separate plan after Phase 1 tests are green.
