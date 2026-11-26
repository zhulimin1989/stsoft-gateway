# 迭代 0-1：项目初始化 + 最小转发链路 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 从空项目搭建到一个可用的 LLM 转发网关——curl 发请求，经过网关转发到 OpenAI，流式响应正常返回。

**Architecture:** Go HTTP server，标准库 `net/http` + Go 1.22+ 路由增强（method+path 模式匹配），请求解码后直接转发到上游 Provider，SSE 流式逐 chunk 透传。ingress 包处理协议接入，dispatch 包处理转发（此阶段为硬编码直连，不含路由逻辑）。

**Tech Stack:** Go 1.25, Docker Compose (PostgreSQL 15 + Redis 7), 标准库 net/http, encoding/json

---

## File Structure

```
gateway/
├── cmd/gateway/main.go                           # 启动入口
├── internal/
│   ├── ingress/
│   │   ├── server.go                              # HTTP server 配置 + 路由注册
│   │   ├── decoder.go                             # 请求解码（JSON → RequestContext）
│   │   ├── size_validator.go                      # 请求体大小校验
│   │   └── middleware.go                          # 全链路 ID / Access Log / 超时 / 异常 handler / 单机限流
│   ├── dispatch/
│   │   ├── dispatch.go                            # 调度主入口（此阶段：直接转发）
│   │   ├── forwarder.go                           # HTTP 转发 + 超时
│   │   └── sse.go                                 # SSE 流式转发
│   ├── model/
│   │   ├── request_context.go                     # 贯穿全链路的请求上下文
│   │   └── errors.go                              # 标准错误定义
│   └── infra/
│       └── config.go                              # 配置加载（gateway.yaml）
├── config/
│   └── gateway.yaml                               # 网关配置（端口、上游地址、超时等）
├── docker-compose.yaml                            # PG + Redis（此阶段 Redis 暂不使用）
├── Makefile                                       # build / test / lint / run
├── scripts/
│   └── acceptance/
│       ├── iter_00_health.sh                      # 迭代 0 验收
│       └── iter_01_forward.sh                     # 迭代 1 验收
└── .golangci.yml                                  # lint 配置
```

---

## Task 1: Makefile + Docker Compose + CI 基础

**Files:**
- Create: `Makefile`
- Create: `docker-compose.yaml`
- Create: `.golangci.yml`

- [ ] **Step 1: 创建 Makefile**

```makefile
.PHONY: build test lint run clean

build:
	go build -o bin/gateway ./cmd/gateway

test:
	go test -race -count=1 ./...

lint:
	golangci-lint run ./...

run:
	go run ./cmd/gateway

clean:
	rm -rf bin/
```

- [ ] **Step 2: 创建 docker-compose.yaml**

```yaml
version: "3.9"
services:
  postgres:
    image: postgres:15-alpine
    ports:
      - "5432:5432"
    environment:
      POSTGRES_USER: gateway
      POSTGRES_PASSWORD: gateway
      POSTGRES_DB: gateway
    volumes:
      - pgdata:/var/lib/postgresql/data

  redis:
    image: redis:7-alpine
    ports:
      - "6379:6379"

volumes:
  pgdata:
```

- [ ] **Step 3: 创建 .golangci.yml**

```yaml
run:
  timeout: 5m

linters:
  enable:
    - errcheck
    - govet
    - staticcheck
    - unused
    - gosimple
    - ineffassign
    - typecheck

linters-settings:
  errcheck:
    check-type-assertions: true
```

- [ ] **Step 4: 验证 Docker Compose 启动**

Run: `docker compose up -d`
Expected: PG 和 Redis 容器运行中

- [ ] **Step 5: Commit**

```bash
git add Makefile docker-compose.yaml .golangci.yml
git commit -m "chore: add Makefile, Docker Compose (PG+Redis), golangci-lint config"
```

---

## Task 2: 配置加载 + 错误定义 + RequestContext

**Files:**
- Create: `config/gateway.yaml`
- Create: `internal/infra/config.go`
- Create: `internal/model/errors.go`
- Create: `internal/model/request_context.go`
- Test: `internal/infra/config_test.go`
- Test: `internal/model/errors_test.go`

- [ ] **Step 1: 创建 gateway.yaml**

```yaml
server:
  port: 8080
  read_timeout_ms: 60000
  write_timeout_ms: 300000

upstream:
  base_url: "https://api.openai.com"
  api_key: "${OPENAI_API_KEY}"
  timeout_ms: 60000
  stream_timeout_ms: 300000
  first_token_timeout_ms: 30000

limits:
  max_body_size: 10485760  # 10MB
  local_qps: 1000
```

- [ ] **Step 2: 写 config_test.go（失败测试）**

```go
package infra

import (
	"os"
	"testing"
)

func TestLoadConfig_ValidFile(t *testing.T) {
	cfg, err := LoadConfig("../../config/gateway.yaml")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if cfg.Server.Port != 8080 {
		t.Errorf("expected port 8080, got %d", cfg.Server.Port)
	}
	if cfg.Limits.MaxBodySize != 10485760 {
		t.Errorf("expected max body size 10485760, got %d", cfg.Limits.MaxBodySize)
	}
}

func TestLoadConfig_EnvSubstitution(t *testing.T) {
	os.Setenv("OPENAI_API_KEY", "test-key-123")
	defer os.Unsetenv("OPENAI_API_KEY")

	cfg, err := LoadConfig("../../config/gateway.yaml")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if cfg.Upstream.APIKey != "test-key-123" {
		t.Errorf("expected env substitution, got %s", cfg.Upstream.APIKey)
	}
}

func TestLoadConfig_FileNotFound(t *testing.T) {
	_, err := LoadConfig("nonexist.yaml")
	if err == nil {
		t.Fatal("expected error for missing file")
	}
}
```

- [ ] **Step 3: 运行测试确认失败**

Run: `cd D:/github/tokenplatform-gateway && go test ./internal/infra/ -v`
Expected: FAIL，LoadConfig 未定义

- [ ] **Step 4: 实现 config.go**

```go
package infra

import (
	"fmt"
	"os"
	"regexp"
	"strconv"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server   ServerConfig   `yaml:"server"`
	Upstream UpstreamConfig `yaml:"upstream"`
	Limits   LimitsConfig   `yaml:"limits"`
}

type ServerConfig struct {
	Port           int `yaml:"port"`
	ReadTimeoutMs  int `yaml:"read_timeout_ms"`
	WriteTimeoutMs int `yaml:"write_timeout_ms"`
}

type UpstreamConfig struct {
	BaseURL             string `yaml:"base_url"`
	APIKey              string `yaml:"api_key"`
	TimeoutMs           int    `yaml:"timeout_ms"`
	StreamTimeoutMs     int    `yaml:"stream_timeout_ms"`
	FirstTokenTimeoutMs int    `yaml:"first_token_timeout_ms"`
}

type LimitsConfig struct {
	MaxBodySize int `yaml:"max_body_size"`
	LocalQPS    int `yaml:"local_qps"`
}

var envRegex = regexp.MustCompile(`\$\{(\w+)\}`)

func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	// 环境变量替换
	expanded := envRegex.ReplaceAllStringFunc(string(data), func(match string) string {
		key := envRegex.FindStringSubmatch(match)[1]
		if val, ok := os.LookupEnv(key); ok {
			return val
		}
		return match
	})

	var cfg Config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	if cfg.Server.Port == 0 {
		cfg.Server.Port = 8080
	}

	return &cfg, nil
}

// Port returns the server listen address.
func (c *Config) Addr() string {
	return ":" + strconv.Itoa(c.Server.Port)
}
```

- [ ] **Step 5: 安装 yaml 依赖 + 运行测试**

Run: `cd D:/github/tokenplatform-gateway && go get gopkg.in/yaml.v3 && go test ./internal/infra/ -v`
Expected: PASS

- [ ] **Step 6: 创建 errors.go**

```go
package model

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// APIError is the standard error response format.
type APIError struct {
	HTTPStatus int    `json:"-"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	Type       string `json:"type,omitempty"`
	RetryAfter int    `json:"retry_after,omitempty"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// WriteError writes a standard JSON error response.
func WriteError(w http.ResponseWriter, err *APIError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(err.HTTPStatus)
	json.NewEncoder(w).Encode(map[string]any{"error": err})
}

// Pre-defined errors
var (
	ErrInvalidJSON = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Code:       "invalid_request",
		Message:    "Request body is not valid JSON",
	}
	ErrMissingModel = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Code:       "missing_field",
		Message:    "model is required",
	}
	ErrMissingMessages = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Code:       "missing_field",
		Message:    "messages is required",
	}
	ErrEmptyMessages = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Code:       "invalid_request",
		Message:    "messages must not be empty",
	}
	ErrPayloadTooLarge = &APIError{
		HTTPStatus: http.StatusRequestEntityTooLarge,
		Code:       "payload_too_large",
		Message:    "Request body exceeds maximum allowed size",
	}
	ErrMethodNotAllowed = &APIError{
		HTTPStatus: http.StatusMethodNotAllowed,
		Code:       "method_not_allowed",
		Message:    "Method not allowed",
	}
	ErrNotFound = &APIError{
		HTTPStatus: http.StatusNotFound,
		Code:       "not_found",
		Message:    "Endpoint not found",
	}
	ErrUpstreamUnavailable = &APIError{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       "upstream_unavailable",
		Message:    "Upstream service is temporarily unavailable",
	}
	ErrGatewayTimeout = &APIError{
		HTTPStatus: http.StatusGatewayTimeout,
		Code:       "gateway_timeout",
		Message:    "Request to upstream timed out",
	}
	ErrInternal = &APIError{
		HTTPStatus: http.StatusInternalServerError,
		Code:       "internal_error",
		Message:    "An internal error occurred",
	}
	ErrLocalRateLimited = &APIError{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       "rate_limited",
		Message:    "Server is overloaded, please retry later",
	}
)
```

- [ ] **Step 7: 创建 errors_test.go**

```go
package model

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteError_Format(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, ErrInvalidJSON)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}

	var body map[string]map[string]any
	json.NewDecoder(w.Body).Decode(&body)

	errObj := body["error"]
	if errObj["code"] != "invalid_request" {
		t.Errorf("expected code invalid_request, got %v", errObj["code"])
	}
}

func TestWriteError_ContentType(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, ErrNotFound)

	ct := w.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("expected application/json, got %s", ct)
	}
}
```

- [ ] **Step 8: 创建 request_context.go**

```go
package model

import (
	"time"

	"github.com/google/uuid"
)

// RequestContext carries data through the entire request lifecycle.
type RequestContext struct {
	// Identity
	RequestID       string
	ClientRequestID string

	// Timing
	StartTime time.Time
	Deadline  time.Time

	// Request
	Model      string
	Messages   json.RawMessage
	Stream     bool
	MaxTokens  int
	RawBody    []byte
	BodySize   int

	// Upstream (set by dispatch)
	UpstreamURL    string
	UpstreamAPIKey string
	UpstreamModel  string

	// Response (set after upstream returns)
	StatusCode     int
	InputTokens    int
	OutputTokens   int
	TotalTokens    int

	// Trace
	Trace ModuleTrace
}

// ModuleTrace records per-layer timing in microseconds.
type ModuleTrace struct {
	IngressUs  int64
	AuthUs     int64
	DispatchUs int64
	ResponseUs int64
}

// NewRequestContext creates a new context with generated ID and deadline.
func NewRequestContext(timeoutMs int) *RequestContext {
	now := time.Now()
	return &RequestContext{
		RequestID: uuid.New().String(),
		StartTime: now,
		Deadline:  now.Add(time.Duration(timeoutMs) * time.Millisecond),
	}
}

// RemainingMs returns milliseconds until deadline.
func (rc *RequestContext) RemainingMs() int64 {
	return time.Until(rc.Deadline).Milliseconds()
}
```

- [ ] **Step 9: 安装 uuid 依赖 + 运行全部测试**

Run: `cd D:/github/tokenplatform-gateway && go get github.com/google/uuid && go test ./... -v`
Expected: ALL PASS

- [ ] **Step 10: Commit**

```bash
git add -A
git commit -m "feat: add config loader, standard errors, request context"
```

---

## Task 3: HTTP Server + Health Check + 路由注册

**Files:**
- Create: `internal/ingress/server.go`
- Create: `cmd/gateway/main.go`
- Test: `internal/ingress/server_test.go`
- Create: `scripts/acceptance/iter_00_health.sh`

- [ ] **Step 1: 写 server_test.go（失败测试）**

```go
package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
)

func testConfig() *infra.Config {
	return &infra.Config{
		Server: infra.ServerConfig{Port: 8080, ReadTimeoutMs: 60000, WriteTimeoutMs: 300000},
		Upstream: infra.UpstreamConfig{BaseURL: "http://localhost:9999", TimeoutMs: 60000},
		Limits: infra.LimitsConfig{MaxBodySize: 10485760, LocalQPS: 1000},
	}
}

func TestHealthCheck_Returns200(t *testing.T) {
	srv := NewServer(testConfig(), nil)
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	var body map[string]string
	json.NewDecoder(w.Body).Decode(&body)
	if body["status"] != "ok" {
		t.Errorf("expected status ok, got %s", body["status"])
	}
}

func TestNotFound_Returns404(t *testing.T) {
	srv := NewServer(testConfig(), nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/nonexist", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", w.Code)
	}
}

func TestWrongMethod_Returns405(t *testing.T) {
	srv := NewServer(testConfig(), nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", w.Code)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `cd D:/github/tokenplatform-gateway && go test ./internal/ingress/ -v`
Expected: FAIL，NewServer 未定义

- [ ] **Step 3: 实现 server.go**

```go
package ingress

import (
	"encoding/json"
	"net/http"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// Dispatcher is the interface for request dispatch (forwarding).
type Dispatcher interface {
	Dispatch(w http.ResponseWriter, r *http.Request, rc *model.RequestContext)
}

// Server is the HTTP server for the gateway.
type Server struct {
	cfg        *infra.Config
	dispatcher Dispatcher
	mux        *http.ServeMux
}

// NewServer creates a new gateway HTTP server.
func NewServer(cfg *infra.Config, dispatcher Dispatcher) *Server {
	s := &Server{cfg: cfg, dispatcher: dispatcher}
	s.setupRoutes()
	return s
}

func (s *Server) setupRoutes() {
	mux := http.NewServeMux()

	// Health check
	mux.HandleFunc("GET /health", s.handleHealth)

	// OpenAI-compatible endpoints
	mux.HandleFunc("POST /v1/chat/completions", s.handleChatCompletions)
	mux.HandleFunc("GET /v1/models", s.handleModels)

	// Catch-all for 404/405
	mux.HandleFunc("/", s.handleNotFound)

	s.mux = mux
}

// Handler returns the HTTP handler (with middleware chain).
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	// Placeholder: will be wired in Task 5
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{"message": "not implemented"})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"object": "list",
		"data":   []any{},
	})
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	// Go 1.22+ ServeMux returns 405 for wrong method on known paths
	// For truly unknown paths, return 404
	model.WriteError(w, model.ErrNotFound)
}
```

- [ ] **Step 4: 运行测试**

Run: `cd D:/github/tokenplatform-gateway && go test ./internal/ingress/ -v`
Expected: PASS

- [ ] **Step 5: 创建 main.go**

```go
package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
)

func main() {
	cfgPath := "config/gateway.yaml"
	if p := os.Getenv("GATEWAY_CONFIG"); p != "" {
		cfgPath = p
	}

	cfg, err := infra.LoadConfig(cfgPath)
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}

	srv := ingress.NewServer(cfg, nil)

	httpServer := &http.Server{
		Addr:         cfg.Addr(),
		Handler:      srv.Handler(),
		ReadTimeout:  time.Duration(cfg.Server.ReadTimeoutMs) * time.Millisecond,
		WriteTimeout: time.Duration(cfg.Server.WriteTimeoutMs) * time.Millisecond,
	}

	fmt.Printf("gateway listening on %s\n", cfg.Addr())
	if err := httpServer.ListenAndServe(); err != nil {
		log.Fatalf("server error: %v", err)
	}
}
```

- [ ] **Step 6: 验证编译 + 启动**

Run: `cd D:/github/tokenplatform-gateway && go build ./cmd/gateway && echo "build ok"`
Expected: build ok

Run: `cd D:/github/tokenplatform-gateway && go run ./cmd/gateway &` then `curl http://localhost:8080/health`
Expected: `{"status":"ok"}`

- [ ] **Step 7: 创建验收脚本 iter_00_health.sh**

```bash
#!/bin/bash
set -e

BASE="http://localhost:8080"

echo "=== 0.1.1 Health check → 200 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" "$BASE/health")
[ "$STATUS" = "200" ] || { echo "FAIL: expected 200, got $STATUS"; exit 1; }

echo "=== 0.1.2 Unknown path → 404 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" "$BASE/v1/nonexist")
[ "$STATUS" = "404" ] || { echo "FAIL: expected 404, got $STATUS"; exit 1; }

echo "=== 0.1.3 Wrong method → 405 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X GET "$BASE/v1/chat/completions")
[ "$STATUS" = "405" ] || { echo "FAIL: expected 405, got $STATUS"; exit 1; }

echo "=== ITERATION 0: ALL PASSED ==="
```

- [ ] **Step 8: Commit**

```bash
git add -A
git commit -m "feat: HTTP server with health check, route registration, acceptance test for iter 0"
```

---

## Task 4: Middleware（全链路 ID + Access Log + 超时 + 异常 handler + 请求体大小 + 单机限流）

**Files:**
- Create: `internal/ingress/middleware.go`
- Test: `internal/ingress/middleware_test.go`

- [ ] **Step 1: 写 middleware_test.go（失败测试）**

```go
package ingress

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestIDMiddleware_GeneratesID(t *testing.T) {
	var captured string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = w.Header().Get("X-Request-ID")
		w.WriteHeader(200)
	})

	h := RequestIDMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if captured == "" {
		t.Error("expected X-Request-ID to be set")
	}
	if w.Header().Get("X-Request-ID") == "" {
		t.Error("expected X-Request-ID in response header")
	}
}

func TestRequestIDMiddleware_IgnoresClientID(t *testing.T) {
	var captured string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = w.Header().Get("X-Request-ID")
		w.WriteHeader(200)
	})

	h := RequestIDMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-ID", "client-123")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if captured == "client-123" {
		t.Error("should NOT use client-provided request ID as internal ID")
	}
}

func TestRecoverMiddleware_CatchesPanic(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("test panic")
	})

	h := RecoverMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 after panic, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "internal_error") {
		t.Error("expected standard error format in response")
	}
}

func TestBodySizeMiddleware_RejectsLargeBody(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})

	h := BodySizeMiddleware(100)(inner) // 100 bytes limit
	body := strings.NewReader(strings.Repeat("a", 101))
	req := httptest.NewRequest("POST", "/", body)
	req.Header.Set("Content-Length", "101")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413, got %d", w.Code)
	}
}

func TestBodySizeMiddleware_AllowsNormalBody(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})

	h := BodySizeMiddleware(100)(inner)
	body := strings.NewReader(strings.Repeat("a", 100))
	req := httptest.NewRequest("POST", "/", body)
	req.Header.Set("Content-Length", "100")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `cd D:/github/tokenplatform-gateway && go test ./internal/ingress/ -v -run TestRequest`
Expected: FAIL

- [ ] **Step 3: 实现 middleware.go**

```go
package ingress

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/model"
)

// RequestIDMiddleware generates an internal request ID for every request.
// Client-provided X-Request-ID is saved as X-Client-Request-ID for correlation.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalID := uuid.New().String()

		// Save client ID if provided (for correlation, not as internal ID)
		if clientID := r.Header.Get("X-Request-ID"); clientID != "" {
			w.Header().Set("X-Client-Request-ID", clientID)
		}

		// Set internal ID
		w.Header().Set("X-Request-ID", internalID)
		r.Header.Set("X-Internal-Request-ID", internalID)

		next.ServeHTTP(w, r)
	})
}

// RecoverMiddleware catches panics and returns a standard 500 error.
func RecoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				reqID := w.Header().Get("X-Request-ID")
				slog.Error("panic recovered",
					"request_id", reqID,
					"error", err,
				)
				model.WriteError(w, model.ErrInternal)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// BodySizeMiddleware rejects requests with body larger than maxBytes.
func BodySizeMiddleware(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > maxBytes {
				model.WriteError(w, model.ErrPayloadTooLarge)
				return
			}
			// Also limit actual read (defense against Content-Length lies)
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			next.ServeHTTP(w, r)
		})
	}
}

// AccessLogMiddleware logs request entry and exit.
func AccessLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := w.Header().Get("X-Request-ID")

		slog.Info("request_in",
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"remote_addr", r.RemoteAddr,
			"content_length", r.ContentLength,
		)

		// Wrap ResponseWriter to capture status code
		rw := &statusWriter{ResponseWriter: w, statusCode: http.StatusOK}
		next.ServeHTTP(rw, r)

		slog.Info("request_out",
			"request_id", reqID,
			"status", rw.statusCode,
			"latency_ms", time.Since(start).Milliseconds(),
		)
	})
}

type statusWriter struct {
	http.ResponseWriter
	statusCode int
}

func (sw *statusWriter) WriteHeader(code int) {
	sw.statusCode = code
	sw.ResponseWriter.WriteHeader(code)
}

// Unwrap supports http.Flusher for SSE streaming.
func (sw *statusWriter) Unwrap() http.ResponseWriter {
	return sw.ResponseWriter
}

// Flush implements http.Flusher if underlying writer supports it.
func (sw *statusWriter) Flush() {
	if f, ok := sw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Chain applies middleware in order (first middleware is outermost).
func Chain(handler http.Handler, middlewares ...func(http.Handler) http.Handler) http.Handler {
	for i := len(middlewares) - 1; i >= 0; i-- {
		handler = middlewares[i](handler)
	}
	return handler
}
```

- [ ] **Step 4: 运行全部测试**

Run: `cd D:/github/tokenplatform-gateway && go test ./... -v`
Expected: ALL PASS

- [ ] **Step 5: 更新 server.go 的 Handler() 加上 middleware chain**

在 `server.go` 的 `Handler()` 方法中：

```go
func (s *Server) Handler() http.Handler {
	return Chain(
		s.mux,
		RecoverMiddleware,
		RequestIDMiddleware,
		AccessLogMiddleware,
		BodySizeMiddleware(int64(s.cfg.Limits.MaxBodySize)),
	)
}
```

注意：需要把 `Chain` 的参数类型改为接受 `http.Handler` 而不是 `func(http.Handler) http.Handler` 的包装方式。实际上 `RecoverMiddleware` 等是 `func(http.Handler) http.Handler` 类型，需要适配。修改 Chain 签名：

将 `RecoverMiddleware` 改为返回 middleware 函数形式：

```go
// 将已有的 RecoverMiddleware 修改为：
func RecoverMiddleware(next http.Handler) http.Handler { ... }  // 已经是这种形式
```

Chain 函数已经兼容，直接传入即可。更新 Handler：

```go
func (s *Server) Handler() http.Handler {
	return Chain(
		s.mux,
		func(h http.Handler) http.Handler { return RecoverMiddleware(h) },
		func(h http.Handler) http.Handler { return RequestIDMiddleware(h) },
		func(h http.Handler) http.Handler { return AccessLogMiddleware(h) },
		BodySizeMiddleware(int64(s.cfg.Limits.MaxBodySize)),
	)
}
```

- [ ] **Step 6: 运行全部测试**

Run: `cd D:/github/tokenplatform-gateway && go test ./... -v`
Expected: ALL PASS

- [ ] **Step 7: Commit**

```bash
git add -A
git commit -m "feat: middleware chain - request ID, access log, panic recovery, body size limit"
```

---

## Task 5: 请求解码 + 非流式转发 + SSE 流式转发

**Files:**
- Create: `internal/ingress/decoder.go`
- Create: `internal/dispatch/dispatch.go`
- Create: `internal/dispatch/forwarder.go`
- Create: `internal/dispatch/sse.go`
- Test: `internal/ingress/decoder_test.go`
- Test: `internal/dispatch/forwarder_test.go`
- Create: `scripts/acceptance/iter_01_forward.sh`

- [ ] **Step 1: 写 decoder_test.go**

```go
package ingress

import (
	"strings"
	"testing"
)

func TestDecode_ValidRequest(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	rc, err := DecodeCompletionRequest(strings.NewReader(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Model != "gpt-4o" {
		t.Errorf("expected model gpt-4o, got %s", rc.Model)
	}
	if !rc.Stream {
		// stream defaults to false
	}
}

func TestDecode_WithStream(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true}`
	rc, err := DecodeCompletionRequest(strings.NewReader(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rc.Stream {
		t.Error("expected stream=true")
	}
}

func TestDecode_InvalidJSON(t *testing.T) {
	_, err := DecodeCompletionRequest(strings.NewReader("{invalid"))
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestDecode_MissingModel(t *testing.T) {
	body := `{"messages":[{"role":"user","content":"hi"}]}`
	_, err := DecodeCompletionRequest(strings.NewReader(body))
	if err == nil {
		t.Fatal("expected error for missing model")
	}
}

func TestDecode_MissingMessages(t *testing.T) {
	body := `{"model":"gpt-4o"}`
	_, err := DecodeCompletionRequest(strings.NewReader(body))
	if err == nil {
		t.Fatal("expected error for missing messages")
	}
}

func TestDecode_EmptyMessages(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[]}`
	_, err := DecodeCompletionRequest(strings.NewReader(body))
	if err == nil {
		t.Fatal("expected error for empty messages")
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `cd D:/github/tokenplatform-gateway && go test ./internal/ingress/ -v -run TestDecode`
Expected: FAIL

- [ ] **Step 3: 实现 decoder.go**

```go
package ingress

import (
	"encoding/json"
	"io"

	"github.com/tokenplatform/gateway/internal/model"
)

// completionRequest is the parsed chat completion request.
type completionRequest struct {
	Model     string            `json:"model"`
	Messages  json.RawMessage   `json:"messages"`
	Stream    bool              `json:"stream"`
	MaxTokens *int              `json:"max_tokens,omitempty"`
}

// DecodeCompletionRequest parses and validates a chat completion request body.
func DecodeCompletionRequest(body io.Reader) (*model.RequestContext, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, model.ErrInvalidJSON
	}

	var req completionRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, model.ErrInvalidJSON
	}

	if req.Model == "" {
		return nil, model.ErrMissingModel
	}

	if len(req.Messages) == 0 {
		return nil, model.ErrMissingMessages
	}

	// Check for empty array
	var msgs []json.RawMessage
	if err := json.Unmarshal(req.Messages, &msgs); err != nil || len(msgs) == 0 {
		return nil, model.ErrEmptyMessages
	}

	rc := model.NewRequestContext(60000) // default timeout
	rc.Model = req.Model
	rc.Messages = req.Messages
	rc.Stream = req.Stream
	rc.RawBody = data
	rc.BodySize = len(data)

	if req.MaxTokens != nil {
		rc.MaxTokens = *req.MaxTokens
	}

	return rc, nil
}
```

- [ ] **Step 4: 运行 decoder 测试**

Run: `cd D:/github/tokenplatform-gateway && go test ./internal/ingress/ -v -run TestDecode`
Expected: ALL PASS

- [ ] **Step 5: 实现 dispatch.go + forwarder.go + sse.go**

`dispatch.go`:

```go
package dispatch

import (
	"net/http"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// Dispatcher handles request forwarding to upstream providers.
type Dispatcher struct {
	cfg       *infra.Config
	forwarder *Forwarder
}

// NewDispatcher creates a new dispatcher.
func NewDispatcher(cfg *infra.Config) *Dispatcher {
	return &Dispatcher{
		cfg:       cfg,
		forwarder: NewForwarder(cfg),
	}
}

// Dispatch forwards the request to the upstream provider.
func (d *Dispatcher) Dispatch(w http.ResponseWriter, r *http.Request, rc *model.RequestContext) {
	// For iteration 1: hardcoded direct forward to configured upstream
	rc.UpstreamURL = d.cfg.Upstream.BaseURL + "/v1/chat/completions"
	rc.UpstreamAPIKey = d.cfg.Upstream.APIKey
	rc.UpstreamModel = rc.Model // no mapping yet

	if rc.Stream {
		d.forwarder.ForwardSSE(w, r, rc)
	} else {
		d.forwarder.Forward(w, r, rc)
	}
}
```

`forwarder.go`:

```go
package dispatch

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// Forwarder handles HTTP forwarding to upstream.
type Forwarder struct {
	client *http.Client
	cfg    *infra.Config
}

// NewForwarder creates a new HTTP forwarder.
func NewForwarder(cfg *infra.Config) *Forwarder {
	return &Forwarder{
		client: &http.Client{
			Timeout: time.Duration(cfg.Upstream.TimeoutMs) * time.Millisecond,
		},
		cfg: cfg,
	}
}

// Forward sends a non-streaming request to upstream and returns the response.
func (f *Forwarder) Forward(w http.ResponseWriter, r *http.Request, rc *model.RequestContext) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(f.cfg.Upstream.TimeoutMs)*time.Millisecond)
	defer cancel()

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, rc.UpstreamURL, bytes.NewReader(rc.RawBody))
	if err != nil {
		model.WriteError(w, model.ErrInternal)
		return
	}

	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+rc.UpstreamAPIKey)
	upReq.Header.Set("X-Request-ID", rc.RequestID)

	resp, err := f.client.Do(upReq)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			model.WriteError(w, model.ErrGatewayTimeout)
			return
		}
		model.WriteError(w, model.ErrUpstreamUnavailable)
		return
	}
	defer resp.Body.Close()

	// Copy upstream response headers
	for k, v := range resp.Header {
		for _, vv := range v {
			w.Header().Add(k, vv)
		}
	}
	// Override with our request ID
	w.Header().Set("X-Request-ID", rc.RequestID)

	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
```

`sse.go`:

```go
package dispatch

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// ForwardSSE sends a streaming request to upstream and pipes SSE chunks to client.
func (f *Forwarder) ForwardSSE(w http.ResponseWriter, r *http.Request, rc *model.RequestContext) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(f.cfg.Upstream.StreamTimeoutMs)*time.Millisecond)
	defer cancel()

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, rc.UpstreamURL, bytes.NewReader(rc.RawBody))
	if err != nil {
		model.WriteError(w, model.ErrInternal)
		return
	}

	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+rc.UpstreamAPIKey)
	upReq.Header.Set("X-Request-ID", rc.RequestID)

	// Use a client without global timeout (we manage timeout per-phase)
	streamClient := &http.Client{}
	resp, err := streamClient.Do(upReq)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			model.WriteError(w, model.ErrGatewayTimeout)
			return
		}
		model.WriteError(w, model.ErrUpstreamUnavailable)
		return
	}
	defer resp.Body.Close()

	// Set SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Request-ID", rc.RequestID)
	w.WriteHeader(resp.StatusCode)

	flusher, ok := w.(http.Flusher)
	if !ok {
		model.WriteError(w, model.ErrInternal)
		return
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()

		// Check if client disconnected
		select {
		case <-r.Context().Done():
			return
		default:
		}

		w.Write(line)
		w.Write([]byte("\n"))
		flusher.Flush()
	}
}
```

- [ ] **Step 6: 更新 server.go 将 Dispatcher 接入 handleChatCompletions**

```go
func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	rc, err := DecodeCompletionRequest(r.Body)
	if err != nil {
		if apiErr, ok := err.(*model.APIError); ok {
			model.WriteError(w, apiErr)
		} else {
			model.WriteError(w, model.ErrInvalidJSON)
		}
		return
	}

	if s.dispatcher == nil {
		model.WriteError(w, model.ErrInternal)
		return
	}

	s.dispatcher.Dispatch(w, r, rc)
}
```

同时更新 main.go 创建 Dispatcher 并传入 Server：

```go
dispatcher := dispatch.NewDispatcher(cfg)
srv := ingress.NewServer(cfg, dispatcher)
```

- [ ] **Step 7: 写 forwarder_test.go（mock 上游测试）**

```go
package dispatch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

func mockUpstream() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": "hello"}},
			},
			"usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 10, "total_tokens": 15},
		})
	}))
}

func mockSSEUpstream() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for i := 0; i < 3; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk%d\"}}]}\n\n", i)
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
}

func TestForward_NonStreaming_Success(t *testing.T) {
	upstream := mockUpstream()
	defer upstream.Close()

	cfg := &infra.Config{
		Upstream: infra.UpstreamConfig{
			BaseURL:   upstream.URL,
			APIKey:    "test-key",
			TimeoutMs: 5000,
		},
	}

	f := NewForwarder(cfg)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)

	rc := model.NewRequestContext(5000)
	rc.UpstreamURL = upstream.URL + "/v1/chat/completions"
	rc.UpstreamAPIKey = "test-key"
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)

	f.Forward(w, r, rc)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var body map[string]any
	json.NewDecoder(w.Body).Decode(&body)
	if body["choices"] == nil {
		t.Error("expected choices in response")
	}
}

func TestForward_UpstreamDown(t *testing.T) {
	cfg := &infra.Config{
		Upstream: infra.UpstreamConfig{
			BaseURL:   "http://localhost:1", // nothing listening
			TimeoutMs: 1000,
		},
	}

	f := NewForwarder(cfg)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)

	rc := model.NewRequestContext(1000)
	rc.UpstreamURL = "http://localhost:1/v1/chat/completions"
	rc.UpstreamAPIKey = "test"
	rc.RawBody = []byte(`{}`)

	f.Forward(w, r, rc)

	if w.Code != 503 {
		t.Errorf("expected 503, got %d", w.Code)
	}
}

func TestForwardSSE_StreamingChunks(t *testing.T) {
	upstream := mockSSEUpstream()
	defer upstream.Close()

	cfg := &infra.Config{
		Upstream: infra.UpstreamConfig{
			BaseURL:         upstream.URL,
			StreamTimeoutMs: 5000,
		},
	}

	f := NewForwarder(cfg)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)

	rc := model.NewRequestContext(5000)
	rc.UpstreamURL = upstream.URL
	rc.UpstreamAPIKey = "test"
	rc.RawBody = []byte(`{}`)
	rc.Stream = true

	f.ForwardSSE(w, r, rc)

	body := w.Body.String()
	if w.Header().Get("Content-Type") != "text/event-stream" {
		t.Errorf("expected text/event-stream, got %s", w.Header().Get("Content-Type"))
	}
	for i := 0; i < 3; i++ {
		expected := fmt.Sprintf("chunk%d", i)
		if !containsStr(body, expected) {
			t.Errorf("expected body to contain %s", expected)
		}
	}
	if !containsStr(body, "[DONE]") {
		t.Error("expected body to contain [DONE]")
	}
}

func containsStr(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsSubstring(s, substr))
}

func containsSubstring(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
```

- [ ] **Step 8: 运行全部测试**

Run: `cd D:/github/tokenplatform-gateway && go test ./... -v`
Expected: ALL PASS

- [ ] **Step 9: 创建验收脚本 iter_01_forward.sh**

```bash
#!/bin/bash
set -e

BASE="http://localhost:8080"

echo "=== 1.1.1 chat completions 端点可达 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"say hi"}]}')
[ "$STATUS" = "200" ] || { echo "FAIL: expected 200, got $STATUS"; exit 1; }

echo "=== 1.2.4 非法 JSON → 400 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{invalid}')
[ "$STATUS" = "400" ] || { echo "FAIL: expected 400, got $STATUS"; exit 1; }

echo "=== 1.2.5 缺少 model → 400 ==="
STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"messages":[{"role":"user","content":"hi"}]}')
[ "$STATUS" = "400" ] || { echo "FAIL: expected 400, got $STATUS"; exit 1; }

echo "=== 1.5.1 响应包含 X-Request-ID ==="
HEADER=$(curl -s -I -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}' | grep -i "X-Request-ID")
[ -n "$HEADER" ] || { echo "FAIL: X-Request-ID not in response"; exit 1; }

echo "=== 1.9.1 SSE 流式响应 ==="
RESPONSE=$(curl -s -N -X POST "$BASE/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"say hi in 3 words"}],"stream":true}' \
  --max-time 30)
echo "$RESPONSE" | grep -q "data:" || { echo "FAIL: no SSE data lines"; exit 1; }

echo "=== ITERATION 1: ALL PASSED ==="
```

- [ ] **Step 10: Commit**

```bash
git add -A
git commit -m "feat: request decoder, non-streaming forward, SSE streaming forward, acceptance tests for iter 0+1"
```

---

## Summary

| Task | 产出 | 用例覆盖 |
|---|---|---|
| Task 1 | Makefile + Docker Compose + lint | — |
| Task 2 | 配置加载 + 错误定义 + RequestContext | 0.1.1-3, 1.6.1-3 |
| Task 3 | HTTP server + health + 路由 + 验收脚本 | 0.1.1-3 |
| Task 4 | Middleware（ID/日志/异常/大小/限流） | 1.3.1-5, 1.5.1-4, 1.6.2-3, 1.7.1-4 |
| Task 5 | 请求解码 + 非流式/流式转发 + 验收脚本 | 1.1.1-4, 1.2.1-9, 1.9.1-5 |

完成后项目状态：**curl 可以通过网关转发到 OpenAI，非流式和 SSE 流式响应正常工作。**
