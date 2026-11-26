#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
. "${ROOT_DIR}/scripts/lib/go_env.sh"
setup_go_env "${ROOT_DIR}"

: "${REDIS_ADDR:=127.0.0.1:6379}"
: "${MOCK_PORT:=18080}"
: "${GATEWAY_PORTS:=8080,8082,8083}"
: "${DIST_SUITE:=p0}"
: "${DIST_RUNTIME:=auto}"
: "${REPORT_DIR:=reports/dist/$(date +%F_%H%M%S)}"
: "${GATEWAY_CONFIG:=config/gateway.mock.yaml}"
: "${GATEWAY_HMAC_SECRET:=dist-test-secret}"
: "${GATEWAY_TEST_KEY:=tk-test-001}"
: "${GATEWAY_TEST_KEY_ID:=integration-test-key}"
: "${GATEWAY_TEST_RPM_LIMIT:=1000}"
: "${GATEWAY_TEST_TPM_LIMIT:=500000}"
: "${GATEWAY_TEST_CONCURRENCY:=50}"
: "${GATEWAY_TEST_QUOTA_TOTAL:=0}"
: "${KEEP_RUNNING:=0}"

mkdir -p "${REPORT_DIR}"
IFS=',' read -r -a PORTS <<< "${GATEWAY_PORTS}"
PIDS=()
SERVICES_MODE=""

log() {
  printf '[dist] %s\n' "$*"
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || { echo "$1 not found"; exit 1; }
}

wait_http() {
  local url="$1"
  local name="$2"
  for _ in $(seq 1 60); do
    if curl -fsS "${url}" >/dev/null 2>&1; then
      log "${name} ready: ${url}"
      return 0
    fi
    sleep 1
  done
  echo "${name} not ready: ${url}"
  exit 1
}

wait_redis() {
  local host="$1"
  local port="$2"
  for _ in $(seq 1 60); do
    if redis-cli -h "${host}" -p "${port}" ping >/dev/null 2>&1; then
      log "redis ready: ${host}:${port}"
      return 0
    fi
    sleep 1
  done
  echo "redis not ready: ${host}:${port}"
  exit 1
}

redis_host() {
  if [[ "${REDIS_ADDR}" == *:* ]]; then
    printf '%s' "${REDIS_ADDR%%:*}"
  else
    printf '127.0.0.1'
  fi
}

redis_port() {
  if [[ "${REDIS_ADDR}" == *:* ]]; then
    printf '%s' "${REDIS_ADDR##*:}"
  else
    printf '6379'
  fi
}

start_local_redis() {
  need_cmd redis-server
  need_cmd redis-cli

  local host
  local port
  host="$(redis_host)"
  port="$(redis_port)"

  if redis-cli -h "${host}" -p "${port}" ping >/dev/null 2>&1; then
    log "reusing existing redis: ${host}:${port}"
    return 0
  fi

  if [[ "${host}" != "127.0.0.1" && "${host}" != "localhost" ]]; then
    echo "local redis mode requires REDIS_ADDR host to be localhost/127.0.0.1, got ${REDIS_ADDR}"
    exit 1
  fi

  log "starting local redis on ${host}:${port}"
  redis-server \
    --save "" \
    --appendonly no \
    --bind "${host}" \
    --port "${port}" \
    > "${REPORT_DIR}/redis.log" 2>&1 &
  PIDS+=("$!")

  wait_redis "${host}" "${port}"
}

start_local_mockllm() {
  log "starting local mockllm on :${MOCK_PORT}"
  MOCKLLM_PORT="${MOCK_PORT}" ./bin/mockllm > "${REPORT_DIR}/mockllm.log" 2>&1 &
  PIDS+=("$!")
  wait_http "http://127.0.0.1:${MOCK_PORT}/admin/state" "mockllm"
}

start_docker_stack() {
  need_cmd docker
  log "starting redis + mockllm via docker"
  if ! docker compose -f docker-compose.test.yaml up -d redis mockllm; then
    return 1
  fi
  wait_http "http://127.0.0.1:${MOCK_PORT}/admin/state" "mockllm"
  SERVICES_MODE="docker"
  return 0
}

start_local_stack() {
  start_local_redis
  start_local_mockllm
  SERVICES_MODE="local"
}

cleanup() {
  if [[ "${KEEP_RUNNING}" == "1" ]]; then
    log "KEEP_RUNNING=1, skip cleanup"
    return
  fi

  for pid in "${PIDS[@]:-}"; do
    kill "${pid}" 2>/dev/null || true
  done

  GATEWAY_HMAC_SECRET="${GATEWAY_HMAC_SECRET}" \
  GATEWAY_TEST_KEY="${GATEWAY_TEST_KEY}" \
  GATEWAY_TEST_KEY_ID="${GATEWAY_TEST_KEY_ID}" \
  REDIS_ADDR="${REDIS_ADDR}" \
  go run ./scripts/integration/ --cleanup >/dev/null 2>&1 || true

  if [[ "${SERVICES_MODE}" == "docker" ]]; then
    docker compose -f docker-compose.test.yaml down -v >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

need_cmd curl

log "building binaries"
log "using go: ${GO_BIN_RESOLVED:-$(command -v go)}"
mkdir -p bin
go build -o bin/gateway ./cmd/gateway
go build -o bin/mockllm ./cmd/mockllm
go build -o bin/disttest ./cmd/disttest

case "${DIST_RUNTIME}" in
  docker)
    start_docker_stack
    ;;
  local)
    start_local_stack
    ;;
  auto)
    if command -v docker >/dev/null 2>&1 && start_docker_stack; then
      :
    else
      log "docker stack unavailable, falling back to local redis-server + mockllm"
      start_local_stack
    fi
    ;;
  *)
    echo "unsupported DIST_RUNTIME=${DIST_RUNTIME} (expected auto|docker|local)"
    exit 1
    ;;
esac

log "seeding redis"
GATEWAY_HMAC_SECRET="${GATEWAY_HMAC_SECRET}" \
GATEWAY_TEST_KEY="${GATEWAY_TEST_KEY}" \
GATEWAY_TEST_KEY_ID="${GATEWAY_TEST_KEY_ID}" \
GATEWAY_TEST_RPM_LIMIT="${GATEWAY_TEST_RPM_LIMIT}" \
GATEWAY_TEST_TPM_LIMIT="${GATEWAY_TEST_TPM_LIMIT}" \
GATEWAY_TEST_CONCURRENCY="${GATEWAY_TEST_CONCURRENCY}" \
GATEWAY_TEST_QUOTA_TOTAL="${GATEWAY_TEST_QUOTA_TOTAL}" \
GATEWAY_MOCK_ENABLED=true \
REDIS_ADDR="${REDIS_ADDR}" \
go run ./scripts/integration/ --seed > "${REPORT_DIR}/seed.log" 2>&1

for port in "${PORTS[@]}"; do
  admin_port=$((port + 1000))
  log "starting gateway on :${port}"
  GATEWAY_ENV=ci \
  GATEWAY_ALLOW_UNVERIFIED_BUILD=true \
  REDIS_ADDR="${REDIS_ADDR}" \
  GATEWAY_PORT="${port}" \
  GATEWAY_ADMIN_PORT="${admin_port}" \
  GATEWAY_CONFIG="${GATEWAY_CONFIG}" \
  GATEWAY_HMAC_SECRET="${GATEWAY_HMAC_SECRET}" \
  GATEWAY_MOCK_ENABLED=true \
  GATEWAY_MOCK_OPENAI_ENABLED=true \
  GATEWAY_MOCK_OPENAI_BASE_URL="http://127.0.0.1:${MOCK_PORT}/openai" \
  GATEWAY_MOCK_ANTHROPIC_ENABLED=true \
  GATEWAY_MOCK_ANTHROPIC_BASE_URL="http://127.0.0.1:${MOCK_PORT}/anthropic" \
  GATEWAY_MOCK_GEMINI_ENABLED=true \
  GATEWAY_MOCK_GEMINI_BASE_URL="http://127.0.0.1:${MOCK_PORT}/gemini" \
  ./bin/gateway > "${REPORT_DIR}/gateway-${port}.log" 2>&1 &
  PIDS+=("$!")
done

for port in "${PORTS[@]}"; do
  wait_http "http://127.0.0.1:${port}/health" "gateway-${port}"
done

GATEWAY_URLS=""
for port in "${PORTS[@]}"; do
  if [[ -n "${GATEWAY_URLS}" ]]; then
    GATEWAY_URLS+=","
  fi
  GATEWAY_URLS+="http://127.0.0.1:${port}"
done

log "running distributed suite=${DIST_SUITE}"
./bin/disttest \
  -gateways "${GATEWAY_URLS}" \
  -mock-admin "http://127.0.0.1:${MOCK_PORT}" \
  -redis "${REDIS_ADDR}" \
  -suite "${DIST_SUITE}" \
  -report-dir "${REPORT_DIR}" \
  -auth-token "${GATEWAY_TEST_KEY}" \
  -auth-key-id "${GATEWAY_TEST_KEY_ID}" \
  -hmac-secret "${GATEWAY_HMAC_SECRET}" \
  -baseline-rpm "${GATEWAY_TEST_RPM_LIMIT}" \
  -baseline-tpm "${GATEWAY_TEST_TPM_LIMIT}" \
  -baseline-quota "${GATEWAY_TEST_QUOTA_TOTAL}" \
  -baseline-cc "${GATEWAY_TEST_CONCURRENCY}" \
  > "${REPORT_DIR}/disttest.log" 2>&1

log "done, reports in ${REPORT_DIR}"
