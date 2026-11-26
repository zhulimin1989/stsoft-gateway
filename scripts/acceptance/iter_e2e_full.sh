#!/usr/bin/env bash
# =============================================================================
# E2E Acceptance Test — Full User Journey
# Covers: auth, multi-protocol, routing, streaming, embeddings, models list
#
# Prerequisites:
#   1. Gateway running (default: localhost:8080)
#   2. Redis seeded with model catalog, key pool, and key meta
#   3. At least one upstream provider reachable (or mock)
#
# Usage: GATEWAY_URL=http://localhost:8080 API_KEY=sk-test-valid ./iter_e2e_full.sh
# =============================================================================

set -euo pipefail

GW="${GATEWAY_URL:-http://localhost:8080}"
KEY="${API_KEY:-sk-test-valid}"
PASS=0
FAIL=0

check() {
  local name="$1" expected="$2" actual="$3"
  if [ "$actual" = "$expected" ]; then
    echo "  PASS: $name (status=$actual)"
    ((PASS++))
  else
    echo "  FAIL: $name (expected=$expected, got=$actual)"
    ((FAIL++))
  fi
}

echo "=== E2E Acceptance: Gateway at $GW ==="
echo ""

# ------ 1. Health Check ------
echo "[1] Health Check"
status=$(curl -s -o /dev/null -w "%{http_code}" "$GW/health")
check "GET /health" "200" "$status"

# ------ 2. No Auth ------
echo "[2] No Auth → 401"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}')
check "POST without auth" "401" "$status"

# ------ 3. Invalid Key → 401 ------
echo "[3] Invalid Key → 401"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/chat/completions" \
  -H "Authorization: Bearer sk-invalid-key-12345" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}')
check "POST with invalid key" "401" "$status"

# ------ 4. OpenAI Protocol — Valid Request ------
echo "[4] OpenAI Protocol — Valid Chat Completion"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"Say hello"}]}')
check "POST /v1/chat/completions" "200" "$status"

# ------ 5. Anthropic Protocol — x-api-key ------
echo "[5] Anthropic Protocol — /v1/messages"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/messages" \
  -H "x-api-key: $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"claude-3-5-sonnet","max_tokens":100,"messages":[{"role":"user","content":"Say hello"}]}')
check "POST /v1/messages" "200" "$status"

# ------ 6. Gemini Protocol — x-goog-api-key ------
echo "[6] Gemini Protocol — /v1beta/models"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1beta/models/gemini-1.5-pro:generateContent" \
  -H "x-goog-api-key: $KEY" \
  -H "Content-Type: application/json" \
  -d '{"contents":[{"role":"user","parts":[{"text":"Say hello"}]}]}')
check "POST /v1beta/models/{model}:generateContent" "200" "$status"

# ------ 7. Streaming (OpenAI) ------
echo "[7] Streaming — OpenAI SSE"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"Say hello"}],"stream":true}')
check "POST streaming" "200" "$status"

# ------ 8. Model List ------
echo "[8] GET /v1/models"
status=$(curl -s -o /dev/null -w "%{http_code}" "$GW/v1/models")
check "GET /v1/models" "200" "$status"

# ------ 9. Embeddings ------
echo "[9] POST /v1/embeddings"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/embeddings" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"text-embedding-3-small","input":"hello world"}')
check "POST /v1/embeddings" "200" "$status"

# ------ 10. Invalid Model → 400 ------
echo "[10] Invalid Model → 400"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"nonexistent-model","messages":[{"role":"user","content":"hi"}]}')
check "POST with invalid model" "400" "$status"

# ------ 11. Missing Messages → 400 ------
echo "[11] Missing Messages → 400"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o"}')
check "POST without messages" "400" "$status"

# ------ 12. Invalid JSON → 400 ------
echo "[12] Invalid JSON → 400"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{invalid json}')
check "POST with invalid JSON" "400" "$status"

# ------ 13. Not Found → 404 ------
echo "[13] Unknown endpoint → 404"
status=$(curl -s -o /dev/null -w "%{http_code}" "$GW/v1/nonexistent")
check "GET unknown endpoint" "404" "$status"

# ------ 14. Response Headers ------
echo "[14] Response Headers"
headers=$(curl -s -D - -o /dev/null \
  -X POST "$GW/v1/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}')
if echo "$headers" | grep -qi "x-request-id"; then
  echo "  PASS: X-Request-ID present"
  ((PASS++))
else
  echo "  FAIL: X-Request-ID missing"
  ((FAIL++))
fi

# ------ 15. Query Param Key ------
echo "[15] Query Param Key (?key=)"
status=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$GW/v1/chat/completions?key=$KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}')
check "POST with query param key" "200" "$status"

# ------ Summary ------
echo ""
echo "================================="
echo "  PASS: $PASS / $((PASS+FAIL))"
echo "  FAIL: $FAIL / $((PASS+FAIL))"
echo "================================="

if [ "$FAIL" -gt 0 ]; then
  exit 1
fi
