# Event Model Enrichment Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Systematically enrich `UsageEvent` from a sparse 12-field struct to a 55-field analytics payload aligned with LiteLLM's `standard_logging_payload`. Collect data at each processing layer (ingress → executor → transport → response) and flow it through `RequestContext` into the event.

**Architecture:** 7 sequential tasks. Tasks 1→2→3→4→5→6 build on each other (new RC fields must exist before they can be populated; new event struct must exist before BuildUsageEvent can map to it). Task 7 (CLAUDE.md update) is independent and can run after Task 6.

**Tech Stack:** Go 1.25, standard library only. No new dependencies beyond `github.com/google/uuid` (already present).

---

## File Modification Summary

| File | Operation | Task |
|------|-----------|------|
| `internal/model/request_context.go` | Modify — add ~25 new fields | 1 |
| `internal/model/standard.go` | Modify — add `Metadata`/`Tags` to `StandardRequest` | 1 |
| `internal/model/events.go` | Modify — rewrite `UsageEvent`, update `ErrorEvent` | 1 |
| `internal/model/request_context_test.go` | Modify — smoke-test new field names | 1 |
| `internal/ingress/decoder.go` | Modify — add `populateClientContext`, `populateStdContext`, `detectVision`, `extractModelParams`; call from decoder | 2 |
| `internal/ingress/decoder_anthropic.go` | Modify — call `populateClientContext` + `populateStdContext` | 2 |
| `internal/ingress/decoder_gemini.go` | Modify — call `populateClientContext`; set `CallType` | 2 |
| `internal/ingress/decoder_embedding.go` | Modify — call `populateClientContext`; set `CallType` | 2 |
| `internal/ingress/decoder_test.go` | Modify — add client-context extraction tests | 2 |
| `internal/dispatch/executor.go` | Modify — copy `plan.KeyID/AccountID` → rc, set `IsFallback`/`FallbackCount` | 3 |
| `internal/dispatch/executor_test.go` | Modify — verify fallback enrichment | 3 (create if absent) |
| `internal/upstream/sse_transport.go` | Modify — TTFB, `UpstreamRequestID`, `TokenSource`, `DisconnectStage`, `FinishReason` | 4 |
| `internal/upstream/transport.go` | Modify — read `UpstreamRequestID` and set `TokenSource` | 4 |
| `internal/upstream/sse_transport_test.go` | Modify — new tests for all transport enrichments | 4 |
| `internal/response/usage_extractor.go` | Modify — add `FinishReason` + `TokenSource` extraction | 5 |
| `internal/response/responder.go` | Modify — set `rc.ResponseSizeBytes` | 5 |
| `internal/ingress/server.go` | Modify — set `rc.IsIdempotentReplay` on idempotency hit | 5 |
| `internal/response/usage_extractor_test.go` | Modify — add finish_reason tests | 5 |
| `internal/response/event_builder.go` | Modify — rewrite `BuildUsageEvent`, update `BuildErrorEvent` | 6 |
| `internal/response/event_builder_test.go` | Modify — full coverage of new fields | 6 |
| `CLAUDE.md` | Modify — add event model description | 7 |

---

## Task 1: Data Model — RequestContext fields, StandardRequest fields, rewrite UsageEvent

**Goal:** Add all new fields to `RequestContext`, add `Metadata`/`Tags` to `StandardRequest`, rewrite `UsageEvent` with the complete 55-field struct. All downstream tasks depend on these types existing.

**Files:**
- Modify: `internal/model/request_context.go`
- Modify: `internal/model/standard.go`
- Modify: `internal/model/events.go`
- Modify: `internal/model/request_context_test.go`

---

- [ ] **Step 1: Write failing tests for new RequestContext fields**

Open `internal/model/request_context_test.go`. Append the following test block. These will **FAIL** until the fields are added (compile error = fail):

```go
// Task 1 — verify new RequestContext fields compile and zero-value correctly.
// Design ref: event-model-enrichment plan §Task1
func TestRequestContext_NewFields_ZeroValue(t *testing.T) {
    rc := NewRequestContext(60000)

    // HTTP client context
    if rc.ClientIP != "" { t.Error("ClientIP should be empty") }
    if rc.UserAgent != "" { t.Error("UserAgent should be empty") }
    if rc.APIPath != "" { t.Error("APIPath should be empty") }
    if rc.AppName != "" { t.Error("AppName should be empty") }
    if rc.SessionID != "" { t.Error("SessionID should be empty") }
    if rc.CallType != "" { t.Error("CallType should be empty") }

    // Derived request properties
    if rc.EndUser != "" { t.Error("EndUser should be empty") }
    if rc.MessageCount != 0 { t.Error("MessageCount should be 0") }
    if rc.HasToolCalls { t.Error("HasToolCalls should be false") }
    if rc.HasVision { t.Error("HasVision should be false") }
    if rc.ModelParameters != nil { t.Error("ModelParameters should be nil") }

    // Business context
    if rc.Metadata != nil { t.Error("Metadata should be nil") }
    if rc.Tags != nil { t.Error("Tags should be nil") }

    // Auth metadata
    if rc.AuthCacheHit != "" { t.Error("AuthCacheHit should be empty") }
    if rc.IsIdempotentReplay { t.Error("IsIdempotentReplay should be false") }

    // Upstream execution
    if rc.UpstreamKeyID != "" { t.Error("UpstreamKeyID should be empty") }
    if rc.AccountID != "" { t.Error("AccountID should be empty") }
    if rc.IsFallback { t.Error("IsFallback should be false") }
    if rc.FallbackCount != 0 { t.Error("FallbackCount should be 0") }

    // Upstream response metadata
    if rc.UpstreamRequestID != "" { t.Error("UpstreamRequestID should be empty") }
    if rc.TTFBMs != 0 { t.Error("TTFBMs should be 0") }

    // Response quality
    if rc.FinishReason != "" { t.Error("FinishReason should be empty") }
    if rc.ResponseSizeBytes != 0 { t.Error("ResponseSizeBytes should be 0") }

    // Metering quality
    if rc.DisconnectStage != "" { t.Error("DisconnectStage should be empty") }
    if rc.TokenSource != "" { t.Error("TokenSource should be empty") }
}

func TestRequestContext_NewFields_Assignment(t *testing.T) {
    rc := NewRequestContext(60000)
    rc.ClientIP = "1.2.3.4"
    rc.UserAgent = "openai-python/1.0"
    rc.APIPath = "/v1/chat/completions"
    rc.AppName = "myapp"
    rc.SessionID = "sess-123"
    rc.CallType = "chat"
    rc.EndUser = "user@example.com"
    rc.MessageCount = 3
    rc.HasToolCalls = true
    rc.HasVision = false
    rc.ModelParameters = map[string]any{"temperature": 0.7}
    rc.Metadata = map[string]string{"env": "prod"}
    rc.Tags = []string{"billing:team-a"}
    rc.AuthCacheHit = "lru"
    rc.IsIdempotentReplay = true
    rc.UpstreamKeyID = "key-uuid-123"
    rc.AccountID = "acct-456"
    rc.IsFallback = true
    rc.FallbackCount = 2
    rc.UpstreamRequestID = "req_abc"
    rc.TTFBMs = 150
    rc.FinishReason = "stop"
    rc.ResponseSizeBytes = 1024
    rc.DisconnectStage = "stream_mid"
    rc.TokenSource = "provider"

    if rc.ClientIP != "1.2.3.4" { t.Error("ClientIP") }
    if rc.CallType != "chat" { t.Error("CallType") }
    if rc.MessageCount != 3 { t.Error("MessageCount") }
    if rc.ModelParameters["temperature"] != 0.7 { t.Error("ModelParameters") }
    if rc.Metadata["env"] != "prod" { t.Error("Metadata") }
    if len(rc.Tags) != 1 || rc.Tags[0] != "billing:team-a" { t.Error("Tags") }
    if rc.IsFallback != true || rc.FallbackCount != 2 { t.Error("Fallback fields") }
    if rc.TTFBMs != 150 { t.Error("TTFBMs") }
    if rc.FinishReason != "stop" { t.Error("FinishReason") }
    if rc.DisconnectStage != "stream_mid" { t.Error("DisconnectStage") }
    if rc.TokenSource != "provider" { t.Error("TokenSource") }
}
```

- [ ] **Step 2: Run tests — expect compile FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/model/ -run "TestRequestContext_NewFields" -v
```

Expected: compile error — new fields don't exist yet.

- [ ] **Step 3: Add new fields to RequestContext**

Open `internal/model/request_context.go`. After the existing `ClientIP string` line, insert the full new field block:

Replace:
```go
    // Identity
    RequestID       string
    ClientRequestID string
    KeyID           string
    TenantID        string
    TeamID          string
    ClientIP        string
    Meta            *KeyMeta
```

With:
```go
    // Identity
    RequestID       string
    ClientRequestID string
    KeyID           string
    TenantID        string
    TeamID          string
    Meta            *KeyMeta

    // HTTP client context (set by ingress decoder)
    ClientIP  string // real client IP (from X-Forwarded-For or RemoteAddr)
    UserAgent string // User-Agent header value
    APIPath   string // request URL path, e.g. "/v1/chat/completions"
    AppName   string // X-App-Name header
    SessionID string // X-Session-ID header
    CallType  string // chat / embedding / image / tts / stt / rerank

    // Derived request properties (set by decoder from Std)
    EndUser         string
    MessageCount    int
    HasToolCalls    bool
    HasVision       bool
    ModelParameters map[string]any

    // Business context (from request body)
    Metadata map[string]string
    Tags     []string

    // Auth metadata
    AuthCacheHit      string // "lru" / "redis" / "db"
    IsIdempotentReplay bool

    // Upstream execution (set by executor)
    UpstreamKeyID string // PoolKey.ID — internal UUID, safe to log
    AccountID     string // provider account ID
    IsFallback    bool
    FallbackCount int

    // Upstream response metadata (set by transport)
    UpstreamRequestID string // provider's own request ID
    TTFBMs            int64  // time to first byte in milliseconds

    // Response quality (set by response layer)
    FinishReason      string // stop / length / tool_calls / content_filter / error
    ResponseSizeBytes int

    // Metering quality
    DisconnectStage string // before_upstream / stream_start / stream_mid
    TokenSource     string // provider / estimated
```

- [ ] **Step 4: Add Metadata and Tags to StandardRequest**

Open `internal/model/standard.go`. After `N *int \`json:"n,omitempty"\`` add:

```go
    Metadata map[string]string `json:"metadata,omitempty"`
    Tags     []string          `json:"tags,omitempty"`
```

So the full StandardRequest field list ends with:
```go
    N                *int              `json:"n,omitempty"`
    LogProbs         *bool             `json:"logprobs,omitempty"`
    TopLogProbs      *int              `json:"top_logprobs,omitempty"`
    Metadata         map[string]string `json:"metadata,omitempty"`
    Tags             []string          `json:"tags,omitempty"`
```

- [ ] **Step 5: Rewrite UsageEvent and update ErrorEvent**

Open `internal/model/events.go`. Replace the entire file content:

```go
package model

// UsageEvent is the metering fact emitted after each request.
// Aligned with LiteLLM standard_logging_payload.
// Design ref: event-model-enrichment plan 2026-04-22
type UsageEvent struct {
    // ── Event identity ──────────────────────────────────────
    EventID   string `json:"event_id"`
    RequestID string `json:"request_id"`
    Ts        int64  `json:"ts"` // Unix nanoseconds

    // ── Attribution ─────────────────────────────────────────
    TenantID      string `json:"tenant_id"`
    KeyID         string `json:"key_id"`
    EntitlementID string `json:"entitlement_id,omitempty"`
    EndUser       string `json:"end_user,omitempty"`     // from request.user field
    RequesterIP   string `json:"requester_ip,omitempty"` // real client IP
    UserAgent     string `json:"user_agent,omitempty"`   // SDK/framework identifier

    // ── Business context ────────────────────────────────────
    Metadata  map[string]string `json:"metadata,omitempty"`  // user-passed KV tags
    Tags      []string          `json:"tags,omitempty"`       // structured tag array
    AppName   string            `json:"app_name,omitempty"`   // from X-App-Name header
    SessionID string            `json:"session_id,omitempty"` // from X-Session-ID header

    // ── Call characteristics ─────────────────────────────────
    CallType        string `json:"call_type"`        // chat/embedding/image/tts
    InboundProtocol string `json:"inbound_protocol"` // openai/anthropic/gemini
    APIPath         string `json:"api_path"`          // /v1/chat/completions
    IsStream        bool   `json:"is_stream"`

    // ── Model & routing ──────────────────────────────────────
    Model           string `json:"model"`
    Provider        string `json:"provider"`
    UpstreamModel   string `json:"upstream_model"`
    UpstreamKeyID   string `json:"upstream_key_id,omitempty"` // PoolKey.ID (safe UUID, not the secret)
    AccountID       string `json:"account_id,omitempty"`      // provider account
    RoutingStrategy string `json:"routing_strategy,omitempty"`
    RoutingReason   string `json:"routing_reason,omitempty"`
    Region          string `json:"region,omitempty"`
    IsFallback      bool   `json:"is_fallback,omitempty"`
    FallbackCount   int    `json:"fallback_count,omitempty"`

    // ── Request properties ───────────────────────────────────
    MessageCount    int            `json:"message_count,omitempty"`
    ModelParameters map[string]any `json:"model_parameters,omitempty"` // temperature, top_p, etc.
    HasToolCalls    bool           `json:"has_tool_calls,omitempty"`
    HasVision       bool           `json:"has_vision,omitempty"`

    // ── Token metering ───────────────────────────────────────
    PromptTokens     int    `json:"prompt_tokens"`
    CompletionTokens int    `json:"completion_tokens"`
    TotalTokens      int    `json:"total_tokens"`
    TokenSource      string `json:"token_source"` // "provider" or "estimated"

    // ── Cost ────────────────────────────────────────────────
    Spend      float64 `json:"spend,omitempty"`
    InputCost  float64 `json:"input_cost,omitempty"`
    OutputCost float64 `json:"output_cost,omitempty"`

    // ── Status & quality ────────────────────────────────────
    Status             string `json:"status"`                      // "success" or "failure"
    StatusCode         int    `json:"status_code"`
    FinishReason       string `json:"finish_reason,omitempty"`     // stop/length/tool_calls/content_filter/error
    DisconnectStage    string `json:"disconnect_stage,omitempty"`  // before_upstream/stream_start/stream_mid
    IsIdempotentReplay bool   `json:"is_idempotent_replay,omitempty"`
    ResponseSizeBytes  int    `json:"response_size_bytes,omitempty"`

    // ── Upstream correlation ─────────────────────────────────
    UpstreamRequestID string `json:"upstream_request_id,omitempty"` // provider's own request ID

    // ── Timing ──────────────────────────────────────────────
    StartTime int64 `json:"start_time"` // Unix nanoseconds
    EndTime   int64 `json:"end_time"`   // Unix nanoseconds
    TTFBMs    int64 `json:"ttfb_ms,omitempty"`
    LatencyMs int64 `json:"latency_ms"`

    // ── Auth ────────────────────────────────────────────────
    AuthCacheHit string `json:"auth_cache_hit,omitempty"` // lru/redis/db

    // ── Content logging flag ─────────────────────────────────
    HasLoggedContent bool `json:"has_logged_content,omitempty"`

    // ── Module trace (microseconds) ─────────────────────────
    IngressUs     int64 `json:"ingress_us,omitempty"`
    AuthUs        int64 `json:"auth_us,omitempty"`
    RoutingUs     int64 `json:"routing_us,omitempty"`
    FlowControlUs int64 `json:"flow_control_us,omitempty"`
    AdaptUs       int64 `json:"adapt_us,omitempty"`
    ForwardUs     int64 `json:"forward_us,omitempty"`
    ResponseUs    int64 `json:"response_us,omitempty"`
    DispatchUs    int64 `json:"dispatch_us,omitempty"`
}

// ErrorEvent is emitted when a request fails.
// Design ref: 网关功能.md 七-3 ErrorEvent 组装
type ErrorEvent struct {
    EventID   string `json:"event_id"`
    RequestID string `json:"request_id"`
    TenantID  string `json:"tenant_id,omitempty"`
    KeyID     string `json:"key_id,omitempty"`
    Model     string `json:"model,omitempty"`

    // Attribution (mirrors UsageEvent for cross-event joins)
    RequesterIP string `json:"requester_ip,omitempty"`
    UserAgent   string `json:"user_agent,omitempty"`
    AppName     string `json:"app_name,omitempty"`
    APIPath     string `json:"api_path,omitempty"`

    FailStage string `json:"fail_stage"` // ingress / auth / dispatch / upstream
    ErrorType string `json:"error_type"` // timeout / rate_limited / quota_exceeded / upstream_error / internal
    ErrorCode string `json:"error_code"`
    Message   string `json:"message"`

    StatusCode int   `json:"status_code"`
    Ts         int64 `json:"ts"` // Unix nanoseconds
}
```

- [ ] **Step 6: Run tests — expect pass**

```
cd D:/github/tokenplatform-gateway && go test ./internal/model/ -run "TestRequestContext_NewFields" -v
```

Expected: PASS

- [ ] **Step 7: Run full test suite to catch any breakage from renamed fields**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

Expected: Some test files in `response/` may fail because `events.go` changed (e.g., `Success bool` → `Status string`, `InputTokens` → `PromptTokens`). These will be fixed in Task 6. For now, only proceed if model/ tests pass cleanly and other failures are limited to compile errors on old field names in `event_builder.go` and `event_builder_test.go`.

- [ ] **Step 8: Commit**

```bash
git add internal/model/request_context.go internal/model/standard.go internal/model/events.go internal/model/request_context_test.go
git commit -m "feat(model): add 25 new RC fields, Metadata/Tags to StandardRequest, rewrite UsageEvent to 55-field analytics payload"
```

---

## Task 2: Ingress Extraction — populate all new RC fields at decode time

**Goal:** Extract real IP, User-Agent, API path, custom headers, end_user, message_count, has_tool_calls, has_vision, model_parameters, metadata, tags, and call_type in all 4 decoders via shared helpers. Tests must be written and pass before commit.

**Files:**
- Modify: `internal/ingress/decoder.go`
- Modify: `internal/ingress/decoder_anthropic.go`
- Modify: `internal/ingress/decoder_gemini.go`
- Modify: `internal/ingress/decoder_embedding.go`
- Modify: `internal/ingress/decoder_test.go`

---

- [ ] **Step 1: Write failing tests for ingress extraction**

Open `internal/ingress/decoder_test.go`. Append the following test functions (they will FAIL because the RC fields are not yet populated by the decoder):

```go
// Task 2 tests — ingress extraction of client context and request properties.

func makeRequestWithHeaders(body string, headers map[string]string) *http.Request {
    r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
    r.Header.Set("Content-Type", "application/json")
    for k, v := range headers {
        r.Header.Set(k, v)
    }
    return r
}

func TestDecode_PopulatesClientIP(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
    r := makeRequestWithHeaders(body, nil)
    r.RemoteAddr = "203.0.113.5:54321"
    rc, err := DecodeCompletionRequest(r)
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.ClientIP != "203.0.113.5" {
        t.Errorf("expected ClientIP=203.0.113.5, got %q", rc.ClientIP)
    }
}

func TestDecode_PopulatesUserAgent(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
    r := makeRequestWithHeaders(body, map[string]string{"User-Agent": "openai-python/1.35.0"})
    rc, err := DecodeCompletionRequest(r)
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.UserAgent != "openai-python/1.35.0" {
        t.Errorf("expected UserAgent=openai-python/1.35.0, got %q", rc.UserAgent)
    }
}

func TestDecode_PopulatesAPIPath(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
    r := makeRequestWithHeaders(body, nil)
    rc, err := DecodeCompletionRequest(r)
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.APIPath != "/v1/chat/completions" {
        t.Errorf("expected APIPath=/v1/chat/completions, got %q", rc.APIPath)
    }
}

func TestDecode_PopulatesAppNameAndSessionID(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
    r := makeRequestWithHeaders(body, map[string]string{
        "X-App-Name":  "billing-service",
        "X-Session-ID": "sess-abc123",
    })
    rc, err := DecodeCompletionRequest(r)
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.AppName != "billing-service" {
        t.Errorf("expected AppName=billing-service, got %q", rc.AppName)
    }
    if rc.SessionID != "sess-abc123" {
        t.Errorf("expected SessionID=sess-abc123, got %q", rc.SessionID)
    }
}

func TestDecode_PopulatesCallType_Chat(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
    rc, err := DecodeCompletionRequest(makeRequest(body))
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.CallType != "chat" {
        t.Errorf("expected CallType=chat, got %q", rc.CallType)
    }
}

func TestDecode_PopulatesEndUser(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"user":"alice@example.com"}`
    rc, err := DecodeCompletionRequest(makeRequest(body))
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.EndUser != "alice@example.com" {
        t.Errorf("expected EndUser=alice@example.com, got %q", rc.EndUser)
    }
}

func TestDecode_PopulatesMessageCount(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"system","content":"You are helpful"},{"role":"user","content":"hi"}]}`
    rc, err := DecodeCompletionRequest(makeRequest(body))
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.MessageCount != 2 {
        t.Errorf("expected MessageCount=2, got %d", rc.MessageCount)
    }
}

func TestDecode_PopulatesHasToolCalls(t *testing.T) {
    body := `{
        "model":"gpt-4o",
        "messages":[{"role":"user","content":"what is the weather?"}],
        "tools":[{"type":"function","function":{"name":"get_weather","description":"Get weather"}}]
    }`
    rc, err := DecodeCompletionRequest(makeRequest(body))
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if !rc.HasToolCalls {
        t.Error("expected HasToolCalls=true when tools provided")
    }
}

func TestDecode_PopulatesModelParameters(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"temperature":0.8,"max_tokens":500}`
    rc, err := DecodeCompletionRequest(makeRequest(body))
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.ModelParameters == nil {
        t.Fatal("expected ModelParameters to be non-nil")
    }
    if rc.ModelParameters["temperature"] != 0.8 {
        t.Errorf("expected temperature=0.8, got %v", rc.ModelParameters["temperature"])
    }
    if rc.ModelParameters["max_tokens"] != 500 {
        t.Errorf("expected max_tokens=500, got %v", rc.ModelParameters["max_tokens"])
    }
}

func TestDecode_PopulatesMetadataAndTags(t *testing.T) {
    body := `{
        "model":"gpt-4o",
        "messages":[{"role":"user","content":"hi"}],
        "metadata":{"env":"prod","team":"billing"},
        "tags":["priority:high","billing:team-a"]
    }`
    rc, err := DecodeCompletionRequest(makeRequest(body))
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.Metadata["env"] != "prod" {
        t.Errorf("expected metadata.env=prod, got %q", rc.Metadata["env"])
    }
    if len(rc.Tags) != 2 || rc.Tags[0] != "priority:high" {
        t.Errorf("expected 2 tags starting with priority:high, got %v", rc.Tags)
    }
}

func TestDecode_HasVision_ImageURL(t *testing.T) {
    body := `{
        "model":"gpt-4o",
        "messages":[{
            "role":"user",
            "content":[{"type":"image_url","image_url":{"url":"https://example.com/img.png"}},{"type":"text","text":"describe"}]
        }]
    }`
    rc, err := DecodeCompletionRequest(makeRequest(body))
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if !rc.HasVision {
        t.Error("expected HasVision=true when image_url in content")
    }
}

func TestDecode_HasVision_False_TextOnly(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"just text"}]}`
    rc, err := DecodeCompletionRequest(makeRequest(body))
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    if rc.HasVision {
        t.Error("expected HasVision=false for text-only messages")
    }
}

func TestDecode_XForwardedFor_RealIP(t *testing.T) {
    body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
    r := makeRequestWithHeaders(body, map[string]string{
        "X-Forwarded-For": "10.0.0.1, 172.16.0.1",
    })
    r.RemoteAddr = "192.168.1.1:1234"
    rc, err := DecodeCompletionRequest(r)
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }
    // No trusted proxies configured → RealIP returns RemoteAddr
    if rc.ClientIP != "192.168.1.1" {
        t.Errorf("expected 192.168.1.1 from RemoteAddr (no trusted proxies), got %q", rc.ClientIP)
    }
}
```

- [ ] **Step 2: Run tests — expect FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/ingress/ -run "TestDecode_Populates|TestDecode_HasVision|TestDecode_XForwardedFor|TestDecode_CallType" -v
```

Expected: FAIL — RC fields not populated yet.

- [ ] **Step 3: Add shared helpers to decoder.go**

Open `internal/ingress/decoder.go`. Add the following imports to the import block (add `"bytes"` if not present):

```go
import (
    "bytes"
    "encoding/json"
    "errors"
    "io"
    "net/http"

    "github.com/tokenplatform/gateway/internal/model"
)
```

Then append the following helper functions at the bottom of the file (after `DecodeCompletionRequest`):

```go
// populateClientContext extracts HTTP-level client metadata from the request
// and writes it into rc. Called by all 4 decoders to avoid duplication.
func populateClientContext(r *http.Request, rc *model.RequestContext) {
    rc.ClientIP = RealIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), nil)
    rc.UserAgent = r.Header.Get("User-Agent")
    rc.APIPath = r.URL.Path
    rc.AppName = r.Header.Get("X-App-Name")
    rc.SessionID = r.Header.Get("X-Session-ID")
}

// populateStdContext derives analytics fields from the already-parsed StandardRequest
// attached to rc.Std. No-op if rc.Std is nil.
func populateStdContext(rc *model.RequestContext) {
    if rc.Std == nil {
        return
    }
    rc.EndUser = rc.Std.User
    rc.MessageCount = len(rc.Std.Messages)
    rc.HasToolCalls = len(rc.Std.Tools) > 0
    rc.HasVision = detectVision(rc.Std.Messages)
    rc.ModelParameters = extractModelParams(rc.Std)
    rc.Metadata = rc.Std.Metadata
    rc.Tags = rc.Std.Tags
}

// detectVision returns true if any message content contains an image_url or image block.
func detectVision(messages []model.StandardMessage) bool {
    for _, msg := range messages {
        if bytes.Contains(msg.Content, []byte(`"image_url"`)) ||
            bytes.Contains(msg.Content, []byte(`"image"`)) {
            return true
        }
    }
    return false
}

// extractModelParams collects sampling parameters from the StandardRequest
// into a flat map suitable for analytics. Returns nil if no params are set.
func extractModelParams(std *model.StandardRequest) map[string]any {
    p := make(map[string]any)
    if std.Temperature != nil {
        p["temperature"] = *std.Temperature
    }
    if std.TopP != nil {
        p["top_p"] = *std.TopP
    }
    if std.MaxTokens > 0 {
        p["max_tokens"] = std.MaxTokens
    }
    if std.N != nil {
        p["n"] = *std.N
    }
    if std.Seed != nil {
        p["seed"] = *std.Seed
    }
    if std.FrequencyPenalty != nil {
        p["frequency_penalty"] = *std.FrequencyPenalty
    }
    if std.PresencePenalty != nil {
        p["presence_penalty"] = *std.PresencePenalty
    }
    if len(p) == 0 {
        return nil
    }
    return p
}
```

- [ ] **Step 4: Call helpers from DecodeCompletionRequest**

In `DecodeCompletionRequest` (decoder.go), after setting `rc.Std = &std`, add two lines:

Replace:
```go
    rc.InboundProtocol = "openai"
    rc.Model = std.Model
    rc.Stream = std.Stream
    rc.MaxTokens = std.MaxTokens
    rc.BodySize = len(data)
    rc.Std = &std // attach standard request to context

    return rc, nil
```

With:
```go
    rc.InboundProtocol = "openai"
    rc.Model = std.Model
    rc.Stream = std.Stream
    rc.MaxTokens = std.MaxTokens
    rc.BodySize = len(data)
    rc.Std = &std // attach standard request to context
    rc.CallType = "chat"

    populateClientContext(r, rc)
    populateStdContext(rc)

    return rc, nil
```

- [ ] **Step 5: Call helpers from DecodeAnthropicRequest**

Open `internal/ingress/decoder_anthropic.go`. After `rc.Std = std`, add:

Replace:
```go
    rc.InboundProtocol = "anthropic"
    rc.Model = req.Model
    rc.Stream = req.Stream
    rc.MaxTokens = req.MaxTokens
    rc.BodySize = len(data)
    rc.Std = std

    return rc, nil
```

With:
```go
    rc.InboundProtocol = "anthropic"
    rc.Model = req.Model
    rc.Stream = req.Stream
    rc.MaxTokens = req.MaxTokens
    rc.BodySize = len(data)
    rc.Std = std
    rc.CallType = "chat"

    populateClientContext(r, rc)
    populateStdContext(rc)

    return rc, nil
```

- [ ] **Step 6: Call helpers from DecodeGeminiRequest**

Open `internal/ingress/decoder_gemini.go`. After `rc.Std = std`, add:

Replace:
```go
    rc.InboundProtocol = "gemini"
    rc.Model = modelName
    rc.Stream = std.Stream
    rc.MaxTokens = std.MaxTokens
    rc.BodySize = len(data)
    rc.Std = std

    return rc, nil
```

With:
```go
    rc.InboundProtocol = "gemini"
    rc.Model = modelName
    rc.Stream = std.Stream
    rc.MaxTokens = std.MaxTokens
    rc.BodySize = len(data)
    rc.Std = std
    rc.CallType = "chat"

    populateClientContext(r, rc)
    populateStdContext(rc)

    return rc, nil
```

- [ ] **Step 7: Call populateClientContext from DecodeEmbeddingRequest**

Open `internal/ingress/decoder_embedding.go`. After `rc.BodySize = len(data)`, add:

Replace:
```go
    rc.InboundProtocol = "openai"
    rc.Model = req.Model
    rc.BodySize = len(data)

    return rc, data, nil
```

With:
```go
    rc.InboundProtocol = "openai"
    rc.Model = req.Model
    rc.BodySize = len(data)
    rc.CallType = "embedding"

    populateClientContext(r, rc)
    // Note: embedding requests do not have rc.Std; EndUser from embeddingRequest.User
    rc.EndUser = req.User

    return rc, data, nil
```

- [ ] **Step 8: Run ingress extraction tests — expect PASS**

```
cd D:/github/tokenplatform-gateway && go test ./internal/ingress/ -run "TestDecode_Populates|TestDecode_HasVision|TestDecode_XForwardedFor|TestDecode_CallType" -v
```

Expected: all PASS.

- [ ] **Step 9: Run full test suite**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

Expected: PASS (Task 6 will fix the still-broken event_builder_test.go if it was broken in Task 1; verify no new failures).

- [ ] **Step 10: Commit**

```bash
git add internal/ingress/decoder.go internal/ingress/decoder_anthropic.go \
        internal/ingress/decoder_gemini.go internal/ingress/decoder_embedding.go \
        internal/ingress/decoder_test.go
git commit -m "feat(ingress): extract client context, request properties, model params, metadata/tags in all 4 decoders"
```

---

## Task 3: Executor Enrichment — copy plan fields to RC, track fallback

**Goal:** When `TryPlans()` selects a plan and it succeeds, copy `plan.KeyID → rc.UpstreamKeyID`, `plan.AccountID → rc.AccountID`, and set `rc.IsFallback`/`rc.FallbackCount` based on the attempt number.

**Files:**
- Modify: `internal/dispatch/executor.go`
- Create or modify: `internal/dispatch/executor_test.go` (if it exists add to it; if not, create)

---

- [ ] **Step 1: Check for existing executor test file**

```
ls /d/github/tokenplatform-gateway/internal/dispatch/
```

If `executor_test.go` does not exist, we create it. If it does, append to it.

- [ ] **Step 2: Write failing tests for executor enrichment**

Create or open `internal/dispatch/executor_test.go` and add:

```go
package dispatch

import (
    "context"
    "net/http"
    "net/http/httptest"
    "testing"

    "github.com/tokenplatform/gateway/internal/model"
    "github.com/tokenplatform/gateway/internal/upstream"
)

// mockTransport is a Transport that always returns success with configurable status.
type mockTransport struct {
    statusCode int
    body       []byte
}

func (m *mockTransport) Do(_ context.Context, _ model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult {
    return &model.UpstreamResult{
        Success:    m.statusCode >= 200 && m.statusCode < 300,
        StatusCode: m.statusCode,
        Body:       m.body,
    }
}

func (m *mockTransport) Stream(_ context.Context, _ model.AttemptPlan, rc *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
    return &model.UpstreamResult{Success: true, StatusCode: 200, Streamed: true}
}

// Ensure mockTransport satisfies the upstream.Transport interface.
var _ upstream.Transport = (*mockTransport)(nil)

// TestTryPlans_CopiesKeyIDAndAccountID verifies that on a successful attempt,
// plan.KeyID is copied to rc.UpstreamKeyID and plan.AccountID to rc.AccountID.
func TestTryPlans_CopiesKeyIDAndAccountID(t *testing.T) {
    transport := &mockTransport{statusCode: 200, body: []byte(`{"usage":{"prompt_tokens":5,"completion_tokens":10,"total_tokens":15}}`)}
    e := NewExecutor(nil, transport, nil, nil, nil, nil, nil)

    rc := model.NewRequestContext(60000)
    rc.Stream = false

    plans := []model.AttemptPlan{
        {
            ProviderID:    "openai",
            KeyID:         "upstream-key-uuid-abc",
            AccountID:     "acct-org-123",
            BaseURL:       "https://api.openai.com",
            APIKey:        "sk-secret",
            UpstreamModel: "gpt-4o",
        },
    }

    w := httptest.NewRecorder()
    result := e.TryPlans(context.Background(), plans, rc, w)

    if result == nil || !result.Success {
        t.Fatal("expected successful result")
    }
    if rc.UpstreamKeyID != "upstream-key-uuid-abc" {
        t.Errorf("expected UpstreamKeyID=upstream-key-uuid-abc, got %q", rc.UpstreamKeyID)
    }
    if rc.AccountID != "acct-org-123" {
        t.Errorf("expected AccountID=acct-org-123, got %q", rc.AccountID)
    }
}

// TestTryPlans_FirstAttempt_NotFallback verifies that a first-attempt success
// leaves IsFallback=false and FallbackCount=0.
func TestTryPlans_FirstAttempt_NotFallback(t *testing.T) {
    transport := &mockTransport{statusCode: 200}
    e := NewExecutor(nil, transport, nil, nil, nil, nil, nil)

    rc := model.NewRequestContext(60000)
    plans := []model.AttemptPlan{{ProviderID: "openai", KeyID: "k1", BaseURL: "http://x", APIKey: "s", UpstreamModel: "m"}}
    e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

    if rc.IsFallback {
        t.Error("expected IsFallback=false on first attempt")
    }
    if rc.FallbackCount != 0 {
        t.Errorf("expected FallbackCount=0, got %d", rc.FallbackCount)
    }
}

// TestTryPlans_SecondAttempt_IsFallback verifies that when the first plan fails
// and the second succeeds, IsFallback=true and FallbackCount=1.
type failThenSucceedTransport struct {
    call int
}

func (f *failThenSucceedTransport) Do(_ context.Context, plan model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult {
    f.call++
    if f.call == 1 {
        return &model.UpstreamResult{Success: false, StatusCode: 503}
    }
    return &model.UpstreamResult{Success: true, StatusCode: 200}
}

func (f *failThenSucceedTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
    return &model.UpstreamResult{Success: true, StatusCode: 200, Streamed: true}
}

var _ upstream.Transport = (*failThenSucceedTransport)(nil)

func TestTryPlans_SecondAttempt_IsFallback(t *testing.T) {
    transport := &failThenSucceedTransport{}
    e := NewExecutor(nil, transport, nil, nil, nil, nil, nil)

    rc := model.NewRequestContext(60000)
    plans := []model.AttemptPlan{
        {ProviderID: "openai", KeyID: "k1", BaseURL: "http://x", APIKey: "s", UpstreamModel: "m"},
        {ProviderID: "azure", KeyID: "k2", AccountID: "acct-2", BaseURL: "http://y", APIKey: "s2", UpstreamModel: "m"},
    }
    result := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

    if result == nil || !result.Success {
        t.Fatal("expected second attempt to succeed")
    }
    if !rc.IsFallback {
        t.Error("expected IsFallback=true on second attempt")
    }
    if rc.FallbackCount != 1 {
        t.Errorf("expected FallbackCount=1, got %d", rc.FallbackCount)
    }
    if rc.UpstreamKeyID != "k2" {
        t.Errorf("expected UpstreamKeyID=k2 (winning plan), got %q", rc.UpstreamKeyID)
    }
    if rc.AccountID != "acct-2" {
        t.Errorf("expected AccountID=acct-2, got %q", rc.AccountID)
    }
}
```

- [ ] **Step 3: Run tests — expect FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/dispatch/ -run "TestTryPlans_Copies|TestTryPlans_FirstAttempt|TestTryPlans_SecondAttempt" -v
```

Expected: FAIL — executor doesn't populate these RC fields yet.

- [ ] **Step 4: Modify TryPlans in executor.go**

Open `internal/dispatch/executor.go`. In `TryPlans`, after setting the existing upstream URL fields, add the plan → rc copies. Also track success attempt number for fallback state.

Replace this block (after the gate check, before transport calls):

```go
        // Populate upstream context on rc
        rc.UpstreamURL = plan.BaseURL
        rc.UpstreamAPIKey = plan.APIKey
        rc.UpstreamModel = plan.UpstreamModel
        rc.ProviderID = plan.ProviderID
```

With:

```go
        // Populate upstream context on rc
        rc.UpstreamURL = plan.BaseURL
        rc.UpstreamAPIKey = plan.APIKey
        rc.UpstreamModel = plan.UpstreamModel
        rc.ProviderID = plan.ProviderID
        // Safe fields for analytics — never log plan.APIKey
        rc.UpstreamKeyID = plan.KeyID
        rc.AccountID = plan.AccountID
```

Then, after `attempts++` (on the line after the transport call), find the success return and update it:

Replace:
```go
        // Success — return result for Responder to handle
        if result.Success {
            return result
        }
```

With:
```go
        // Success — record fallback state before returning
        if result.Success {
            rc.IsFallback = attempts > 1
            rc.FallbackCount = attempts - 1
            return result
        }
```

- [ ] **Step 5: Run executor tests — expect PASS**

```
cd D:/github/tokenplatform-gateway && go test ./internal/dispatch/ -run "TestTryPlans_Copies|TestTryPlans_FirstAttempt|TestTryPlans_SecondAttempt" -v
```

Expected: PASS.

- [ ] **Step 6: Run full test suite**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/dispatch/executor.go internal/dispatch/executor_test.go
git commit -m "feat(dispatch): copy plan.KeyID/AccountID to RC, set IsFallback/FallbackCount on successful attempt"
```

---

## Task 4: Transport Enrichment — TTFB, UpstreamRequestID, TokenSource, DisconnectStage, FinishReason

**Goal:** In `sse_transport.go`, record TTFB on first data chunk, read `x-request-id` from the upstream response header, set `TokenSource` to "provider" when real usage is captured, set `DisconnectStage` when a stream is interrupted, and extract `FinishReason` from SSE chunks. In `transport.go` (non-streaming), read `x-request-id` header and set `TokenSource`.

**Files:**
- Modify: `internal/upstream/sse_transport.go`
- Modify: `internal/upstream/transport.go`
- Modify: `internal/upstream/sse_transport_test.go`

---

- [ ] **Step 1: Write failing tests for transport enrichment**

Open `internal/upstream/sse_transport_test.go`. Append the following tests:

```go
// Task 4 — transport enrichment tests.

func TestExtractStreamUsage_SetsTokenSource_Provider(t *testing.T) {
    rc := &model.RequestContext{}
    data := []byte(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
    extractStreamUsage(data, rc)
    if rc.TokenSource != "provider" {
        t.Errorf("expected TokenSource=provider after real usage, got %q", rc.TokenSource)
    }
}

func TestApplyStreamedTokenFallback_SetsTokenSource_Estimated(t *testing.T) {
    rc := &model.RequestContext{SSEOutputChars: 100}
    applyStreamedTokenFallback(rc)
    if rc.TokenSource != "estimated" {
        t.Errorf("expected TokenSource=estimated from fallback, got %q", rc.TokenSource)
    }
}

func TestApplyStreamedTokenFallback_DoesNotOverwriteProviderSource(t *testing.T) {
    rc := &model.RequestContext{
        TotalTokens: 50,
        TokenSource: "provider",
    }
    applyStreamedTokenFallback(rc)
    if rc.TokenSource != "provider" {
        t.Errorf("expected TokenSource=provider to be preserved, got %q", rc.TokenSource)
    }
}

func TestApplyStreamedTokenFallback_DisconnectStage_StreamStart(t *testing.T) {
    // No output chars and no real tokens → disconnected before content began
    rc := &model.RequestContext{SSEOutputChars: 0}
    applyStreamedTokenFallback(rc)
    if rc.DisconnectStage != "stream_start" {
        t.Errorf("expected DisconnectStage=stream_start, got %q", rc.DisconnectStage)
    }
}

func TestApplyStreamedTokenFallback_DisconnectStage_StreamMid(t *testing.T) {
    // Has output chars → disconnected mid-stream
    rc := &model.RequestContext{SSEOutputChars: 200}
    applyStreamedTokenFallback(rc)
    if rc.DisconnectStage != "stream_mid" {
        t.Errorf("expected DisconnectStage=stream_mid, got %q", rc.DisconnectStage)
    }
}

func TestApplyStreamedTokenFallback_NoDisconnectStage_WhenAlreadySet(t *testing.T) {
    rc := &model.RequestContext{DisconnectStage: "before_upstream", TotalTokens: 0}
    applyStreamedTokenFallback(rc)
    if rc.DisconnectStage != "before_upstream" {
        t.Errorf("expected DisconnectStage to stay before_upstream, got %q", rc.DisconnectStage)
    }
}

func TestExtractFinishReason_OpenAI_Stop(t *testing.T) {
    rc := &model.RequestContext{}
    data := []byte(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
    extractFinishReason(data, rc)
    if rc.FinishReason != "stop" {
        t.Errorf("expected FinishReason=stop, got %q", rc.FinishReason)
    }
}

func TestExtractFinishReason_OpenAI_Length(t *testing.T) {
    rc := &model.RequestContext{}
    data := []byte(`{"choices":[{"finish_reason":"length"}]}`)
    extractFinishReason(data, rc)
    if rc.FinishReason != "length" {
        t.Errorf("expected FinishReason=length, got %q", rc.FinishReason)
    }
}

func TestExtractFinishReason_OpenAI_ToolCalls(t *testing.T) {
    rc := &model.RequestContext{}
    data := []byte(`{"choices":[{"finish_reason":"tool_calls"}]}`)
    extractFinishReason(data, rc)
    if rc.FinishReason != "tool_calls" {
        t.Errorf("expected FinishReason=tool_calls, got %q", rc.FinishReason)
    }
}

func TestExtractFinishReason_OpenAI_Null_NoEffect(t *testing.T) {
    rc := &model.RequestContext{}
    data := []byte(`{"choices":[{"finish_reason":null}]}`)
    extractFinishReason(data, rc)
    if rc.FinishReason != "" {
        t.Errorf("expected empty FinishReason for null, got %q", rc.FinishReason)
    }
}

func TestExtractFinishReason_Anthropic_EndTurn(t *testing.T) {
    rc := &model.RequestContext{}
    data := []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":40}}`)
    extractFinishReason(data, rc)
    if rc.FinishReason != "stop" {
        t.Errorf("expected FinishReason=stop for end_turn, got %q", rc.FinishReason)
    }
}

func TestExtractFinishReason_Anthropic_MaxTokens(t *testing.T) {
    rc := &model.RequestContext{}
    data := []byte(`{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`)
    extractFinishReason(data, rc)
    if rc.FinishReason != "length" {
        t.Errorf("expected FinishReason=length for max_tokens, got %q", rc.FinishReason)
    }
}

func TestExtractFinishReason_Anthropic_ToolUse(t *testing.T) {
    rc := &model.RequestContext{}
    data := []byte(`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`)
    extractFinishReason(data, rc)
    if rc.FinishReason != "tool_calls" {
        t.Errorf("expected FinishReason=tool_calls for tool_use, got %q", rc.FinishReason)
    }
}

func TestExtractFinishReason_DoesNotOverwrite(t *testing.T) {
    rc := &model.RequestContext{FinishReason: "stop"}
    data := []byte(`{"choices":[{"finish_reason":"length"}]}`)
    extractFinishReason(data, rc)
    if rc.FinishReason != "stop" {
        t.Errorf("expected FinishReason to stay stop, got %q", rc.FinishReason)
    }
}
```

- [ ] **Step 2: Run tests — expect FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/upstream/ -run "TestExtractStreamUsage_SetsToken|TestApplyStreamed|TestExtractFinishReason" -v
```

Expected: FAIL — `extractFinishReason` not defined; `TokenSource`/`DisconnectStage` not set yet.

- [ ] **Step 3: Add extractFinishReason to sse_transport.go**

Open `internal/upstream/sse_transport.go`. Append the following function at the end (before `type simpleError`):

```go
// extractFinishReason extracts the finish_reason from an SSE data chunk.
// Supports OpenAI choices[].finish_reason and Anthropic message_delta stop_reason.
// No-op if rc.FinishReason is already set (first reason wins).
func extractFinishReason(data []byte, rc *model.RequestContext) {
    if rc.FinishReason != "" {
        return // already set
    }
    var chunk struct {
        Choices []struct {
            FinishReason string `json:"finish_reason"`
        } `json:"choices"`
        Delta struct {
            StopReason string `json:"stop_reason"`
        } `json:"delta"`
    }
    if err := json.Unmarshal(data, &chunk); err != nil {
        return
    }
    for _, c := range chunk.Choices {
        if c.FinishReason != "" && c.FinishReason != "null" {
            rc.FinishReason = c.FinishReason
            return
        }
    }
    if chunk.Delta.StopReason != "" {
        switch chunk.Delta.StopReason {
        case "end_turn":
            rc.FinishReason = "stop"
        case "max_tokens":
            rc.FinishReason = "length"
        case "tool_use":
            rc.FinishReason = "tool_calls"
        default:
            rc.FinishReason = chunk.Delta.StopReason
        }
    }
}
```

- [ ] **Step 4: Update extractStreamUsage to set TokenSource="provider"**

In `extractStreamUsage`, after each path that sets `rc.TotalTokens` to a positive value, add `rc.TokenSource = "provider"`.

Replace the OpenAI block:
```go
    if err := json.Unmarshal(data, &openai); err == nil && openai.Usage != nil && openai.Usage.TotalTokens > 0 {
        rc.InputTokens = openai.Usage.PromptTokens
        rc.OutputTokens = openai.Usage.CompletionTokens
        rc.TotalTokens = openai.Usage.TotalTokens
        return
    }
```

With:
```go
    if err := json.Unmarshal(data, &openai); err == nil && openai.Usage != nil && openai.Usage.TotalTokens > 0 {
        rc.InputTokens = openai.Usage.PromptTokens
        rc.OutputTokens = openai.Usage.CompletionTokens
        rc.TotalTokens = openai.Usage.TotalTokens
        rc.TokenSource = "provider"
        return
    }
```

Replace the Anthropic message_delta block:
```go
    if err := json.Unmarshal(data, &msgDelta); err == nil && msgDelta.Type == "message_delta" {
        rc.OutputTokens = msgDelta.Usage.OutputTokens
        rc.TotalTokens = rc.InputTokens + rc.OutputTokens
        return
    }
```

With:
```go
    if err := json.Unmarshal(data, &msgDelta); err == nil && msgDelta.Type == "message_delta" {
        rc.OutputTokens = msgDelta.Usage.OutputTokens
        rc.TotalTokens = rc.InputTokens + rc.OutputTokens
        rc.TokenSource = "provider"
        return
    }
```

Replace the Gemini block:
```go
    if err := json.Unmarshal(data, &gemini); err == nil && gemini.UsageMetadata != nil && gemini.UsageMetadata.TotalTokenCount > 0 {
        rc.InputTokens = gemini.UsageMetadata.PromptTokenCount
        rc.OutputTokens = gemini.UsageMetadata.CandidatesTokenCount
        rc.TotalTokens = gemini.UsageMetadata.TotalTokenCount
    }
```

With:
```go
    if err := json.Unmarshal(data, &gemini); err == nil && gemini.UsageMetadata != nil && gemini.UsageMetadata.TotalTokenCount > 0 {
        rc.InputTokens = gemini.UsageMetadata.PromptTokenCount
        rc.OutputTokens = gemini.UsageMetadata.CandidatesTokenCount
        rc.TotalTokens = gemini.UsageMetadata.TotalTokenCount
        rc.TokenSource = "provider"
    }
```

- [ ] **Step 5: Update applyStreamedTokenFallback to set TokenSource and DisconnectStage**

Replace the entire `applyStreamedTokenFallback` function:

```go
// applyStreamedTokenFallback estimates token counts when the provider didn't return
// a usage block or the stream was interrupted. Called on ALL Streamed=true return
// paths, because once the LLM accepts a request, at minimum input tokens are consumed.
func applyStreamedTokenFallback(rc *model.RequestContext) {
    if rc.TotalTokens > 0 {
        return // real usage already captured — never overwrite
    }

    // Set TokenSource to "estimated" since we're falling back
    if rc.TokenSource == "" {
        rc.TokenSource = "estimated"
    }

    // Set DisconnectStage based on how far the stream got
    if rc.DisconnectStage == "" {
        if rc.SSEOutputChars == 0 {
            rc.DisconnectStage = "stream_start"
        } else {
            rc.DisconnectStage = "stream_mid"
        }
    }

    // Estimate output from accumulated content runes
    if rc.SSEOutputChars > 0 {
        rc.OutputTokens = rc.SSEOutputChars / 4
        if rc.OutputTokens < 1 {
            rc.OutputTokens = 1
        }
    }
    // Estimate input only if provider hasn't already set it (e.g. via Anthropic message_start)
    if rc.InputTokens == 0 {
        if rc.Std != nil && len(rc.Std.Messages) > 0 {
            total := 0
            for _, msg := range rc.Std.Messages {
                total += len(msg.Content)
            }
            rc.InputTokens = total / 4
        }
        if rc.InputTokens == 0 && rc.BodySize > 0 {
            rc.InputTokens = rc.BodySize / 4
        }
        if rc.InputTokens < 1 && (rc.OutputTokens > 0 || rc.SSEOutputChars > 0 || rc.BodySize > 0 || rc.Std != nil) {
            rc.InputTokens = 1
        }
    }
    if rc.InputTokens > 0 || rc.OutputTokens > 0 {
        rc.TotalTokens = rc.InputTokens + rc.OutputTokens
    }
}
```

- [ ] **Step 6: Add TTFB recording and UpstreamRequestID + FinishReason extraction to the SSE scan loop**

In `Stream()` in `sse_transport.go`, after reading `resp`, add UpstreamRequestID extraction:

After this line:
```go
    if resp.StatusCode >= 400 {
```

Before the early return, but AFTER the `resp.StatusCode >= 400` check passes (i.e., when status is 2xx), add:

Find the block that writes headers to the client and add the UpstreamRequestID read. Insert after `defer resp.Body.Close()` but before the `resp.StatusCode >= 400` check won't fit cleanly — instead place it after the error return, in the success path. Specifically, after this block:

```go
    if resp.StatusCode >= 400 {
        return &model.UpstreamResult{
            StatusCode: resp.StatusCode,
            Error:      errUpstreamHTTPError,
            Latency:    time.Since(start),
        }
    }
```

Add:
```go
    // Capture upstream's request ID for correlation
    if id := resp.Header.Get("x-request-id"); id != "" {
        rc.UpstreamRequestID = id
    }
    if id := resp.Header.Get("X-Request-Id"); id != "" && rc.UpstreamRequestID == "" {
        rc.UpstreamRequestID = id
    }
```

Then update the scan loop. Replace the existing scan loop body:

```go
    scanner := bufio.NewScanner(resp.Body)
    scanner.Buffer(make([]byte, 0, 4*1024), 64*1024) // 4KB initial, 64KB max (LLM SSE chunks are typically <1KB)

    for scanner.Scan() {
        line := scanner.Bytes()

        select {
        case <-ctx.Done():
            slog.Warn("SSE context cancelled", "request_id", rc.RequestID)
            applyStreamedTokenFallback(rc)
            return &model.UpstreamResult{
                Success:    false,
                StatusCode: resp.StatusCode,
                Streamed:   true,
                Error:      ctx.Err(),
                Latency:    time.Since(start),
            }
        default:
        }

        // Extract usage from SSE data lines (typically in the last chunk before [DONE])
        if bytes.HasPrefix(line, []byte("data: ")) {
            data := line[6:]
            if !bytes.Equal(data, []byte("[DONE]")) {
                if bytes.Contains(data, []byte(`"usage"`)) || bytes.Contains(data, []byte(`"usageMetadata"`)) {
                    extractStreamUsage(data, rc)
                }
                if bytes.Contains(data, []byte(`"content"`)) || bytes.Contains(data, []byte(`"text"`)) {
                    rc.SSEOutputChars += deltaTextLen(data)
                }
            }
        }
```

With:

```go
    scanner := bufio.NewScanner(resp.Body)
    scanner.Buffer(make([]byte, 0, 4*1024), 64*1024) // 4KB initial, 64KB max (LLM SSE chunks are typically <1KB)

    var ttfbRecorded bool

    for scanner.Scan() {
        line := scanner.Bytes()

        select {
        case <-ctx.Done():
            slog.Warn("SSE context cancelled", "request_id", rc.RequestID)
            applyStreamedTokenFallback(rc)
            return &model.UpstreamResult{
                Success:    false,
                StatusCode: resp.StatusCode,
                Streamed:   true,
                Error:      ctx.Err(),
                Latency:    time.Since(start),
            }
        default:
        }

        // Extract analytics from SSE data lines
        if bytes.HasPrefix(line, []byte("data: ")) {
            data := line[6:]
            if !bytes.Equal(data, []byte("[DONE]")) {
                // Record time-to-first-byte on the first non-empty data chunk
                if !ttfbRecorded && len(data) > 2 {
                    rc.TTFBMs = time.Since(rc.StartTime).Milliseconds()
                    ttfbRecorded = true
                }
                if bytes.Contains(data, []byte(`"usage"`)) || bytes.Contains(data, []byte(`"usageMetadata"`)) {
                    extractStreamUsage(data, rc)
                }
                if bytes.Contains(data, []byte(`"content"`)) || bytes.Contains(data, []byte(`"text"`)) {
                    rc.SSEOutputChars += deltaTextLen(data)
                }
                if bytes.Contains(data, []byte(`"finish_reason":`)) &&
                    !bytes.Contains(data, []byte(`"finish_reason":null`)) {
                    extractFinishReason(data, rc)
                }
                // Anthropic stop_reason in message_delta
                if bytes.Contains(data, []byte(`"stop_reason":`)) &&
                    !bytes.Contains(data, []byte(`"stop_reason":null`)) {
                    extractFinishReason(data, rc)
                }
            }
        }
```

- [ ] **Step 7: Update transport.go (non-streaming) to read UpstreamRequestID and set TokenSource**

Open `internal/upstream/transport.go`. In the `Do()` method, after reading the response body, add:

Replace:
```go
    headers := make(map[string]string)
    for k := range resp.Header {
        headers[k] = resp.Header.Get(k)
    }

    return &model.UpstreamResult{
        Success:    resp.StatusCode >= 200 && resp.StatusCode < 300,
        StatusCode: resp.StatusCode,
        Body:       body,
        Headers:    headers,
        Latency:    time.Since(start),
    }
```

With:
```go
    headers := make(map[string]string)
    for k := range resp.Header {
        headers[k] = resp.Header.Get(k)
    }

    // Capture upstream correlation ID
    if id := resp.Header.Get("x-request-id"); id != "" && rc.UpstreamRequestID == "" {
        rc.UpstreamRequestID = id
    }

    return &model.UpstreamResult{
        Success:    resp.StatusCode >= 200 && resp.StatusCode < 300,
        StatusCode: resp.StatusCode,
        Body:       body,
        Headers:    headers,
        Latency:    time.Since(start),
    }
```

Note: `TokenSource` for non-streaming is set in Task 5 by `ExtractUsage` (which knows whether real usage was found).

- [ ] **Step 8: Run transport enrichment tests — expect PASS**

```
cd D:/github/tokenplatform-gateway && go test ./internal/upstream/ -run "TestExtractStreamUsage_SetsToken|TestApplyStreamed|TestExtractFinishReason" -v
```

Expected: PASS.

- [ ] **Step 9: Run full test suite**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

Expected: PASS.

- [ ] **Step 10: Commit**

```bash
git add internal/upstream/sse_transport.go internal/upstream/transport.go internal/upstream/sse_transport_test.go
git commit -m "feat(transport): record TTFB, UpstreamRequestID, TokenSource, DisconnectStage, FinishReason in SSE and non-streaming transport"
```

---

## Task 5: Response Enrichment — FinishReason, ResponseSizeBytes, IsIdempotentReplay

**Goal:** Extract `FinishReason` and set `TokenSource="provider"` in the non-streaming `ExtractUsage`. Set `rc.ResponseSizeBytes` in `WriteResult`. Set `rc.IsIdempotentReplay=true` in `server.go` when serving an idempotency cache hit.

**Files:**
- Modify: `internal/response/usage_extractor.go`
- Modify: `internal/response/responder.go`
- Modify: `internal/ingress/server.go`
- Modify: `internal/response/usage_extractor_test.go`

---

- [ ] **Step 1: Write failing tests for response enrichment**

Open `internal/response/usage_extractor_test.go`. Append:

```go
// Task 5 — FinishReason and TokenSource extraction tests.

func TestExtractUsage_SetsFinishReason_Stop(t *testing.T) {
    body := []byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":5,"completion_tokens":10,"total_tokens":15}}`)
    rc := model.NewRequestContext(60000)

    ExtractUsage(body, rc)

    if rc.FinishReason != "stop" {
        t.Errorf("expected FinishReason=stop, got %q", rc.FinishReason)
    }
}

func TestExtractUsage_SetsFinishReason_Length(t *testing.T) {
    body := []byte(`{"choices":[{"finish_reason":"length"}],"usage":{"prompt_tokens":5,"completion_tokens":10,"total_tokens":15}}`)
    rc := model.NewRequestContext(60000)

    ExtractUsage(body, rc)

    if rc.FinishReason != "length" {
        t.Errorf("expected FinishReason=length, got %q", rc.FinishReason)
    }
}

func TestExtractUsage_Anthropic_StopReason_EndTurn(t *testing.T) {
    // Anthropic non-streaming response uses stop_reason at top level
    body := []byte(`{"id":"msg_1","type":"message","role":"assistant","content":[],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":20}}`)
    rc := model.NewRequestContext(60000)

    ExtractUsage(body, rc)

    if rc.FinishReason != "stop" {
        t.Errorf("expected FinishReason=stop for end_turn, got %q", rc.FinishReason)
    }
}

func TestExtractUsage_Anthropic_StopReason_MaxTokens(t *testing.T) {
    body := []byte(`{"stop_reason":"max_tokens","usage":{"input_tokens":10,"output_tokens":20}}`)
    rc := model.NewRequestContext(60000)

    ExtractUsage(body, rc)

    if rc.FinishReason != "length" {
        t.Errorf("expected FinishReason=length for max_tokens, got %q", rc.FinishReason)
    }
}

func TestExtractUsage_SetsTokenSource_Provider(t *testing.T) {
    body := []byte(`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":10,"total_tokens":15}}`)
    rc := model.NewRequestContext(60000)

    ExtractUsage(body, rc)

    if rc.TokenSource != "provider" {
        t.Errorf("expected TokenSource=provider when usage returned, got %q", rc.TokenSource)
    }
}

func TestExtractUsage_NoUsage_TokenSourceEmpty(t *testing.T) {
    body := []byte(`{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
    rc := model.NewRequestContext(60000)

    ExtractUsage(body, rc)

    if rc.TokenSource != "" {
        t.Errorf("expected TokenSource empty when no usage, got %q", rc.TokenSource)
    }
}

func TestExtractUsage_Anthropic_InputOutputTokens(t *testing.T) {
    // Anthropic non-streaming returns input_tokens/output_tokens, not prompt_tokens/completion_tokens
    body := []byte(`{"usage":{"input_tokens":15,"output_tokens":25}}`)
    rc := model.NewRequestContext(60000)

    ExtractUsage(body, rc)

    if rc.InputTokens != 15 {
        t.Errorf("expected InputTokens=15 for Anthropic usage, got %d", rc.InputTokens)
    }
    if rc.OutputTokens != 25 {
        t.Errorf("expected OutputTokens=25 for Anthropic usage, got %d", rc.OutputTokens)
    }
    if rc.TotalTokens != 40 {
        t.Errorf("expected TotalTokens=40 for Anthropic usage, got %d", rc.TotalTokens)
    }
}
```

- [ ] **Step 2: Run tests — expect FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/response/ -run "TestExtractUsage_Sets|TestExtractUsage_Anthropic|TestExtractUsage_No" -v
```

Expected: FAIL — `FinishReason` and `TokenSource` not set yet.

- [ ] **Step 3: Rewrite ExtractUsage in usage_extractor.go**

Replace the entire file content of `internal/response/usage_extractor.go`:

```go
package response

import (
    "encoding/json"

    "github.com/tokenplatform/gateway/internal/model"
)

// usageResponse matches multiple provider response shapes for usage extraction.
type usageResponse struct {
    // OpenAI / standard
    Usage *openAIUsage `json:"usage"`
    // OpenAI choices for finish_reason
    Choices []struct {
        FinishReason string `json:"finish_reason"`
    } `json:"choices"`
    // Anthropic non-streaming: stop_reason at top level
    StopReason string `json:"stop_reason"`
}

type openAIUsage struct {
    // OpenAI field names
    PromptTokens     int `json:"prompt_tokens"`
    CompletionTokens int `json:"completion_tokens"`
    TotalTokens      int `json:"total_tokens"`
    // Anthropic field names (non-streaming)
    InputTokens  int `json:"input_tokens"`
    OutputTokens int `json:"output_tokens"`
}

// ExtractUsage parses the upstream response body for token usage, finish_reason,
// and token source. Supports OpenAI and Anthropic non-streaming response shapes.
// Design ref: 网关功能.md 六-1 响应 usage 提取 + event-model-enrichment plan
func ExtractUsage(body []byte, rc *model.RequestContext) {
    var resp usageResponse
    if err := json.Unmarshal(body, &resp); err != nil {
        return
    }

    if resp.Usage != nil {
        // OpenAI shape: prompt_tokens / completion_tokens / total_tokens
        if resp.Usage.TotalTokens > 0 {
            rc.InputTokens = resp.Usage.PromptTokens
            rc.OutputTokens = resp.Usage.CompletionTokens
            rc.TotalTokens = resp.Usage.TotalTokens
            rc.TokenSource = "provider"
        } else if resp.Usage.InputTokens > 0 || resp.Usage.OutputTokens > 0 {
            // Anthropic shape: input_tokens / output_tokens (no total_tokens field)
            rc.InputTokens = resp.Usage.InputTokens
            rc.OutputTokens = resp.Usage.OutputTokens
            rc.TotalTokens = rc.InputTokens + rc.OutputTokens
            rc.TokenSource = "provider"
        }
    }

    // finish_reason from OpenAI choices[0]
    if len(resp.Choices) > 0 && resp.Choices[0].FinishReason != "" {
        rc.FinishReason = resp.Choices[0].FinishReason
    }

    // stop_reason from Anthropic non-streaming
    if resp.StopReason != "" && rc.FinishReason == "" {
        switch resp.StopReason {
        case "end_turn":
            rc.FinishReason = "stop"
        case "max_tokens":
            rc.FinishReason = "length"
        case "tool_use":
            rc.FinishReason = "tool_calls"
        default:
            rc.FinishReason = resp.StopReason
        }
    }
}

// ExtractUsageFromSSELine extracts usage from a single SSE data line.
// In streaming, usage appears in the last chunk before [DONE].
// Kept for compatibility; prefer extractStreamUsage in sse_transport.go for streaming paths.
func ExtractUsageFromSSELine(line []byte, rc *model.RequestContext) {
    if len(line) < 6 {
        return
    }
    jsonData := line
    if len(line) > 6 && string(line[:6]) == "data: " {
        jsonData = line[6:]
    }

    var resp struct {
        Usage *openAIUsage `json:"usage"`
    }
    if err := json.Unmarshal(jsonData, &resp); err != nil || resp.Usage == nil {
        return
    }
    rc.InputTokens = resp.Usage.PromptTokens
    rc.OutputTokens = resp.Usage.CompletionTokens
    rc.TotalTokens = resp.Usage.TotalTokens
}
```

- [ ] **Step 4: Set ResponseSizeBytes in responder.go**

Open `internal/response/responder.go`. In `WriteResult`, after writing the formatted response, set `rc.ResponseSizeBytes`.

In the formatter path, replace:
```go
                    w.Header().Set("Content-Type", formatter.ContentType())
                    w.WriteHeader(result.StatusCode)
                    w.Write(formatted)
                    rc.ResponseBody = formatted // for idempotency cache
                    return
```

With:
```go
                    w.Header().Set("Content-Type", formatter.ContentType())
                    w.WriteHeader(result.StatusCode)
                    w.Write(formatted)
                    rc.ResponseBody = formatted // for idempotency cache
                    rc.ResponseSizeBytes = len(formatted)
                    return
```

In the passthrough path, replace:
```go
    w.WriteHeader(result.StatusCode)
    w.Write(result.Body)
    rc.ResponseBody = result.Body // for idempotency cache
```

With:
```go
    w.WriteHeader(result.StatusCode)
    w.Write(result.Body)
    rc.ResponseBody = result.Body // for idempotency cache
    rc.ResponseSizeBytes = len(result.Body)
```

- [ ] **Step 5: Set IsIdempotentReplay in server.go**

Open `internal/ingress/server.go`. In `authAndDispatch`, find the idempotency cache hit block:

```go
    // Idempotency cache hit → short-circuit return cached response
    if rc.IdempotencyCachedResponse != "" {
        w.Header().Set("Content-Type", "application/json")
        w.Header().Set("X-Request-ID", rc.RequestID)
        w.Header().Set("X-Idempotent-Replayed", "true")
        w.WriteHeader(http.StatusOK)
        w.Write([]byte(rc.IdempotencyCachedResponse))
        return
    }
```

Replace with:
```go
    // Idempotency cache hit → short-circuit return cached response
    if rc.IdempotencyCachedResponse != "" {
        rc.IsIdempotentReplay = true
        w.Header().Set("Content-Type", "application/json")
        w.Header().Set("X-Request-ID", rc.RequestID)
        w.Header().Set("X-Idempotent-Replayed", "true")
        w.WriteHeader(http.StatusOK)
        w.Write([]byte(rc.IdempotencyCachedResponse))
        return
    }
```

- [ ] **Step 6: Run response enrichment tests — expect PASS**

```
cd D:/github/tokenplatform-gateway && go test ./internal/response/ -run "TestExtractUsage_Sets|TestExtractUsage_Anthropic|TestExtractUsage_No" -v
```

Expected: PASS.

- [ ] **Step 7: Run full test suite**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

Expected: PASS (event_builder_test.go may still fail due to old field references — those get fixed in Task 6).

- [ ] **Step 8: Commit**

```bash
git add internal/response/usage_extractor.go internal/response/responder.go \
        internal/response/usage_extractor_test.go internal/ingress/server.go
git commit -m "feat(response): extract FinishReason/TokenSource/Anthropic usage, set ResponseSizeBytes, mark IsIdempotentReplay"
```

---

## Task 6: Event Builder — rewrite BuildUsageEvent, update BuildErrorEvent, fix tests

**Goal:** Rewrite `BuildUsageEvent` to map all new `rc` fields to the new `UsageEvent` struct. Update `BuildErrorEvent` to populate the new `ErrorEvent` fields. Fix all broken tests from the model change in Task 1.

**Files:**
- Modify: `internal/response/event_builder.go`
- Modify: `internal/response/event_builder_test.go`

---

- [ ] **Step 1: Rewrite event_builder_test.go with tests for new fields**

Replace the entire content of `internal/response/event_builder_test.go`:

```go
package response

import (
    "testing"
    "time"

    "github.com/tokenplatform/gateway/internal/model"
)

// TestBuildUsageEvent_RequiredFields verifies identity, attribution, token, and timing fields.
// Design ref: event-model-enrichment plan §Task6
func TestBuildUsageEvent_RequiredFields(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.StartTime = time.Now().Add(-100 * time.Millisecond)
    rc.TenantID = "tenant-1"
    rc.KeyID = "key-1"
    rc.Model = "gpt-4o"
    rc.UpstreamModel = "gpt-4o-2024-08-06"
    rc.InputTokens = 100
    rc.OutputTokens = 200
    rc.TotalTokens = 300
    rc.StatusCode = 200
    rc.Stream = true
    rc.TokenSource = "provider"

    event := BuildUsageEvent(rc)

    if event.EventID == "" {
        t.Error("expected non-empty EventID")
    }
    if event.RequestID != rc.RequestID {
        t.Errorf("expected RequestID %s, got %s", rc.RequestID, event.RequestID)
    }
    if event.TenantID != "tenant-1" {
        t.Error("wrong TenantID")
    }
    if event.PromptTokens != 100 {
        t.Errorf("expected PromptTokens=100, got %d", event.PromptTokens)
    }
    if event.CompletionTokens != 200 {
        t.Errorf("expected CompletionTokens=200, got %d", event.CompletionTokens)
    }
    if event.TotalTokens != 300 {
        t.Errorf("expected TotalTokens=300, got %d", event.TotalTokens)
    }
    if event.Status != "success" {
        t.Errorf("expected status=success for 200, got %q", event.Status)
    }
    if !event.IsStream {
        t.Error("expected IsStream=true")
    }
    if event.LatencyMs < 50 {
        t.Errorf("expected latency >= 50ms, got %d", event.LatencyMs)
    }
    if event.TokenSource != "provider" {
        t.Errorf("expected TokenSource=provider, got %q", event.TokenSource)
    }
    if event.StartTime == 0 {
        t.Error("expected StartTime to be set")
    }
    if event.EndTime == 0 {
        t.Error("expected EndTime to be set")
    }
    if event.Ts == 0 {
        t.Error("expected Ts to be set")
    }
}

// TestBuildUsageEvent_UniqueIDs verifies EventIDs are unique across calls.
func TestBuildUsageEvent_UniqueIDs(t *testing.T) {
    rc := model.NewRequestContext(60000)
    e1 := BuildUsageEvent(rc)
    e2 := BuildUsageEvent(rc)

    if e1.EventID == e2.EventID {
        t.Error("expected unique EventIDs")
    }
}

// TestBuildUsageEvent_StatusFailure verifies Status="failure" for non-2xx.
func TestBuildUsageEvent_StatusFailure(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.StatusCode = 500

    event := BuildUsageEvent(rc)
    if event.Status != "failure" {
        t.Errorf("expected status=failure for 500, got %q", event.Status)
    }
}

// TestBuildUsageEvent_StatusFailure_Zero verifies Status="failure" when StatusCode=0.
func TestBuildUsageEvent_StatusFailure_Zero(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.StatusCode = 0

    event := BuildUsageEvent(rc)
    if event.Status != "failure" {
        t.Errorf("expected status=failure for 0, got %q", event.Status)
    }
}

// TestBuildUsageEvent_AttributionFields verifies all attribution fields are mapped.
func TestBuildUsageEvent_AttributionFields(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.TenantID = "t1"
    rc.KeyID = "k1"
    rc.ClientIP = "1.2.3.4"
    rc.UserAgent = "openai-python/1.35"
    rc.EndUser = "alice@example.com"
    rc.AppName = "billing-svc"
    rc.SessionID = "sess-xyz"
    rc.AuthCacheHit = "lru"

    meta := &model.KeyMeta{EntitlementID: "ent-001"}
    rc.Meta = meta

    event := BuildUsageEvent(rc)

    if event.RequesterIP != "1.2.3.4" {
        t.Errorf("RequesterIP: got %q", event.RequesterIP)
    }
    if event.UserAgent != "openai-python/1.35" {
        t.Errorf("UserAgent: got %q", event.UserAgent)
    }
    if event.EndUser != "alice@example.com" {
        t.Errorf("EndUser: got %q", event.EndUser)
    }
    if event.AppName != "billing-svc" {
        t.Errorf("AppName: got %q", event.AppName)
    }
    if event.SessionID != "sess-xyz" {
        t.Errorf("SessionID: got %q", event.SessionID)
    }
    if event.EntitlementID != "ent-001" {
        t.Errorf("EntitlementID: got %q", event.EntitlementID)
    }
    if event.AuthCacheHit != "lru" {
        t.Errorf("AuthCacheHit: got %q", event.AuthCacheHit)
    }
}

// TestBuildUsageEvent_BusinessContext verifies metadata, tags, call characteristics.
func TestBuildUsageEvent_BusinessContext(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.Metadata = map[string]string{"env": "prod"}
    rc.Tags = []string{"billing:team-a"}
    rc.CallType = "chat"
    rc.InboundProtocol = "openai"
    rc.APIPath = "/v1/chat/completions"

    event := BuildUsageEvent(rc)

    if event.Metadata["env"] != "prod" {
        t.Errorf("Metadata: got %v", event.Metadata)
    }
    if len(event.Tags) != 1 || event.Tags[0] != "billing:team-a" {
        t.Errorf("Tags: got %v", event.Tags)
    }
    if event.CallType != "chat" {
        t.Errorf("CallType: got %q", event.CallType)
    }
    if event.InboundProtocol != "openai" {
        t.Errorf("InboundProtocol: got %q", event.InboundProtocol)
    }
    if event.APIPath != "/v1/chat/completions" {
        t.Errorf("APIPath: got %q", event.APIPath)
    }
}

// TestBuildUsageEvent_RoutingFields verifies model, provider, and fallback fields.
func TestBuildUsageEvent_RoutingFields(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.Model = "gpt-4o"
    rc.ProviderID = "openai"
    rc.UpstreamModel = "gpt-4o-2024-08-06"
    rc.UpstreamKeyID = "key-uuid-abc"
    rc.AccountID = "acct-123"
    rc.IsFallback = true
    rc.FallbackCount = 2

    event := BuildUsageEvent(rc)

    if event.Model != "gpt-4o" {
        t.Errorf("Model: got %q", event.Model)
    }
    if event.Provider != "openai" {
        t.Errorf("Provider: got %q", event.Provider)
    }
    if event.UpstreamKeyID != "key-uuid-abc" {
        t.Errorf("UpstreamKeyID: got %q", event.UpstreamKeyID)
    }
    if event.AccountID != "acct-123" {
        t.Errorf("AccountID: got %q", event.AccountID)
    }
    if !event.IsFallback {
        t.Error("IsFallback: expected true")
    }
    if event.FallbackCount != 2 {
        t.Errorf("FallbackCount: got %d", event.FallbackCount)
    }
}

// TestBuildUsageEvent_RequestProperties verifies message-level analytics fields.
func TestBuildUsageEvent_RequestProperties(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.MessageCount = 5
    rc.HasToolCalls = true
    rc.HasVision = false
    rc.ModelParameters = map[string]any{"temperature": 0.7, "max_tokens": 1000}

    event := BuildUsageEvent(rc)

    if event.MessageCount != 5 {
        t.Errorf("MessageCount: got %d", event.MessageCount)
    }
    if !event.HasToolCalls {
        t.Error("HasToolCalls: expected true")
    }
    if event.ModelParameters["temperature"] != 0.7 {
        t.Errorf("ModelParameters: got %v", event.ModelParameters)
    }
}

// TestBuildUsageEvent_StatusAndQuality verifies response quality fields.
func TestBuildUsageEvent_StatusAndQuality(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.StatusCode = 200
    rc.FinishReason = "stop"
    rc.ResponseSizeBytes = 2048
    rc.IsIdempotentReplay = true
    rc.TTFBMs = 120
    rc.UpstreamRequestID = "req_upstream_abc"

    event := BuildUsageEvent(rc)

    if event.FinishReason != "stop" {
        t.Errorf("FinishReason: got %q", event.FinishReason)
    }
    if event.ResponseSizeBytes != 2048 {
        t.Errorf("ResponseSizeBytes: got %d", event.ResponseSizeBytes)
    }
    if !event.IsIdempotentReplay {
        t.Error("IsIdempotentReplay: expected true")
    }
    if event.TTFBMs != 120 {
        t.Errorf("TTFBMs: got %d", event.TTFBMs)
    }
    if event.UpstreamRequestID != "req_upstream_abc" {
        t.Errorf("UpstreamRequestID: got %q", event.UpstreamRequestID)
    }
}

// TestBuildUsageEvent_DisconnectAndTokenSource verifies streaming anomaly fields.
func TestBuildUsageEvent_DisconnectAndTokenSource(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.DisconnectStage = "stream_mid"
    rc.TokenSource = "estimated"

    event := BuildUsageEvent(rc)

    if event.DisconnectStage != "stream_mid" {
        t.Errorf("DisconnectStage: got %q", event.DisconnectStage)
    }
    if event.TokenSource != "estimated" {
        t.Errorf("TokenSource: got %q", event.TokenSource)
    }
}

// TestBuildUsageEvent_TokenSource_DefaultProvider verifies that when TotalTokens>0
// but TokenSource is empty, the event reports "provider" as the source.
func TestBuildUsageEvent_TokenSource_DefaultProvider(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.TotalTokens = 100
    rc.TokenSource = "" // not explicitly set

    event := BuildUsageEvent(rc)
    if event.TokenSource != "provider" {
        t.Errorf("expected TokenSource=provider when TotalTokens>0 and TokenSource empty, got %q", event.TokenSource)
    }
}

// TestBuildUsageEvent_TokenSource_DefaultEstimated verifies that when TotalTokens==0
// and TokenSource is empty, the event reports "estimated".
func TestBuildUsageEvent_TokenSource_DefaultEstimated(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.TotalTokens = 0
    rc.TokenSource = ""

    event := BuildUsageEvent(rc)
    if event.TokenSource != "estimated" {
        t.Errorf("expected TokenSource=estimated when TotalTokens==0 and TokenSource empty, got %q", event.TokenSource)
    }
}

// TestBuildUsageEvent_ModuleTrace verifies all trace fields propagate.
func TestBuildUsageEvent_ModuleTrace(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.Trace.IngressUs = 100
    rc.Trace.AuthUs = 200
    rc.Trace.RoutingUs = 50
    rc.Trace.FlowControlUs = 30
    rc.Trace.AdaptUs = 20
    rc.Trace.ForwardUs = 5000
    rc.Trace.ResponseUs = 400
    rc.Trace.DispatchUs = 5500

    event := BuildUsageEvent(rc)

    if event.IngressUs != 100 { t.Errorf("IngressUs: got %d", event.IngressUs) }
    if event.AuthUs != 200 { t.Errorf("AuthUs: got %d", event.AuthUs) }
    if event.RoutingUs != 50 { t.Errorf("RoutingUs: got %d", event.RoutingUs) }
    if event.FlowControlUs != 30 { t.Errorf("FlowControlUs: got %d", event.FlowControlUs) }
    if event.AdaptUs != 20 { t.Errorf("AdaptUs: got %d", event.AdaptUs) }
    if event.ForwardUs != 5000 { t.Errorf("ForwardUs: got %d", event.ForwardUs) }
    if event.ResponseUs != 400 { t.Errorf("ResponseUs: got %d", event.ResponseUs) }
    if event.DispatchUs != 5500 { t.Errorf("DispatchUs: got %d", event.DispatchUs) }
}

// TestBuildErrorEvent verifies the ErrorEvent fields are populated correctly.
func TestBuildErrorEvent(t *testing.T) {
    rc := model.NewRequestContext(60000)
    rc.TenantID = "tenant-1"
    rc.KeyID = "key-1"
    rc.Model = "gpt-4o"
    rc.ClientIP = "5.6.7.8"
    rc.UserAgent = "curl/7.88"
    rc.AppName = "test-app"
    rc.APIPath = "/v1/chat/completions"

    event := BuildErrorEvent(rc, "upstream", "timeout", model.ErrGatewayTimeout)

    if event.EventID == "" {
        t.Error("expected non-empty EventID")
    }
    if event.FailStage != "upstream" {
        t.Errorf("expected stage upstream, got %s", event.FailStage)
    }
    if event.ErrorType != "timeout" {
        t.Errorf("expected type timeout, got %s", event.ErrorType)
    }
    if event.StatusCode != 504 {
        t.Errorf("expected 504, got %d", event.StatusCode)
    }
    if event.RequesterIP != "5.6.7.8" {
        t.Errorf("RequesterIP: got %q", event.RequesterIP)
    }
    if event.UserAgent != "curl/7.88" {
        t.Errorf("UserAgent: got %q", event.UserAgent)
    }
    if event.AppName != "test-app" {
        t.Errorf("AppName: got %q", event.AppName)
    }
    if event.APIPath != "/v1/chat/completions" {
        t.Errorf("APIPath: got %q", event.APIPath)
    }
    if event.Ts == 0 {
        t.Error("expected Ts to be set")
    }
}

var _ = time.Now // ensure import
```

- [ ] **Step 2: Run tests — expect FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/response/ -run "TestBuildUsageEvent|TestBuildErrorEvent" -v
```

Expected: FAIL — old `BuildUsageEvent` doesn't map new fields; references old struct fields like `Success` and `InputTokens`.

- [ ] **Step 3: Rewrite event_builder.go**

Replace the entire content of `internal/response/event_builder.go`:

```go
package response

import (
    "time"

    "github.com/google/uuid"
    "github.com/tokenplatform/gateway/internal/model"
)

// BuildUsageEvent creates a UsageEvent from the completed RequestContext.
// Maps all enriched RC fields to the full analytics payload.
// Design ref: event-model-enrichment plan 2026-04-22 §Task6
func BuildUsageEvent(rc *model.RequestContext) *model.UsageEvent {
    now := time.Now()

    entitlementID := ""
    if rc.Meta != nil {
        entitlementID = rc.Meta.EntitlementID
    }

    status := "success"
    if rc.StatusCode >= 400 || rc.StatusCode == 0 {
        status = "failure"
    }

    tokenSource := rc.TokenSource
    if tokenSource == "" {
        if rc.TotalTokens > 0 {
            tokenSource = "provider"
        } else {
            tokenSource = "estimated"
        }
    }

    return &model.UsageEvent{
        // Event identity
        EventID:   uuid.New().String(),
        RequestID: rc.RequestID,
        Ts:        now.UnixNano(),

        // Attribution
        TenantID:      rc.TenantID,
        KeyID:         rc.KeyID,
        EntitlementID: entitlementID,
        EndUser:       rc.EndUser,
        RequesterIP:   rc.ClientIP,
        UserAgent:     rc.UserAgent,

        // Business context
        Metadata:  rc.Metadata,
        Tags:      rc.Tags,
        AppName:   rc.AppName,
        SessionID: rc.SessionID,

        // Call characteristics
        CallType:        rc.CallType,
        InboundProtocol: rc.InboundProtocol,
        APIPath:         rc.APIPath,
        IsStream:        rc.Stream,

        // Model & routing
        Model:         rc.Model,
        Provider:      rc.ProviderID,
        UpstreamModel: rc.UpstreamModel,
        UpstreamKeyID: rc.UpstreamKeyID,
        AccountID:     rc.AccountID,
        IsFallback:    rc.IsFallback,
        FallbackCount: rc.FallbackCount,

        // Request properties
        MessageCount:    rc.MessageCount,
        ModelParameters: rc.ModelParameters,
        HasToolCalls:    rc.HasToolCalls,
        HasVision:       rc.HasVision,

        // Token metering
        PromptTokens:     rc.InputTokens,
        CompletionTokens: rc.OutputTokens,
        TotalTokens:      rc.TotalTokens,
        TokenSource:      tokenSource,

        // Status & quality
        Status:             status,
        StatusCode:         rc.StatusCode,
        FinishReason:       rc.FinishReason,
        DisconnectStage:    rc.DisconnectStage,
        IsIdempotentReplay: rc.IsIdempotentReplay,
        ResponseSizeBytes:  rc.ResponseSizeBytes,

        // Upstream correlation
        UpstreamRequestID: rc.UpstreamRequestID,

        // Timing
        StartTime: rc.StartTime.UnixNano(),
        EndTime:   now.UnixNano(),
        TTFBMs:    rc.TTFBMs,
        LatencyMs: now.Sub(rc.StartTime).Milliseconds(),

        // Auth
        AuthCacheHit: rc.AuthCacheHit,

        // Module trace
        IngressUs:     rc.Trace.IngressUs,
        AuthUs:        rc.Trace.AuthUs,
        RoutingUs:     rc.Trace.RoutingUs,
        FlowControlUs: rc.Trace.FlowControlUs,
        AdaptUs:       rc.Trace.AdaptUs,
        ForwardUs:     rc.Trace.ForwardUs,
        ResponseUs:    rc.Trace.ResponseUs,
        DispatchUs:    rc.Trace.DispatchUs,
    }
}

// BuildErrorEvent creates an ErrorEvent from a failed request.
// Design ref: 网关功能.md 七-3 ErrorEvent 组装
func BuildErrorEvent(rc *model.RequestContext, stage string, errType string, apiErr *model.APIError) *model.ErrorEvent {
    return &model.ErrorEvent{
        EventID:   uuid.New().String(),
        RequestID: rc.RequestID,
        TenantID:  rc.TenantID,
        KeyID:     rc.KeyID,
        Model:     rc.Model,

        // Attribution for cross-event correlation
        RequesterIP: rc.ClientIP,
        UserAgent:   rc.UserAgent,
        AppName:     rc.AppName,
        APIPath:     rc.APIPath,

        FailStage: stage,
        ErrorType: errType,
        ErrorCode: apiErr.Code,
        Message:   apiErr.Message,

        StatusCode: apiErr.HTTPStatus,
        Ts:         time.Now().UnixNano(),
    }
}
```

- [ ] **Step 4: Run event builder tests — expect PASS**

```
cd D:/github/tokenplatform-gateway && go test ./internal/response/ -run "TestBuildUsageEvent|TestBuildErrorEvent" -v
```

Expected: PASS.

- [ ] **Step 5: Run full test suite**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

Expected: all PASS — this is the integration checkpoint.

- [ ] **Step 6: Commit**

```bash
git add internal/response/event_builder.go internal/response/event_builder_test.go
git commit -m "feat(events): rewrite BuildUsageEvent to full 55-field analytics payload; update BuildErrorEvent with attribution fields"
```

---

## Task 7: Update CLAUDE.md with new event model description

**Goal:** Document the new `UsageEvent` structure and the data collection architecture in `CLAUDE.md` so future agents have context.

**Files:**
- Modify: `CLAUDE.md`

---

- [ ] **Step 1: Find the existing CLAUDE.md**

```
ls /d/github/tokenplatform-gateway/CLAUDE.md
```

- [ ] **Step 2: Read the existing CLAUDE.md to find the right insertion point**

Read `CLAUDE.md` and find the section about events or metering. Insert the new event model description after the existing events section (or create a new section if none exists).

- [ ] **Step 3: Add event model section to CLAUDE.md**

Add the following section to CLAUDE.md (in the appropriate place, after existing event/metering documentation):

```markdown
## Event Model (UsageEvent)

Every request emits a `UsageEvent` after completion. The event is assembled by `BuildUsageEvent(rc)` in `internal/response/event_builder.go` from the enriched `RequestContext`.

### Data collection points

| Layer | File | Fields populated |
|-------|------|-----------------|
| Ingress decoder | `internal/ingress/decoder.go` | `ClientIP`, `UserAgent`, `APIPath`, `AppName`, `SessionID`, `CallType`, `EndUser`, `MessageCount`, `HasToolCalls`, `HasVision`, `ModelParameters`, `Metadata`, `Tags` |
| Auth chain | `internal/auth/` | `AuthCacheHit`, `IsIdempotentReplay` (set in server.go) |
| Executor | `internal/dispatch/executor.go` | `UpstreamKeyID`, `AccountID`, `IsFallback`, `FallbackCount` |
| SSE transport | `internal/upstream/sse_transport.go` | `TTFBMs`, `UpstreamRequestID`, `TokenSource`, `DisconnectStage`, `FinishReason` |
| Non-streaming transport | `internal/upstream/transport.go` | `UpstreamRequestID` |
| Response layer | `internal/response/usage_extractor.go` | `FinishReason`, `TokenSource`, `InputTokens`, `OutputTokens`, `TotalTokens` |
| Response layer | `internal/response/responder.go` | `ResponseSizeBytes` |

### Key field semantics

- **`TokenSource`**: `"provider"` when upstream returned a usage block; `"estimated"` when estimated from char count or body size.
- **`DisconnectStage`**: Set only when a stream was interrupted. `"stream_start"` = no content received; `"stream_mid"` = partial content received.
- **`IsFallback`** / **`FallbackCount`**: Set when the request succeeded on attempt N>1 after earlier plans failed with 5xx/429.
- **`FinishReason`**: Normalised across providers — OpenAI `finish_reason` values pass through; Anthropic `end_turn`→`stop`, `max_tokens`→`length`, `tool_use`→`tool_calls`.
- **`UpstreamKeyID`**: The `PoolKey.ID` UUID — safe to log. Never the plaintext secret.
- **`Status`**: `"success"` for 2xx; `"failure"` for 4xx/5xx/0.
```

- [ ] **Step 4: Run tests to confirm no regressions**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add CLAUDE.md
git commit -m "docs: document UsageEvent enrichment architecture and field semantics in CLAUDE.md"
```

---

## Self-Check

### Spec coverage

| Requirement | Task |
|-------------|------|
| Add 25 new RC fields | Task 1 |
| Add `Metadata`/`Tags` to `StandardRequest` | Task 1 |
| Rewrite `UsageEvent` to 55 fields | Task 1 |
| Extract real IP, User-Agent, API path from all 4 decoders | Task 2 |
| Extract end_user, message_count, has_tool_calls, has_vision, model_parameters | Task 2 |
| Extract metadata, tags, call_type from all 4 decoders | Task 2 |
| Shared `populateClientContext`/`populateStdContext` helpers | Task 2 |
| Copy `plan.KeyID → rc.UpstreamKeyID`, `plan.AccountID → rc.AccountID` | Task 3 |
| Set `IsFallback`/`FallbackCount` on successful attempt | Task 3 |
| TTFB recording on first SSE data chunk | Task 4 |
| `UpstreamRequestID` from `x-request-id` header (SSE and non-streaming) | Task 4 |
| `TokenSource="provider"` when real usage captured | Tasks 4 & 5 |
| `TokenSource="estimated"` in `applyStreamedTokenFallback` | Task 4 |
| `DisconnectStage` set in `applyStreamedTokenFallback` | Task 4 |
| `FinishReason` extraction in SSE scan loop (all 3 protocols) | Task 4 |
| `FinishReason` extraction in non-streaming `ExtractUsage` | Task 5 |
| Anthropic `input_tokens`/`output_tokens` support in `ExtractUsage` | Task 5 |
| `ResponseSizeBytes` in `WriteResult` | Task 5 |
| `IsIdempotentReplay=true` on idempotency hit | Task 5 |
| Rewrite `BuildUsageEvent` to map all new fields | Task 6 |
| Update `BuildErrorEvent` with attribution fields | Task 6 |
| Update `CLAUDE.md` | Task 7 |

### Type consistency

All field names used in tests, RC, `UsageEvent`, and `BuildUsageEvent` are identical throughout this plan:

- `rc.InputTokens` → `event.PromptTokens` (rename in event only, RC keeps old name for backward compat with quota/TPM code)
- `rc.OutputTokens` → `event.CompletionTokens` (same as above)
- `rc.ProviderID` → `event.Provider` (existing RC field name preserved)
- `rc.ClientIP` → `event.RequesterIP` (RC name reflects what it is; event name is the analytics term)

### Breaking changes to watch

- `UsageEvent.Success bool` → `UsageEvent.Status string`: any code that reads `event.Success` will break. Search for callers:
  ```
  grep -r "\.Success" internal/ --include="*.go" | grep -v "_test.go" | grep -v "UpstreamResult"
  ```
  Fix any remaining callers after Task 6.

- `UsageEvent.InputTokens/OutputTokens` → `UsageEvent.PromptTokens/CompletionTokens`: same search pattern.

- `UsageEvent.StartedAt/FinishedAt time.Time` → `UsageEvent.StartTime/EndTime int64` (Unix nanos): any event consumers that read time.Time fields will need updating.

- `UsageEvent.ProviderID` → `UsageEvent.Provider`: field rename.

- `ErrorEvent.OccurredAt time.Time` → `ErrorEvent.Ts int64`: same pattern.

If the dispatch layer or any event sink reads these old field names, they must be updated in the same task or as a follow-up before merging.
