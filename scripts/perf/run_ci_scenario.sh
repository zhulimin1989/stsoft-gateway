#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
. "${ROOT_DIR}/scripts/lib/go_env.sh"
setup_go_env "${ROOT_DIR}"

SCENARIO="${SCENARIO:-${1:-S1}}"
BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
AUTH_TOKEN="${AUTH_TOKEN:-}"
HOT_AUTH_TOKEN="${HOT_AUTH_TOKEN:-}"
COLD_AUTH_TOKEN="${COLD_AUTH_TOKEN:-}"
HOT_RATIO="${HOT_RATIO:-0.90}"
DURATION="${DURATION:-5m}"
RATE="${RATE:-200}"
CHAT_RATE="${CHAT_RATE:-120}"
STREAM_RATE="${STREAM_RATE:-40}"
EMBED_RATE="${EMBED_RATE:-30}"
WORKERS="${WORKERS:-256}"
TIMEOUT="${TIMEOUT:-90s}"
RELOAD_EVERY="${RELOAD_EVERY:-5s}"
CHAT_PATH="${CHAT_PATH:-/v1/chat/completions}"
EMBED_PATH="${EMBED_PATH:-/v1/embeddings}"
ADMIN_RELOAD_PATH="${ADMIN_RELOAD_PATH:-}"
REQUEST_BODY_FILE="${REQUEST_BODY_FILE:-}"
CHAT_BODY_FILE="${CHAT_BODY_FILE:-}"
STREAM_BODY_FILE="${STREAM_BODY_FILE:-}"
EMBED_BODY_FILE="${EMBED_BODY_FILE:-}"
PROFILE="${PROFILE:-}"
TIMESTAMP="$(date +%H%M%S)"
TODAY="$(date +%F)"
REPORT_DIR="${REPORT_DIR:-scripts/perf/report/runs/${TODAY}/${SCENARIO}/${TIMESTAMP}}"

profile_for_scenario() {
  case "$1" in
    S4|S8) echo "mixed" ;;
    S5) echo "fallback" ;;
    S6|S7) echo "degrade" ;;
    *) echo "baseline" ;;
  esac
}

if [[ -z "${PROFILE}" ]]; then
  PROFILE="$(profile_for_scenario "${SCENARIO}")"
fi

RUNNER_ARGS=(
  -scenario "${SCENARIO}"
  -base-url "${BASE_URL}"
  -chat-path "${CHAT_PATH}"
  -embed-path "${EMBED_PATH}"
  -duration "${DURATION}"
  -rate "${RATE}"
  -chat-rate "${CHAT_RATE}"
  -stream-rate "${STREAM_RATE}"
  -embed-rate "${EMBED_RATE}"
  -workers "${WORKERS}"
  -timeout "${TIMEOUT}"
  -reload-every "${RELOAD_EVERY}"
  -hot-ratio "${HOT_RATIO}"
  -report-dir "${REPORT_DIR}"
)

if [[ -n "${AUTH_TOKEN}" ]]; then
  RUNNER_ARGS+=(-auth-token "${AUTH_TOKEN}")
fi
if [[ -n "${HOT_AUTH_TOKEN}" ]]; then
  RUNNER_ARGS+=(-hot-auth-token "${HOT_AUTH_TOKEN}")
fi
if [[ -n "${COLD_AUTH_TOKEN}" ]]; then
  RUNNER_ARGS+=(-cold-auth-token "${COLD_AUTH_TOKEN}")
fi
if [[ -n "${ADMIN_RELOAD_PATH}" ]]; then
  RUNNER_ARGS+=(-admin-reload-path "${ADMIN_RELOAD_PATH}")
fi
if [[ -n "${REQUEST_BODY_FILE}" ]]; then
  RUNNER_ARGS+=(-request-body-file "${REQUEST_BODY_FILE}")
fi
if [[ -n "${CHAT_BODY_FILE}" ]]; then
  RUNNER_ARGS+=(-chat-body-file "${CHAT_BODY_FILE}")
fi
if [[ -n "${STREAM_BODY_FILE}" ]]; then
  RUNNER_ARGS+=(-stream-body-file "${STREAM_BODY_FILE}")
fi
if [[ -n "${EMBED_BODY_FILE}" ]]; then
  RUNNER_ARGS+=(-embed-body-file "${EMBED_BODY_FILE}")
fi

mkdir -p "${REPORT_DIR}"

echo "==> Running perf scenario"
echo "scenario=${SCENARIO}"
echo "profile=${PROFILE}"
echo "report_dir=${REPORT_DIR}"

go run ./scripts/perf/cmd/perfrunner "${RUNNER_ARGS[@]}" | tee "${REPORT_DIR}/stdout.log"
go run ./scripts/perf/cmd/assertthresholds \
  -report "${REPORT_DIR}/summary.json" \
  -profile "${PROFILE}"

echo "PERF_SCENARIO=${SCENARIO}"
echo "PERF_PROFILE=${PROFILE}"
echo "PERF_REPORT_DIR=${REPORT_DIR}"
echo "PERF_SUMMARY_JSON=${REPORT_DIR}/summary.json"

if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
  {
    echo "perf_scenario=${SCENARIO}"
    echo "perf_profile=${PROFILE}"
    echo "perf_report_dir=${REPORT_DIR}"
    echo "perf_summary_json=${REPORT_DIR}/summary.json"
  } >> "${GITHUB_OUTPUT}"
fi
