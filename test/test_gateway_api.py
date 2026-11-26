"""
Token Platform Gateway API smoke suite.

This file focuses on external contract smoke for:
  - OpenAI Chat Completions
  - OpenAI Responses
  - Anthropic Messages / Count Tokens
  - OpenAI-style Embeddings
  - shared gateway surfaces such as probes, models, and rerank

Run examples:
    pytest test/test_gateway_api.py -v --base-url http://127.0.0.1:8080 --api-key rk-xxx --openai-model gpt-4.1 --anthropic-model claude-3-5-sonnet
    pytest test/test_gateway_api.py -v -k openai --base-url http://127.0.0.1:8080 --api-key rk-xxx --openai-model gpt-4.1
    python3 test/test_gateway_api.py -v --base-url http://127.0.0.1:8080 --api-key rk-xxx --openai-model gpt-4.1 --anthropic-model claude-3-5-sonnet
"""

import json
import sys

import requests
from gateway_test_config import load_test_config

try:
    import pytest
except ModuleNotFoundError:
    if __name__ == "__main__":
        raise SystemExit("pytest is required; install it with: pip install pytest requests")
    raise

TEST_CONFIG = load_test_config()

BASE_URL = TEST_CONFIG.base_url
API_KEY = TEST_CONFIG.api_key
OPENAI_MODEL = TEST_CONFIG.openai_model or "UNSET_OPENAI_MODEL"
ANTHROPIC_MODEL = TEST_CONFIG.anthropic_model or "UNSET_ANTHROPIC_MODEL"
EMBED_MODEL = TEST_CONFIG.embedding_model or "UNSET_EMBEDDING_MODEL"
GEMINI_MODEL = TEST_CONFIG.gemini_model or "UNSET_GEMINI_MODEL"
ZHIPU_MODEL = TEST_CONFIG.zhipu_model or "UNSET_ZHIPU_MODEL"
ZHIPU_CODING_MODEL = TEST_CONFIG.zhipu_coding_model or "UNSET_ZHIPU_CODING_MODEL"
ZHIPU_EMBEDDING_MODEL = TEST_CONFIG.zhipu_embedding_model or "UNSET_ZHIPU_EMBEDDING_MODEL"
TIMEOUT = TEST_CONFIG.timeout

DEFAULT_HEADERS = {"Content-Type": "application/json"}
if API_KEY:
    DEFAULT_HEADERS["Authorization"] = f"Bearer {API_KEY}"

# ─── 辅助函数 ───────────────────────────────────────────────────────────────────

def api_post(path: str, body: dict, extra_headers: dict = None, stream: bool = False) -> requests.Response:
    headers = {**DEFAULT_HEADERS, **(extra_headers or {})}
    return requests.post(
        f"{BASE_URL}{path}",
        json=body,
        headers=headers,
        stream=stream,
        timeout=TIMEOUT,
    )


def assert_success(resp: requests.Response, expected_status: int = 200) -> dict:
    skip_if_no_provider(resp)  # 上游不可用时自动 skip，不计入失败
    assert resp.status_code == expected_status, (
        f"HTTP {resp.status_code} != {expected_status}\n"
        f"Body: {resp.text[:800]}"
    )
    return resp.json()


def assert_error(resp: requests.Response, expected_status: int, expected_code: str = None) -> dict:
    assert resp.status_code == expected_status, (
        f"HTTP {resp.status_code} != {expected_status}\n"
        f"Body: {resp.text[:800]}"
    )
    body = resp.json()
    assert "error" in body, f"No 'error' key in response: {body}"
    err = body["error"]
    assert "message" in err
    assert "type" in err
    assert "code" in err
    if expected_code:
        assert err["code"] == expected_code, f"code={err['code']!r} != {expected_code!r}"
    return body


def assert_structured_error(resp: requests.Response, allowed_statuses: tuple[int, ...]) -> dict:
    assert resp.status_code in allowed_statuses, (
        f"HTTP {resp.status_code} not in {allowed_statuses}\n"
        f"Body: {resp.text[:800]}"
    )
    body = resp.json()
    assert "error" in body, f"No 'error' key in response: {body}"
    err = body["error"]
    assert "message" in err
    assert "type" in err
    assert "code" in err
    return body


def assert_chat_shape(data: dict) -> None:
    """验证 chat completion 响应结构"""
    assert "id" in data
    assert "object" in data
    assert data["object"] == "chat.completion"
    assert "created" in data
    assert "model" in data
    assert "choices" in data and len(data["choices"]) > 0

    choice = data["choices"][0]
    assert "index" in choice
    assert "message" in choice
    assert choice["message"]["role"] == "assistant"
    assert "content" in choice["message"]
    assert "finish_reason" in choice

    assert "usage" in data
    usage = data["usage"]
    assert "prompt_tokens" in usage
    assert "completion_tokens" in usage
    assert "total_tokens" in usage
    assert usage["total_tokens"] == usage["prompt_tokens"] + usage["completion_tokens"]


def skip_if_no_provider(resp: requests.Response) -> None:
    """上游 provider 不可用时跳过推理型测试（网关本身工作正常，是后端配置/连通性问题）。

    涵盖的错误码：
      no_available_provider   — 无可用 provider 路由
      provider_circuit_open   — 熔断器开路
      upstream_unavailable    — 上游不可达（502）
      upstream_timeout        — 上游超时（504）
      rate_limit_exceeded     — 环境限流
      quota_exceeded          — 配额耗尽
      balance_depleted        — 余额耗尽
    """
    if resp.status_code not in (402, 429, 502, 503, 504):
        return
    body = {}
    try:
        body = resp.json()
    except Exception:
        pass
    err = body.get("error", {})
    skip_codes = {
        "balance_depleted",
        "no_available_provider",
        "provider_circuit_open",
        "quota_exceeded",
        "rate_limit_exceeded",
        "upstream_timeout",
        "upstream_unavailable",
    }
    skip_types = {"gateway_error", "upstream_error", "overloaded_error"}
    if err.get("code") in skip_codes or err.get("type") in skip_types:
        pytest.skip(f"Provider unavailable [{err.get('code')}]: {err.get('message', '')}")


def collect_stream(resp: requests.Response) -> list:
    """读取 SSE 流，返回所有解析后的 data chunk 列表"""
    chunks = []
    for raw_line in resp.iter_lines():
        if not raw_line:
            continue
        line = raw_line.decode("utf-8") if isinstance(raw_line, bytes) else raw_line
        if not line.startswith("data: "):
            continue
        payload = line[6:]
        if payload == "[DONE]":
            break
        chunks.append(json.loads(payload))
    return chunks


def read_stream_text(resp: requests.Response) -> str:
    parts = []
    for raw in resp.iter_lines():
        if raw is None:
            continue
        text = raw.decode("utf-8") if isinstance(raw, bytes) else raw
        parts.append(text)
    return "\n".join(parts)


def parse_sse_data_lines(stream_text: str) -> list[str]:
    payloads = []
    for line in stream_text.splitlines():
        if line.startswith("data: "):
            payloads.append(line[6:])
    return payloads


def assert_responses_shape(data: dict) -> None:
    assert data["object"] == "response"
    assert "id" in data
    assert "model" in data
    assert data["status"] == "completed"
    assert "output" in data and len(data["output"]) > 0
    assert "usage" in data
    usage = data["usage"]
    assert "input_tokens" in usage
    assert "output_tokens" in usage
    assert "total_tokens" in usage


def assert_gateway_request_id_header(resp: requests.Response) -> None:
    assert resp.headers.get("X-Request-Id") or resp.headers.get("X-Request-ID"), \
        f"X-Request-Id missing from response headers: {dict(resp.headers)}"


def assert_gateway_model_id_header(resp: requests.Response) -> None:
    assert resp.headers.get("X-Model-Id") or resp.headers.get("X-Model-ID"), \
        f"X-Model-Id missing from response headers: {dict(resp.headers)}"


def require_api_key() -> None:
    if not API_KEY:
        pytest.skip("Set GATEWAY_API_KEY or --api-key to run authenticated smoke tests")


def require_openai_model() -> None:
    if not TEST_CONFIG.openai_model:
        pytest.skip("Set GATEWAY_OPENAI_MODEL or --openai-model to run OpenAI contract smoke")


def require_anthropic_model() -> None:
    if not TEST_CONFIG.anthropic_model:
        pytest.skip("Set GATEWAY_ANTHROPIC_MODEL or --anthropic-model to run Anthropic contract smoke")


def require_embedding_model() -> None:
    if not TEST_CONFIG.embedding_model:
        pytest.skip("Set GATEWAY_EMBEDDING_MODEL or --embedding-model to run embeddings smoke")


def openai_model_or_placeholder() -> str:
    return TEST_CONFIG.openai_model or "smoke-openai-model"


def embedding_model_or_placeholder() -> str:
    return TEST_CONFIG.embedding_model or "smoke-embedding-model"


def zhipu_coding_model_or_placeholder() -> str:
    return TEST_CONFIG.zhipu_coding_model or TEST_CONFIG.zhipu_model or "smoke-zhipu-coding-model"


def zhipu_embedding_model_or_placeholder() -> str:
    return TEST_CONFIG.zhipu_embedding_model or "smoke-zhipu-embedding-model"


def skip_if_capability_rejection(resp: requests.Response, feature: str) -> None:
    if resp.status_code == 200:
        return
    body = assert_structured_error(resp, (400, 401, 403, 404, 422))
    pytest.skip(
        f"{feature} rejected by current model/provider "
        f"[{body['error'].get('code')}]: {body['error'].get('message', '')}"
    )


# ═══════════════════════════════════════════════════════════════════════════════
# 一、OpenAI Chat Completions — POST /v1/chat/completions
# ═══════════════════════════════════════════════════════════════════════════════

@pytest.mark.contract
class TestOpenAIChatCompletions:
    """覆盖 /v1/chat/completions 的全部请求参数和响应字段"""

    PATH = "/v1/chat/completions"

    @pytest.fixture(autouse=True)
    def _require_runtime_config(self):
        require_api_key()
        require_openai_model()

    # ── 基础必填参数 ──────────────────────────────────────────────────────────

    def test_minimal_required_params(self):
        """仅传 model + messages，验证最小合法请求"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Say: hi"}],
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    def test_messages_system_user_assistant(self):
        """role=system / user / assistant 三种角色均可传入"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [
                {"role": "system", "content": "You are a concise assistant."},
                {"role": "user",   "content": "What is 1+1?"},
                {"role": "assistant", "content": "2"},
                {"role": "user",   "content": "And 2+2?"},
            ],
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    def test_messages_name_field(self):
        """messages[].name — 发送方名称"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Hi", "name": "Alice"}],
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    # ── 输出长度控制 ──────────────────────────────────────────────────────────

    def test_max_tokens(self):
        """max_tokens 限制输出 Token 数"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Count to 100"}],
            "max_tokens": 20,
        })
        data = assert_success(resp)
        assert data["choices"][0]["finish_reason"] in ("length", "stop")
        assert data["usage"]["completion_tokens"] <= 25  # 允许少量误差

    def test_max_completion_tokens(self):
        """max_completion_tokens 与 max_tokens 等价（网关自动归一化）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Count to 100"}],
            "max_completion_tokens": 20,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    # ── 采样参数 ──────────────────────────────────────────────────────────────

    def test_temperature(self):
        """temperature=0 — 确定性输出"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Say: DETERMINISTIC"}],
            "temperature": 0,
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    def test_temperature_high(self):
        """temperature=0.9 — 高随机性（kimi 上限 1.0，取 0.9 避免上游 400）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "One word: color"}],
            "temperature": 0.9,
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    def test_top_p(self):
        """top_p 核采样"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "One word"}],
            "top_p": 0.5,
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    @pytest.mark.capability
    def test_frequency_penalty(self):
        """frequency_penalty — kimi 不支持此参数，网关应透传并由上游决定行为（允许 400）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Repeat the word 'hello' five times"}],
            "frequency_penalty": 1.5,
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 400, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            assert_chat_shape(resp.json())

    @pytest.mark.capability
    def test_presence_penalty(self):
        """presence_penalty — kimi 不支持此参数，网关应透传并由上游决定行为（允许 400）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Write about space"}],
            "presence_penalty": 1.0,
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 400, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            assert_chat_shape(resp.json())

    def test_seed(self):
        """seed + temperature=0 — 验证两次调用都能成功返回（kimi 不保证 seed 完全复现）"""
        body = {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Pick a number 1-10"}],
            "temperature": 0,
            "seed": 42,
            "max_tokens": 300,
        }
        r1 = assert_success(api_post(self.PATH, body))
        r2 = assert_success(api_post(self.PATH, body))
        # 验证两次调用结构相同（seed 仅为尽力保证，不强要求内容一致）
        assert_chat_shape(r1)
        assert_chat_shape(r2)

    @pytest.mark.capability
    def test_n_multiple_completions(self):
        """n=2 返回两条候选（kimi 不支持 n>1，允许 400；支持时验证 choices 数量）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "One word: animal"}],
            "n": 2,
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 400, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            data = resp.json()
            assert len(data["choices"]) == 2
            assert data["choices"][0]["index"] == 0
            assert data["choices"][1]["index"] == 1

    # ── 停止序列 ──────────────────────────────────────────────────────────────

    def test_stop_string(self):
        """stop 字符串形式 — 网关 StandardRequest.Stop 为 []string，字符串 stop 会被拒绝（400）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Say: hello STOP world"}],
            "stop": "STOP",
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        # 网关将 stop 定义为字符串数组；传单个字符串会导致 JSON 解析失败
        assert resp.status_code in (200, 400), f"Unexpected status: {resp.status_code} {resp.text[:200]}"

    def test_stop_array(self):
        """stop 数组 — 最多 4 个停止序列"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Count: 1, 2, 3, 4, 5"}],
            "stop": ["3", "four"],
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    # ── 对数概率 ──────────────────────────────────────────────────────────────

    @pytest.mark.capability
    def test_logprobs(self):
        """logprobs=true 是能力相关项；成功时验证 shape，不把缺失误判为网关协议 bug。"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Say: yes"}],
            "logprobs": True,
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        if resp.status_code != 200:
            skip_if_capability_rejection(resp, "logprobs")
        data = resp.json()
        logprobs = data["choices"][0].get("logprobs")
        if not TEST_CONFIG.expect_logprobs and logprobs is None:
            pytest.skip("Current model accepted the request but did not return logprobs; treat as capability-bound")
        assert logprobs is not None

    @pytest.mark.capability
    def test_top_logprobs(self):
        """top_logprobs 是能力相关项；只有配置要求时才强制校验返回内容。"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Say: yes"}],
            "logprobs": True,
            "top_logprobs": 3,
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        if resp.status_code != 200:
            skip_if_capability_rejection(resp, "top_logprobs")
        data = resp.json()
        lp = data["choices"][0].get("logprobs")
        if not TEST_CONFIG.expect_top_logprobs and lp is None:
            pytest.skip("Current model accepted the request but did not return top_logprobs; treat as capability-bound")
        assert lp is not None
        if lp.get("content"):
            for token_info in lp["content"]:
                assert "top_logprobs" in token_info
                assert len(token_info["top_logprobs"]) >= 1  # 模型返回数量可能略多于请求值

    # ── 响应格式 ──────────────────────────────────────────────────────────────

    def test_response_format_json_object(self):
        """response_format type=json_object 强制 JSON 输出"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": 'Return JSON: {"name":"Alice","age":30}'}],
            "response_format": {"type": "json_object"},
            "max_tokens": 300,
        })
        data = assert_success(resp)
        content = data["choices"][0]["message"]["content"]
        parsed = json.loads(content)  # 必须是合法 JSON
        assert isinstance(parsed, dict)

    def test_response_format_json_schema(self):
        """response_format type=json_schema 结构化输出"""
        schema = {
            "type": "object",
            "properties": {
                "answer": {"type": "string"},
                "confidence": {"type": "number"},
            },
            "required": ["answer", "confidence"],
        }
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Is sky blue? Give answer and confidence 0-1"}],
            "response_format": {
                "type": "json_schema",
                "json_schema": {"name": "result", "schema": schema},
            },
            "max_tokens": 60,
        })
        data = assert_success(resp)
        content = data["choices"][0]["message"]["content"]
        parsed = json.loads(content)
        assert "answer" in parsed
        assert "confidence" in parsed

    def test_response_format_text(self):
        """response_format type=text 默认文本输出"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Say hello"}],
            "response_format": {"type": "text"},
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    # ── Function Calling ──────────────────────────────────────────────────────

    def test_tools_basic(self):
        """tools + tool_choice=auto — 模型可选择调用工具"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "What's the weather in Beijing?"}],
            "tools": [{
                "type": "function",
                "function": {
                    "name": "get_weather",
                    "description": "Get current weather for a city",
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "city": {"type": "string", "description": "City name"},
                        },
                        "required": ["city"],
                    },
                },
            }],
            "tool_choice": "auto",
            "max_tokens": 100,
        })
        data = assert_success(resp)
        assert_chat_shape(data)
        # 有可能调用工具，finish_reason 可能是 tool_calls 或 stop
        assert data["choices"][0]["finish_reason"] in ("tool_calls", "stop")

    @pytest.mark.capability
    def test_tools_required(self):
        """tool_choice=required 强制调用工具（kimi 不支持 required，允许 400；支持时验证调用）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Get weather for Shanghai"}],
            "tools": [{
                "type": "function",
                "function": {
                    "name": "get_weather",
                    "description": "Get current weather",
                    "parameters": {
                        "type": "object",
                        "properties": {"city": {"type": "string"}},
                        "required": ["city"],
                    },
                },
            }],
            "tool_choice": "required",
            "max_tokens": 100,
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 400, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            data = resp.json()
            assert data["choices"][0]["finish_reason"] == "tool_calls"
            tool_calls = data["choices"][0]["message"]["tool_calls"]
            assert len(tool_calls) > 0
            assert tool_calls[0]["function"]["name"] == "get_weather"

    def test_tools_none(self):
        """tool_choice=none 禁止调用工具"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Get weather for Beijing"}],
            "tools": [{
                "type": "function",
                "function": {
                    "name": "get_weather",
                    "description": "Get current weather",
                    "parameters": {"type": "object", "properties": {"city": {"type": "string"}}},
                },
            }],
            "tool_choice": "none",
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert data["choices"][0]["finish_reason"] != "tool_calls"
        assert data["choices"][0]["message"].get("tool_calls") is None

    @pytest.mark.capability
    def test_tool_choice_specific_function(self):
        """tool_choice 指定具体函数名（kimi 不支持此格式，允许 400；支持时验证函数名）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Hello"}],
            "tools": [
                {
                    "type": "function",
                    "function": {
                        "name": "func_a",
                        "description": "Function A",
                        "parameters": {"type": "object", "properties": {}},
                    },
                },
                {
                    "type": "function",
                    "function": {
                        "name": "func_b",
                        "description": "Function B",
                        "parameters": {"type": "object", "properties": {}},
                    },
                },
            ],
            "tool_choice": {"type": "function", "function": {"name": "func_a"}},
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 400, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            data = resp.json()
            if data["choices"][0]["finish_reason"] == "tool_calls":
                name = data["choices"][0]["message"]["tool_calls"][0]["function"]["name"]
                assert name == "func_a"

    def test_tool_result_in_messages(self):
        """tool 角色消息 — 模拟工具调用结果回传"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [
                {"role": "user", "content": "What's the weather in Beijing?"},
                {
                    "role": "assistant",
                    "content": None,
                    "tool_calls": [{
                        "id": "call_001",
                        "type": "function",
                        "function": {"name": "get_weather", "arguments": '{"city":"Beijing"}'},
                    }],
                },
                {
                    "role": "tool",
                    "tool_call_id": "call_001",
                    "content": '{"temp": "22°C", "condition": "sunny"}',
                },
            ],
            "max_tokens": 60,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    # ── 观测与追踪参数 ────────────────────────────────────────────────────────

    def test_metadata(self):
        """metadata 透传到观测日志（不影响响应内容）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "metadata": {"env": "test", "feature": "qa"},
            "max_tokens": 100,
        })
        skip_if_no_provider(resp)
        # 部分上游会忽略 metadata，504 超时时重试一次
        if resp.status_code == 504:
            resp = api_post(self.PATH, {
                "model": OPENAI_MODEL,
                "messages": [{"role": "user", "content": "hi"}],
                "metadata": {"env": "test"},
                "max_tokens": 50,
            })
        data = assert_success(resp)
        assert_chat_shape(data)

    def test_tags(self):
        """tags 自定义标签列表"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "tags": ["qa", "automated", "v2"],
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    def test_user(self):
        """user 终端用户标识"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "user": "test-user-001",
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert_chat_shape(data)

    # ── 推理模型参数 ──────────────────────────────────────────────────────────

    @pytest.mark.capability
    def test_reasoning_effort(self):
        """reasoning_effort — 推理强度（非推理模型可能返回 422）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "What is 5*5?"}],
            "reasoning_effort": "medium",
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            assert_chat_shape(resp.json())

    @pytest.mark.capability
    def test_thinking_budget(self):
        """thinking_budget — 思维链 Token 预算（部分 provider 可能返回 422 unsupported_param）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "What is 2+2?"}],
            "thinking_budget": 1024,
            "max_tokens": 50,
        })
        skip_if_no_provider(resp)
        # thinking_budget 是 Gemini/Anthropic 协议参数，OpenAI provider 可能返回 422
        assert resp.status_code in (200, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            assert_chat_shape(resp.json())

    @pytest.mark.capability
    def test_enable_thinking(self):
        """enable_thinking=true — 开启思维模式（非推理模型可能返回 422）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "What is 2+2?"}],
            "enable_thinking": True,
            "max_tokens": 300,
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            assert_chat_shape(resp.json())

    # ── 流式输出 ──────────────────────────────────────────────────────────────

    def test_stream_basic(self):
        """stream=true — SSE 逐 Token 返回"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Say: streaming works"}],
            "stream": True,
            "max_tokens": 300,
        }, stream=True)
        skip_if_no_provider(resp)
        assert resp.status_code == 200
        assert "text/event-stream" in resp.headers.get("Content-Type", "")

        chunks = collect_stream(resp)
        assert len(chunks) > 0
        # 每个 chunk 应有 choices
        for chunk in chunks:
            assert "choices" in chunk or chunk.get("usage") is not None

        # 拼接内容非空
        text = "".join(
            c["choices"][0]["delta"].get("content", "")
            for c in chunks
            if c.get("choices") and c["choices"][0].get("delta")
        )
        assert len(text) > 0

    def test_stream_options_include_usage(self):
        """stream_options.include_usage=true — 流末附带 usage 块"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "stream": True,
            "stream_options": {"include_usage": True},
            "max_tokens": 300,
        }, stream=True)
        skip_if_no_provider(resp)
        assert resp.status_code == 200
        chunks = collect_stream(resp)
        usage_chunks = [c for c in chunks if c.get("usage")]
        assert len(usage_chunks) > 0, "No usage chunk found in stream"
        u = usage_chunks[0]["usage"]
        assert "prompt_tokens" in u
        assert "completion_tokens" in u

    # ── 响应字段验证 ──────────────────────────────────────────────────────────

    def test_response_usage_fields(self):
        """验证 usage 全部字段存在且类型正确"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Hello"}],
            "max_tokens": 300,
        })
        data = assert_success(resp)
        u = data["usage"]
        assert isinstance(u["prompt_tokens"], int) and u["prompt_tokens"] > 0
        assert isinstance(u["completion_tokens"], int) and u["completion_tokens"] > 0
        assert u["total_tokens"] == u["prompt_tokens"] + u["completion_tokens"]

    def test_response_finish_reasons(self):
        """finish_reason=stop 正常结束"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Say hi"}],
            "max_tokens": 300,
        })
        data = assert_success(resp)
        assert data["choices"][0]["finish_reason"] in ("stop", "length", "tool_calls", "content_filter")

    def test_response_finish_reason_length(self):
        """finish_reason=length — 被 max_tokens 截断（推理模型需要更多 token 空间）"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "Count from 1 to 100, write each number on a new line"}],
            "max_tokens": 80,
        })
        data = assert_success(resp)
        assert data["choices"][0]["finish_reason"] == "length"

    # ── 自定义请求头 ──────────────────────────────────────────────────────────

    def test_custom_request_headers(self):
        """X-App-Name / X-Session-ID / X-Client-Request-ID / X-End-User 透传头"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "max_tokens": 300,
        }, extra_headers={
            "X-App-Name": "qa-test",
            "X-Session-ID": "session-qa-001",
            "X-Client-Request-ID": "req-test-001",
            "X-End-User": "end-user-001",
        })
        data = assert_success(resp)
        assert_chat_shape(data)
        # 响应应回显 X-Client-Request-ID
        echoed = resp.headers.get("X-Client-Request-ID") or resp.headers.get("X-Client-Request-Id")
        assert echoed == "req-test-001"

    def test_response_headers_present(self):
        """验证标准响应头存在"""
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "max_tokens": 300,
        })
        assert_success(resp)
        assert resp.headers.get("X-Request-ID") or resp.headers.get("X-Request-Id"), "X-Request-ID missing"
        assert resp.headers.get("X-Model-ID") or resp.headers.get("X-Model-Id"), "X-Model-ID missing"


# ═══════════════════════════════════════════════════════════════════════════════
# 二、Anthropic Messages — POST /v1/messages
# ═══════════════════════════════════════════════════════════════════════════════

@pytest.mark.contract
class TestAnthropicMessages:
    """覆盖 /v1/messages 的全部请求参数和响应字段"""

    PATH = "/v1/messages"
    HEADERS = {
        "Authorization": f"Bearer {API_KEY}",
        "Content-Type": "application/json",
        "anthropic-version": TEST_CONFIG.anthropic_version,
    }

    @pytest.fixture(autouse=True)
    def _require_runtime_config(self):
        require_api_key()
        require_anthropic_model()

    def _post(self, body, stream=False):
        return requests.post(
            f"{BASE_URL}{self.PATH}",
            json=body,
            headers=self.HEADERS,
            stream=stream,
            timeout=TIMEOUT,
        )

    def assert_msg_shape(self, data: dict):
        """验证 Anthropic Messages 响应结构"""
        assert "id" in data
        assert data["type"] == "message"
        assert data["role"] == "assistant"
        assert "model" in data
        assert "content" in data and len(data["content"]) > 0
        assert data["content"][0]["type"] in ("text", "tool_use", "thinking")
        assert "stop_reason" in data
        assert "usage" in data
        u = data["usage"]
        assert "input_tokens" in u
        assert "output_tokens" in u

    # ── 基础必填参数 ──────────────────────────────────────────────────────────

    def test_minimal_required_params(self):
        """最小合法请求：model + messages + max_tokens（Anthropic 必填）"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Say: hi"}],
            "max_tokens": 30,
        })
        data = assert_success(resp)
        self.assert_msg_shape(data)

    def test_max_tokens_explicit(self):
        """max_tokens 明确指定"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Count to 100"}],
            "max_tokens": 30,
        })
        data = assert_success(resp)
        assert data["stop_reason"] in ("end_turn", "max_tokens")

    def test_max_tokens_default(self):
        """/v1/messages 协议中 max_tokens 为必填项，省略应返回 400"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Say: default"}],
        })
        assert_error(resp, 400, "missing_param")
        assert resp.json()["error"].get("param") in ("max_tokens", None)

    # ── system 字段 ───────────────────────────────────────────────────────────

    def test_system_string(self):
        """system 字符串形式"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Who are you?"}],
            "system": "You are a robot named R2D2. Always say your name.",
            "max_tokens": 40,
        })
        data = assert_success(resp)
        content_text = data["content"][0].get("text", "")
        assert "R2D2" in content_text or len(content_text) > 0

    def test_system_content_blocks(self):
        """system content block 数组形式"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Who are you?"}],
            "system": [{"type": "text", "text": "You are a helpful assistant named Claude."}],
            "max_tokens": 30,
        })
        data = assert_success(resp)
        self.assert_msg_shape(data)

    # ── 采样参数 ──────────────────────────────────────────────────────────────

    def test_temperature(self):
        """temperature=0 确定性输出"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Say: YES"}],
            "temperature": 0,
            "max_tokens": 10,
        })
        data = assert_success(resp)
        self.assert_msg_shape(data)

    def test_top_p(self):
        """top_p 核采样"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "One word"}],
            "top_p": 0.9,
            "max_tokens": 5,
        })
        data = assert_success(resp)
        self.assert_msg_shape(data)

    def test_top_k(self):
        """top_k 采样"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "One word"}],
            "top_k": 10,
            "max_tokens": 5,
        })
        data = assert_success(resp)
        self.assert_msg_shape(data)

    def test_stop_sequences(self):
        """stop_sequences 停止序列（Anthropic 字段名）"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Say: hello STOP world"}],
            "stop_sequences": ["STOP"],
            "max_tokens": 30,
        })
        data = assert_success(resp)
        assert data["stop_reason"] in ("end_turn", "stop_sequence", "max_tokens")

    # ── 多轮对话 ──────────────────────────────────────────────────────────────

    def test_multi_turn_messages(self):
        """多轮 user/assistant 交替"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [
                {"role": "user",      "content": "My name is Bob."},
                {"role": "assistant", "content": "Hello Bob!"},
                {"role": "user",      "content": "What's my name?"},
            ],
            "max_tokens": 20,
        })
        data = assert_success(resp)
        content = data["content"][0].get("text", "")
        assert "Bob" in content

    # ── messages content block 类型 ───────────────────────────────────────────

    def test_messages_content_text_block(self):
        """messages[].content 为 content block 数组"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{
                "role": "user",
                "content": [{"type": "text", "text": "Say: block test"}],
            }],
            "max_tokens": 15,
        })
        data = assert_success(resp)
        self.assert_msg_shape(data)

    # ── Tool Use ──────────────────────────────────────────────────────────────

    def test_tools_basic(self):
        """tools 声明 + tool_choice=auto"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "What's the weather in Tokyo?"}],
            "tools": [{
                "name": "get_weather",
                "description": "Get weather for a city",
                "input_schema": {
                    "type": "object",
                    "properties": {"city": {"type": "string"}},
                    "required": ["city"],
                },
            }],
            "tool_choice": {"type": "auto"},
            "max_tokens": 100,
        })
        data = assert_success(resp)
        assert data["stop_reason"] in ("tool_use", "end_turn")

    def test_tools_forced(self):
        """tool_choice type=any 强制调用工具"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Get weather for Tokyo"}],
            "tools": [{
                "name": "get_weather",
                "description": "Get weather",
                "input_schema": {
                    "type": "object",
                    "properties": {"city": {"type": "string"}},
                    "required": ["city"],
                },
            }],
            "tool_choice": {"type": "any"},
            "max_tokens": 100,
        })
        data = assert_success(resp)
        assert data["stop_reason"] == "tool_use"
        tool_block = next((b for b in data["content"] if b["type"] == "tool_use"), None)
        assert tool_block is not None
        assert tool_block["name"] == "get_weather"
        assert "city" in tool_block["input"]

    def test_tool_result_message(self):
        """tool_result 回传 — messages[].content type=tool_result"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [
                {"role": "user", "content": "What's the weather in Tokyo?"},
                {
                    "role": "assistant",
                    "content": [{
                        "type": "tool_use",
                        "id": "toolu_01",
                        "name": "get_weather",
                        "input": {"city": "Tokyo"},
                    }],
                },
                {
                    "role": "user",
                    "content": [{
                        "type": "tool_result",
                        "tool_use_id": "toolu_01",
                        "content": "Tokyo: 25°C, sunny",
                    }],
                },
            ],
            "tools": [{
                "name": "get_weather",
                "description": "Get weather",
                "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}},
            }],
            "max_tokens": 60,
        })
        data = assert_success(resp)
        self.assert_msg_shape(data)

    # ── thinking（Extended Thinking）────────────────────────────────────────

    @pytest.mark.capability
    def test_thinking_enabled(self):
        """thinking type=enabled + budget_tokens"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "What is 17*23?"}],
            "thinking": {"type": "enabled", "budget_tokens": 1024},
            "max_tokens": 2000,
        })
        skip_if_no_provider(resp)
        # 部分模型版本不支持 thinking，允许 400
        assert resp.status_code in (200, 400)
        if resp.status_code == 200:
            data = resp.json()
            self.assert_msg_shape(data)

    # ── output_config ─────────────────────────────────────────────────────────

    @pytest.mark.capability
    def test_output_config_json_schema(self):
        """output_config Anthropic 原生 JSON Schema 约束"""
        schema = {
            "type": "object",
            "properties": {
                "result": {"type": "integer"},
            },
            "required": ["result"],
        }
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "What is 3+4? Return JSON."}],
            "output_config": {"format": {"type": "json_schema", "schema": schema}},
            "max_tokens": 50,
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 400, 422)
        if resp.status_code == 200:
            data = resp.json()
            content = data["content"][0].get("text", "")
            parsed = json.loads(content)
            assert "result" in parsed

    # ── 流式输出 ──────────────────────────────────────────────────────────────

    def test_stream_basic(self):
        """stream=true — Anthropic SSE 事件流"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Say: streaming"}],
            "stream": True,
            "max_tokens": 20,
        }, stream=True)
        skip_if_no_provider(resp)
        assert resp.status_code == 200
        assert "text/event-stream" in resp.headers.get("Content-Type", "")

        events = []
        for raw_line in resp.iter_lines():
            if not raw_line:
                continue
            line = raw_line.decode("utf-8") if isinstance(raw_line, bytes) else raw_line
            if line.startswith("event:"):
                events.append(line[7:].strip())
        # Anthropic SSE 应包含 message_start / content_block_delta / message_stop
        assert any(e in events for e in ("message_start", "content_block_start", "message_stop"))

    # ── 响应字段验证 ──────────────────────────────────────────────────────────

    def test_response_usage_fields(self):
        """usage 字段完整性"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Hello"}],
            "max_tokens": 10,
        })
        data = assert_success(resp)
        u = data["usage"]
        assert isinstance(u["input_tokens"], int) and u["input_tokens"] > 0
        assert isinstance(u["output_tokens"], int) and u["output_tokens"] > 0

    def test_stop_reason_end_turn(self):
        """stop_reason=end_turn 正常结束"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Say: done"}],
            "max_tokens": 30,
        })
        data = assert_success(resp)
        assert data["stop_reason"] in ("end_turn", "max_tokens")

    def test_stop_reason_max_tokens(self):
        """stop_reason=max_tokens — 被截断"""
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Count from 1 to 100"}],
            "max_tokens": 5,
        })
        data = assert_success(resp)
        assert data["stop_reason"] == "max_tokens"

    def test_response_headers_present(self):
        resp = self._post({
            "model": ANTHROPIC_MODEL,
            "messages": [{"role": "user", "content": "Say hi"}],
            "max_tokens": 16,
        })
        assert_success(resp)
        assert_gateway_request_id_header(resp)
        assert_gateway_model_id_header(resp)


# ═══════════════════════════════════════════════════════════════════════════════
# 三、OpenAI Responses — POST /v1/responses
# ═══════════════════════════════════════════════════════════════════════════════

@pytest.mark.contract
class TestOpenAIResponses:
    """覆盖 /v1/responses 的核心合同 smoke。"""

    PATH = "/v1/responses"

    @pytest.fixture(autouse=True)
    def _require_runtime_config(self):
        require_api_key()
        require_openai_model()

    def test_minimal_required_params(self):
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "input": "Say: hi",
        })
        data = assert_success(resp)
        assert_responses_shape(data)
        assert isinstance(data.get("output_text", ""), str)

    def test_structured_input_items(self):
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "instructions": "Be concise.",
            "input": [
                {
                    "role": "user",
                    "content": [
                        {"type": "input_text", "text": "Say hello in one word"},
                    ],
                },
            ],
        })
        data = assert_success(resp)
        assert_responses_shape(data)

    def test_previous_response_id_shape(self):
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "input": "Continue briefly",
            "previous_response_id": "resp_smoke_previous",
        })
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 400, 404, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        if resp.status_code == 200:
            assert_responses_shape(resp.json())
        else:
            assert_structured_error(resp, (400, 404, 422))

    def test_stream_basic(self):
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "input": "Say: streaming works",
            "stream": True,
        }, stream=True)
        skip_if_no_provider(resp)
        assert resp.status_code == 200
        assert "text/event-stream" in resp.headers.get("Content-Type", "")
        assert_gateway_request_id_header(resp)
        assert_gateway_model_id_header(resp)

        body = read_stream_text(resp)
        payloads = parse_sse_data_lines(body)
        assert len(payloads) > 0
        events = []
        for payload in payloads:
            if payload == "[DONE]":
                continue
            events.append(json.loads(payload))
        assert any(evt.get("type") == "response.output_text.delta" for evt in events) or \
            any(evt.get("type") == "response.completed" for evt in events)
        completed = next((evt for evt in events if evt.get("type") == "response.completed"), None)
        assert completed is not None
        response = completed["response"]
        assert response["object"] == "response"
        assert response["status"] == "completed"
        assert "usage" in response

    def test_response_headers_present(self):
        resp = api_post(self.PATH, {
            "model": OPENAI_MODEL,
            "input": "Say hi",
        })
        assert_success(resp)
        assert_gateway_request_id_header(resp)
        assert_gateway_model_id_header(resp)


# ═══════════════════════════════════════════════════════════════════════════════
# 四、Embeddings — POST /v1/embeddings
# ═══════════════════════════════════════════════════════════════════════════════

@pytest.mark.contract
class TestEmbeddings:
    """覆盖 /v1/embeddings 的全部请求参数和响应字段"""

    PATH = "/v1/embeddings"

    @pytest.fixture(autouse=True)
    def _require_runtime_config(self):
        require_api_key()
        require_embedding_model()

    def assert_embed_shape(self, data: dict, expected_count: int = 1):
        assert data["object"] == "list"
        assert "data" in data and len(data["data"]) == expected_count
        for item in data["data"]:
            assert item["object"] == "embedding"
            assert "embedding" in item
            assert len(item["embedding"]) > 0
            assert all(isinstance(v, float) for v in item["embedding"])
            assert "index" in item
        assert "model" in data
        assert "usage" in data
        assert "prompt_tokens" in data["usage"]

    def test_single_string_input(self):
        """input 为单条字符串"""
        resp = api_post(self.PATH, {
            "model": EMBED_MODEL,
            "input": "Hello world",
        })
        data = assert_success(resp)
        self.assert_embed_shape(data, expected_count=1)

    def test_array_string_input(self):
        """input 为字符串数组（批量）"""
        resp = api_post(self.PATH, {
            "model": EMBED_MODEL,
            "input": ["Hello world", "How are you", "Goodbye"],
        })
        data = assert_success(resp)
        self.assert_embed_shape(data, expected_count=3)
        # 索引应从 0 开始连续
        assert [item["index"] for item in data["data"]] == [0, 1, 2]

    def test_encoding_format_float(self):
        """encoding_format=float（默认）"""
        resp = api_post(self.PATH, {
            "model": EMBED_MODEL,
            "input": "test",
            "encoding_format": "float",
        })
        data = assert_success(resp)
        embedding = data["data"][0]["embedding"]
        assert isinstance(embedding[0], float)

    def test_encoding_format_base64(self):
        """encoding_format=base64"""
        resp = api_post(self.PATH, {
            "model": EMBED_MODEL,
            "input": "test",
            "encoding_format": "base64",
        })
        data = assert_success(resp)
        embedding = data["data"][0]["embedding"]
        # base64 格式下 embedding 是字符串
        assert isinstance(embedding, str)

    @pytest.mark.capability
    def test_dimensions(self):
        """dimensions 截断向量维度"""
        resp = api_post(self.PATH, {
            "model": EMBED_MODEL,
            "input": "test",
            "dimensions": 256,
        })
        # 部分模型不支持 dimensions，允许 400
        assert resp.status_code in (200, 400, 422)
        if resp.status_code == 200:
            data = resp.json()
            assert len(data["data"][0]["embedding"]) == 256

    def test_usage_fields(self):
        """usage.prompt_tokens 准确"""
        resp = api_post(self.PATH, {
            "model": EMBED_MODEL,
            "input": "Hello",
        })
        data = assert_success(resp)
        assert data["usage"]["prompt_tokens"] > 0


# ═══════════════════════════════════════════════════════════════════════════════
# 五、错误场景
# ═══════════════════════════════════════════════════════════════════════════════

@pytest.mark.contract
class TestErrorCases:
    """覆盖标准错误码和错误响应格式"""

    # ── 401 认证错误 ──────────────────────────────────────────────────────────

    def test_401_missing_api_key(self):
        """无 Authorization 头 → 401 missing_api_key"""
        resp = requests.post(
            f"{BASE_URL}/v1/chat/completions",
            json={"model": OPENAI_MODEL, "messages": [{"role": "user", "content": "hi"}]},
            headers={"Content-Type": "application/json"},
            timeout=TIMEOUT,
        )
        assert_error(resp, 401, "missing_api_key")

    def test_401_invalid_api_key(self):
        """无效 API Key → 401"""
        resp = requests.post(
            f"{BASE_URL}/v1/chat/completions",
            json={"model": openai_model_or_placeholder(), "messages": [{"role": "user", "content": "hi"}]},
            headers={"Authorization": "Bearer invalid-key-xxx", "Content-Type": "application/json"},
            timeout=TIMEOUT,
        )
        assert resp.status_code == 401
        body = resp.json()
        assert body["error"]["type"] == "authentication_error"

    # ── 400 参数错误 ──────────────────────────────────────────────────────────

    def test_400_missing_model(self):
        """缺少 model → 400 missing_param"""
        require_api_key()
        resp = api_post("/v1/chat/completions", {
            "messages": [{"role": "user", "content": "hi"}],
        })
        assert_error(resp, 400, "missing_param")
        assert resp.json()["error"]["param"] == "model"

    def test_400_missing_messages(self):
        """缺少 messages → 400 missing_param"""
        require_api_key()
        resp = api_post("/v1/chat/completions", {
            "model": openai_model_or_placeholder(),
        })
        assert_error(resp, 400, "missing_param")
        assert resp.json()["error"]["param"] == "messages"

    def test_400_empty_messages(self):
        """messages 为空数组 → 400 invalid_param"""
        require_api_key()
        resp = api_post("/v1/chat/completions", {
            "model": openai_model_or_placeholder(),
            "messages": [],
        })
        assert_error(resp, 400)

    def test_400_invalid_json(self):
        """非法 JSON 请求体 → 400"""
        require_api_key()
        resp = requests.post(
            f"{BASE_URL}/v1/chat/completions",
            data="not json {{",
            headers={**DEFAULT_HEADERS, "Content-Type": "application/json"},
            timeout=TIMEOUT,
        )
        assert_error(resp, 400, "invalid_request")

    def test_400_model_not_found(self):
        """不存在的模型 → 400 model_not_found"""
        require_api_key()
        resp = api_post("/v1/chat/completions", {
            "model": "nonexistent/model-xyz-9999",
            "messages": [{"role": "user", "content": "hi"}],
        })
        assert resp.status_code in (400, 404)

    def test_400_missing_input_embeddings(self):
        """embeddings 缺少 input → 400 missing_input（网关先校验 input 再查模型目录）"""
        require_api_key()
        resp = api_post("/v1/embeddings", {
            "model": embedding_model_or_placeholder(),
        })
        assert_error(resp, 400, "missing_input")

    # ── 404 路径错误 ──────────────────────────────────────────────────────────

    def test_404_unknown_path(self):
        """未知路径 → 404 not_found"""
        require_api_key()
        resp = requests.get(
            f"{BASE_URL}/v1/nonexistent-endpoint",
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
        )
        assert resp.status_code == 404

    # ── 405 方法错误 ──────────────────────────────────────────────────────────

    def test_405_wrong_method(self):
        """GET /v1/chat/completions → 405"""
        require_api_key()
        resp = requests.get(
            f"{BASE_URL}/v1/chat/completions",
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
        )
        assert resp.status_code == 405

    # ── 错误响应格式规范 ──────────────────────────────────────────────────────

    def test_error_response_has_request_id(self):
        """所有错误响应应包含 request_id"""
        require_api_key()
        resp = api_post("/v1/chat/completions", {
            "messages": [{"role": "user", "content": "hi"}],
        })
        body = resp.json()
        assert resp.status_code == 400
        assert "request_id" in body["error"] or "X-Request-ID" in resp.headers

    def test_error_response_structure(self):
        """标准错误格式: {error: {message, type, code, param?, request_id?}}"""
        require_api_key()
        resp = api_post("/v1/chat/completions", {
            "model": openai_model_or_placeholder(),
        })
        body = resp.json()
        assert "error" in body
        err = body["error"]
        required_keys = {"message", "type", "code"}
        assert required_keys.issubset(err.keys()), f"Missing keys: {required_keys - err.keys()}"


# ═══════════════════════════════════════════════════════════════════════════════
# 六、网关公开面
# ═══════════════════════════════════════════════════════════════════════════════

@pytest.mark.contract
class TestGatewaySurface:
    """补足 `test/` 目录对 probes / models / count_tokens / rerank 的外部视角覆盖。"""

    def test_live_probe(self):
        resp = requests.get(f"{BASE_URL}/live", timeout=TIMEOUT)
        assert resp.status_code == 200
        assert "application/json" in resp.headers.get("Content-Type", "")
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert "status" in body

    def test_ready_probe(self):
        resp = requests.get(f"{BASE_URL}/ready", timeout=TIMEOUT)
        assert resp.status_code == 200
        assert "application/json" in resp.headers.get("Content-Type", "")
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert "status" in body

    def test_health_probe(self):
        resp = requests.get(f"{BASE_URL}/health", timeout=TIMEOUT)
        assert resp.status_code == 200
        assert "application/json" in resp.headers.get("Content-Type", "")
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert "status" in body

    def test_models_index(self):
        resp = requests.get(f"{BASE_URL}/v1/models", headers=DEFAULT_HEADERS, timeout=TIMEOUT)
        if resp.status_code == 401:
            assert_structured_error(resp, (401,))
            pytest.skip("Current gateway requires auth on /v1/models and the provided key is not accepted")
        assert resp.status_code == 200, f"HTTP {resp.status_code}: {resp.text[:400]}"
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert body["object"] == "list"
        assert isinstance(body.get("data"), list)
        if body["data"]:
            first = body["data"][0]
            assert "id" in first
            assert first.get("object") == "model"

    def test_anthropic_count_tokens(self):
        require_api_key()
        require_anthropic_model()
        resp = requests.post(
            f"{BASE_URL}/v1/messages/count_tokens",
            json={
                "model": ANTHROPIC_MODEL,
                "messages": [{"role": "user", "content": "Count me"}],
            },
            headers={
                **DEFAULT_HEADERS,
                "anthropic-version": TEST_CONFIG.anthropic_version,
            },
            timeout=TIMEOUT,
        )
        skip_if_no_provider(resp)
        assert resp.status_code in (200, 400, 404, 422), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        assert_gateway_request_id_header(resp)
        if resp.status_code == 200:
            body = resp.json()
            assert "input_tokens" in body
        else:
            assert_structured_error(resp, (400, 404, 422))

    def test_rerank_current_contract(self):
        require_api_key()
        resp = api_post("/v1/rerank", {
            "model": OPENAI_MODEL if TEST_CONFIG.openai_model else "smoke-rerank-model",
            "query": "hello",
            "documents": ["a", "b"],
        })
        assert resp.status_code in (400, 404, 501), f"Unexpected: {resp.status_code} {resp.text[:200]}"
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert "error" in body
        if resp.status_code == 501:
            assert body["error"]["code"] == "rerank_dispatch_unwired"

    def test_gemini_native_generate_content(self):
        require_api_key()
        if not TEST_CONFIG.gemini_model:
            pytest.skip("Set GATEWAY_GEMINI_MODEL or --gemini-model to run Gemini native smoke")
        resp = requests.post(
            f"{BASE_URL}/v1beta/models/{GEMINI_MODEL}:generateContent",
            json={
                "contents": [
                    {"role": "user", "parts": [{"text": "Say: hi"}]},
                ],
            },
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
        )
        skip_if_no_provider(resp)
        assert resp.status_code == 200, f"HTTP {resp.status_code}: {resp.text[:400]}"
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert isinstance(body.get("candidates"), list)

    def test_gemini_native_stream_generate_content(self):
        require_api_key()
        if not TEST_CONFIG.gemini_model:
            pytest.skip("Set GATEWAY_GEMINI_MODEL or --gemini-model to run Gemini native stream smoke")
        resp = requests.post(
            f"{BASE_URL}/v1beta/models/{GEMINI_MODEL}:streamGenerateContent",
            json={
                "contents": [
                    {"role": "user", "parts": [{"text": "Say: hi in streaming mode"}]},
                ],
            },
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
            stream=True,
        )
        skip_if_no_provider(resp)
        assert resp.status_code == 200, f"HTTP {resp.status_code}: {resp.text[:400]}"
        assert "text/event-stream" in resp.headers.get("Content-Type", "")
        assert_gateway_request_id_header(resp)
        body = read_stream_text(resp)
        payloads = parse_sse_data_lines(body)
        assert len(payloads) > 0
        json_payloads = [json.loads(payload) for payload in payloads if payload != "[DONE]"]
        assert any("candidates" in payload for payload in json_payloads)

    def test_zhipu_native_chat(self):
        require_api_key()
        if not TEST_CONFIG.zhipu_model:
            pytest.skip("Set GATEWAY_ZHIPU_MODEL or --zhipu-model to run Zhipu native smoke")
        resp = requests.post(
            f"{BASE_URL}/api/paas/v4/chat/completions",
            json={
                "model": ZHIPU_MODEL,
                "messages": [{"role": "user", "content": "Say: hi"}],
            },
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
        )
        skip_if_no_provider(resp)
        assert resp.status_code == 200, f"HTTP {resp.status_code}: {resp.text[:400]}"
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert "choices" in body and len(body["choices"]) > 0

    def test_zhipu_native_stream(self):
        require_api_key()
        if not TEST_CONFIG.zhipu_model:
            pytest.skip("Set GATEWAY_ZHIPU_MODEL or --zhipu-model to run Zhipu native stream smoke")
        resp = requests.post(
            f"{BASE_URL}/api/paas/v4/chat/completions",
            json={
                "model": ZHIPU_MODEL,
                "stream": True,
                "messages": [{"role": "user", "content": "Say: hi in streaming mode"}],
            },
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
            stream=True,
        )
        skip_if_no_provider(resp)
        assert resp.status_code == 200, f"HTTP {resp.status_code}: {resp.text[:400]}"
        assert "text/event-stream" in resp.headers.get("Content-Type", "")
        assert_gateway_request_id_header(resp)
        body = read_stream_text(resp)
        payloads = parse_sse_data_lines(body)
        assert len(payloads) > 0
        json_payloads = [json.loads(payload) for payload in payloads if payload != "[DONE]"]
        assert any("choices" in payload for payload in json_payloads)
        assert "[DONE]" in payloads or len(json_payloads) > 0

    def test_zhipu_coding_native_chat(self):
        require_api_key()
        if not TEST_CONFIG.zhipu_coding_model and not TEST_CONFIG.zhipu_model:
            pytest.skip("Set GATEWAY_ZHIPU_CODING_MODEL/--zhipu-coding-model or reuse --zhipu-model to run GLM coding smoke")
        resp = requests.post(
            f"{BASE_URL}/api/coding/paas/v4/chat/completions",
            json={
                "model": zhipu_coding_model_or_placeholder(),
                "messages": [{"role": "user", "content": "Write one test case name only"}],
            },
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
        )
        skip_if_no_provider(resp)
        assert resp.status_code == 200, f"HTTP {resp.status_code}: {resp.text[:400]}"
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert "choices" in body and len(body["choices"]) > 0

    def test_zhipu_coding_native_stream(self):
        require_api_key()
        if not TEST_CONFIG.zhipu_coding_model and not TEST_CONFIG.zhipu_model:
            pytest.skip("Set GATEWAY_ZHIPU_CODING_MODEL/--zhipu-coding-model or reuse --zhipu-model to run GLM coding stream smoke")
        resp = requests.post(
            f"{BASE_URL}/api/coding/paas/v4/chat/completions",
            json={
                "model": zhipu_coding_model_or_placeholder(),
                "stream": True,
                "messages": [{"role": "user", "content": "Write one short test title only"}],
            },
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
            stream=True,
        )
        skip_if_no_provider(resp)
        assert resp.status_code == 200, f"HTTP {resp.status_code}: {resp.text[:400]}"
        assert "text/event-stream" in resp.headers.get("Content-Type", "")
        assert_gateway_request_id_header(resp)
        body = read_stream_text(resp)
        payloads = parse_sse_data_lines(body)
        assert len(payloads) > 0
        json_payloads = [json.loads(payload) for payload in payloads if payload != "[DONE]"]
        assert any("choices" in payload for payload in json_payloads)
        assert "[DONE]" in payloads or len(json_payloads) > 0

    def test_zhipu_native_embeddings(self):
        require_api_key()
        if not TEST_CONFIG.zhipu_embedding_model:
            pytest.skip("Set GATEWAY_ZHIPU_EMBEDDING_MODEL or --zhipu-embedding-model to run Zhipu embeddings smoke")
        resp = requests.post(
            f"{BASE_URL}/api/paas/v4/embeddings",
            json={
                "model": ZHIPU_EMBEDDING_MODEL,
                "input": "hello embedding",
            },
            headers=DEFAULT_HEADERS,
            timeout=TIMEOUT,
        )
        skip_if_no_provider(resp)
        assert resp.status_code == 200, f"HTTP {resp.status_code}: {resp.text[:400]}"
        assert_gateway_request_id_header(resp)
        body = resp.json()
        assert body["object"] == "list"
        assert isinstance(body.get("data"), list) and len(body["data"]) > 0


# ═══════════════════════════════════════════════════════════════════════════════
# 七、响应头验证
# ═══════════════════════════════════════════════════════════════════════════════

@pytest.mark.contract
class TestResponseHeaders:
    """验证标准响应头的存在和格式"""

    @pytest.fixture(autouse=True)
    def _require_runtime_config(self):
        require_api_key()
        require_openai_model()

    def test_x_request_id(self):
        """X-Request-ID 在所有响应（含错误响应）中均应存在"""
        resp = api_post("/v1/chat/completions", {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "max_tokens": 5,
        })
        # 网关在所有响应中注入 X-Request-Id（含 503 上游不可用时）
        assert resp.headers.get("X-Request-Id") or resp.headers.get("X-Request-ID"), \
            "X-Request-Id missing from response headers"

    def test_x_model_id(self):
        """X-Model-ID 在所有响应中均应存在"""
        resp = api_post("/v1/chat/completions", {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "max_tokens": 5,
        })
        assert resp.headers.get("X-Model-Id") or resp.headers.get("X-Model-ID"), \
            "X-Model-Id missing from response headers"

    def test_x_ratelimit_headers(self):
        """X-RateLimit-* 限流状态头（仅在配置了 RPM 限制的 Key 上出现）"""
        resp = api_post("/v1/chat/completions", {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "max_tokens": 5,
        })
        skip_if_no_provider(resp)
        assert resp.status_code == 200
        has_limit = resp.headers.get("X-RateLimit-Limit-Requests")
        has_remaining = resp.headers.get("X-RateLimit-Remaining-Requests")
        # 若两个头都存在，则校验它们的值；若都缺失说明该 Key 未配置 RPM 限制，跳过
        if has_limit or has_remaining:
            assert has_limit, "X-RateLimit-Limit-Requests missing"
            assert has_remaining, "X-RateLimit-Remaining-Requests missing"
        else:
            pytest.skip("X-RateLimit-* headers absent — key has no RPM limit configured")

    def test_client_request_id_echo(self):
        """X-Client-Request-ID 在所有响应中均被回显"""
        cid = "test-correlation-id-12345"
        resp = api_post("/v1/chat/completions", {
            "model": OPENAI_MODEL,
            "messages": [{"role": "user", "content": "hi"}],
            "max_tokens": 5,
        }, extra_headers={"X-Client-Request-ID": cid})
        # 网关在所有响应（含 503）中回显 X-Client-Request-Id
        echoed = resp.headers.get("X-Client-Request-Id") or resp.headers.get("X-Client-Request-ID")
        assert echoed == cid, f"X-Client-Request-Id not echoed, got: {echoed}"


if __name__ == "__main__":
    raise SystemExit(pytest.main([__file__, *sys.argv[1:]]))
