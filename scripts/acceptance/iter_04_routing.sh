#!/bin/bash
set -e

BASE="http://localhost:8080"

echo "=== 4.1.2 Model not found → 400 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"model":"nonexist-model","messages":[{"role":"user","content":"hi"}]}')
[ "$STATUS" = "400" ] || { echo "FAIL: expected 400, got $STATUS"; exit 1; }

echo "=== 4.1.1 Valid model routes correctly ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"say hi"}]}')
[ "$STATUS" = "200" ] || { echo "FAIL: expected 200, got $STATUS"; exit 1; }

echo "=== ITERATION 4: ALL PASSED ==="
