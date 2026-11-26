from __future__ import annotations

import pytest

from gateway_test_config import apply_overrides


def pytest_addoption(parser: pytest.Parser) -> None:
    group = parser.getgroup("gateway-smoke")
    group.addoption("--base-url", action="store", default=None, help="Gateway base URL, e.g. http://127.0.0.1:8080")
    group.addoption("--api-key", action="store", default=None, help="Gateway bearer API key")
    group.addoption("--openai-model", action="store", default=None, help="Model alias for /v1/chat/completions and /v1/responses")
    group.addoption("--anthropic-model", action="store", default=None, help="Model alias for /v1/messages and /v1/messages/count_tokens")
    group.addoption("--embedding-model", action="store", default=None, help="Model alias for /v1/embeddings")
    group.addoption("--gemini-model", action="store", default=None, help="Optional model alias for Gemini native endpoint smoke")
    group.addoption("--zhipu-model", action="store", default=None, help="Optional model alias for Zhipu native endpoint smoke")
    group.addoption("--zhipu-coding-model", action="store", default=None, help="Optional model alias for /api/coding/paas/v4/chat/completions")
    group.addoption("--zhipu-embedding-model", action="store", default=None, help="Optional model alias for /api/paas/v4/embeddings")
    group.addoption("--anthropic-version", action="store", default=None, help="anthropic-version request header")
    group.addoption("--timeout", action="store", default=None, help="HTTP timeout in seconds")
    group.addoption("--expect-logprobs", action="store_true", default=False, help="Require logprobs payloads on successful OpenAI chat responses")
    group.addoption("--expect-top-logprobs", action="store_true", default=False, help="Require top_logprobs payloads on successful OpenAI chat responses")



def pytest_configure(config: pytest.Config) -> None:
    apply_overrides(
        base_url=config.getoption("base_url"),
        api_key=config.getoption("api_key"),
        openai_model=config.getoption("openai_model"),
        anthropic_model=config.getoption("anthropic_model"),
        embedding_model=config.getoption("embedding_model"),
        gemini_model=config.getoption("gemini_model"),
        zhipu_model=config.getoption("zhipu_model"),
        zhipu_coding_model=config.getoption("zhipu_coding_model"),
        zhipu_embedding_model=config.getoption("zhipu_embedding_model"),
        anthropic_version=config.getoption("anthropic_version"),
        timeout=config.getoption("timeout"),
        expect_logprobs=config.getoption("expect_logprobs"),
        expect_top_logprobs=config.getoption("expect_top_logprobs"),
    )
    config.addinivalue_line("markers", "contract: gateway contract smoke checks")
    config.addinivalue_line("markers", "capability: model-capability-sensitive smoke checks")
