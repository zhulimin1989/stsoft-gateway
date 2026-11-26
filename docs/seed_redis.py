#!/usr/bin/env python3
"""
Redis 初始化脚本 — tokenplatform-gateway v0.1

已失效: 这个旧脚本写入的 gw:providers payload 没有 protocol_bindings。
当前 protocol-bindings-only loader 会拒绝这类 provider,不要再用它初始化
可启动的 gateway 数据。请改用发布链路生成带 protocol_bindings 的 provider
snapshot 后再写入 Redis。

在与 ElastiCache 同 VPC 的 EC2 实例上执行：
    pip3 install redis
    python3 seed_redis.py

参考：docs/deploy-ecs-cloudwatch.md §5
"""

import json
import hmac
import hashlib

OBSOLETE_REASON = (
    "docs/seed_redis.py is obsolete: it does not write protocol_bindings, "
    "and the current gateway loader rejects providers without protocol_bindings."
)

# ── 填入你的实际值 ──────────────────────────────────────────
REDIS_HOST   = "your-cluster.xxxxxx.ng.0001.apne1.cache.amazonaws.com"
REDIS_PORT   = 6379

# 与 Secrets Manager gateway/hmac-secret 的值完全一致
HMAC_SECRET  = "your-64-char-hex-secret"

# 上游厂商信息（按实际修改）
PROVIDER_ID       = "openai"                          # openai/anthropic/deepseek/kimi/...
PROVIDER_BASE_URL = "https://api.openai.com"
UPSTREAM_API_KEY  = "sk-xxxxxxxxxxxxxxxxxxxxxxxx"     # 真实上游 API Key

# 逻辑模型名（对外）和上游实际模型名（发给厂商）
LOGICAL_MODEL  = "gpt-4o"
UPSTREAM_MODEL = "gpt-4o"

# 网关客户端 API Key（调用方使用，建议 tk- 前缀）
CLIENT_API_KEY = "tk-your-first-test-key-abc123"
CLIENT_KEY_ID  = "key-001"
TENANT_ID      = "tenant-001"
WORKSPACE_ID   = "workspace-001"
# ───────────────────────────────────────────────────────────


def hmac_sha256(key: str, secret: str) -> str:
    return hmac.new(secret.encode(), key.encode(), hashlib.sha256).hexdigest()


def main():
    raise SystemExit(OBSOLETE_REASON)

    import redis

    r = redis.Redis(host=REDIS_HOST, port=REDIS_PORT, decode_responses=True)

    # 连通性检查
    r.ping()
    print(f"✅ Redis 连接成功: {REDIS_HOST}:{REDIS_PORT}")

    account_id = f"{PROVIDER_ID}-main"

    # 1. gw:providers
    r.hset("gw:providers", PROVIDER_ID, json.dumps({
        "id": PROVIDER_ID,
        "name": PROVIDER_ID.capitalize(),
        "base_url": PROVIDER_BASE_URL,
        "auth_type": "bearer",
        "status": "active",
    }))
    print(f"   gw:providers[{PROVIDER_ID}] ✓")

    # 2. gw:model_catalog
    r.hset("gw:model_catalog", LOGICAL_MODEL, json.dumps({
        "model_id": LOGICAL_MODEL,
        "display_name": LOGICAL_MODEL,
        "capabilities": ["chat"],
        "context_window": 128000,
        "max_output": 16384,
        "owned_by": PROVIDER_ID,
    }))
    print(f"   gw:model_catalog[{LOGICAL_MODEL}] ✓")

    # 3. gw:routes
    r.hset("gw:routes", LOGICAL_MODEL, json.dumps({
        "model_id": LOGICAL_MODEL,
        "providers": [{
            "provider_id": PROVIDER_ID,
            "account_id": account_id,
            "upstream_model": UPSTREAM_MODEL,
            "priority": 1,
            "weight": 100,
            "status": "active",
        }],
        "fallback_model": "",
        "provider_strategy": "priority",
    }))
    print(f"   gw:routes[{LOGICAL_MODEL}] ✓")

    # 4. gw:keypool  field = "{account_id}:{model_id}"
    pool_field = f"{account_id}:{LOGICAL_MODEL}"
    r.hset("gw:keypool", pool_field, json.dumps({
        "account_id": account_id,
        "model_id": LOGICAL_MODEL,
        "strategy": "priority",
        "keys": [{
            "key_id": f"{PROVIDER_ID}-key-001",
            # v0.1 明文存储；启用 KMS 后改为 "enc:<base64_ciphertext>"
            "plaintext": UPSTREAM_API_KEY,
            "priority": 1,
            "weight": 100,
            "rpm_limit": 500,
            "tpm_limit": 200000,
            "status": "enabled",
        }],
    }))
    print(f"   gw:keypool[{pool_field}] ✓")

    # 5. gw:keymeta  field = HMAC-SHA256(CLIENT_API_KEY)
    key_hash = hmac_sha256(CLIENT_API_KEY, HMAC_SECRET)
    r.hset("gw:keymeta", key_hash, json.dumps({
        "schema_version": 2,
        "key_id": CLIENT_KEY_ID,
        "alias": "local-seed-key",
        "status": "active",
        "expires_at": 0,
        "ip_whitelist": [],
        "enforce_model_whitelist": False,
        "allowed_models": [],
        "scope_attrs": {
            "tenant_id": TENANT_ID,
            "workspace_id": WORKSPACE_ID,
        },
    }))
    print(f"   gw:keymeta[{key_hash[:16]}...] ✓")

    # 6. gw:platform:config
    r.set("gw:platform:config", json.dumps({
        "platform_rpm": 10000,
        "platform_cc": 500,
        "default_provider_strategy": "priority",
        "default_markup": 0.0,
        "default_timeout_ms": 60000,
        "stream_timeout_ms": 300000,
        "first_token_timeout_ms": 30000,
        "max_body_size": 10485760,
    }))
    print("   gw:platform:config ✓")

    # 7. gw:security:policy
    r.set("gw:security:policy", json.dumps({
        "revoked_keys": [],
        "blocked_ips": [],
        "updated_at": 0,
    }))
    print("   gw:security:policy ✓")

    print()
    print("─" * 55)
    print("✅ Redis 初始化完成")
    print(f"   客户端 API Key : {CLIENT_API_KEY}")
    print(f"   Key Hash       : {key_hash}")
    print()
    print("   调用示例:")
    print(f"   curl https://your-domain.com/v1/chat/completions \\")
    print(f"     -H 'Authorization: Bearer {CLIENT_API_KEY}' \\")
    print(f"     -H 'Content-Type: application/json' \\")
    print(f"     -d '{{\"model\":\"{LOGICAL_MODEL}\",\"messages\":[{{\"role\":\"user\",\"content\":\"hello\"}}]}}'")


if __name__ == "__main__":
    main()
