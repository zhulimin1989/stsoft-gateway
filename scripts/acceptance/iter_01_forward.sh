#!/bin/bash
set -e

BASE="http://localhost:8080"

echo "=== 1.2.4 Invalid JSON → 400 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{invalid}')
[ "$STATUS" = "400" ] || { echo "FAIL: expected 400, got $STATUS"; exit 1; }

echo "=== 1.2.5 Missing model → 400 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"messages":[{"role":"user","content":"hi"}]}')
[ "$STATUS" = "400" ] || { echo "FAIL: expected 400, got $STATUS"; exit 1; }

echo "=== 1.5.1 Response has X-Request-ID ==="
HEADER=$(curl -s -D - -o /dev/null -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}' | grep -i "X-Request-ID")
[ -n "$HEADER" ] || { echo "FAIL: X-Request-ID not in response"; exit 1; }

echo "=== 1.1.2 Models endpoint → 200 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" "$BASE/v1/models")
[ "$STATUS" = "200" ] || { echo "FAIL: expected 200, got $STATUS"; exit 1; }

echo "=== ITERATION 1: ALL PASSED ==="
