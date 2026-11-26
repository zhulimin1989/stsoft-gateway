#!/usr/bin/env bash
# =============================================================================
# Publisher ↔ Gateway end-to-end smoke
#
# What this exercises:
#   1. Boot Redis-backed publisher (port 9080) + gateway (port 8080) + mockllm
#      (port 18080). Postgres + Redis already running on host.
#   2. Hit every meaningful publisher endpoint (admin / user / billing / sre)
#      and verify the resulting Redis state.
#   3. Drive a chat request through gateway → mockllm to prove the full
#      forward path holds together with publisher-seeded data.
#   4. Tear everything down.
#
# Run from the gateway repo root:
#   bash scripts/integration_e2e/publisher_gateway_e2e.sh
#
# Pre-requisites (already true on this machine):
#   - PostgreSQL on 127.0.0.1:5432 with role `publisher` / pwd `publisher`
#     owning database `tokenplatform`; publisher_outbox table migrated.
#   - Redis on 127.0.0.1:6379 (no auth).
#   - Both repos built and on disk:
#       D:/github/tokenplatform-gateway
#       D:/github/tokenplatform-publisher
# =============================================================================
set -uo pipefail

# ─── config ──────────────────────────────────────────────────────────────────
GATEWAY_REPO="${GATEWAY_REPO:-D:/github/tokenplatform-gateway}"
PUBLISHER_REPO="${PUBLISHER_REPO:-D:/github/tokenplatform-publisher}"
PUBLISHER_CONFIG_PATH="${PUBLISHER_CONFIG_PATH:-${PUBLISHER_CONFIG:-config/publisher.cfg}}"
if [[ "$PUBLISHER_CONFIG_PATH" == "config/publisher.cfg" &&
      ! -f "${PUBLISHER_REPO}/${PUBLISHER_CONFIG_PATH}" &&
      -f "${PUBLISHER_REPO}/config/publisher.ci.cfg" ]]; then
  PUBLISHER_CONFIG_PATH="config/publisher.ci.cfg"
fi
REDIS_HOST="${REDIS_HOST:-127.0.0.1}"
REDIS_PORT="${REDIS_PORT:-6379}"
GATEWAY_PORT="${GATEWAY_PORT:-8080}"
PUBLISHER_PORT="${PUBLISHER_PORT:-9080}"
MOCKLLM_PORT="${MOCKLLM_PORT:-18080}"
ADMIN_TOKEN="admin_fa5bdf91a711bfeeaa412dcd79dea3af11f78e398f375f20cd024de1f573a002"
USER_TOKEN="user_5f18932b1b6caa02512c71d164d619b05129d14e0cb72d2841bbeda52f92fd75"
BILLING_TOKEN="billing_a9d57c1f2117f7b960d2a1f66a61835568353325ea4fc97e6478abaad71626ca"
SRE_TOKEN="sre_8e96267b0af330e03f6650d29beeaa884c0e427f8e2281282be76b65994aa52c"
# Test fixture identifiers. Publisher validates KeyID as UUID v4 — must
# have `4` as the 3rd group leading digit AND 8/9/a/b as the 4th group
# leading digit. Plain-repeat hex (all 1s) is rejected.
PROVIDER_ID="mock-openai"
PROVIDER_ID_2="mock-deepseek"             # for bulk variants
BRIDGE_PROVIDER_ID="mock-openai-claude-code"
MODEL_ID="gpt-4o"
MODEL_ID_2="claude-3-5-sonnet"            # for bulk variants
BRIDGE_MODEL_ID="claude-code-openai-bridge"
KEY_ID="11111111-1111-4111-8111-111111111111"
KEY_ID_2="33333333-3333-4333-8333-333333333333"
BRIDGE_KEY_ID="55555555-5555-4555-8555-555555555555"
USER_KEY_ID="22222222-2222-4222-8222-222222222222"
USER_KEY_ID_2="44444444-4444-4444-8444-444444444444"
BRIDGE_USER_KEY_ID="66666666-6666-4666-8666-666666666666"
USER_KEY_PLAINTEXT="tk-test-001"
USER_KEY_PLAINTEXT_2="tk-test-002"
BRIDGE_USER_KEY_PLAINTEXT="tk-bridge-001"
RAW_KEY="$USER_KEY_PLAINTEXT"
BRIDGE_RAW_KEY="$BRIDGE_USER_KEY_PLAINTEXT"
LOG_DIR="${GATEWAY_REPO}/scripts/integration_e2e/.run"
mkdir -p "$LOG_DIR"

# ─── colour helpers ──────────────────────────────────────────────────────────
RED=$'\033[0;31m'; GREEN=$'\033[0;32m'; YELLOW=$'\033[1;33m'; CYAN=$'\033[0;36m'; NC=$'\033[0m'
info() { echo "${CYAN}[INFO]${NC}  $*"; }
ok()   { echo "${GREEN}[ OK ]${NC}  $*"; PASS=$((PASS+1)); }
fail() { echo "${RED}[FAIL]${NC}  $*"; FAIL=$((FAIL+1)); FAILURES+=("$*"); }
warn() { echo "${YELLOW}[WARN]${NC}  $*"; }
step() { echo; echo "${YELLOW}━━━ $* ━━━${NC}"; }

PASS=0; FAIL=0; declare -a FAILURES=()

# ─── kill any stale processes on our ports (previous failed runs leak) ──────
kill_listener_on() {
  local port="$1"
  local pid
  pid=$(netstat -ano 2>/dev/null | awk -v p=":$port " '$2 ~ p && $4=="LISTENING" {print $5; exit}')
  if [[ -n "$pid" && "$pid" != "0" ]]; then
    taskkill //F //PID "$pid" >/dev/null 2>&1 && echo "${CYAN}[INFO]${NC}  killed stale PID=$pid on :$port" || true
  fi
}
for port in "$PUBLISHER_PORT" "$GATEWAY_PORT" "$MOCKLLM_PORT"; do kill_listener_on "$port"; done
sleep 1

# ─── shutdown hook ───────────────────────────────────────────────────────────
PUB_PID=""; GW_PID=""; MOCK_PID=""
cleanup() {
  step "shutdown"
  [[ -n "$MOCK_PID" ]] && kill "$MOCK_PID" 2>/dev/null && info "mockllm killed (pid=$MOCK_PID)"
  [[ -n "$GW_PID" ]]  && kill "$GW_PID"  2>/dev/null && info "gateway killed (pid=$GW_PID)"
  [[ -n "$PUB_PID" ]] && kill "$PUB_PID" 2>/dev/null && info "publisher killed (pid=$PUB_PID)"
  if (( FAIL == 0 )); then
    echo "${GREEN}━━━ all $PASS checks passed ━━━${NC}"
  else
    echo "${RED}━━━ $FAIL of $((PASS+FAIL)) checks FAILED ━━━${NC}"
    for f in "${FAILURES[@]}"; do echo "  - $f"; done
    exit 1
  fi
}
trap cleanup EXIT INT TERM

# ─── helpers ────────────────────────────────────────────────────────────────
redis_cli() { redis-cli -h "$REDIS_HOST" -p "$REDIS_PORT" "$@"; }
# Portable SHA256 hex: avoid python3 (WindowsApps stub on this box just
# silently exits non-zero). sha256sum / openssl both work in git bash.
sha256_hex() { printf '%s' "$1" | sha256sum | awk '{print $1}'; }
now_micros() { date +%s%N | head -c 16; }  # unix microseconds (16 digits)
# json_field PATH JSON — extract a top-level field by string match (no jq
# dependency). Returns empty string when not present.
json_field() {
  local key="$1" json="$2"
  # Use grep -o on a literal pattern that captures the value.
  printf '%s' "$json" | grep -oE "\"$key\":\s*(\"[^\"]*\"|[0-9.]+|true|false|null|\[[^]]*\])" \
    | head -1 | sed -E 's/^"[^"]*":\s*//;s/^"(.*)"$/\1/'
}
# assert_redis_json_field KEY FIELD JSON_PATH EXPECTED — HGET KEY FIELD,
# pull JSON path (top-level field name), compare to expected. Two-shot
# wait + retry to absorb outbox→Redis settle.
assert_redis_json_field() {
  local rkey="$1" rfield="$2" jpath="$3" want="$4" desc="$5"
  local elapsed=0 got=""
  while (( elapsed < 12 )); do
    local val; val=$(redis_cli HGET "$rkey" "$rfield" 2>/dev/null)
    if [[ -n "$val" ]]; then
      got=$(json_field "$jpath" "$val")
      if [[ "$got" == "$want" ]]; then
        ok "$desc — Redis[$rkey/$rfield].$jpath=$want"
        return 0
      fi
    fi
    sleep 0.5; elapsed=$((elapsed+1))
  done
  fail "$desc — expected Redis[$rkey/$rfield].$jpath='$want' got '$got'"
  return 1
}
# assert_redis_string_value KEY JSON_PATH EXPECTED — same idea for String keys.
assert_redis_string_value() {
  local rkey="$1" jpath="$2" want="$3" desc="$4"
  local elapsed=0 got=""
  while (( elapsed < 12 )); do
    local val; val=$(redis_cli GET "$rkey" 2>/dev/null)
    if [[ -n "$val" ]]; then
      got=$(json_field "$jpath" "$val")
      if [[ "$got" == "$want" ]]; then
        ok "$desc — Redis[$rkey].$jpath=$want"
        return 0
      fi
    fi
    sleep 0.5; elapsed=$((elapsed+1))
  done
  fail "$desc — expected Redis[$rkey].$jpath='$want' got '$got'"
  return 1
}

# assert_gateway_log PATTERN DESC SINCE_LINE — tail $LOG_DIR/gateway.log,
# look for grep -E pattern in entries AFTER SINCE_LINE. Two-shot wait so
# pubsub→config reload has a moment to land in the log. Pattern is a
# regex; use `\"type\":\"<event>\"` to scope by event type.
assert_gateway_log() {
  local pattern="$1" desc="$2" since="${3:-1}"
  local elapsed=0 hits=""
  while (( elapsed < 10 )); do
    hits=$(tail -n +"$since" "$LOG_DIR/gateway.log" 2>/dev/null | grep -E "$pattern" | head -3)
    if [[ -n "$hits" ]]; then
      ok "$desc — gateway log: $(echo "$hits" | head -1 | head -c 110)"
      return 0
    fi
    sleep 0.5; elapsed=$((elapsed+1))
  done
  fail "$desc — gateway log no entry matching /$pattern/"
  return 1
}
# gw_log_line returns the current line count of the gateway log so a later
# assert can scope its tail to entries written after this point.
gw_log_line() { wc -l < "$LOG_DIR/gateway.log" 2>/dev/null | tr -d '[:space:]' || echo "1"; }
wait_http_200() {
  local url="$1" timeout="${2:-30}" elapsed=0
  while (( elapsed < timeout )); do
    if curl -fsS -o /dev/null "$url" 2>/dev/null; then return 0; fi
    sleep 0.5; elapsed=$((elapsed+1))
  done
  return 1
}
wait_redis_key() {
  local key="$1" timeout="${2:-10}" elapsed=0
  while (( elapsed < timeout*2 )); do
    if [[ -n "$(redis_cli EXISTS "$key" 2>/dev/null | tr -d '[:space:]')" ]]; then
      local exists; exists=$(redis_cli EXISTS "$key")
      [[ "$exists" == "1" ]] && return 0
    fi
    sleep 0.5; elapsed=$((elapsed+1))
  done
  return 1
}
wait_redis_hfield() {
  local key="$1" field="$2" timeout="${3:-10}" elapsed=0
  while (( elapsed < timeout*2 )); do
    if [[ -n "$(redis_cli HGET "$key" "$field" 2>/dev/null | tr -d '[:space:]')" ]]; then
      return 0
    fi
    sleep 0.5; elapsed=$((elapsed+1))
  done
  return 1
}
pub_call() {
  # pub_call METHOD PATH BODY TOKEN → echo "STATUS BODY"
  local method="$1" path="$2" body="$3" token="$4" idem="${5:-$(python3 -c "import uuid;print(uuid.uuid4())")}"
  local resp; resp=$(curl -sS -o /tmp/_pub_resp.json -w "%{http_code}" \
    -X "$method" "http://127.0.0.1:${PUBLISHER_PORT}${path}" \
    -H "Authorization: Bearer $token" \
    -H "Content-Type: application/json" \
    -H "Idempotency-Key: $idem" \
    --data-binary "$body" 2>/dev/null || echo "000")
  local out; out=$(cat /tmp/_pub_resp.json 2>/dev/null || echo "")
  echo "$resp"
  echo "$out"
}
gw_call() {
  # gw_call METHOD PATH BODY TOKEN → status code on stdout, body on stderr
  local method="$1" path="$2" body="$3" token="${4:-}"
  local args=(-sS -o /tmp/_gw_resp.json -w "%{http_code}" -X "$method" "http://127.0.0.1:${GATEWAY_PORT}${path}" -H "Content-Type: application/json")
  [[ -n "$token" ]] && args+=(-H "Authorization: Bearer $token")
  [[ -n "$body" ]] && args+=(--data-binary "$body")
  curl "${args[@]}" 2>/dev/null
}

# ─── Phase 0: wipe Redis fixture range ───────────────────────────────────────
step "wipe Redis gw:* keys (test isolation)"
# Use SCAN to delete all gw:* keys without blocking Redis.
COUNT=$(redis_cli --scan --pattern 'gw:*' | wc -l)
if (( COUNT > 0 )); then
  redis_cli --scan --pattern 'gw:*' | while read -r k; do redis_cli DEL "$k" >/dev/null; done
  info "deleted $COUNT existing gw:* keys"
else
  info "no existing gw:* keys"
fi

# ─── Phase 1: build binaries ────────────────────────────────────────────────
step "build binaries"
(cd "$GATEWAY_REPO" && go build -o "$LOG_DIR/gateway.exe" ./cmd/gateway) \
  && ok "gateway build" \
  || { fail "gateway build"; exit 1; }
(cd "$GATEWAY_REPO" && go build -o "$LOG_DIR/mockllm.exe" ./cmd/mockllm) \
  && ok "mockllm build" \
  || { fail "mockllm build"; exit 1; }
(cd "$PUBLISHER_REPO" && go build -o "$LOG_DIR/publisher.exe" ./cmd/publisher) \
  && ok "publisher build" \
  || { fail "publisher build"; exit 1; }

# ─── Phase 2: boot services ─────────────────────────────────────────────────
step "boot services"
MOCKLLM_PORT="$MOCKLLM_PORT" "$LOG_DIR/mockllm.exe" >"$LOG_DIR/mockllm.log" 2>&1 &
MOCK_PID=$!
info "mockllm started (pid=$MOCK_PID), waiting for :$MOCKLLM_PORT"
wait_http_200 "http://127.0.0.1:${MOCKLLM_PORT}/admin/state" 10 && ok "mockllm ready" || { fail "mockllm not ready"; exit 1; }

(cd "$PUBLISHER_REPO" && PUBLISHER_CONFIG="$PUBLISHER_CONFIG_PATH" "$LOG_DIR/publisher.exe" --config "$PUBLISHER_CONFIG_PATH") \
  >"$LOG_DIR/publisher.log" 2>&1 &
PUB_PID=$!
info "publisher started (pid=$PUB_PID), waiting for :$PUBLISHER_PORT"
wait_http_200 "http://127.0.0.1:${PUBLISHER_PORT}/healthz" 15 && ok "publisher ready" || { fail "publisher not ready — see $LOG_DIR/publisher.log"; exit 1; }

# Gateway: ALLOW_PLAINTEXT for the test (no KMS configured).
export REDIS_ADDR="${REDIS_HOST}:${REDIS_PORT}"
export POSTGRES_DSN=""
export GATEWAY_ENV="test"
export GATEWAY_ALLOW_UNVERIFIED_BUILD="true"
export GATEWAY_ALLOW_PLAINTEXT_KEYS="true"
export GATEWAY_HMAC_SECRET="test-secret-shared"
# Drive the gateway event emitter into Redis Streams so mockbilling
# (phase 12) can consume gateway.usage_events without Kafka.
export GATEWAY_EVENT_BACKEND="redis_streams"
export GATEWAY_CONFIG="${GATEWAY_REPO}/config/gateway.yaml"
export GATEWAY_PORT_OVERRIDE="$GATEWAY_PORT"
# Patch yaml: port + trusted_proxies. The latter lets the X-Forwarded-For
# header spoof a client IP from this test harness so we can verify the
# blocked-ip path actually rejects matching requests.
GW_CFG="$LOG_DIR/gateway.yaml"
sed -e "s|port: 80\$|port: ${GATEWAY_PORT}|" \
    -e "s|trusted_proxies:.*\$|trusted_proxies: [\"127.0.0.1/32\"]|" \
    "${GATEWAY_REPO}/config/gateway.yaml" > "$GW_CFG"
# If trusted_proxies wasn't already in the file, append a server-block override.
if ! grep -q "trusted_proxies: \[" "$GW_CFG"; then
  # Find the line under "server:" and append (best-effort; yaml format).
  awk '/^server:/{print;print "  trusted_proxies: [\"127.0.0.1/32\"]";next}1' "$GW_CFG" > "$GW_CFG.tmp" && mv "$GW_CFG.tmp" "$GW_CFG"
fi
GATEWAY_CONFIG="$GW_CFG" "$LOG_DIR/gateway.exe" >"$LOG_DIR/gateway.log" 2>&1 &
GW_PID=$!
info "gateway started (pid=$GW_PID), waiting for :$GATEWAY_PORT"
wait_http_200 "http://127.0.0.1:${GATEWAY_PORT}/health" 30 && ok "gateway ready" || { fail "gateway not ready — see $LOG_DIR/gateway.log"; exit 1; }

# ─── Phase 3: admin endpoints (provider/model/route/keypool/platform) ───────
step "admin endpoints"

# 3.1 Provider
PROVIDER_BODY=$(cat <<JSON
{"id":"$PROVIDER_ID","code":"openai","name":"Mock OpenAI","base_url":"http://127.0.0.1:${MOCKLLM_PORT}/openai","auth_type":"bearer","status":"active","key_strategy":"priority"}
JSON
)
status=$(pub_call PUT "/admin/api/v1/providers/${PROVIDER_ID}" "$PROVIDER_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT provider [$status]" || fail "PUT provider got $status"
wait_redis_hfield "gw:providers" "$PROVIDER_ID" 10 \
  && ok "Redis gw:providers field=$PROVIDER_ID present" \
  || fail "Redis gw:providers field=$PROVIDER_ID missing"
# Content-level: verify Redis-side JSON has the fields we sent.
assert_redis_json_field "gw:providers" "$PROVIDER_ID" "base_url" "http://127.0.0.1:${MOCKLLM_PORT}/openai" "provider.base_url"
assert_redis_json_field "gw:providers" "$PROVIDER_ID" "status" "active" "provider.status"
assert_redis_json_field "gw:providers" "$PROVIDER_ID" "key_strategy" "priority" "provider.key_strategy"

# 3.2 Model catalog
CATALOG_BODY=$(cat <<JSON
{"model_id":"$MODEL_ID","display_name":"GPT-4o (test)","capabilities":["chat","vision"],"context_window":128000,"max_output":16384,"owned_by":"openai"}
JSON
)
status=$(pub_call PUT "/admin/api/v1/models/${MODEL_ID}/catalog" "$CATALOG_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT catalog [$status]" || fail "PUT catalog got $status"
wait_redis_hfield "gw:model_catalog" "$MODEL_ID" 10 \
  && ok "Redis gw:model_catalog field=$MODEL_ID present" \
  || fail "Redis gw:model_catalog field=$MODEL_ID missing"
assert_redis_json_field "gw:model_catalog" "$MODEL_ID" "owned_by" "openai" "catalog.owned_by"
assert_redis_json_field "gw:model_catalog" "$MODEL_ID" "max_output" "16384" "catalog.max_output"
assert_redis_json_field "gw:model_catalog" "$MODEL_ID" "context_window" "128000" "catalog.context_window"

# 3.3 Route
ROUTE_BODY=$(cat <<JSON
{"model_id":"$MODEL_ID","providers":[{"provider_id":"$PROVIDER_ID","upstream_model":"gpt-4o","priority":1,"weight":100,"status":"active"}],"provider_strategy":"priority"}
JSON
)
status=$(pub_call PUT "/admin/api/v1/models/${MODEL_ID}/route" "$ROUTE_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT route [$status]" || fail "PUT route got $status"
wait_redis_hfield "gw:routes" "$MODEL_ID" 10 \
  && ok "Redis gw:routes field=$MODEL_ID present" \
  || fail "Redis gw:routes field=$MODEL_ID missing"
assert_redis_json_field "gw:routes" "$MODEL_ID" "provider_strategy" "priority" "route.provider_strategy"
assert_redis_json_field "gw:routes" "$MODEL_ID" "model_id" "$MODEL_ID" "route.model_id"

# 3.4 KeyPool — per-entry path
ENTRY_BODY=$(cat <<JSON
{"key_id":"$KEY_ID","alias":"mock-primary","ciphertext":"mock-upstream-key","priority":1,"weight":100,"rpm_limit":500,"tpm_limit":200000,"status":"enabled"}
JSON
)
status=$(pub_call PUT "/admin/api/v1/key-pools/${PROVIDER_ID}/keys/${KEY_ID}" "$ENTRY_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT keypool entry [$status]" || fail "PUT keypool entry got $status"
wait_redis_hfield "gw:keypool:${PROVIDER_ID}" "$KEY_ID" 10 \
  && ok "Redis gw:keypool:${PROVIDER_ID} field=$KEY_ID present" \
  || fail "Redis gw:keypool:${PROVIDER_ID} field=$KEY_ID missing"
assert_redis_json_field "gw:keypool:${PROVIDER_ID}" "$KEY_ID" "alias" "mock-primary" "keypool.alias"
assert_redis_json_field "gw:keypool:${PROVIDER_ID}" "$KEY_ID" "status" "enabled" "keypool.status"
assert_redis_json_field "gw:keypool:${PROVIDER_ID}" "$KEY_ID" "ciphertext" "mock-upstream-key" "keypool.ciphertext"

# 3.5 Platform config
PLATFORM_BODY=$(cat <<JSON
{"platform_rpm":10000,"platform_cc":500,"default_provider_strategy":"priority","default_timeout_ms":60000,"stream_timeout_ms":300000,"first_token_timeout_ms":30000,"attempt_timeout_ms":20000,"max_body_size":10485760,"max_fallback_depth":2,"default_route_policy":{"allow_fallback":true},"responses_affinity_enabled":true}
JSON
)
status=$(pub_call PUT "/admin/api/v1/platform-config" "$PLATFORM_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT platform-config [$status]" || fail "PUT platform-config got $status"
wait_redis_key "gw:platform:config" 10 \
  && ok "Redis gw:platform:config present" \
  || fail "Redis gw:platform:config missing"
assert_redis_string_value "gw:platform:config" "platform_rpm" "10000" "platform.rpm"
assert_redis_string_value "gw:platform:config" "default_provider_strategy" "priority" "platform.default_strategy"
assert_redis_string_value "gw:platform:config" "responses_affinity_enabled" "true" "platform.responses_affinity"

# ─── Phase 4: user endpoints (key + revoked-keys) ──────────────────────────
step "user endpoints"

KEY_HASH="$(sha256_hex "$RAW_KEY")"
REVISION="$(now_micros)"
KEYMETA_BODY=$(cat <<JSON
{"schema_version":2,"revision":$REVISION,"key_id":"$USER_KEY_ID","key_hash":"$KEY_HASH","alias":"test-key","scope_attrs":{"tenant_id":"acme","workspace_id":"engineering"},"status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["$MODEL_ID"]}
JSON
)
status=$(pub_call PUT "/user/api/v1/keys" "$KEYMETA_BODY" "$USER_TOKEN" | head -1)
if [[ "$status" =~ ^2 ]]; then
  ok "PUT user key [$status]"
else
  fail "PUT user key got $status"
  echo "    body: $(cat /tmp/_pub_resp.json 2>/dev/null | head -c 400)"
fi
wait_redis_hfield "gw:keymeta" "$KEY_HASH" 10 \
  && ok "Redis gw:keymeta field=$KEY_HASH present" \
  || fail "Redis gw:keymeta field=$KEY_HASH missing"

# 4.2 Revoked-keys (add single, then remove)
BOGUS_HASH="0000000000000000000000000000000000000000000000000000000000000000"
status=$(pub_call POST "/user/api/v1/revoked-keys" "{\"key_hash\":\"$BOGUS_HASH\"}" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST revoked-keys [$status]" || fail "POST revoked-keys got $status"
sleep 1
if redis_cli SISMEMBER "gw:revoked_keys" "$BOGUS_HASH" | grep -q 1; then
  ok "Redis gw:revoked_keys member=$BOGUS_HASH present"
else
  fail "gw:revoked_keys member=$BOGUS_HASH missing"
fi
status=$(pub_call DELETE "/user/api/v1/revoked-keys/${BOGUS_HASH}" "" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE revoked-key [$status]" || fail "DELETE revoked-key got $status"
sleep 1
if redis_cli SISMEMBER "gw:revoked_keys" "$BOGUS_HASH" | grep -q 0; then
  ok "Redis gw:revoked_keys member=$BOGUS_HASH removed"
else
  fail "gw:revoked_keys member=$BOGUS_HASH still present after DELETE"
fi

# ─── Phase 5: SRE endpoints ─────────────────────────────────────────────────
step "SRE endpoints"

# 5.1 IP blocklist (add → check → remove)
TEST_IP="203.0.113.99"
status=$(pub_call POST "/sre/api/v1/blocked-ips" "{\"ip\":\"$TEST_IP\"}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST blocked-ips [$status]" || fail "POST blocked-ips got $status"
sleep 1
if redis_cli SISMEMBER "gw:ip_blocklist" "$TEST_IP" | grep -q 1; then
  ok "Redis gw:ip_blocklist member=$TEST_IP present"
else
  fail "gw:ip_blocklist member=$TEST_IP missing"
fi
status=$(pub_call DELETE "/sre/api/v1/blocked-ips/${TEST_IP}" "" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE blocked-ips [$status]" || fail "DELETE blocked-ips got $status"

# 5.2 SRE disable/enable key (writes to gw:revoked_keys + audit)
status=$(pub_call POST "/sre/api/v1/keys/${KEY_HASH}/disable" "{\"reason\":\"smoke-test\",\"operator\":\"e2e\"}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST sre/keys/disable [$status]" || fail "POST sre/keys/disable got $status"
sleep 1
status=$(pub_call POST "/sre/api/v1/keys/${KEY_HASH}/enable" "{\"reason\":\"smoke-test-end\",\"operator\":\"e2e\"}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST sre/keys/enable [$status]" || fail "POST sre/keys/enable got $status"

# ─── Phase 6: billing endpoint (writes gw:key_balance; gateway doesn't read yet) ──
step "billing endpoint"
BILL_REV="$(now_micros)"
status=$(pub_call PUT "/billing/api/v1/key-balance/${USER_KEY_ID}" "{\"has_balance\":true,\"revision\":$BILL_REV}" "$BILLING_TOKEN" | head -1)
if [[ "$status" =~ ^2 ]]; then
  ok "PUT key-balance [$status]"
else
  fail "PUT key-balance got $status"
  echo "    body: $(cat /tmp/_pub_resp.json 2>/dev/null | head -c 400)"
fi
sleep 1
balance=$(redis_cli HGET gw:key_balance "$USER_KEY_ID" 2>/dev/null | tr -d '[:space:]')
if [[ "$balance" == "1" ]]; then
  ok "Redis gw:key_balance field=$USER_KEY_ID = 1"
else
  warn "gw:key_balance field=$USER_KEY_ID is '$balance' (gateway doesn't read this yet — T54 territory)"
fi

# ─── Phase 7: end-to-end chat through gateway → mockllm ────────────────────
step "end-to-end chat: client → gateway → mockllm"
# Give gateway a beat to pick up the latest pub/sub event before sending.
sleep 2
# Use Authorization: Bearer with the raw key the SHA256 of which lives in gw:keymeta.
RESP=$(curl -sS -o /tmp/_gw_chat.json -w "%{http_code}" \
  -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
  -H "Authorization: Bearer $RAW_KEY" \
  -H "Content-Type: application/json" \
  -d "{\"model\":\"$MODEL_ID\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}" 2>/dev/null || echo "000")
if [[ "$RESP" == "200" ]]; then
  ok "gateway /v1/chat/completions returned 200"
  python3 -c "import json,sys;d=json.load(open(sys.argv[1]));print('  model:',d.get('model'),' choices:',len(d.get('choices',[])))" /tmp/_gw_chat.json 2>/dev/null
else
  fail "gateway /v1/chat/completions got $RESP"
  echo "  body: $(cat /tmp/_gw_chat.json 2>/dev/null | head -c 500)"
fi

# Also hit /v1/models — gateway should reflect publisher-seeded catalog.
RESP=$(curl -sS -o /tmp/_gw_models.json -w "%{http_code}" \
  -H "Authorization: Bearer $RAW_KEY" \
  "http://127.0.0.1:${GATEWAY_PORT}/v1/models" 2>/dev/null || echo "000")
if [[ "$RESP" == "200" ]]; then
  if grep -q "\"$MODEL_ID\"" /tmp/_gw_models.json; then
    ok "/v1/models lists $MODEL_ID"
    if grep -q "\"owned_by\":\"openai\"" /tmp/_gw_models.json; then
      ok "/v1/models reports owned_by=openai (publisher value, not provider_id)"
    else
      warn "/v1/models owned_by may have fallen back to ProviderID"
    fi
  else
    fail "/v1/models did not include $MODEL_ID"
  fi
else
  fail "/v1/models got $RESP"
fi

# ─── Phase 7.1: bridge round-trip through publisher-generated bindings ─────
step "bridge round-trip: publisher profile → gateway /v1/messages → mock OpenAI"

BRIDGE_KEY_HASH="$(sha256_hex "$BRIDGE_RAW_KEY")"
BRIDGE_PROVIDER_BODY=$(cat <<JSON
{"id":"$BRIDGE_PROVIDER_ID","code":"openai","name":"Mock OpenAI Claude Code Bridge","base_url":"http://127.0.0.1:${MOCKLLM_PORT}/openai","status":"active","key_strategy":"priority","provider_profile":"openai_compatible","client_compatibility":["claude_code"]}
JSON
)
status=$(pub_call PUT "/admin/api/v1/providers/${BRIDGE_PROVIDER_ID}" "$BRIDGE_PROVIDER_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "bridge: PUT provider profile openai_compatible×claude_code [$status]" || fail "bridge: PUT provider got $status"
wait_redis_hfield "gw:providers" "$BRIDGE_PROVIDER_ID" 10 \
  && ok "bridge: Redis gw:providers field=$BRIDGE_PROVIDER_ID present" \
  || fail "bridge: Redis gw:providers field=$BRIDGE_PROVIDER_ID missing"
BRIDGE_PROVIDER_JSON="$(redis_cli HGET "gw:providers" "$BRIDGE_PROVIDER_ID" 2>/dev/null)"
if echo "$BRIDGE_PROVIDER_JSON" | grep -q '"name":"anthropic-messages-to-openai"' &&
   echo "$BRIDGE_PROVIDER_JSON" | grep -q '"bridge":"anthropic_to_openai_chat"'; then
  ok "bridge: publisher compiled anthropic-messages-to-openai with anthropic_to_openai_chat"
else
  fail "bridge: compiled provider missing anthropic_to_openai_chat binding"
  echo "    provider: $(echo "$BRIDGE_PROVIDER_JSON" | head -c 500)"
fi

BRIDGE_CATALOG_BODY=$(cat <<JSON
{"model_id":"$BRIDGE_MODEL_ID","display_name":"Claude Code OpenAI bridge","capabilities":["chat"],"context_window":128000,"max_output":4096,"owned_by":"openai"}
JSON
)
status=$(pub_call PUT "/admin/api/v1/models/${BRIDGE_MODEL_ID}/catalog" "$BRIDGE_CATALOG_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "bridge: PUT catalog [$status]" || fail "bridge: PUT catalog got $status"
BRIDGE_ROUTE_BODY=$(cat <<JSON
{"model_id":"$BRIDGE_MODEL_ID","providers":[{"provider_id":"$BRIDGE_PROVIDER_ID","upstream_model":"gpt-4o","priority":1,"weight":100,"status":"active"}],"provider_strategy":"priority"}
JSON
)
status=$(pub_call PUT "/admin/api/v1/models/${BRIDGE_MODEL_ID}/route" "$BRIDGE_ROUTE_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "bridge: PUT route [$status]" || fail "bridge: PUT route got $status"
BRIDGE_ENTRY_BODY=$(cat <<JSON
{"key_id":"$BRIDGE_KEY_ID","alias":"bridge-primary","ciphertext":"mock-upstream-key-bridge","priority":1,"weight":100,"rpm_limit":500,"tpm_limit":200000,"status":"enabled"}
JSON
)
status=$(pub_call PUT "/admin/api/v1/key-pools/${BRIDGE_PROVIDER_ID}/keys/${BRIDGE_KEY_ID}" "$BRIDGE_ENTRY_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "bridge: PUT keypool entry [$status]" || fail "bridge: PUT keypool entry got $status"
BRIDGE_REV="$(now_micros)"
BRIDGE_KEYMETA_BODY=$(cat <<JSON
{"schema_version":2,"revision":$BRIDGE_REV,"key_id":"$BRIDGE_USER_KEY_ID","key_hash":"$BRIDGE_KEY_HASH","alias":"bridge-key","scope_attrs":{"tenant_id":"acme","workspace_id":"bridge"},"status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["$BRIDGE_MODEL_ID"]}
JSON
)
status=$(pub_call PUT "/user/api/v1/keys" "$BRIDGE_KEYMETA_BODY" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "bridge: PUT user key [$status]" || fail "bridge: PUT user key got $status"

sleep 2
curl -sS -X DELETE "http://127.0.0.1:${MOCKLLM_PORT}/admin/requests" >/dev/null || true
BRIDGE_ANTHROPIC_BODY=$(cat <<JSON
{"model":"$BRIDGE_MODEL_ID","max_tokens":32,"messages":[{"role":"user","content":[{"type":"text","text":"hello bridge"}]}]}
JSON
)
RESP=$(curl -sS -o /tmp/_gw_bridge_messages.json -w "%{http_code}" \
  -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/messages" \
  -H "Authorization: Bearer $BRIDGE_RAW_KEY" \
  -H "Content-Type: application/json" \
  -H "anthropic-version: 2023-06-01" \
  --data-binary "$BRIDGE_ANTHROPIC_BODY" 2>/dev/null || echo "000")
if [[ "$RESP" == "200" ]]; then
  ok "bridge: gateway /v1/messages returned 200"
else
  fail "bridge: gateway /v1/messages got $RESP"
  echo "    body: $(cat /tmp/_gw_bridge_messages.json 2>/dev/null | head -c 500)"
fi

curl -sS "http://127.0.0.1:${MOCKLLM_PORT}/admin/requests" -o /tmp/_mock_requests_bridge.json
if python3 - "$BRIDGE_MODEL_ID" "gpt-4o" <<'PY'
import json
import sys

logical_model = sys.argv[1]
upstream_model = sys.argv[2]
with open("/tmp/_mock_requests_bridge.json", "r", encoding="utf-8") as f:
    requests = json.load(f)

matches = []
for rec in requests:
    try:
        body = json.loads(rec.get("body", "{}"))
    except json.JSONDecodeError:
        continue
    if rec.get("path") == "/openai/v1/chat/completions" and body.get("model") == upstream_model:
        matches.append((rec, body))

if not matches:
    raise SystemExit(f"no mock OpenAI chat request for upstream model {upstream_model}; saw {len(requests)} requests")

rec, body = matches[-1]
messages = body.get("messages")
if not isinstance(messages, list) or len(messages) != 1:
    raise SystemExit(f"mock request messages malformed: {body}")
msg = messages[0]
if msg.get("role") != "user" or msg.get("content") != "hello bridge":
    raise SystemExit(f"mock request message not OpenAI chat text: {msg}")
if body.get("max_completion_tokens") != 32:
    raise SystemExit(f"max_tokens was not mapped to max_completion_tokens: {body}")
for forbidden in ("anthropic_version", "anthropic-beta"):
    if forbidden in body:
        raise SystemExit(f"Anthropic-only field leaked into OpenAI body: {forbidden}")
if logical_model == body.get("model"):
    raise SystemExit("upstream body kept logical Anthropic model instead of route upstream_model")

print(f"mock path={rec.get('path')} body={json.dumps(body, ensure_ascii=False, sort_keys=True)}")
PY
then
  ok "bridge: mock upstream received OpenAI Chat body"
else
  fail "bridge: mock upstream did not receive expected OpenAI Chat body"
  echo "    requests: $(cat /tmp/_mock_requests_bridge.json 2>/dev/null | head -c 700)"
fi

# ─── Phase 7.5: modify scenarios — gateway behaviour must change with the data ──
step "modify scenarios: every publisher write produces a gateway-side effect"

# A chat helper that returns just the HTTP status with the current raw key.
chat_status() {
  curl -sS -o /tmp/_chat.json -w "%{http_code}" -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
    -H "Authorization: Bearer $RAW_KEY" -H "Content-Type: application/json" \
    -d "{\"model\":\"${1:-$MODEL_ID}\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"
}

# 7.5.1 — Modify Provider status: active → disabled.
# Expected gateway effect: route falls back to no usable provider, chat fails
# with model-not-found / no-provider; restore returns 200.
PROVIDER_DISABLED=$(cat <<JSON
{"id":"$PROVIDER_ID","code":"openai","name":"Mock OpenAI","base_url":"http://127.0.0.1:${MOCKLLM_PORT}/openai","auth_type":"bearer","status":"disabled","key_strategy":"priority"}
JSON
)
GW_LINE=$(gw_log_line)
status=$(pub_call PUT "/admin/api/v1/providers/${PROVIDER_ID}" "$PROVIDER_DISABLED" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "modify: provider status active→disabled [$status]" || fail "modify provider got $status"
assert_redis_json_field "gw:providers" "$PROVIDER_ID" "status" "disabled" "provider.status post-modify"
assert_gateway_log "config update received.*type.*:.*provider_update" "gateway received provider_update event" "$GW_LINE"
assert_gateway_log "providers reloaded|provider aliases registered" "gateway reloaded providers" "$GW_LINE"
sleep 2
CHAT=$(chat_status)
if [[ "$CHAT" =~ ^(404|503|400)$ ]]; then
  ok "modify: gateway rejects chat after provider disabled [$CHAT]"
else
  fail "modify: gateway should reject after provider disabled, got $CHAT"
fi
# Restore for downstream phases.
pub_call PUT "/admin/api/v1/providers/${PROVIDER_ID}" "$PROVIDER_BODY" "$ADMIN_TOKEN" >/dev/null
sleep 2
CHAT=$(chat_status)
[[ "$CHAT" == "200" ]] && ok "modify: provider re-enabled, chat works again [$CHAT]" || fail "provider re-enable expected 200 got $CHAT"

# 7.5.2 — Modify user key allowed_models: [gpt-4o] → [some-other-model].
# Expected gateway effect: requests for gpt-4o get rejected by
# ModelPermissionChecker (403 model_not_allowed).
REV_MOD="$(now_micros)"
KEY_RESTRICT=$(cat <<JSON
{"schema_version":2,"revision":$REV_MOD,"key_id":"$USER_KEY_ID","key_hash":"$KEY_HASH","alias":"restricted","scope_attrs":{"tenant_id":"acme"},"status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["some-other-model"]}
JSON
)
GW_LINE=$(gw_log_line)
pub_call PUT "/user/api/v1/keys" "$KEY_RESTRICT" "$USER_TOKEN" >/dev/null
sleep 2
assert_redis_json_field "gw:keymeta" "$KEY_HASH" "alias" "restricted" "keymeta.alias post-modify"
assert_gateway_log "config update received.*type.*:.*key_update" "gateway received key_update event" "$GW_LINE"
# Note: key_update handler quietly Invalidate()s the LRU without an info log
# (unlike key_revoke). The event type alone is the receive+process signal.
CHAT=$(chat_status "$MODEL_ID")
if [[ "$CHAT" =~ ^(401|403)$ ]]; then
  ok "modify: allowed_models tightened → gateway rejects gpt-4o [$CHAT]"
else
  fail "modify: allowed_models restrict expected 401/403, got $CHAT (body: $(head -c 200 /tmp/_chat.json))"
fi
# Restore to wide-open allowed_models.
REV_RESTORE="$(now_micros)"
KEY_OPEN=$(cat <<JSON
{"schema_version":2,"revision":$REV_RESTORE,"key_id":"$USER_KEY_ID","key_hash":"$KEY_HASH","alias":"open","scope_attrs":{"tenant_id":"acme"},"status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["$MODEL_ID"]}
JSON
)
pub_call PUT "/user/api/v1/keys" "$KEY_OPEN" "$USER_TOKEN" >/dev/null
sleep 2
CHAT=$(chat_status)
[[ "$CHAT" == "200" ]] && ok "modify: allowed_models restored, chat works [$CHAT]" || fail "modify restore expected 200 got $CHAT"

# 7.5.3 — Modify user key status: active → suspended.
# Expected gateway effect: StatusChecker rejects (401/403).
REV_SUSP="$(now_micros)"
KEY_SUSP=$(cat <<JSON
{"schema_version":2,"revision":$REV_SUSP,"key_id":"$USER_KEY_ID","key_hash":"$KEY_HASH","alias":"susp","scope_attrs":{"tenant_id":"acme"},"status":"suspended","expires_at":0,"ip_whitelist":[],"allowed_models":["$MODEL_ID"]}
JSON
)
pub_call PUT "/user/api/v1/keys" "$KEY_SUSP" "$USER_TOKEN" >/dev/null
sleep 2
assert_redis_json_field "gw:keymeta" "$KEY_HASH" "status" "suspended" "keymeta.status post-modify"
CHAT=$(chat_status)
if [[ "$CHAT" =~ ^(401|403)$ ]]; then
  ok "modify: key status → suspended → gateway rejects [$CHAT]"
else
  fail "modify: key suspended expected 401/403, got $CHAT (body: $(head -c 200 /tmp/_chat.json))"
fi
# Restore to active.
REV_ACT="$(now_micros)"
KEY_ACT=$(cat <<JSON
{"schema_version":2,"revision":$REV_ACT,"key_id":"$USER_KEY_ID","key_hash":"$KEY_HASH","alias":"active","scope_attrs":{"tenant_id":"acme"},"status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["$MODEL_ID"]}
JSON
)
pub_call PUT "/user/api/v1/keys" "$KEY_ACT" "$USER_TOKEN" >/dev/null
sleep 2
CHAT=$(chat_status)
[[ "$CHAT" == "200" ]] && ok "modify: key status restored to active, chat works [$CHAT]" || fail "modify status restore expected 200 got $CHAT"

# 7.5.4 — Modify Route: provider entry status active → disabled.
# Expected gateway effect: no eligible route, chat fails.
ROUTE_DISABLED=$(cat <<JSON
{"model_id":"$MODEL_ID","providers":[{"provider_id":"$PROVIDER_ID","upstream_model":"gpt-4o","priority":1,"weight":100,"status":"disabled"}],"provider_strategy":"priority"}
JSON
)
GW_LINE=$(gw_log_line)
pub_call PUT "/admin/api/v1/models/${MODEL_ID}/route" "$ROUTE_DISABLED" "$ADMIN_TOKEN" >/dev/null
sleep 2
assert_gateway_log "config update received.*type.*:.*model_route_update" "gateway received model_route_update" "$GW_LINE"
assert_gateway_log "model reloaded" "gateway reloaded route catalog" "$GW_LINE"
CHAT=$(chat_status)
if [[ "$CHAT" =~ ^(404|503|400)$ ]]; then
  ok "modify: route entry disabled → gateway can't route [$CHAT]"
else
  fail "modify: route disabled expected 4xx/5xx, got $CHAT"
fi
# Restore.
pub_call PUT "/admin/api/v1/models/${MODEL_ID}/route" "$ROUTE_BODY" "$ADMIN_TOKEN" >/dev/null
sleep 2
CHAT=$(chat_status)
[[ "$CHAT" == "200" ]] && ok "modify: route restored, chat works [$CHAT]" || fail "modify route restore expected 200 got $CHAT"

# ─── Phase 8: bulk + remaining endpoints (full publisher API coverage) ─────
step "publisher endpoint coverage — bulk + overrides + replay + health"

# health probes (publisher-only — no auth)
for path in /healthz /livez /readyz /metrics; do
  code=$(curl -sS -o /dev/null -w "%{http_code}" "http://127.0.0.1:${PUBLISHER_PORT}${path}")
  [[ "$code" == "200" ]] && ok "GET $path [$code]" || fail "GET $path got $code"
done

# Admin: bulk model catalog
KEY_HASH_2="$(sha256_hex "$USER_KEY_PLAINTEXT_2")"
REV_BULK="$(now_micros)"
BULK_CATALOG=$(cat <<JSON
{"items":[
  {"model_id":"$MODEL_ID","entry":{"model_id":"$MODEL_ID","display_name":"GPT-4o","capabilities":["chat"],"context_window":128000,"max_output":16384,"owned_by":"openai","revision":$REV_BULK}},
  {"model_id":"$MODEL_ID_2","entry":{"model_id":"$MODEL_ID_2","display_name":"Claude 3.5 Sonnet","capabilities":["chat","vision"],"context_window":200000,"max_output":8192,"owned_by":"anthropic","revision":$REV_BULK}}
]}
JSON
)
status=$(pub_call POST "/admin/api/v1/models/catalog/bulk" "$BULK_CATALOG" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST catalog/bulk [$status]" || { fail "POST catalog/bulk got $status"; echo "    body: $(cat /tmp/_pub_resp.json | head -c 300)"; }

# Admin: bulk route
BULK_ROUTES=$(cat <<JSON
{"items":[
  {"model_id":"$MODEL_ID","route":{"model_id":"$MODEL_ID","providers":[{"provider_id":"$PROVIDER_ID","upstream_model":"gpt-4o","priority":1,"weight":100,"status":"active"}],"provider_strategy":"priority","revision":$REV_BULK}},
  {"model_id":"$MODEL_ID_2","route":{"model_id":"$MODEL_ID_2","providers":[{"provider_id":"$PROVIDER_ID","upstream_model":"claude-3-5-sonnet","priority":1,"weight":100,"status":"active"}],"provider_strategy":"priority","revision":$REV_BULK}}
]}
JSON
)
status=$(pub_call POST "/admin/api/v1/models/routes/bulk" "$BULK_ROUTES" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST routes/bulk [$status]" || fail "POST routes/bulk got $status"

# Admin: whole-pool replace
WHOLE_POOL=$(cat <<JSON
{"meta":{"provider_id":"$PROVIDER_ID","strategy":"priority","revision":$REV_BULK},"entries":[{"key_id":"$KEY_ID","alias":"primary","ciphertext":"mock-upstream-key","priority":1,"weight":100,"rpm_limit":500,"tpm_limit":200000,"status":"enabled"},{"key_id":"$KEY_ID_2","alias":"secondary","ciphertext":"mock-upstream-key-2","priority":2,"weight":50,"rpm_limit":500,"tpm_limit":200000,"status":"enabled"}]}
JSON
)
status=$(pub_call PUT "/admin/api/v1/key-pools/${PROVIDER_ID}" "$WHOLE_POOL" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT key-pools/{provider_id} whole-pool [$status]" || fail "whole-pool got $status"

# Admin: bulk keypool entries
BULK_ENTRIES=$(cat <<JSON
{"items":[
  {"provider_id":"$PROVIDER_ID","entry":{"key_id":"$KEY_ID","alias":"primary-v2","ciphertext":"mock-upstream-key","priority":1,"weight":120,"rpm_limit":1000,"tpm_limit":400000,"status":"enabled"}}
]}
JSON
)
status=$(pub_call POST "/admin/api/v1/key-pools/keys/bulk" "$BULK_ENTRIES" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST key-pools/keys/bulk [$status]" || fail "keypool entries bulk got $status"

# User: bulk keys
REV1="$(now_micros)"; REV2="$(now_micros)"
BULK_KEYS=$(cat <<JSON
{"items":[
  {"schema_version":2,"revision":$REV1,"key_id":"$USER_KEY_ID","key_hash":"$KEY_HASH","alias":"k1","status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["$MODEL_ID"]},
  {"schema_version":2,"revision":$REV2,"key_id":"$USER_KEY_ID_2","key_hash":"$KEY_HASH_2","alias":"k2","status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["$MODEL_ID"]}
]}
JSON
)
status=$(pub_call POST "/user/api/v1/keys/bulk" "$BULK_KEYS" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST user/keys/bulk [$status]" || { fail "user/keys/bulk got $status"; echo "    body: $(cat /tmp/_pub_resp.json | head -c 300)"; }

# User: bulk revoked-keys add/remove
BOGUS_HASH_2="1111111111111111111111111111111111111111111111111111111111111111"
status=$(pub_call POST "/user/api/v1/revoked-keys/bulk" "{\"key_hashes\":[\"$BOGUS_HASH_2\"]}" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST revoked-keys/bulk [$status]" || fail "bulk revoked-keys add got $status"
status=$(pub_call DELETE "/user/api/v1/revoked-keys/bulk" "{\"key_hashes\":[\"$BOGUS_HASH_2\"]}" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE revoked-keys/bulk [$status]" || fail "bulk revoked-keys remove got $status"

# User: whole revoked-keys set replace
status=$(pub_call PUT "/user/api/v1/revoked-keys" "{\"key_hashes\":[\"$BOGUS_HASH_2\"]}" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT revoked-keys (replace) [$status]" || fail "revoked-keys replace got $status"
status=$(pub_call PUT "/user/api/v1/revoked-keys" "{\"key_hashes\":[]}" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT revoked-keys (empty replace) [$status]" || fail "revoked-keys empty replace got $status"

# User: bulk delete keys
status=$(pub_call DELETE "/user/api/v1/keys/bulk" "{\"key_hashes\":[\"$KEY_HASH_2\"]}" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE user/keys/bulk [$status]" || fail "user/keys/bulk delete got $status"

# Billing: bulk + delete
BILL_REV2="$(now_micros)"
BULK_BAL=$(cat <<JSON
{"items":[{"key_id":"$USER_KEY_ID","has_balance":true,"revision":$BILL_REV2}]}
JSON
)
status=$(pub_call PUT "/billing/api/v1/key-balance/bulk" "$BULK_BAL" "$BILLING_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT key-balance/bulk [$status]" || fail "key-balance/bulk got $status"
status=$(pub_call DELETE "/billing/api/v1/key-balance/${USER_KEY_ID_2}" "" "$BILLING_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE key-balance [$status]" || fail "key-balance delete got $status"

# SRE: bulk disable / enable
status=$(pub_call POST "/sre/api/v1/keys/bulk/disable" "{\"key_hashes\":[\"$KEY_HASH\"],\"reason\":\"smoke-bulk\",\"operator\":\"e2e\"}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST sre/keys/bulk/disable [$status]" || fail "sre bulk disable got $status"
status=$(pub_call POST "/sre/api/v1/keys/bulk/enable" "{\"key_hashes\":[\"$KEY_HASH\"],\"reason\":\"smoke-bulk\",\"operator\":\"e2e\"}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST sre/keys/bulk/enable [$status]" || fail "sre bulk enable got $status"

# SRE: bulk IP add / remove + replace
status=$(pub_call POST "/sre/api/v1/blocked-ips/bulk" "{\"ips\":[\"198.51.100.1\",\"198.51.100.2\"]}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST blocked-ips/bulk [$status]" || fail "sre blocked-ips bulk add got $status"
status=$(pub_call DELETE "/sre/api/v1/blocked-ips/bulk" "{\"ips\":[\"198.51.100.1\",\"198.51.100.2\"]}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE blocked-ips/bulk [$status]" || fail "sre blocked-ips bulk remove got $status"
status=$(pub_call PUT "/sre/api/v1/blocked-ips" "{\"ips\":[\"198.51.100.42\"]}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT blocked-ips (replace) [$status]" || fail "sre blocked-ips replace got $status"

# SRE: routing overrides (reserved per spec — endpoints exist, may return validation errors)
OVR_BODY=$(cat <<JSON
{"scope":"openai|https://api.openai.com|gpt-4o","action":"disable","reason":"e2e-test","effective_from":$(date +%s),"created_by":"e2e"}
JSON
)
status=$(pub_call PUT "/sre/api/v1/overrides" "$OVR_BODY" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "PUT sre/overrides [$status]" || warn "PUT sre/overrides got $status (reserved per spec)"
status=$(pub_call DELETE "/sre/api/v1/overrides" "{\"scope\":\"openai|https://api.openai.com|gpt-4o\"}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE sre/overrides [$status]" || warn "DELETE sre/overrides got $status (reserved per spec)"
BULK_OVR=$(cat <<JSON
{"items":[
  {"scope":"openai|https://api.openai.com|gpt-4o","override":{"scope":"openai|https://api.openai.com|gpt-4o","action":"disable","reason":"bulk-test-1","effective_from":$(date +%s),"created_by":"e2e"}},
  {"scope":"openai|https://api.openai.com|gpt-4o-mini","override":{"scope":"openai|https://api.openai.com|gpt-4o-mini","action":"disable","reason":"bulk-test-2","effective_from":$(date +%s),"created_by":"e2e"}}
]}
JSON
)
status=$(pub_call POST "/sre/api/v1/overrides/bulk" "$BULK_OVR" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST sre/overrides/bulk [$status]" || { fail "sre overrides bulk got $status"; echo "    body: $(cat /tmp/_pub_resp.json | head -c 300)"; }
status=$(pub_call DELETE "/sre/api/v1/overrides/bulk" "{\"scopes\":[\"openai|https://api.openai.com|gpt-4o\",\"openai|https://api.openai.com|gpt-4o-mini\"]}" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE sre/overrides/bulk [$status]" || { fail "sre overrides bulk delete got $status"; echo "    body: $(cat /tmp/_pub_resp.json | head -c 300)"; }
# Negative case: empty bulk should be 400.
status=$(pub_call POST "/sre/api/v1/overrides/bulk" "{\"items\":[]}" "$SRE_TOKEN" | head -1)
[[ "$status" == "400" ]] && ok "POST sre/overrides/bulk (empty) returns 400" || fail "sre overrides bulk empty expected 400 got $status"

# SRE: replay (dry_run, window scan over the last hour). Replay requires
# either batch_id or a time window — neither => 400 by publisher (validation),
# not 500. We use a wide RFC3339 window so the dry-run actually scans rows.
NOW_RFC=$(date -u +%Y-%m-%dT%H:%M:%SZ)
HOUR_AGO=$(date -u -d "-1 hour" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u +%Y-%m-%dT%H:%M:%SZ)
REPLAY_BODY="{\"since\":\"$HOUR_AGO\",\"until\":\"$NOW_RFC\",\"status\":\"failed\",\"limit\":10,\"dry_run\":true}"
status=$(pub_call POST "/sre/api/v1/replay" "$REPLAY_BODY" "$SRE_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "POST sre/replay (window dry_run) [$status]" || { fail "sre replay got $status"; echo "    body: $(cat /tmp/_pub_resp.json | head -c 300)"; }
# Also assert 400 when neither batch_id nor time window is given.
status=$(pub_call POST "/sre/api/v1/replay" "{\"status\":\"failed\",\"limit\":1,\"dry_run\":true}" "$SRE_TOKEN" | head -1)
[[ "$status" == "400" ]] && ok "POST sre/replay missing filter returns 400" || fail "sre replay no-filter expected 400 got $status"

# Admin: whole keypool delete (cleanup before we delete catalog/route)
status=$(pub_call DELETE "/admin/api/v1/key-pools/${PROVIDER_ID}" "" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE key-pools/{provider_id} (whole) [$status]" || fail "whole pool delete got $status"

# Admin: bulk keypool entry delete (now empty — should still 2xx)
status=$(pub_call DELETE "/admin/api/v1/key-pools/keys/bulk" "{\"items\":[{\"provider_id\":\"$PROVIDER_ID\",\"key_id\":\"$KEY_ID_2\"}]}" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE key-pools/keys/bulk [$status]" || fail "keypool bulk entry delete got $status"

# Gateway health endpoints
for path in /health /ready /live; do
  code=$(curl -sS -o /dev/null -w "%{http_code}" "http://127.0.0.1:${GATEWAY_PORT}${path}")
  [[ "$code" =~ ^(200|503)$ ]] && ok "gateway GET $path [$code]" || fail "gateway $path got $code"
done

# ─── Phase 9: namespace auth — abnormal scenarios ──────────────────────────
step "publisher auth abnormal scenarios"

# 9.1 No bearer → 401
status=$(curl -sS -o /tmp/_pub_resp.json -w "%{http_code}" -X PUT "http://127.0.0.1:${PUBLISHER_PORT}/admin/api/v1/platform-config" -H "Content-Type: application/json" --data "{}" || echo "000")
[[ "$status" == "401" ]] && ok "PUT admin without bearer → 401" || fail "no-bearer expected 401 got $status"

# 9.2 Wrong-namespace token → 403 (user token reaching /admin)
status=$(pub_call PUT "/admin/api/v1/platform-config" "{}" "$USER_TOKEN" | head -1)
[[ "$status" == "403" ]] && ok "user token → /admin → 403" || fail "cross-namespace expected 403 got $status"

# 9.3 Unknown bearer → 401
status=$(pub_call PUT "/admin/api/v1/platform-config" "{}" "bogus_token_xxx" | head -1)
[[ "$status" == "401" ]] && ok "unknown bearer → 401" || fail "unknown bearer expected 401 got $status"

# 9.4 Wrong Content-Type → 400 (DisallowUnknownFields path catches non-JSON)
status=$(curl -sS -o /tmp/_pub_resp.json -w "%{http_code}" -X PUT "http://127.0.0.1:${PUBLISHER_PORT}/admin/api/v1/platform-config" \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: text/plain" --data "not json" || echo "000")
[[ "$status" == "400" ]] && ok "wrong content-type → 400" || fail "wrong CT expected 400 got $status"

# 9.5 Body shape errors that the spec marks as 400
# KeyMeta missing required fields
status=$(pub_call PUT "/user/api/v1/keys" '{"schema_version":2,"revision":'$(now_micros)',"key_id":"not-a-uuid","key_hash":"abc","status":""}' "$USER_TOKEN" | head -1)
[[ "$status" == "400" ]] && ok "user PUT key bad-uuid → 400" || fail "bad uuid expected 400 got $status"

# Invalid IP
status=$(pub_call POST "/sre/api/v1/blocked-ips" '{"ip":"not-an-ip"}' "$SRE_TOKEN" | head -1)
[[ "$status" == "400" ]] && ok "SRE blocked-ips bad IP → 400" || fail "bad ip expected 400 got $status"

# SRE disable without reason/operator
status=$(pub_call POST "/sre/api/v1/keys/${KEY_HASH}/disable" "{}" "$SRE_TOKEN" | head -1)
[[ "$status" == "400" ]] && ok "SRE disable missing reason+operator → 400" || fail "missing reason expected 400 got $status"

# Billing balance with empty reason on has_balance=false
status=$(pub_call PUT "/billing/api/v1/key-balance/${USER_KEY_ID}" "{\"has_balance\":false,\"revision\":$(now_micros)}" "$BILLING_TOKEN" | head -1)
[[ "$status" == "400" ]] && ok "billing has_balance=false without reason → 400" || fail "missing reason expected 400 got $status"

# ─── Phase 10: SRE effects on gateway behaviour ────────────────────────────
step "SRE actually takes effect on gateway"

# Re-seed a working user key (Phase 4 already deleted it; bulk in Phase 8
# left only USER_KEY_ID with a fresh policy).
SRE_REV="$(now_micros)"
RESEED=$(cat <<JSON
{"schema_version":2,"revision":$SRE_REV,"key_id":"$USER_KEY_ID","key_hash":"$KEY_HASH","alias":"sre-test","scope_attrs":{"tenant_id":"acme"},"status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["$MODEL_ID"]}
JSON
)
# Re-seed the route + keypool since Phase 8 cleanup removed them.
status=$(pub_call PUT "/admin/api/v1/providers/${PROVIDER_ID}" "$PROVIDER_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "re-seed provider [$status]" || fail "re-seed provider got $status"
status=$(pub_call PUT "/admin/api/v1/models/${MODEL_ID}/catalog" "$CATALOG_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "re-seed catalog [$status]" || fail "re-seed catalog got $status"
status=$(pub_call PUT "/admin/api/v1/models/${MODEL_ID}/route" "$ROUTE_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "re-seed route [$status]" || fail "re-seed route got $status"
status=$(pub_call PUT "/admin/api/v1/key-pools/${PROVIDER_ID}/keys/${KEY_ID}" "$ENTRY_BODY" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "re-seed keypool entry [$status]" || fail "re-seed keypool got $status"
status=$(pub_call PUT "/user/api/v1/keys" "$RESEED" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "re-seed user key [$status]" || fail "re-seed key got $status"
sleep 2  # let pub/sub propagate

# Sanity: key works.
CHAT_STATUS=$(curl -sS -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
  -H "Authorization: Bearer $RAW_KEY" -H "Content-Type: application/json" \
  -d "{\"model\":\"$MODEL_ID\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}")
[[ "$CHAT_STATUS" == "200" ]] && ok "sanity chat works before SRE actions [$CHAT_STATUS]" || fail "sanity chat got $CHAT_STATUS"

# 10.1 SRE disable key → gateway should reject auth (revoked set hit)
GW_LINE=$(gw_log_line)
pub_call POST "/sre/api/v1/keys/${KEY_HASH}/disable" "{\"reason\":\"e2e-effect-test\",\"operator\":\"e2e\"}" "$SRE_TOKEN" >/dev/null
sleep 2  # let security pub/sub propagate
assert_gateway_log "security update received.*type.*:.*revoked_key_added" "gateway received revoked_key_added" "$GW_LINE"
assert_gateway_log "revoked keys refreshed" "gateway updated RevokedKeysChecker" "$GW_LINE"
CHAT_STATUS=$(curl -sS -o /tmp/_chat.json -w "%{http_code}" -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
  -H "Authorization: Bearer $RAW_KEY" -H "Content-Type: application/json" \
  -d "{\"model\":\"$MODEL_ID\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}")
if [[ "$CHAT_STATUS" == "401" || "$CHAT_STATUS" == "403" ]]; then
  ok "SRE disable: gateway rejects request with [$CHAT_STATUS]"
else
  fail "SRE disable: expected 401/403, got $CHAT_STATUS (body: $(head -c 200 /tmp/_chat.json))"
fi

# 10.2 SRE enable → gateway should let through again
pub_call POST "/sre/api/v1/keys/${KEY_HASH}/enable" "{\"reason\":\"e2e-effect-test-end\",\"operator\":\"e2e\"}" "$SRE_TOKEN" >/dev/null
sleep 2
CHAT_STATUS=$(curl -sS -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
  -H "Authorization: Bearer $RAW_KEY" -H "Content-Type: application/json" \
  -d "{\"model\":\"$MODEL_ID\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}")
[[ "$CHAT_STATUS" == "200" ]] && ok "SRE enable restores request [200]" || fail "SRE enable expected 200, got $CHAT_STATUS"

# 10.3 SRE block IP → gateway should reject with that IP spoofed via XFF.
# Use a unique IP not touched by Phase 5/8 so the SecurityPolicy.BlockedIPs
# slice differs and the "IP blocklist refreshed" log path actually fires.
SPOOF_IP="203.0.113.77"
# Make sure it's not lingering from a prior failed run.
pub_call DELETE "/sre/api/v1/blocked-ips/${SPOOF_IP}" "" "$SRE_TOKEN" >/dev/null
sleep 2
GW_LINE=$(gw_log_line)
pub_call POST "/sre/api/v1/blocked-ips" "{\"ip\":\"$SPOOF_IP\"}" "$SRE_TOKEN" >/dev/null
sleep 2
assert_gateway_log "security update received.*type.*:.*blocked_ip_added" "gateway received blocked_ip_added" "$GW_LINE"
assert_gateway_log "IP blocklist refreshed" "gateway updated IPBlocklistChecker" "$GW_LINE"
CHAT_STATUS=$(curl -sS -o /tmp/_chat.json -w "%{http_code}" -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
  -H "Authorization: Bearer $RAW_KEY" -H "Content-Type: application/json" \
  -H "X-Forwarded-For: $SPOOF_IP" \
  -d "{\"model\":\"$MODEL_ID\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}")
if [[ "$CHAT_STATUS" =~ ^4 ]]; then
  ok "SRE blocked IP: gateway rejects spoofed XFF [$CHAT_STATUS]"
else
  fail "SRE blocked IP expected 4xx, got $CHAT_STATUS (body: $(head -c 200 /tmp/_chat.json))"
fi

# 10.4 Unblock + verify allow-list works
pub_call DELETE "/sre/api/v1/blocked-ips/${SPOOF_IP}" "" "$SRE_TOKEN" >/dev/null
sleep 2
CHAT_STATUS=$(curl -sS -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
  -H "Authorization: Bearer $RAW_KEY" -H "Content-Type: application/json" \
  -H "X-Forwarded-For: $SPOOF_IP" \
  -d "{\"model\":\"$MODEL_ID\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}")
[[ "$CHAT_STATUS" == "200" ]] && ok "SRE unblock restores XFF request [200]" || fail "SRE unblock expected 200, got $CHAT_STATUS"

# 10.5 User-channel revoked-keys SADD → gateway rejects
pub_call POST "/user/api/v1/revoked-keys" "{\"key_hash\":\"$KEY_HASH\"}" "$USER_TOKEN" >/dev/null
sleep 2
CHAT_STATUS=$(curl -sS -o /tmp/_chat.json -w "%{http_code}" -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
  -H "Authorization: Bearer $RAW_KEY" -H "Content-Type: application/json" \
  -d "{\"model\":\"$MODEL_ID\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}")
if [[ "$CHAT_STATUS" == "401" || "$CHAT_STATUS" == "403" ]]; then
  ok "User revoked-keys: gateway rejects [$CHAT_STATUS]"
else
  fail "User revoked expected 401/403, got $CHAT_STATUS (body: $(head -c 200 /tmp/_chat.json))"
fi
# Clean up — un-revoke so subsequent phases can use the key.
pub_call DELETE "/user/api/v1/revoked-keys/${KEY_HASH}" "" "$USER_TOKEN" >/dev/null
sleep 2

# ─── Phase 11: Billing closed loop — gateway → Redis stream → mockbilling → publisher → Redis flag ──
step "billing closed loop: chat → usage event → mockbilling → publisher → gw:key_balance flip"

# Start mockbilling with a low default budget so a single chat drains it.
# Use the same publisher / redis the rest of the e2e uses.
MOCKBILLING_PORT="${MOCKBILLING_PORT:-18090}"
kill_listener_on "$MOCKBILLING_PORT"
(cd "$GATEWAY_REPO" && go build -o "$LOG_DIR/mockbilling.exe" ./cmd/mockbilling) \
  && ok "mockbilling build" || { fail "mockbilling build"; }
MOCKBILLING_ADDR=":$MOCKBILLING_PORT" "$LOG_DIR/mockbilling.exe" \
  --addr ":$MOCKBILLING_PORT" \
  --redis "${REDIS_HOST}:${REDIS_PORT}" \
  --stream "gateway.usage_events" \
  --publisher "http://127.0.0.1:${PUBLISHER_PORT}" \
  --default-budget 30 \
  >"$LOG_DIR/mockbilling.log" 2>&1 &
MOCKBILLING_PID=$!
info "mockbilling started (pid=$MOCKBILLING_PID)"
wait_http_200 "http://127.0.0.1:${MOCKBILLING_PORT}/admin/state" 10 \
  && ok "mockbilling ready" || { fail "mockbilling not ready — see $LOG_DIR/mockbilling.log"; }

# Fire a chat — produces a usage_event on the stream.
for _ in 1 2 3; do
  curl -sS -o /dev/null -X POST "http://127.0.0.1:${GATEWAY_PORT}/v1/chat/completions" \
    -H "Authorization: Bearer $RAW_KEY" -H "Content-Type: application/json" \
    -d "{\"model\":\"$MODEL_ID\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}" >/dev/null
done
sleep 3  # let stream propagate

# mockbilling state should now show our key with a remaining balance below default.
STATE=$(curl -sS "http://127.0.0.1:${MOCKBILLING_PORT}/admin/state")
echo "    mockbilling /admin/state: $(echo "$STATE" | head -c 300)"
if echo "$STATE" | grep -q "$USER_KEY_ID"; then
  ok "mockbilling consumed gateway.usage_events for key $USER_KEY_ID"
else
  fail "mockbilling never saw events for key $USER_KEY_ID"
fi

# Force-set balance to 0 via admin; mockbilling should call publisher to flip flag.
curl -sS -X POST "http://127.0.0.1:${MOCKBILLING_PORT}/admin/set" \
  -H "Content-Type: application/json" \
  -d "{\"key_id\":\"$USER_KEY_ID\",\"tokens\":0}" >/dev/null
sleep 2
balance=$(redis_cli HGET gw:key_balance "$USER_KEY_ID" 2>/dev/null | tr -d '[:space:]')
[[ "$balance" == "0" ]] && ok "Redis gw:key_balance $USER_KEY_ID flipped to '0' via mockbilling→publisher" \
  || fail "gw:key_balance expected '0', got '$balance'"
# Also verify the reason was published.
reason=$(redis_cli HGET gw:key_balance_reason "$USER_KEY_ID" 2>/dev/null | tr -d '[:space:]')
if [[ -n "$reason" ]]; then
  ok "Redis gw:key_balance_reason set ('$reason')"
else
  warn "gw:key_balance_reason empty (publisher may use different key shape)"
fi

# Top up via mockbilling /admin/credit → publisher → Redis flips back to "1"
curl -sS -X POST "http://127.0.0.1:${MOCKBILLING_PORT}/admin/credit" \
  -H "Content-Type: application/json" \
  -d "{\"key_id\":\"$USER_KEY_ID\",\"tokens\":500}" >/dev/null
sleep 2
balance=$(redis_cli HGET gw:key_balance "$USER_KEY_ID" 2>/dev/null | tr -d '[:space:]')
[[ "$balance" == "1" ]] && ok "Redis gw:key_balance flipped back to '1' after credit" \
  || fail "gw:key_balance expected '1' after credit, got '$balance'"

# Shut mockbilling down so the cleanup-trap doesn't have to track it.
kill "$MOCKBILLING_PID" 2>/dev/null && info "mockbilling killed"

# ─── Phase 12: DELETE paths (cleanup + correctness) ──────────────────────────
step "delete endpoints"

status=$(pub_call DELETE "/admin/api/v1/key-pools/${PROVIDER_ID}/keys/${KEY_ID}" "" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE keypool entry [$status]" || fail "DELETE keypool entry got $status"
sleep 1
exists=$(redis_cli HEXISTS "gw:keypool:${PROVIDER_ID}" "$KEY_ID")
[[ "$exists" == "0" ]] && ok "Redis keypool entry removed" || fail "keypool entry still present"

status=$(pub_call DELETE "/user/api/v1/keys/${KEY_HASH}" "" "$USER_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE user key [$status]" || fail "DELETE user key got $status"
sleep 1
exists=$(redis_cli HEXISTS "gw:keymeta" "$KEY_HASH")
[[ "$exists" == "0" ]] && ok "Redis user keymeta removed" || fail "user keymeta still present"

status=$(pub_call DELETE "/admin/api/v1/models/${MODEL_ID}/route" "" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE route [$status]" || fail "DELETE route got $status"
status=$(pub_call DELETE "/admin/api/v1/models/${MODEL_ID}/catalog" "" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE catalog [$status]" || fail "DELETE catalog got $status"
status=$(pub_call DELETE "/admin/api/v1/providers/${PROVIDER_ID}" "" "$ADMIN_TOKEN" | head -1)
[[ "$status" =~ ^2 ]] && ok "DELETE provider [$status]" || fail "DELETE provider got $status"
