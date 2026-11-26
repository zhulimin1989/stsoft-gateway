#!/usr/bin/env bash
set -euo pipefail

# Seeds a minimal local gateway runtime dataset into Redis:
# - 2 providers: openai + deepseek
# - 2 models: gpt-4o + deepseek-chat
# - 1 client API key in gw:keymeta
# - tenant/platform/security baseline records
#
# Usage:
#   bash scripts/seed_redis.sh
# Optional env overrides:
#   REDIS_ADDR=127.0.0.1:6379
#   REDIS_PASSWORD=
#   REDIS_DB=0
#   CLIENT_API_KEY=tk-local-test-001
#   OPENAI_API_KEY=sk-...
#   DEEPSEEK_API_KEY=sk-...
#   PUBLISH_FULL_RELOAD=1

require_bin() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "missing required command: $1" >&2
    exit 1
  fi
}

require_bin redis-cli
require_bin python3

REDIS_ADDR="${REDIS_ADDR:-127.0.0.1:6379}"
REDIS_HOST="${REDIS_ADDR%:*}"
REDIS_PORT="${REDIS_ADDR##*:}"
REDIS_DB="${REDIS_DB:-0}"
REDIS_PASSWORD="${REDIS_PASSWORD:-}"

CLIENT_API_KEY="${CLIENT_API_KEY:-tk-local-test-001}"
CLIENT_KEY_ID="${CLIENT_KEY_ID:-key-local-001}"
TENANT_ID="${TENANT_ID:-tenant-local-001}"
WORKSPACE_ID="${WORKSPACE_ID:-ws-local-001}"

OPENAI_PROVIDER_ID="${OPENAI_PROVIDER_ID:-openai}"
OPENAI_BASE_URL="${OPENAI_BASE_URL:-https://api.openai.com}"
OPENAI_ACCOUNT_ID="${OPENAI_ACCOUNT_ID:-openai-main}"
OPENAI_MODEL_ID="${OPENAI_MODEL_ID:-gpt-4o}"
OPENAI_UPSTREAM_MODEL="${OPENAI_UPSTREAM_MODEL:-gpt-4o}"
OPENAI_API_KEY="${OPENAI_API_KEY:-sk-openai-placeholder}"

DEEPSEEK_PROVIDER_ID="${DEEPSEEK_PROVIDER_ID:-deepseek}"
DEEPSEEK_BASE_URL="${DEEPSEEK_BASE_URL:-https://api.deepseek.com}"
DEEPSEEK_ACCOUNT_ID="${DEEPSEEK_ACCOUNT_ID:-deepseek-main}"
DEEPSEEK_MODEL_ID="${DEEPSEEK_MODEL_ID:-deepseek-chat}"
DEEPSEEK_UPSTREAM_MODEL="${DEEPSEEK_UPSTREAM_MODEL:-deepseek-chat}"
DEEPSEEK_API_KEY="${DEEPSEEK_API_KEY:-sk-deepseek-placeholder}"

redis_cmd=(redis-cli -h "$REDIS_HOST" -p "$REDIS_PORT" -n "$REDIS_DB" --raw)
if [[ -n "$REDIS_PASSWORD" ]]; then
  redis_cmd+=(-a "$REDIS_PASSWORD")
fi

redis_ping() {
  "${redis_cmd[@]}" PING >/dev/null
}

redis_hset() {
  local key="$1"
  local field="$2"
  local value="$3"
  "${redis_cmd[@]}" HSET "$key" "$field" "$value" >/dev/null
}

redis_set() {
  local key="$1"
  local value="$2"
  "${redis_cmd[@]}" SET "$key" "$value" >/dev/null
}

redis_publish() {
  local channel="$1"
  local value="$2"
  "${redis_cmd[@]}" PUBLISH "$channel" "$value" >/dev/null
}

sha256_hex() {
  python3 - "$1" <<'PY'
import hashlib
import sys
print(hashlib.sha256(sys.argv[1].encode("utf-8")).hexdigest())
PY
}

json_provider() {
  python3 - "$1" "$2" "$3" "$4" <<'PY'
import json
import sys
print(json.dumps({
    "id": sys.argv[1],
    "code": sys.argv[1],
    "name": sys.argv[2],
    "base_url": sys.argv[3],
    "auth_type": "bearer",
    "status": sys.argv[4],
}, separators=(",", ":")))
PY
}

json_model() {
  python3 - "$1" "$2" "$3" "$4" "$5" "$6" <<'PY'
import json
import sys
print(json.dumps({
    "model_id": sys.argv[1],
    "display_name": sys.argv[2],
    "capabilities": [sys.argv[3]],
    "context_window": int(sys.argv[4]),
    "max_output": int(sys.argv[5]),
    "owned_by": sys.argv[6],
}, separators=(",", ":")))
PY
}

json_route() {
  python3 - "$1" "$2" "$3" "$4" <<'PY'
import json
import sys
print(json.dumps({
    "model_id": sys.argv[1],
    "providers": [{
        "provider_id": sys.argv[2],
        "account_id": sys.argv[3],
        "upstream_model": sys.argv[4],
        "priority": 1,
        "weight": 100,
        "status": "active",
    }],
    "fallback_model": "",
    "provider_strategy": "priority",
}, separators=(",", ":")))
PY
}

json_keypool() {
  python3 - "$1" "$2" "$3" "$4" "$5" <<'PY'
import json
import sys
print(json.dumps({
    "provider_id": sys.argv[1],
    "account_id": sys.argv[2],
    "model_id": sys.argv[3],
    "strategy": "priority",
    "keys": [{
        "key_id": f"{sys.argv[1]}-key-001",
        "alias": f"{sys.argv[1]}-primary",
        "plaintext": sys.argv[4],
        "priority": 1,
        "weight": 100,
        "rpm_limit": 500,
        "tpm_limit": 200000,
        "status": "enabled",
    }],
}, separators=(",", ":")))
PY
}

json_keymeta() {
  python3 - "$1" "$2" "$3" "$4" "$5" "$6" "$7" <<'PY'
import json
import sys
print(json.dumps({
    "schema_version": 2,
    "key_id": sys.argv[1],
    "alias": sys.argv[7],
    "status": "active",
    "expires_at": 0,
    "ip_whitelist": [],
    "enforce_model_whitelist": True,
    "allowed_models": [sys.argv[4], sys.argv[5]],
    "scope_attrs": {
        "workspace_id": sys.argv[2],
        "tenant_id": sys.argv[3],
    },
}, separators=(",", ":")))
PY
}

json_tenant() {
  python3 - "$1" <<'PY'
import json
import sys
print(json.dumps({
    "tenant_id": sys.argv[1],
    "status": "active",
}, separators=(",", ":")))
PY
}

json_platform() {
  python3 <<'PY'
import json
print(json.dumps({
    "platform_rpm": 10000,
    "platform_cc": 500,
    "tenant_bucket_enabled": False,
    "default_provider_strategy": "priority",
    "default_markup": 0.0,
    "default_timeout_ms": 60000,
    "stream_timeout_ms": 300000,
    "first_token_timeout_ms": 30000,
    "attempt_timeout_ms": 0,
    "max_body_size": 10485760,
    "max_fallback_depth": 1,
    "disclosure_policy": {"mode": "transparent"},
}, separators=(",", ":")))
PY
}

json_security() {
  python3 <<'PY'
import json
print(json.dumps({
    "revoked_keys": [],
    "blocked_ips": [],
    "updated_at": 0,
}, separators=(",", ":")))
PY
}

json_full_reload() {
  python3 <<'PY'
import json
print(json.dumps({
    "type": "full_reload",
    "revisions": {
        "topology": 1,
        "credential": 1,
        "platform": 1,
        "security": 1,
    },
}, separators=(",", ":")))
PY
}

KEY_HASH="$(sha256_hex "$CLIENT_API_KEY")"

echo "Seeding Redis at ${REDIS_HOST}:${REDIS_PORT} db=${REDIS_DB} ..."
redis_ping

redis_hset "gw:providers" "$OPENAI_PROVIDER_ID" "$(json_provider "$OPENAI_PROVIDER_ID" "OpenAI" "$OPENAI_BASE_URL" "active")"
redis_hset "gw:providers" "$DEEPSEEK_PROVIDER_ID" "$(json_provider "$DEEPSEEK_PROVIDER_ID" "DeepSeek" "$DEEPSEEK_BASE_URL" "active")"

redis_hset "gw:model_catalog" "$OPENAI_MODEL_ID" "$(json_model "$OPENAI_MODEL_ID" "$OPENAI_MODEL_ID" "chat" "128000" "16384" "$OPENAI_PROVIDER_ID")"
redis_hset "gw:model_catalog" "$DEEPSEEK_MODEL_ID" "$(json_model "$DEEPSEEK_MODEL_ID" "$DEEPSEEK_MODEL_ID" "chat" "64000" "8192" "$DEEPSEEK_PROVIDER_ID")"

redis_hset "gw:routes" "$OPENAI_MODEL_ID" "$(json_route "$OPENAI_MODEL_ID" "$OPENAI_PROVIDER_ID" "$OPENAI_ACCOUNT_ID" "$OPENAI_UPSTREAM_MODEL")"
redis_hset "gw:routes" "$DEEPSEEK_MODEL_ID" "$(json_route "$DEEPSEEK_MODEL_ID" "$DEEPSEEK_PROVIDER_ID" "$DEEPSEEK_ACCOUNT_ID" "$DEEPSEEK_UPSTREAM_MODEL")"

redis_hset "gw:keypool" "${OPENAI_ACCOUNT_ID}:${OPENAI_MODEL_ID}" "$(json_keypool "$OPENAI_PROVIDER_ID" "$OPENAI_ACCOUNT_ID" "$OPENAI_MODEL_ID" "$OPENAI_API_KEY" "$OPENAI_MODEL_ID")"
redis_hset "gw:keypool" "${DEEPSEEK_ACCOUNT_ID}:${DEEPSEEK_MODEL_ID}" "$(json_keypool "$DEEPSEEK_PROVIDER_ID" "$DEEPSEEK_ACCOUNT_ID" "$DEEPSEEK_MODEL_ID" "$DEEPSEEK_API_KEY" "$DEEPSEEK_MODEL_ID")"

redis_hset "gw:keymeta" "$KEY_HASH" "$(json_keymeta "$CLIENT_KEY_ID" "$WORKSPACE_ID" "$TENANT_ID" "$OPENAI_MODEL_ID" "$DEEPSEEK_MODEL_ID" "$KEY_HASH" "local-seed-key")"
redis_hset "gw:tenants" "$TENANT_ID" "$(json_tenant "$TENANT_ID")"

redis_set "gw:platform:config" "$(json_platform)"
redis_set "gw:security:policy" "$(json_security)"
redis_set "gw:config:rev:topology" "1"
redis_set "gw:config:rev:credential" "1"
redis_set "gw:config:rev:platform" "1"
redis_set "gw:config:rev:security" "1"

if [[ "${PUBLISH_FULL_RELOAD:-0}" == "1" ]]; then
  redis_publish "gw:config:update" "$(json_full_reload)"
  echo "Published gw:config:update full_reload"
fi

cat <<EOF
Seed complete.
  Client API key : ${CLIENT_API_KEY}
  Key hash       : ${KEY_HASH}
  Models         : ${OPENAI_MODEL_ID}, ${DEEPSEEK_MODEL_ID}

Try:
  curl http://127.0.0.1:8082/v1/models
  curl http://127.0.0.1:8082/v1/chat/completions \\
    -H 'Authorization: Bearer ${CLIENT_API_KEY}' \\
    -H 'Content-Type: application/json' \\
    -d '{"model":"${OPENAI_MODEL_ID}","messages":[{"role":"user","content":"hello"}]}'
EOF
