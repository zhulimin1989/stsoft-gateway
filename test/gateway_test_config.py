from __future__ import annotations

import os
from dataclasses import dataclass
from typing import Iterable

DEFAULT_BASE_URL = "http://127.0.0.1:8080"
DEFAULT_TIMEOUT = 90
DEFAULT_ANTHROPIC_VERSION = "2023-06-01"

ENV_BASE_URL = "GATEWAY_BASE_URL"
ENV_API_KEY = "GATEWAY_API_KEY"
ENV_OPENAI_MODEL = "GATEWAY_OPENAI_MODEL"
ENV_ANTHROPIC_MODEL = "GATEWAY_ANTHROPIC_MODEL"
ENV_EMBEDDING_MODEL = "GATEWAY_EMBEDDING_MODEL"
ENV_GEMINI_MODEL = "GATEWAY_GEMINI_MODEL"
ENV_ZHIPU_MODEL = "GATEWAY_ZHIPU_MODEL"
ENV_ZHIPU_CODING_MODEL = "GATEWAY_ZHIPU_CODING_MODEL"
ENV_ZHIPU_EMBEDDING_MODEL = "GATEWAY_ZHIPU_EMBEDDING_MODEL"
ENV_TIMEOUT = "GATEWAY_TIMEOUT"
ENV_ANTHROPIC_VERSION = "GATEWAY_ANTHROPIC_VERSION"
ENV_EXPECT_LOGPROBS = "GATEWAY_EXPECT_LOGPROBS"
ENV_EXPECT_TOP_LOGPROBS = "GATEWAY_EXPECT_TOP_LOGPROBS"
ENV_MODELS = "GATEWAY_MODELS"

TRUE_VALUES = {"1", "true", "yes", "on"}


@dataclass(frozen=True)
class GatewayTestConfig:
    base_url: str
    api_key: str
    openai_model: str
    anthropic_model: str
    embedding_model: str
    gemini_model: str
    zhipu_model: str
    zhipu_coding_model: str
    zhipu_embedding_model: str
    timeout: int
    anthropic_version: str
    expect_logprobs: bool
    expect_top_logprobs: bool
    models: tuple[str, ...]


def _normalize_base_url(base_url: str | None) -> str:
    value = (base_url or DEFAULT_BASE_URL).strip()
    return value.rstrip("/")


def _normalize_text(value: str | None) -> str:
    return (value or "").strip()


def _normalize_timeout(value: str | int | None) -> int:
    if value is None or value == "":
        return DEFAULT_TIMEOUT
    return int(value)


def _normalize_bool(value: str | bool | None, default: bool = False) -> bool:
    if value is None:
        return default
    if isinstance(value, bool):
        return value
    return value.strip().lower() in TRUE_VALUES


def parse_models(raw: str | Iterable[str] | None) -> tuple[str, ...]:
    if raw is None:
        return ()
    if isinstance(raw, str):
        parts = raw.split(",")
    else:
        parts = list(raw)
    cleaned = []
    for part in parts:
        value = str(part).strip()
        if value:
            cleaned.append(value)
    return tuple(cleaned)


def load_test_config() -> GatewayTestConfig:
    return GatewayTestConfig(
        base_url=_normalize_base_url(os.getenv(ENV_BASE_URL)),
        api_key=_normalize_text(os.getenv(ENV_API_KEY)),
        openai_model=_normalize_text(os.getenv(ENV_OPENAI_MODEL)),
        anthropic_model=_normalize_text(os.getenv(ENV_ANTHROPIC_MODEL)),
        embedding_model=_normalize_text(os.getenv(ENV_EMBEDDING_MODEL)),
        gemini_model=_normalize_text(os.getenv(ENV_GEMINI_MODEL)),
        zhipu_model=_normalize_text(os.getenv(ENV_ZHIPU_MODEL)),
        zhipu_coding_model=_normalize_text(os.getenv(ENV_ZHIPU_CODING_MODEL)),
        zhipu_embedding_model=_normalize_text(os.getenv(ENV_ZHIPU_EMBEDDING_MODEL)),
        timeout=_normalize_timeout(os.getenv(ENV_TIMEOUT)),
        anthropic_version=_normalize_text(os.getenv(ENV_ANTHROPIC_VERSION)) or DEFAULT_ANTHROPIC_VERSION,
        expect_logprobs=_normalize_bool(os.getenv(ENV_EXPECT_LOGPROBS), default=False),
        expect_top_logprobs=_normalize_bool(os.getenv(ENV_EXPECT_TOP_LOGPROBS), default=False),
        models=parse_models(os.getenv(ENV_MODELS)),
    )


def apply_overrides(**kwargs: object) -> None:
    env_map = {
        "base_url": ENV_BASE_URL,
        "api_key": ENV_API_KEY,
        "openai_model": ENV_OPENAI_MODEL,
        "anthropic_model": ENV_ANTHROPIC_MODEL,
        "embedding_model": ENV_EMBEDDING_MODEL,
        "gemini_model": ENV_GEMINI_MODEL,
        "zhipu_model": ENV_ZHIPU_MODEL,
        "zhipu_coding_model": ENV_ZHIPU_CODING_MODEL,
        "zhipu_embedding_model": ENV_ZHIPU_EMBEDDING_MODEL,
        "timeout": ENV_TIMEOUT,
        "anthropic_version": ENV_ANTHROPIC_VERSION,
        "expect_logprobs": ENV_EXPECT_LOGPROBS,
        "expect_top_logprobs": ENV_EXPECT_TOP_LOGPROBS,
        "models": ENV_MODELS,
    }
    for key, env_name in env_map.items():
        value = kwargs.get(key)
        if value is None:
            continue
        if isinstance(value, (list, tuple)):
            text = ",".join(str(item).strip() for item in value if str(item).strip())
        elif isinstance(value, bool):
            text = "true" if value else "false"
        else:
            text = str(value).strip()
        os.environ[env_name] = text


def mask_secret(secret: str, prefix: int = 6, suffix: int = 4) -> str:
    value = secret.strip()
    if not value:
        return ""
    if len(value) <= prefix + suffix:
        return value[:prefix] + "..."
    return f"{value[:prefix]}...{value[-suffix:]}"
