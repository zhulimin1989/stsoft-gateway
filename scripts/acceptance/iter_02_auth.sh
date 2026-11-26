#!/bin/bash
set -e

BASE="http://localhost:8080"

echo "=== 2.1.2 No Authorization header → 401 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}')
[ "$STATUS" = "401" ] || { echo "FAIL: expected 401, got $STATUS"; exit 1; }

echo "=== 2.1.3 Wrong format (no Bearer) → 401 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -H "Authorization: tk-some-key" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}')
[ "$STATUS" = "401" ] || { echo "FAIL: expected 401, got $STATUS"; exit 1; }

echo "=== 2.1.4 Key not found → 401 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer tk-nonexistent" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}')
[ "$STATUS" = "401" ] || { echo "FAIL: expected 401, got $STATUS"; exit 1; }

echo "=== 2.1.1 Valid Key → 200 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $VALID_API_KEY" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}')
[ "$STATUS" = "200" ] || { echo "FAIL: expected 200, got $STATUS"; exit 1; }

echo "=== ITERATION 2: ALL PASSED ==="
