#!/usr/bin/env bash
# =============================================================================
# Gateway 集成测试一键脚本
# 流程：检查环境 → 构建网关 → 写入 Redis 测试数据 → 启动网关 →
#        等待就绪 → 执行测试 → 停止网关 → 清理 Redis
# =============================================================================
set -euo pipefail

# =============================================================================
# ★ 在这里填写配置（也可通过环境变量传入，环境变量优先）
# =============================================================================

# ── 网关签名密钥（必填，网关启动和 seed 必须一致）────────────────────────────
: "${GATEWAY_HMAC_SECRET:=my-test-secret}"

# ── Provider API Key（至少填一个，空字符串=跳过该 Provider）─────────────────
: "${OPENAI_API_KEY:=}"           # sk-xxxxxxxxxxxxxxxx
: "${DEEPSEEK_API_KEY:=}"         # sk-xxxxxxxxxxxxxxxx
: "${ANTHROPIC_API_KEY:=}"        # sk-ant-xxxxxxxxxxxx
: "${GEMINI_API_KEY:=}"           # AIzaxxxxxxxxxxxxxxxxx
: "${KIMI_API_KEY:=}"             # sk-xxxxxxxxxxxxxxxx
: "${QWEN_API_KEY:=}"             # sk-xxxxxxxxxxxxxxxx

# ── 基础设施（通常不用改）────────────────────────────────────────────────────
: "${REDIS_ADDR:=localhost:6379}"
: "${GATEWAY_PORT:=8080}"
: "${GATEWAY_CONFIG:=config/gateway.yaml}"
: "${GATEWAY_TEST_KEY:=tk-test-001}"
: "${SKIP_CLEANUP:=0}"            # 设为 1 则测试结束后不清理 Redis（调试用）

# =============================================================================

# ── 颜色 ──────────────────────────────────────────────────────────────────────
RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; CYAN='\033[0;36m'; NC='\033[0m'
info()  { echo -e "${CYAN}[INFO]${NC}  $*"; }
ok()    { echo -e "${GREEN}[OK]${NC}    $*"; }
warn()  { echo -e "${YELLOW}[WARN]${NC}  $*"; }
error() { echo -e "${RED}[ERROR]${NC} $*"; }
step()  { echo -e "\n${YELLOW}━━━ $* ━━━${NC}"; }

# ── 自动加载 .env 文件（如果存在，且不会覆盖已有的环境变量）─────────────────
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
cd "${ROOT_DIR}"
. "${ROOT_DIR}/scripts/lib/go_env.sh"
setup_go_env "${ROOT_DIR}"

if [[ -f "$SCRIPT_DIR/.env" ]]; then
  # 只 export 文件里有值的行，保留环境变量优先级
  while IFS='=' read -r key value; do
    [[ -z "$key" || "$key" == \#* ]] && continue
    value="${value%%#*}"          # 去掉行尾注释
    value="${value%"${value##*[![:space:]]}"}"  # trim 右侧空白
    [[ -z "$value" ]] && continue
    # 只在环境里还没有该变量时才赋值（: "${VAR:=val}" 语义）
    if [[ -z "${!key:-}" ]]; then
      export "$key=$value"
    fi
  done < "$SCRIPT_DIR/.env"
  echo "[INFO]  已加载 $SCRIPT_DIR/.env"
fi

# ── 内部别名（不要修改）────────────────────────────────────────────────────────
HMAC_SECRET="$GATEWAY_HMAC_SECRET"
TEST_KEY="$GATEWAY_TEST_KEY"

# 构建输出文件（Windows 下自动加 .exe）
BIN="./gateway-integration-test"
if [[ "${OSTYPE:-}" == msys* ]] || [[ "${OSTYPE:-}" == cygwin* ]]; then
  BIN="${BIN}.exe"
fi

GATEWAY_PID=""
TEST_EXIT=0

# ── 清理函数（EXIT trap 自动执行）──────────────────────────────────────────────
cleanup() {
  step "Cleanup"

  # 停止网关
  if [[ -n "$GATEWAY_PID" ]] && kill -0 "$GATEWAY_PID" 2>/dev/null; then
    info "Stopping gateway (PID $GATEWAY_PID)..."
    kill "$GATEWAY_PID" 2>/dev/null || true
    # 等待最多 10s 让 SSE 连接完成摘流
    for i in $(seq 1 20); do
      kill -0 "$GATEWAY_PID" 2>/dev/null || break
      sleep 0.5
    done
    ok "Gateway stopped"
  fi

  # 清理 Redis 测试数据
  if [[ "$SKIP_CLEANUP" != "1" ]]; then
    info "Cleaning Redis test data..."
    GATEWAY_HMAC_SECRET="$HMAC_SECRET" \
    GATEWAY_TEST_KEY="$TEST_KEY" \
    REDIS_ADDR="$REDIS_ADDR" \
    go run ./scripts/integration/ --cleanup 2>/dev/null || warn "Cleanup failed (non-fatal)"
  else
    warn "Skipping Redis cleanup (SKIP_CLEANUP=1)"
  fi

  # 删除临时构建产物
  [[ -f "$BIN" ]] && rm -f "$BIN"

  if [[ $TEST_EXIT -eq 0 ]]; then
    echo -e "\n${GREEN}✔ 集成测试通过${NC}\n"
  else
    echo -e "\n${RED}✘ 集成测试失败${NC}\n"
  fi
}
trap cleanup EXIT

# ── Step 0: 检查 ──────────────────────────────────────────────────────────────
step "0/4  检查环境"

# 至少一个 Provider key
HAS_KEY=0
for VAR in OPENAI_API_KEY DEEPSEEK_API_KEY ANTHROPIC_API_KEY GEMINI_API_KEY KIMI_API_KEY QWEN_API_KEY; do
  if [[ -n "${!VAR:-}" ]]; then HAS_KEY=1; break; fi
done
if [[ $HAS_KEY -eq 0 ]]; then
  error "至少设置一个 Provider API Key，例如："
  error "  export OPENAI_API_KEY=sk-xxx"
  exit 1
fi

# Redis 可达
if ! command -v redis-cli &>/dev/null; then
  warn "redis-cli 未找到，跳过 Redis 连通性预检"
else
  if ! redis-cli -u "redis://${REDIS_ADDR}" ping 2>/dev/null | grep -q PONG; then
    error "无法连接 Redis ($REDIS_ADDR)，请先执行 docker compose up -d"
    exit 1
  fi
  ok "Redis ($REDIS_ADDR) 可达"
fi

if [[ "$HMAC_SECRET" == "default-hmac-secret-change-in-production" ]]; then
  warn "使用默认 HMAC secret，生产环境请设置 GATEWAY_HMAC_SECRET"
fi

# ── Step 1: 构建网关 ──────────────────────────────────────────────────────────
step "1/4  构建网关"
info "Using Go: ${GO_BIN_RESOLVED:-$(command -v go)}"
go build -o "$BIN" ./cmd/gateway
ok "构建完成 → $BIN"

# ── Step 2: 写入 Redis 测试数据 ───────────────────────────────────────────────
step "2/4  写入测试数据"
GATEWAY_HMAC_SECRET="$HMAC_SECRET" \
GATEWAY_TEST_KEY="$TEST_KEY" \
REDIS_ADDR="$REDIS_ADDR" \
go run ./scripts/integration/ --seed

# ── Step 3: 启动网关 ──────────────────────────────────────────────────────────
step "3/4  启动网关"

GATEWAY_HMAC_SECRET="$HMAC_SECRET" \
GATEWAY_CONFIG="$GATEWAY_CONFIG" \
GATEWAY_ENV=test \
GATEWAY_ALLOW_UNVERIFIED_BUILD=true \
"$BIN" > /tmp/gateway-integration.log 2>&1 &
GATEWAY_PID=$!

info "Gateway PID=$GATEWAY_PID, 日志 → /tmp/gateway-integration.log"

# 等待 /health 就绪（最多 30s）
info "等待网关就绪..."
READY=0
for i in $(seq 1 30); do
  if curl -sf "http://localhost:${GATEWAY_PORT}/health" >/dev/null 2>&1; then
    READY=1
    break
  fi
  # 检查进程是否已崩溃
  if ! kill -0 "$GATEWAY_PID" 2>/dev/null; then
    error "网关进程已退出，查看日志："
    cat /tmp/gateway-integration.log
    exit 1
  fi
  echo -n "."
  sleep 1
done
echo ""

if [[ $READY -eq 0 ]]; then
  error "网关 30s 内未就绪，查看日志："
  cat /tmp/gateway-integration.log
  exit 1
fi
ok "网关已就绪 (http://localhost:${GATEWAY_PORT})"

# ── Step 4: 执行测试 ──────────────────────────────────────────────────────────
step "4/4  执行集成测试"

set +e
GATEWAY_HMAC_SECRET="$HMAC_SECRET" \
GATEWAY_TEST_KEY="$TEST_KEY" \
GATEWAY_URL="http://localhost:${GATEWAY_PORT}" \
REDIS_ADDR="$REDIS_ADDR" \
go run ./scripts/integration/ --test
TEST_EXIT=$?
set -e
