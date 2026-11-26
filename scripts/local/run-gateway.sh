#!/usr/bin/env bash
# 本地起 gateway + 开 admindebug UI。
# 设计目标:开发机一行命令起完整网关(含 admindebug),浏览器直接看 UI 效果。
#
# 用法:
#   bash scripts/local/run-gateway.sh           # 前台启动(Ctrl+C 退出)
#   bash scripts/local/run-gateway.sh -b        # 后台启动,日志写 logs/gateway.log
#   bash scripts/local/run-gateway.sh stop      # 停掉后台进程
#   bash scripts/local/run-gateway.sh logs      # tail -f 后台日志
#
# 前置:Redis 在 localhost:6379 跑(docker compose up -d redis)。
# Postgres 是可选的(outbox L2 fallback 才用),没起也能起 gateway。

set -euo pipefail

cd "$(dirname "$0")/../.."

REPO_ROOT="$(pwd)"
PID_FILE="$REPO_ROOT/.gateway.pid"
LOG_DIR="$REPO_ROOT/logs"
LOG_FILE="$LOG_DIR/gateway.log"
BIN="$REPO_ROOT/bin/gateway"
CONFIG="$REPO_ROOT/config/gateway.local.yaml"
ADMIN_TOKEN="${GATEWAY_ADMIN_SECRET:-local-admin-token-change-me}"

# ANSI colors (TTY only).
if [ -t 1 ]; then
  C_OK=$'\e[32m'; C_WARN=$'\e[33m'; C_ERR=$'\e[31m'; C_DIM=$'\e[2m'; C_END=$'\e[0m'
else
  C_OK=""; C_WARN=""; C_ERR=""; C_DIM=""; C_END=""
fi

log()  { echo "${C_DIM}[run-gateway]${C_END} $*"; }
ok()   { echo "${C_OK}✓${C_END} $*"; }
warn() { echo "${C_WARN}!${C_END} $*"; }
fail() { echo "${C_ERR}✗${C_END} $*" >&2; exit 1; }

cmd="${1:-fg}"

# ── stop / logs commands ─────────────────────────────────────────
case "$cmd" in
  stop)
    if [ -f "$PID_FILE" ]; then
      pid="$(cat "$PID_FILE")"
      if kill -0 "$pid" 2>/dev/null; then
        kill "$pid" && ok "stopped pid=$pid"
      else
        warn "pid $pid not running"
      fi
      rm -f "$PID_FILE"
    else
      warn "no $PID_FILE — gateway not started by this script"
    fi
    exit 0
    ;;
  logs)
    [ -f "$LOG_FILE" ] || fail "no log file at $LOG_FILE — start with -b first"
    exec tail -f "$LOG_FILE"
    ;;
  -b|--background)
    BACKGROUND=1
    ;;
  fg|"")
    BACKGROUND=0
    ;;
  -h|--help)
    sed -n '2,16p' "$0"
    exit 0
    ;;
  *)
    fail "unknown command: $cmd (use: fg / -b / stop / logs)"
    ;;
esac

# ── prerequisite checks ─────────────────────────────────────────
log "checking prerequisites…"

command -v go >/dev/null 2>&1 || fail "go not in PATH"
command -v redis-cli >/dev/null 2>&1 || warn "redis-cli not in PATH (Redis check will be skipped)"

if command -v redis-cli >/dev/null 2>&1; then
  if redis-cli -h "${REDIS_HOST:-127.0.0.1}" -p "${REDIS_PORT:-6379}" PING >/dev/null 2>&1; then
    ok "Redis reachable at ${REDIS_HOST:-127.0.0.1}:${REDIS_PORT:-6379}"
  else
    fail "Redis not reachable — start it first (e.g. 'docker compose up -d redis')"
  fi
fi

[ -f "$CONFIG" ] || fail "config not found: $CONFIG"
ok "config: $CONFIG"

# ── check existing background instance ──────────────────────────
if [ -f "$PID_FILE" ]; then
  existing_pid="$(cat "$PID_FILE")"
  if kill -0 "$existing_pid" 2>/dev/null; then
    fail "gateway already running (pid=$existing_pid). Use 'stop' first or 'logs' to tail."
  else
    rm -f "$PID_FILE"
  fi
fi

# ── build ────────────────────────────────────────────────────────
log "building cmd/gateway → bin/gateway …"
mkdir -p "$REPO_ROOT/bin"
go build -o "$BIN" ./cmd/gateway || fail "go build failed"
ok "binary: $BIN"

# ── env setup ────────────────────────────────────────────────────
# HMAC_SECRET 与 control-server / disttest / publisher 必须对齐。本地
# default 用 gateway.local.yaml 里的 "your-hmac-secret-change-me",外部
# 没设 HMAC_SECRET 时不 export — yaml 兜底值生效。
#
# admindebug 三件套:
#   GATEWAY_DEBUG_UI=true            打开 /admindebug/* 路由
#   GATEWAY_ADMIN_SECRET=<token>     bearer / ?token= 鉴权
#   GATEWAY_DEBUG_ALLOW_WRITES=true  允许写类操作(reload-config / flush)
#
# emit recorder:
#   GATEWAY_EMIT_RECORDER_CAP=1000   Event tab 显示的 ring buffer 容量
export GATEWAY_CONFIG="$CONFIG"
export GATEWAY_ALLOW_UNVERIFIED_BUILD="true"
# 仅必要 env:admindebug UI 开关 + bearer。其余配置(env=dev / plaintext
# keypool / mock 模式 / Redis 地址 / HMAC secret 等)全部由
# gateway.local.yaml 自身决定 — 这个脚本就是个 wrapper,不该藏 env。
export GATEWAY_DEBUG_UI="true"
export GATEWAY_ADMIN_SECRET="$ADMIN_TOKEN"
export GATEWAY_DEBUG_ALLOW_WRITES="true"
# Outbox tab 走 publisher PG 直查 publisher_outbox 表(无 HTTP 中转),
# 所以需要 publisher 的 PG DSN。这是 debug-only env、不属于 gateway
# 业务配置 —— gateway.local.yaml 不应该承载 publisher 的连接串。
# 默认用 publisher.cfg 里的本地 DSN;外部已设则不覆盖。
export GATEWAY_DEBUG_PUBLISHER_PG_DSN="${GATEWAY_DEBUG_PUBLISHER_PG_DSN:-postgres://publisher:publisher@127.0.0.1:5432/tokenplatform?sslmode=disable}"

# ── banner ───────────────────────────────────────────────────────
mkdir -p "$LOG_DIR"
cat <<EOF

${C_OK}gateway ready to start${C_END}

  business port : http://localhost:8082
  admin port    : http://localhost:8083  (metrics / pprof, loopback only)
  admindebug UI : http://localhost:8082/admindebug/ui?token=${ADMIN_TOKEN}
                  (UI 加载后无需 token 参数,AJAX 走 Authorization Bearer)

  HMAC secret   : (from $CONFIG, default 'your-hmac-secret-change-me')
  admin token   : $ADMIN_TOKEN
  config        : $CONFIG
  log file      : $LOG_FILE  (background mode only)

  tabs available in /admindebug/ui:
    总览 / Providers / Models / ModelMap / ProviderKey / UserKey /
    Platform / Redis / Outbox / Event / SRE / Diff

  Stop:  bash scripts/local/run-gateway.sh stop
  Tail:  bash scripts/local/run-gateway.sh logs

EOF

# ── run ──────────────────────────────────────────────────────────
if [ "${BACKGROUND:-0}" = "1" ]; then
  nohup "$BIN" > "$LOG_FILE" 2>&1 &
  pid=$!
  echo "$pid" > "$PID_FILE"
  ok "started background, pid=$pid"
  log "tail logs: bash scripts/local/run-gateway.sh logs"
else
  exec "$BIN"
fi
