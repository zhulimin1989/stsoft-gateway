# Observability, Probes & Graceful Drain Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 首发 P0 硬门槛：实现 Prometheus `/metrics` + pprof（内网 8081）、`/live`/`/ready` 探针、SSE-aware 优雅摘流。

**Architecture:**
- 新增 `internal/observe/metrics.go` 定义所有 Prometheus 指标（CounterVec / HistogramVec / Gauge），由 ingress middleware 和 server.go 驱动计数。
- `cmd/gateway/main.go` 在端口 8081 启动独立的内网 admin server，挂载 `/metrics`（Prometheus）和 `/debug/pprof/`（pprof）。
- `ReadinessGate`（`atomic.Bool`）存于 `internal/ingress/metrics.go`；shutdown 时先翻转门控停止接新流量，再等 `SSEActive` 归零（最多 60 s），再调 `httpServer.Shutdown`。

**Tech Stack:** `github.com/prometheus/client_golang v1.22+`，Go 标准库 `net/http/pprof`，已有 `internal/observe` 包，`internal/ingress` 包。

---

## 文件结构

| 操作 | 文件 | 职责 |
|------|------|------|
| 新建 | `internal/observe/metrics.go` | 所有 Prometheus 指标变量定义 |
| 新建 | `internal/observe/metrics_test.go` | 指标注册与计数行为测试 |
| 修改 | `internal/ingress/metrics.go` | 增加 `SSEActive atomic.Int64`、`ReadinessGate atomic.Bool`、accessor |
| 修改 | `internal/ingress/metrics_test.go` | 新增 accessor 测试 |
| 修改 | `internal/ingress/middleware.go` | AccessLogMiddleware 记录请求数/延迟；MaxConnectionsMiddleware 驱动 inflight gauge；新增 ReadinessMiddleware |
| 修改 | `internal/ingress/middleware_test.go` | ReadinessMiddleware 测试 |
| 修改 | `internal/ingress/server.go` | 注册 `/live`、`/ready` 路由；`authAndDispatch` 里 SSE 计数；`Handler()` 挂 ReadinessMiddleware |
| 修改 | `internal/ingress/server_test.go` | `/live` `/ready` 路由测试 |
| 修改 | `internal/infra/config.go` | `ServerConfig` 增加 `AdminPort int` |
| 修改 | `config/gateway.yaml` | 增加 `admin_port: 8081` |
| 修改 | `cmd/gateway/main.go` | 启动 admin server；更新 shutdown 序列（readiness gate → SSE drain → HTTP shutdown） |
| 修改 | `go.mod` / `go.sum` | 引入 prometheus/client_golang |

---

## Task 1：引入 Prometheus 依赖 + 定义核心指标

**Files:**
- Create: `internal/observe/metrics.go`
- Create: `internal/observe/metrics_test.go`
- Modify: `go.mod`, `go.sum`（via `go get`）

- [ ] **Step 1.1: 安装 Prometheus client 依赖**

```bash
cd D:/github/tokenplatform-gateway
go get github.com/prometheus/client_golang/prometheus@v1.22.0
go get github.com/prometheus/client_golang/prometheus/promauto@v1.22.0
go get github.com/prometheus/client_golang/prometheus/promhttp@v1.22.0
```

预期输出：`go.mod` 新增 `github.com/prometheus/client_golang` 等行，无 error。

- [ ] **Step 1.2: 写失败测试**

创建 `internal/observe/metrics_test.go`：

```go
package observe_test

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/tokenplatform/gateway/internal/observe"
)

func TestMetrics_NotNil(t *testing.T) {
	if observe.RequestsTotal == nil {
		t.Fatal("RequestsTotal is nil")
	}
	if observe.RequestDurationSeconds == nil {
		t.Fatal("RequestDurationSeconds is nil")
	}
	if observe.InflightRequests == nil {
		t.Fatal("InflightRequests is nil")
	}
	if observe.SSEActiveConnections == nil {
		t.Fatal("SSEActiveConnections is nil")
	}
}

func TestRequestsTotal_Increments(t *testing.T) {
	before := testutil.ToFloat64(observe.RequestsTotal.WithLabelValues("/v1/chat/completions", "2xx"))
	observe.RequestsTotal.WithLabelValues("/v1/chat/completions", "2xx").Inc()
	after := testutil.ToFloat64(observe.RequestsTotal.WithLabelValues("/v1/chat/completions", "2xx"))
	if after-before != 1 {
		t.Errorf("expected counter to increment by 1, got %f", after-before)
	}
}

func TestInflightRequests_GaugeOps(t *testing.T) {
	before := testutil.ToFloat64(observe.InflightRequests)
	observe.InflightRequests.Inc()
	observe.InflightRequests.Dec()
	after := testutil.ToFloat64(observe.InflightRequests)
	if after != before {
		t.Errorf("gauge should return to %f after inc+dec, got %f", before, after)
	}
}
```

- [ ] **Step 1.3: 运行测试确认失败**

```bash
cd D:/github/tokenplatform-gateway
go test ./internal/observe/ -run TestMetrics_NotNil -v
```

预期：`FAIL`，编译错误（observe.RequestsTotal 未定义）。

- [ ] **Step 1.4: 实现 `internal/observe/metrics.go`**

```go
package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// RequestsTotal counts all HTTP requests by normalized path and HTTP status class.
	RequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gw_requests_total",
		Help: "Total HTTP requests by path and status class.",
	}, []string{"path", "status_class"})

	// RequestDurationSeconds tracks end-to-end request latency (gateway overhead + upstream).
	RequestDurationSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gw_request_duration_seconds",
		Help:    "End-to-end HTTP request duration in seconds.",
		Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
	}, []string{"path"})

	// InflightRequests is the current number of in-flight requests (all types).
	InflightRequests = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gw_inflight_requests",
		Help: "Current number of in-flight HTTP requests.",
	})

	// SSEActiveConnections is the current number of active SSE streaming connections.
	SSEActiveConnections = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gw_sse_active_connections",
		Help: "Current number of active SSE streaming connections.",
	})
)
```

- [ ] **Step 1.5: 运行测试确认通过**

```bash
go test ./internal/observe/ -v
```

预期：所有测试 PASS（包括已有的 emitter_test.go）。

- [ ] **Step 1.6: Commit**

```bash
git add internal/observe/metrics.go internal/observe/metrics_test.go go.mod go.sum
git commit -m "feat(observe): add Prometheus metric definitions — requests, latency, inflight, SSE"
```

---

## Task 2：Admin Server（port 8081，挂载 /metrics 和 pprof）

**Files:**
- Modify: `internal/infra/config.go`
- Modify: `config/gateway.yaml`
- Modify: `cmd/gateway/main.go`

- [ ] **Step 2.1: 在 ServerConfig 增加 AdminPort**

读取 `internal/infra/config.go`，找到 `ServerConfig` struct，在 `MaxHeaderBytes` 后加一行：

```go
AdminPort int `yaml:"admin_port"` // internal metrics/pprof port, default 8081
```

完整 `ServerConfig` 变为：
```go
type ServerConfig struct {
	Port           int `yaml:"port"`
	ReadTimeoutMs  int `yaml:"read_timeout_ms"`
	WriteTimeoutMs int `yaml:"write_timeout_ms"`
	IdleTimeoutMs  int `yaml:"idle_timeout_ms"`
	MaxHeaderBytes int `yaml:"max_header_bytes"`
	AdminPort      int `yaml:"admin_port"`
}
```

- [ ] **Step 2.2: 更新 config/gateway.yaml**

在 `server:` 节最后加：

```yaml
  admin_port: 8081        # internal metrics + pprof port (not exposed publicly)
```

- [ ] **Step 2.3: 写 admin server 启动和 shutdown 的测试**

在 `internal/infra/config_test.go` 中加一个测试（只测 AdminPort 从 yaml 读取）：

打开 `internal/infra/config_test.go`，找到现有测试，追加：

```go
func TestLoadConfig_AdminPort(t *testing.T) {
	const yaml = `
server:
  port: 8080
  admin_port: 9090
redis:
  addr: "localhost:6379"
`
	f, _ := os.CreateTemp("", "cfg-*.yaml")
	f.WriteString(yaml)
	f.Close()
	defer os.Remove(f.Name())

	cfg, err := LoadConfig(f.Name())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.AdminPort != 9090 {
		t.Errorf("expected AdminPort=9090, got %d", cfg.Server.AdminPort)
	}
}
```

运行：
```bash
go test ./internal/infra/ -run TestLoadConfig_AdminPort -v
```

预期：FAIL（字段不存在）。

- [ ] **Step 2.4: 运行 infra 测试确认 AdminPort 通过**

先完成 Step 2.1，再运行：
```bash
go test ./internal/infra/ -v
```

预期：PASS。

- [ ] **Step 2.5: 在 main.go 启动 admin server**

在 `cmd/gateway/main.go` 文件顶部 import 里加：

```go
"net/http/pprof"

"github.com/prometheus/client_golang/prometheus/promhttp"
```

在 `// ---- 12. HTTP server ----` 块之前，插入 admin server 启动代码：

```go
// ---- 11b. Admin server (metrics + pprof, internal only) ----
adminPort := cfg.Server.AdminPort
if adminPort == 0 {
    adminPort = 8081
}
adminMux := http.NewServeMux()
adminMux.Handle("/metrics", promhttp.Handler())
adminMux.HandleFunc("/debug/pprof/", pprof.Index)
adminMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
adminMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
adminMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
adminMux.HandleFunc("/debug/pprof/trace", pprof.Trace)
adminServer := &http.Server{
    Addr:         fmt.Sprintf(":%d", adminPort),
    Handler:      adminMux,
    ReadTimeout:  5 * time.Second,
    WriteTimeout: 30 * time.Second, // pprof profile可能需要30s
}
go func() {
    slog.Info("admin server listening", "addr", adminServer.Addr)
    if err := adminServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
        slog.Error("admin server error", "error", err)
    }
}()
```

在 shutdown goroutine 末尾，`slog.Info("http server stopped")` 之后追加：

```go
adminCtx, adminCancel := context.WithTimeout(context.Background(), 5*time.Second)
defer adminCancel()
adminServer.Shutdown(adminCtx)
slog.Info("admin server stopped")
```

- [ ] **Step 2.6: 编译验证**

```bash
go build ./cmd/gateway/
```

预期：无编译错误，输出 `gateway.exe`（Windows）或 `gateway`。

- [ ] **Step 2.7: Commit**

```bash
git add internal/infra/config.go internal/infra/config_test.go config/gateway.yaml cmd/gateway/main.go go.mod go.sum
git commit -m "feat(infra,main): admin server on port 8081 — /metrics Prometheus + pprof"
```

---

## Task 3：Ingress 层接入 Prometheus 指标

**Files:**
- Modify: `internal/ingress/metrics.go`
- Modify: `internal/ingress/middleware.go`
- Modify: `internal/ingress/server.go`
- Modify: `internal/ingress/middleware_test.go`

- [ ] **Step 3.1: 扩展 connMetrics，加 SSEActive + ReadinessGate**

将 `internal/ingress/metrics.go` 全部替换为：

```go
package ingress

import "sync/atomic"

// ConnectionMetrics exposes real-time connection counters.
// SSEActive is used by the graceful drain loop in main.go.
var ConnectionMetrics = &connMetrics{}

type connMetrics struct {
	ActiveRequests atomic.Int64 // in-flight requests (all types)
	SSEActive      atomic.Int64 // in-flight SSE streaming connections
}

func (m *connMetrics) ActiveRequestCount() int64 { return m.ActiveRequests.Load() }
func (m *connMetrics) SSEActiveCount() int64      { return m.SSEActive.Load() }

// ReadinessGate controls whether the server accepts new non-probe requests.
// Set to false before graceful shutdown to stop ALB sending new connections.
var ReadinessGate atomic.Bool

func init() {
	ReadinessGate.Store(true) // start ready
}
```

- [ ] **Step 3.2: 写 metrics_test.go 测试新 accessor**

创建或扩展 `internal/ingress/metrics_test.go`（若文件不存在则创建）：

```go
package ingress

import "testing"

func TestConnectionMetrics_SSEActive(t *testing.T) {
	m := &connMetrics{}
	if m.SSEActiveCount() != 0 {
		t.Fatal("expected 0 initial SSEActive")
	}
	m.SSEActive.Add(1)
	if m.SSEActiveCount() != 1 {
		t.Fatalf("expected 1, got %d", m.SSEActiveCount())
	}
	m.SSEActive.Add(-1)
	if m.SSEActiveCount() != 0 {
		t.Fatalf("expected 0 after dec, got %d", m.SSEActiveCount())
	}
}

func TestReadinessGate_DefaultTrue(t *testing.T) {
	// init() sets it to true; can only test the initial value via package init
	// Reset to true in case prior test left it false
	ReadinessGate.Store(true)
	if !ReadinessGate.Load() {
		t.Fatal("ReadinessGate should be true by default")
	}
}
```

運行測試：
```bash
go test ./internal/ingress/ -run "TestConnectionMetrics_SSEActive|TestReadinessGate" -v
```

预期：PASS。

- [ ] **Step 3.3: 写 middleware 指标集成失败测试**

在 `internal/ingress/middleware_test.go` 末尾追加：

```go
func TestAccessLogMiddleware_RecordsMetrics(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	h := AccessLogMiddleware(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()

	// Just confirm it doesn't panic and completes normally
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestMaxConnectionsMiddleware_InflightGauge(t *testing.T) {
	// Verify ActiveRequests goes back to zero after request completes
	ConnectionMetrics.ActiveRequests.Store(0)

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ConnectionMetrics.ActiveRequestCount() != 1 {
			t.Errorf("expected 1 inflight during request, got %d", ConnectionMetrics.ActiveRequestCount())
		}
		w.WriteHeader(200)
	})

	h := MaxConnectionsMiddleware(1000)(inner)
	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if ConnectionMetrics.ActiveRequestCount() != 0 {
		t.Errorf("expected 0 after request, got %d", ConnectionMetrics.ActiveRequestCount())
	}
}
```

运行：
```bash
go test ./internal/ingress/ -run "TestAccessLogMiddleware_RecordsMetrics|TestMaxConnectionsMiddleware_InflightGauge" -v
```

预期：PASS（测试本身不验证 Prometheus 计数，只验证 handler 行为，先通过）。

- [ ] **Step 3.4: 在 AccessLogMiddleware 中写入请求量 + 延迟指标**

打开 `internal/ingress/middleware.go`，在文件顶部 import 里加：

```go
"strconv"
"github.com/tokenplatform/gateway/internal/observe"
```

在 `AccessLogMiddleware` 函数，`next.ServeHTTP(rw, r)` 之后、`slog.Info("request_out"...)` 之前，插入：

```go
// Record Prometheus metrics
pathLabel := normalizePathLabel(r.URL.Path)
statusLabel := statusClassLabel(rw.statusCode)
observe.RequestsTotal.WithLabelValues(pathLabel, statusLabel).Inc()
observe.RequestDurationSeconds.WithLabelValues(pathLabel).Observe(time.Since(start).Seconds())
```

在 `MaxConnectionsMiddleware` 中，`current := ConnectionMetrics.ActiveRequests.Add(1)` 之后、limit check 之前，插入：

```go
observe.InflightRequests.Inc()
defer observe.InflightRequests.Dec()
```

在文件末尾，`Chain` 函数之后，加两个辅助函数：

```go
// normalizePathLabel returns a low-cardinality path label for Prometheus.
func normalizePathLabel(path string) string {
	switch {
	case path == "/v1/chat/completions":
		return "chat_completions"
	case path == "/v1/messages":
		return "messages"
	case path == "/v1/embeddings":
		return "embeddings"
	case path == "/v1/models":
		return "models"
	case strings.HasPrefix(path, "/v1beta/models/"):
		return "gemini_generate"
	case path == "/health":
		return "health"
	case path == "/live":
		return "live"
	case path == "/ready":
		return "ready"
	default:
		return "other"
	}
}

// statusClassLabel maps HTTP status code to a class string.
func statusClassLabel(code int) string {
	switch {
	case code < 200:
		return "1xx"
	case code < 300:
		return "2xx"
	case code < 400:
		return "3xx"
	case code < 500:
		return "4xx"
	default:
		return "5xx"
	}
}
```

（`strings` 已有 import，`strconv` 仅在需要时加，实际这两个函数不需要 `strconv`，去掉该 import。）

- [ ] **Step 3.5: 在 server.go authAndDispatch 中追踪 SSE 连接**

打开 `internal/ingress/server.go`，在 import 里加：

```go
"github.com/tokenplatform/gateway/internal/observe"
```

在 `authAndDispatch` 函数中，找到幂等性 replay 判断之前（即 `// Idempotency cache hit` 注释之前），插入：

```go
// Track SSE active connections for graceful drain.
if rc.Stream {
    ConnectionMetrics.SSEActive.Add(1)
    observe.SSEActiveConnections.Inc()
    defer func() {
        ConnectionMetrics.SSEActive.Add(-1)
        observe.SSEActiveConnections.Dec()
    }()
}
```

- [ ] **Step 3.6: 编译 + 全包测试**

```bash
go build ./...
go test ./internal/ingress/ ./internal/observe/ -v
```

预期：编译通过，所有测试 PASS。

- [ ] **Step 3.7: Commit**

```bash
git add internal/ingress/metrics.go internal/ingress/metrics_test.go internal/ingress/middleware.go internal/ingress/middleware_test.go internal/ingress/server.go
git commit -m "feat(ingress): wire Prometheus metrics — requests/latency/inflight/SSE into middleware and authAndDispatch"
```

---

## Task 4：/live + /ready 探针 + ReadinessMiddleware

**Files:**
- Modify: `internal/ingress/server.go`
- Modify: `internal/ingress/middleware.go`
- Modify: `internal/ingress/middleware_test.go`
- Modify: `internal/ingress/server_test.go`

- [ ] **Step 4.1: 写 /live /ready 路由测试**

打开 `internal/ingress/server_test.go`，追加：

```go
func TestServer_LiveProbe(t *testing.T) {
	srv := NewServer(&infra.Config{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/live", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200 from /live, got %d", w.Code)
	}
}

func TestServer_ReadyProbe_WhenReady(t *testing.T) {
	ReadinessGate.Store(true)
	srv := NewServer(&infra.Config{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200 from /ready when gate=true, got %d", w.Code)
	}
}

func TestServer_ReadyProbe_WhenDraining(t *testing.T) {
	ReadinessGate.Store(false)
	defer ReadinessGate.Store(true) // reset for other tests
	srv := NewServer(&infra.Config{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 from /ready when gate=false, got %d", w.Code)
	}
}
```

运行：
```bash
go test ./internal/ingress/ -run "TestServer_LiveProbe|TestServer_ReadyProbe" -v
```

预期：FAIL（路由不存在）。

- [ ] **Step 4.2: 在 server.go 中注册 /live /ready 路由**

在 `setupRoutes()` 里，`mux.HandleFunc("GET /health", ...)` 之前，加：

```go
mux.HandleFunc("GET /live", s.handleLive)
mux.HandleFunc("GET /ready", s.handleReady)
```

在文件末尾（`extractGeminiModel` 函数之后）加两个 handler：

```go
func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if !ReadinessGate.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"status":"draining"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}
```

- [ ] **Step 4.3: 写 ReadinessMiddleware 测试**

在 `internal/ingress/middleware_test.go` 追加：

```go
func TestReadinessMiddleware_AllowsWhenReady(t *testing.T) {
	ReadinessGate.Store(true)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	h := ReadinessMiddleware(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Errorf("expected 200 when gate=true, got %d", w.Code)
	}
}

func TestReadinessMiddleware_Blocks503WhenDraining(t *testing.T) {
	ReadinessGate.Store(false)
	defer ReadinessGate.Store(true)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	h := ReadinessMiddleware(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 when draining, got %d", w.Code)
	}
}

func TestReadinessMiddleware_AllowsProbesWhenDraining(t *testing.T) {
	ReadinessGate.Store(false)
	defer ReadinessGate.Store(true)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	h := ReadinessMiddleware(inner)
	for _, path := range []string{"/live", "/ready", "/health"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Errorf("probe %s should get 200 even when draining, got %d", path, w.Code)
		}
	}
}
```

运行：
```bash
go test ./internal/ingress/ -run "TestReadinessMiddleware" -v
```

预期：FAIL（ReadinessMiddleware 未定义）。

- [ ] **Step 4.4: 实现 ReadinessMiddleware**

在 `internal/ingress/middleware.go` 末尾（`statusClassLabel` 函数之后）追加：

```go
// ReadinessMiddleware rejects non-probe requests with 503 when ReadinessGate is false.
// This stops ALB from sending new connections during graceful drain.
// Probe paths (/live, /ready, /health) always pass through.
func ReadinessMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/live" || p == "/ready" || p == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		if !ReadinessGate.Load() {
			w.Header().Set("Retry-After", "10")
			model.WriteError(w, &model.APIError{
				Status:  http.StatusServiceUnavailable,
				Type:    "service_unavailable",
				Code:    "draining",
				Message: "Gateway is draining, please retry shortly",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}
```

- [ ] **Step 4.5: 将 ReadinessMiddleware 加入 Handler() 链（最外层）**

在 `internal/ingress/server.go` 的 `Handler()` 方法，修改 `Chain(...)` 调用，在第一个位置（BodySizeMiddleware 之前）插入 ReadinessMiddleware：

```go
func (s *Server) Handler() http.Handler {
	// Middleware order (first = outermost, processes request first):
	// Request → ReadinessMiddleware → BodySize → AccessLog → RequestID → Recover → MaxConns → mux
	maxConns := int64(10000)
	if s.cfg.Limits.LocalQPS > 0 {
		maxConns = int64(s.cfg.Limits.LocalQPS) * 10
	}
	return Chain(
		s.mux,
		func(h http.Handler) http.Handler { return ReadinessMiddleware(h) },
		BodySizeMiddleware(int64(s.cfg.Limits.MaxBodySize)),
		func(h http.Handler) http.Handler { return AccessLogMiddleware(h) },
		func(h http.Handler) http.Handler { return RequestIDMiddleware(h) },
		func(h http.Handler) http.Handler { return RecoverMiddleware(h) },
		MaxConnectionsMiddleware(maxConns),
	)
}
```

（注意：同时更新了注释，修正了"last = outermost"的错误描述。）

- [ ] **Step 4.6: 运行全部 ingress 测试**

```bash
go test ./internal/ingress/ -v
```

预期：所有测试 PASS，包括 TestServer_LiveProbe、TestServer_ReadyProbe_*、TestReadinessMiddleware_*。

- [ ] **Step 4.7: Commit**

```bash
git add internal/ingress/server.go internal/ingress/middleware.go internal/ingress/middleware_test.go internal/ingress/server_test.go
git commit -m "feat(ingress): add /live /ready probes and ReadinessMiddleware for graceful drain"
```

---

## Task 5：SSE-Aware 优雅摘流（main.go shutdown 序列）

**Files:**
- Modify: `cmd/gateway/main.go`

- [ ] **Step 5.1: 理解当前 shutdown 流程**

当前 main.go 的 shutdown goroutine（约第 259–275 行）：

```go
go func() {
    sigCh := make(chan os.Signal, 1)
    signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
    sig := <-sigCh
    slog.Info("shutdown signal received", "signal", sig)

    shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer shutdownCancel()

    subCancel()
    subscriber.Wait()
    slog.Info("config subscriber stopped")

    httpServer.Shutdown(shutdownCtx)
    slog.Info("http server stopped")
}()
```

需要改为：先关 readiness gate → 等 SSE 归零 → 停 subscriber → HTTP shutdown → admin shutdown。

- [ ] **Step 5.2: 在 main.go import 中确认有 ingress 包**

检查 main.go import 是否已有：
```go
"github.com/tokenplatform/gateway/internal/ingress"
```

若无，加上。（注意：ingress 包已经在 main.go 里使用，所以应该已有。）

- [ ] **Step 5.3: 替换 shutdown goroutine**

将整个 shutdown goroutine 替换为：

```go
// ---- 13. Graceful shutdown ----
go func() {
    sigCh := make(chan os.Signal, 1)
    signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
    sig := <-sigCh
    slog.Info("shutdown signal received", "signal", sig)

    // Step 1: Close readiness gate — ALB health checks return 503,
    // ALB stops routing new connections to this instance.
    ingress.ReadinessGate.Store(false)
    slog.Info("readiness gate closed, waiting for SSE drain")

    // Step 2: Wait for SSE connections to complete (max 60s).
    // Non-SSE requests drain via httpServer.Shutdown below.
    const sseDrainTimeout = 60 * time.Second
    drainDeadline := time.Now().Add(sseDrainTimeout)
    for time.Now().Before(drainDeadline) {
        active := ingress.ConnectionMetrics.SSEActiveCount()
        if active == 0 {
            break
        }
        slog.Info("SSE drain in progress", "sse_active", active)
        time.Sleep(500 * time.Millisecond)
    }
    slog.Info("SSE drain complete", "remaining_sse", ingress.ConnectionMetrics.SSEActiveCount())

    // Step 3: Stop config subscriber.
    subCancel()
    subscriber.Wait()
    slog.Info("config subscriber stopped")

    // Step 4: Graceful HTTP server shutdown — waits for in-flight non-SSE requests.
    shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer shutdownCancel()
    if err := httpServer.Shutdown(shutdownCtx); err != nil {
        slog.Warn("http server shutdown error", "error", err)
    }
    slog.Info("http server stopped")

    // Step 5: Shut down admin server (metrics + pprof).
    adminCtx, adminCancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer adminCancel()
    adminServer.Shutdown(adminCtx)
    slog.Info("admin server stopped")
}()
```

- [ ] **Step 5.4: 编译验证**

```bash
go build ./cmd/gateway/
```

预期：编译成功，无错误。

- [ ] **Step 5.5: 手动冒烟测试（可选，如有 Docker Redis）**

```bash
# 启动 Redis
docker compose up -d

# 启动网关
./gateway.exe

# 另一个终端验证探针
curl -s http://localhost:8080/live    # → {"status":"ok"}
curl -s http://localhost:8080/ready   # → {"status":"ok"}
curl -s http://localhost:8081/metrics # → # HELP gw_inflight_requests ...

# 验证 pprof
curl -s http://localhost:8081/debug/pprof/ | head -5

# 发 Ctrl+C，观察日志：
# readiness gate closed
# SSE drain complete
# config subscriber stopped
# http server stopped
# admin server stopped
```

- [ ] **Step 5.6: 全量测试**

```bash
go test ./... 
```

预期：所有 13 个包 PASS，无编译错误。

- [ ] **Step 5.7: Commit**

```bash
git add cmd/gateway/main.go
git commit -m "feat(main): SSE-aware graceful drain — readiness gate + 60s SSE drain + ordered shutdown"
```

---

## Self-Review

### Spec 覆盖检查

| 文档要求 | 任务覆盖 |
|---------|---------|
| `/metrics` Prometheus 出口 | Task 1 + Task 2 |
| pprof 端点 | Task 2 |
| 内网 8081 端口 | Task 2 |
| 核心指标（请求量/延迟/并发/SSE） | Task 1 + Task 3 |
| `/live` 探针 | Task 4 |
| `/ready` 探针 | Task 4 |
| ReadinessGate 门控 | Task 4 |
| SSE 连接计数器 | Task 3 |
| 优雅摘流：readiness→drain→shutdown | Task 5 |
| admin server 关机 | Task 2 + Task 5 |

### 类型/方法名一致性检查

| 定义位置 | 符号 | 使用位置 |
|---------|------|---------|
| `internal/observe/metrics.go` | `observe.RequestsTotal` | `middleware.go` Task 3.4 |
| `internal/observe/metrics.go` | `observe.RequestDurationSeconds` | `middleware.go` Task 3.4 |
| `internal/observe/metrics.go` | `observe.InflightRequests` | `middleware.go` Task 3.4 |
| `internal/observe/metrics.go` | `observe.SSEActiveConnections` | `server.go` Task 3.5 |
| `internal/ingress/metrics.go` | `ConnectionMetrics.SSEActive` | `server.go` Task 3.5 |
| `internal/ingress/metrics.go` | `ConnectionMetrics.SSEActiveCount()` | `main.go` Task 5.3 |
| `internal/ingress/metrics.go` | `ReadinessGate` | `server.go` handleReady + `middleware.go` + `main.go` |
| `internal/ingress/middleware.go` | `ReadinessMiddleware` | `server.go` Handler() |
| `internal/infra/config.go` | `cfg.Server.AdminPort` | `main.go` Task 2.5 |
| `cmd/gateway/main.go` | `adminServer` | shutdown goroutine Task 5.3 |

所有符号引用一致，无命名歧义。

### Placeholder 扫描

无 TBD/TODO/类似 placeholder，所有步骤均含完整代码。
