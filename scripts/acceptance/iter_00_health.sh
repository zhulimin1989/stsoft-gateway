#!/bin/bash
set -e

BASE="http://localhost:8080"

echo "=== 0.1.1 Health check → 200 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" "$BASE/health")
[ "$STATUS" = "200" ] || { echo "FAIL: expected 200, got $STATUS"; exit 1; }

echo "=== 0.1.2 Unknown path → 404 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" "$BASE/v1/nonexist")
[ "$STATUS" = "404" ] || { echo "FAIL: expected 404, got $STATUS"; exit 1; }

echo "=== ITERATION 0: ALL PASSED ==="
