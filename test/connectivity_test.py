"""
Gateway connectivity sweep.

Examples:
    python3 test/connectivity_test.py --base-url http://127.0.0.1:8080 --api-key rk-xxx --models gpt-4.1,claude-3-5-sonnet
    GATEWAY_BASE_URL=http://127.0.0.1:8080 GATEWAY_API_KEY=rk-xxx GATEWAY_MODELS=gpt-4.1 python3 test/connectivity_test.py
"""

from __future__ import annotations

import argparse
import json
import sys
import time
from pathlib import Path

import requests

from gateway_test_config import apply_overrides, load_test_config, mask_secret, parse_models

ERROR_REASONS = {
    "balance_depleted": "account balance is depleted",
    "missing_api_key": "request is missing Authorization header",
    "authentication_error": "API key is invalid or expired",
    "invalid_api_key": "API key format is invalid or not found",
    "missing_param": "request is missing a required parameter",
    "invalid_request": "request body is malformed JSON or shape is invalid",
    "model_not_found": "model alias is not present in the gateway catalog",
    "no_available_provider": "no upstream provider is currently routable",
    "provider_circuit_open": "provider circuit breaker is open",
    "upstream_unavailable": "upstream service is unreachable",
    "upstream_timeout": "upstream request timed out",
    "rate_limit_exceeded": "request rate limit was exceeded",
    "quota_exceeded": "quota is exhausted",
}

HTTP_REASONS = {
    401: "authentication failed",
    402: "balance depleted",
    403: "access to the model is forbidden",
    404: "path or model does not exist",
    405: "HTTP method is not allowed",
    422: "request parameter validation failed",
    429: "request rate limit was exceeded",
    500: "gateway internal error",
    502: "bad gateway / upstream unavailable",
    503: "upstream service unavailable",
    504: "gateway timeout waiting for upstream",
}

MESSAGES = [
    {"role": "system", "content": "You are a concise assistant."},
    {"role": "user", "content": "Reply with one short sentence proving connectivity."},
]


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Run per-model gateway connectivity checks")
    parser.add_argument("--base-url", default=None, help="Gateway base URL")
    parser.add_argument("--api-key", default=None, help="Gateway bearer API key")
    parser.add_argument("--models", default=None, help="Comma-separated model aliases to probe")
    parser.add_argument("--timeout", type=int, default=None, help="HTTP timeout in seconds")
    parser.add_argument("--max-tokens", type=int, default=128, help="max_tokens for the smoke prompt")
    parser.add_argument("--output-dir", default=".", help="Directory to write JSON result files into")
    return parser.parse_args()


def explain_error(status_code: int, body: dict) -> str:
    err = body.get("error", {}) if isinstance(body, dict) else {}
    code = err.get("code", "")
    msg = err.get("message", "")
    if code in ERROR_REASONS:
        return f"{ERROR_REASONS[code]} (code: {code})"
    if status_code in HTTP_REASONS:
        return f"{HTTP_REASONS[status_code]}: {msg}" if msg else HTTP_REASONS[status_code]
    return msg or f"unknown error (HTTP {status_code})"


def build_headers(api_key: str) -> dict[str, str]:
    return {
        "Authorization": f"Bearer {api_key}",
        "Content-Type": "application/json",
    }


def test_model(base_url: str, api_key: str, timeout: int, max_tokens: int, model: str, output_dir: Path) -> dict:
    url = f"{base_url}/v1/chat/completions"
    payload = {"model": model, "messages": MESSAGES, "max_tokens": max_tokens}
    headers = build_headers(api_key)

    divider = "-" * 72
    print(f"\n{divider}")
    print(f"model      : {model}")
    print(f"endpoint   : {url}")
    print("status     : waiting for response...")

    start = time.time()
    try:
        resp = requests.post(url, json=payload, headers=headers, timeout=timeout)
    except requests.exceptions.ConnectionError as exc:
        elapsed = round(time.time() - start, 2)
        return emit_result(
            model=model,
            elapsed=elapsed,
            status_code=None,
            passed=False,
            error_reason=f"connection error: {exc}",
            reply=None,
            usage=None,
            headers={},
            raw_body=None,
            output_dir=output_dir,
        )
    except requests.exceptions.Timeout:
        elapsed = round(time.time() - start, 2)
        return emit_result(
            model=model,
            elapsed=elapsed,
            status_code=None,
            passed=False,
            error_reason=f"request timed out after {timeout}s",
            reply=None,
            usage=None,
            headers={},
            raw_body=None,
            output_dir=output_dir,
        )

    elapsed = round(time.time() - start, 2)
    try:
        body = resp.json()
    except Exception:
        body = {"raw": resp.text}

    passed = resp.status_code == 200
    reply = None
    usage = None
    error_reason = None

    if passed:
        try:
            reply = body["choices"][0]["message"]["content"]
            usage = body.get("usage", {})
        except (KeyError, IndexError, TypeError):
            reply = "(response shape did not contain choices[0].message.content)"
            usage = body.get("usage") if isinstance(body, dict) else None
        print(f"status     : PASS HTTP {resp.status_code}")
        print(f"elapsed    : {elapsed}s")
        print(f"request id : {resp.headers.get('X-Request-Id') or resp.headers.get('X-Request-ID') or 'n/a'}")
        print(f"model id   : {resp.headers.get('X-Model-Id') or resp.headers.get('X-Model-ID') or 'n/a'}")
    else:
        error_reason = explain_error(resp.status_code, body)
        print(f"status     : FAIL HTTP {resp.status_code}")
        print(f"elapsed    : {elapsed}s")
        print(f"reason     : {error_reason}")
        print(f"request id : {resp.headers.get('X-Request-Id') or resp.headers.get('X-Request-ID') or 'n/a'}")

    return emit_result(
        model=model,
        elapsed=elapsed,
        status_code=resp.status_code,
        passed=passed,
        error_reason=error_reason,
        reply=reply,
        usage=usage,
        headers={
            "X-Request-Id": resp.headers.get("X-Request-Id") or resp.headers.get("X-Request-ID"),
            "X-Model-Id": resp.headers.get("X-Model-Id") or resp.headers.get("X-Model-ID"),
            "Content-Type": resp.headers.get("Content-Type"),
        },
        raw_body=body,
        output_dir=output_dir,
    )


def emit_result(*, model: str, elapsed: float | None, status_code: int | None, passed: bool, error_reason: str | None, reply: str | None, usage: dict | None, headers: dict, raw_body: dict | None, output_dir: Path) -> dict:
    result = {
        "model": model,
        "passed": passed,
        "elapsed_s": elapsed,
        "status_code": status_code,
        "error_reason": error_reason,
        "reply": reply,
        "usage": usage,
        "headers": headers,
        "raw_body": raw_body,
    }
    output_dir.mkdir(parents=True, exist_ok=True)
    safe_name = model.replace("/", "_").replace(":", "_")
    out_file = output_dir / f"connectivity_result_{safe_name}.json"
    out_file.write_text(json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"result json: {out_file}")
    return result


def main() -> int:
    args = parse_args()
    apply_overrides(
        base_url=args.base_url,
        api_key=args.api_key,
        models=parse_models(args.models) if args.models is not None else None,
        timeout=args.timeout,
    )
    cfg = load_test_config()
    models = cfg.models
    if not cfg.api_key:
        print("error: set GATEWAY_API_KEY or pass --api-key", file=sys.stderr)
        return 2
    if not models:
        print("error: set GATEWAY_MODELS or pass --models model-a,model-b", file=sys.stderr)
        return 2

    divider = "=" * 72
    print(divider)
    print("Gateway connectivity sweep")
    print(f"base url   : {cfg.base_url}")
    print(f"api key    : {mask_secret(cfg.api_key)}")
    print(f"models     : {', '.join(models)}")
    print(f"timeout    : {cfg.timeout}s")
    print(divider)

    output_dir = Path(args.output_dir)
    results = [test_model(cfg.base_url, cfg.api_key, cfg.timeout, args.max_tokens, model, output_dir) for model in models]

    passed = [item for item in results if item["passed"]]
    failed = [item for item in results if not item["passed"]]

    print(f"\n{divider}")
    print(f"summary    : {len(passed)} passed / {len(failed)} failed / {len(results)} total")
    for item in results:
        status = "PASS" if item["passed"] else "FAIL"
        elapsed = f"{item['elapsed_s']}s" if item["elapsed_s"] is not None else "n/a"
        suffix = f" <- {item['error_reason']}" if item["error_reason"] else ""
        print(f"[{status}] {item['model']:<32} {elapsed}{suffix}")
    print(divider)

    return 0 if not failed else 1


if __name__ == "__main__":
    raise SystemExit(main())
