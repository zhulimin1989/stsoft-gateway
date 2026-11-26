package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func testStdRequest() *model.StandardRequest {
	return &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
}

func testRC() *model.RequestContext {
	rc := model.NewRequestContext(5000)
	rc.Std = testStdRequest()
	return rc
}

func mockUpstream(t *testing.T) *testutil.IPv4Server {
	return testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-123", "model": body["model"],
			"choices": []map[string]any{
				{"index": 0, "message": map[string]string{"role": "assistant", "content": "hello"}, "finish_reason": "stop"},
			},
			"usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 10, "total_tokens": 15},
		})
	}))
}

func mockSSEUpstream(t *testing.T) *testutil.IPv4Server {
	return testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for i := range 3 {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk%d\"}}]}\n\n", i)
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
}

func newTestTransport(opts TransportOptions) *HTTPTransport {
	reg := NewAdapterRegistry()
	openai := chat.NewOpenAI()
	reg.RegisterRequest("openai", openai)
	reg.RegisterResponse("openai", openai)
	return NewHTTPTransport(opts, reg)
}

func TestDo_Success(t *testing.T) {
	up := mockUpstream(t)
	defer up.Close()
	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := testRC()
	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k", UpstreamModel: "gpt-4o"}), rc)
	if !result.Success || result.StatusCode != 200 || len(result.Body) == 0 {
		t.Errorf("expected success 200 with body, got %d %v", result.StatusCode, result.Error)
	}
}

func TestDo_RequestDeadlineCanExceedTransportDefault(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":0,"total_tokens":1}}`))
	}))
	defer up.Close()

	// Before the fix, both http.Client.Timeout and ResponseHeaderTimeout made
	// the 40ms transport default win even though ingress selected a 250ms
	// request deadline.
	tr := newTestTransport(TransportOptions{TimeoutMs: 40, FirstTokenTimeoutMs: 40})
	rc := testRC()
	rc.Deadline = time.Now().Add(250 * time.Millisecond)
	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID: "openai", BaseURL: up.URL, APIKey: "k", UpstreamModel: "gpt-4o",
	}), rc)

	if !result.Success || result.StatusCode != http.StatusOK {
		t.Fatalf("request deadline should outlive transport default: status=%d err=%v", result.StatusCode, result.Error)
	}
}

func TestDo_RequestDeadlineStillCapsTransport(t *testing.T) {
	release := make(chan struct{})
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(release)
		up.Close()
	})

	tr := newTestTransport(TransportOptions{TimeoutMs: 500})
	rc := testRC()
	rc.Deadline = time.Now().Add(50 * time.Millisecond)
	start := time.Now()
	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID: "openai", BaseURL: up.URL, APIKey: "k", UpstreamModel: "gpt-4o",
	}), rc)

	if result.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("status=%d err=%v, want 504", result.StatusCode, result.Error)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("request deadline was not enforced promptly: %v", elapsed)
	}
}

func TestDo_ExpiredRequestDeadlineDoesNotRestartTransportTimeout(t *testing.T) {
	called := make(chan struct{}, 1)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{TimeoutMs: 500})
	rc := testRC()
	rc.Deadline = time.Now().Add(-time.Millisecond)
	start := time.Now()
	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID: "openai", BaseURL: up.URL, APIKey: "k", UpstreamModel: "gpt-4o",
	}), rc)

	if result.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("status=%d err=%v, want 504", result.StatusCode, result.Error)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("expired deadline was incorrectly restarted: %v", elapsed)
	}
	select {
	case <-called:
		t.Fatal("expired request reached upstream")
	default:
	}
}

func TestDo_ModelNameSubstituted(t *testing.T) {
	var received string
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		received, _ = b["model"].(string)
		w.Write([]byte(`{"choices":[]}`))
	}))
	defer up.Close()
	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := testRC()
	rc.Std.Model = "gpt-4o"
	tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k", UpstreamModel: "gpt-4o-2024-08-06"}), rc)
	if received != "gpt-4o-2024-08-06" {
		t.Errorf("expected gpt-4o-2024-08-06, got %s", received)
	}
}

func TestDo_UpstreamDown(t *testing.T) {
	tr := newTestTransport(TransportOptions{TimeoutMs: 1000})
	rc := testRC()
	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: "http://localhost:1", APIKey: "k"}), rc)
	if result.Success {
		t.Error("expected failure")
	}
}

func TestDo_429RetryAfter_ParsesSeconds(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2.5")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := testRC()
	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k"}), rc)

	if result.RetryAfterMs != 2500 {
		t.Fatalf("expected RetryAfterMs=2500, got %d", result.RetryAfterMs)
	}
}

func TestDo_429RetryAfter_ParsesHTTPDate(t *testing.T) {
	when := time.Now().Add(3 * time.Second).UTC().Format(http.TimeFormat)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", when)
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := testRC()
	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k"}), rc)

	if result.RetryAfterMs < 1000 || result.RetryAfterMs > 4000 {
		t.Fatalf("expected RetryAfterMs around 3000, got %d", result.RetryAfterMs)
	}
}

// TestDo_GatewayRequestID covers the opt-in upstream-request-id header.
// Default (EmitGatewayRequestID=false): no X-Gateway-Request-ID is sent,
// and we also assert the deprecated X-Request-ID is no longer emitted —
// outbound request id is opaque to the upstream unless explicitly opted-in.
// Opt-in (EmitGatewayRequestID=true): the header carries rc.RequestID.
func TestDo_GatewayRequestID(t *testing.T) {
	var gotGateway, gotLegacy string
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotGateway = r.Header.Get("X-Gateway-Request-ID")
		gotLegacy = r.Header.Get("X-Request-ID")
		w.Write([]byte(`{}`))
	}))
	defer up.Close()
	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})

	// Default (opt-out): no upstream header at all.
	rc := testRC()
	rc.RequestID = "req-999"
	tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k"}), rc)
	if gotGateway != "" {
		t.Errorf("expected X-Gateway-Request-ID empty when EmitGatewayRequestID=false, got %q", gotGateway)
	}
	if gotLegacy != "" {
		t.Errorf("expected X-Request-ID never emitted, got %q", gotLegacy)
	}

	// Opt-in: header carries rc.RequestID.
	gotGateway, gotLegacy = "", ""
	tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k", EmitGatewayRequestID: true}), rc)
	if gotGateway != "req-999" {
		t.Errorf("expected req-999, got %q", gotGateway)
	}
	if gotLegacy != "" {
		t.Errorf("expected legacy X-Request-ID never emitted even when opted-in, got %q", gotLegacy)
	}
}

// TestDoAndStream_SessionIDReachesUpstreamWire checks the client X-Session-ID
// is on the wire for both the non-streaming and the streaming outbound path,
// and that nothing is sent when the client did not supply one.
func TestDoAndStream_SessionIDReachesUpstreamWire(t *testing.T) {
	var got []string
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Session-ID"))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	tr := newTestTransport(TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000})
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k"})

	rc := testRC()
	rc.SessionID = "sess-wire-1"
	tr.Do(context.Background(), plan, rc)

	rcStream := testRC()
	rcStream.SessionID = "sess-wire-2"
	rcStream.Std.Stream = true
	tr.Stream(context.Background(), plan, rcStream, httptest.NewRecorder())

	rcNone := testRC()
	tr.Do(context.Background(), plan, rcNone)

	want := []string{"sess-wire-1", "sess-wire-2", ""}
	if len(got) != len(want) {
		t.Fatalf("upstream saw %d requests (%q), want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("request %d X-Session-ID=%q, want %q (all=%q)", i, got[i], want[i], got)
		}
	}
}

func TestDo_RequestWrittenThenContextDeadline_RetainsReconciliationCorrelation(t *testing.T) {
	type capturedRequest struct {
		gatewayID string
		userAgent string
	}
	received := make(chan capturedRequest, 1)
	release := make(chan struct{})
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- capturedRequest{
			gatewayID: r.Header.Get("X-Gateway-Request-ID"),
			userAgent: r.Header.Get("User-Agent"),
		}
		<-release // request is accepted, but no response headers arrive before cancellation
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(release)
		up.Close()
	})

	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := testRC()
	rc.RequestID = "gw-timeout-correlation-1"
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "provider-with-configured-correlation",
		BaseURL:       up.URL,
		APIKey:        "k",
		UpstreamModel: "gpt-4o",
	})
	plan.OutboundSpec.RequestCorrelationMode = model.RequestCorrelationGatewayHeaderAndUserAgent
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	result := tr.Do(ctx, plan, rc)

	if result.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("StatusCode=%d error=%v, want 504", result.StatusCode, result.Error)
	}
	got := <-received
	if got.gatewayID != rc.RequestID {
		t.Fatalf("X-Gateway-Request-ID=%q", got.gatewayID)
	}
	if got.userAgent != "tokenplatform-gateway request_id/"+rc.RequestID {
		t.Fatalf("User-Agent=%q", got.userAgent)
	}
	if !rc.UpstreamStarted || rc.ResponseStarted {
		t.Fatalf("lifecycle=%v/%v, want request-written/no-response", rc.UpstreamStarted, rc.ResponseStarted)
	}
	if rc.UpstreamCorrelationID != rc.RequestID ||
		rc.UpstreamCorrelationMode != model.RequestCorrelationGatewayHeaderAndUserAgent {
		t.Fatalf("correlation=%q/%q", rc.UpstreamCorrelationID, rc.UpstreamCorrelationMode)
	}
	if rc.UpstreamRequestID != "" {
		t.Fatalf("provider request id must remain empty, got %q", rc.UpstreamRequestID)
	}
}

func TestPrepareOutboundAttempt_UserAgentCorrelationPreservesAdapterUserAgent(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "http://upstream.test/v1/chat/completions", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("User-Agent", "provider-sdk/1.2")
	rc := testRC()
	rc.RequestID = "gw-request-ua-preserve"
	plan := model.AttemptPlan{OutboundSpec: &model.OutboundSpec{
		RequestCorrelationMode: model.RequestCorrelationUserAgent,
	}}

	prepared := prepareOutboundAttempt(req, plan, rc)

	if got := prepared.Header.Get("User-Agent"); got != "provider-sdk/1.2 tokenplatform-gateway request_id/gw-request-ua-preserve" {
		t.Fatalf("User-Agent=%q", got)
	}
}

func TestPrepareOutboundAttempt_ForwardsSessionIDHeader(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "http://upstream.test/v1/chat/completions", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	rc := testRC()
	rc.SessionID = "  sess-abc-1  "
	plan := model.AttemptPlan{}

	prepared := prepareOutboundAttempt(req, plan, rc)

	if got := prepared.Header.Get("X-Session-ID"); got != "sess-abc-1" {
		t.Fatalf("X-Session-ID=%q, want trimmed sess-abc-1", got)
	}

	req2, err := http.NewRequest(http.MethodPost, "http://upstream.test/v1/chat/completions", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	rc2 := testRC()
	rc2.SessionID = "   "
	prepared2 := prepareOutboundAttempt(req2, plan, rc2)
	if got := prepared2.Header.Get("X-Session-ID"); got != "" {
		t.Fatalf("X-Session-ID=%q, want empty for blank session id", got)
	}
}

func TestStream_Success(t *testing.T) {
	up := mockSSEUpstream(t)
	defer up.Close()
	tr := newTestTransport(TransportOptions{StreamTimeoutMs: 5000})
	rc := testRC()
	rc.Std.Stream = true
	w := httptest.NewRecorder()
	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k"}), rc, w)
	if !result.Success || !result.Streamed {
		t.Errorf("expected success+streamed, got %v %v", result.Success, result.Streamed)
	}
	for i := range 3 {
		if !strings.Contains(w.Body.String(), fmt.Sprintf("chunk%d", i)) {
			t.Errorf("missing chunk%d", i)
		}
	}
}

func TestStream_UpstreamError_Fallbackable(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer up.Close()
	tr := newTestTransport(TransportOptions{StreamTimeoutMs: 5000})
	rc := testRC()
	w := httptest.NewRecorder()
	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k"}), rc, w)
	if result.Streamed {
		t.Error("should not be streamed on pre-stream error")
	}
	if !result.ShouldFallback() {
		t.Error("expected fallbackable")
	}
}

func TestStream_429RetryAfter_ParsesHeader(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1.5")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer up.Close()
	tr := newTestTransport(TransportOptions{StreamTimeoutMs: 5000})
	rc := testRC()
	w := httptest.NewRecorder()
	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, APIKey: "k"}), rc, w)
	if result.RetryAfterMs != 1500 {
		t.Fatalf("expected RetryAfterMs=1500, got %d", result.RetryAfterMs)
	}
}

func TestStream_UpstreamDown(t *testing.T) {
	tr := newTestTransport(TransportOptions{StreamTimeoutMs: 1000})
	rc := testRC()
	w := httptest.NewRecorder()
	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: "http://localhost:1", APIKey: "k"}), rc, w)
	if result.Success {
		t.Error("expected failure")
	}
}

func TestUpstreamResult_ShouldFallback(t *testing.T) {
	tests := []struct {
		name string
		r    model.UpstreamResult
		want bool
	}{
		{"success", model.UpstreamResult{Success: true}, false},
		{"streamed", model.UpstreamResult{Streamed: true}, false},
		{"500", model.UpstreamResult{StatusCode: 500}, true},
		{"429", model.UpstreamResult{StatusCode: 429}, true},
		{"400", model.UpstreamResult{StatusCode: 400}, false},
		// 上游 401/403 = "这把 PoolKey 失效"信号, 应继续 fallback 到下一把 key
		// (可能换把就能成)。客户端侧 401 已在 auth chain 拦截, 到不了这层。
		// 配合 internal/runtime/auth_health 的运行时 PoolKey 降级, 避免重复打死 key。
		{"401_upstream_auth_failure", model.UpstreamResult{StatusCode: 401}, true},
		{"403_upstream_auth_failure", model.UpstreamResult{StatusCode: 403}, true},
		// Mid-stream 401(上游流中吊销, 罕见)仍然不能 retry — bytes 已在线
		{"401_streamed", model.UpstreamResult{StatusCode: 401, Streamed: true}, false},
		// NoRetry 仍然覆盖一切(adapter build error 形态)
		{"401_no_retry", model.UpstreamResult{StatusCode: 401, NoRetry: true}, false},
		// 其他 4xx 保持现状不重试 — 404 model_not_found 由控制面 catalog 管, 换 key 解决不了
		{"404", model.UpstreamResult{StatusCode: 404}, false},
		{"422", model.UpstreamResult{StatusCode: 422}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.r.ShouldFallback() != tt.want {
				t.Errorf("expected %v", tt.want)
			}
		})
	}
}

func TestSimpleError(t *testing.T) {
	if errNoFlusher.Error() == "" {
		t.Error("expected non-empty")
	}
}

func TestIsContextLengthError(t *testing.T) {
	cases := []struct {
		code int
		body string
		want bool
	}{
		{400, `{"error":{"code":"context_length_exceeded"}}`, true},
		{400, `{"error":{"message":"maximum context length is 8192"}}`, true},
		{400, `{"error":{"message":"prompt is too long"}}`, true},
		{400, `{"error":{"message":"too many tokens in the input"}}`, true},
		{400, `{"error":{"message":"context window exceeded"}}`, true},
		{400, `{"error":{"message":"input is too long for this model"}}`, true},
		{422, `{"error":{"code":"context_length_exceeded"}}`, true},
		{429, `{"error":"rate limit"}`, false},
		{500, `{"error":"internal"}`, false},
		{200, `{"choices":[]}`, false},
		{400, `{"error":{"message":"invalid parameter value"}}`, false},
	}
	for _, tc := range cases {
		got := isContextLengthError(tc.code, []byte(tc.body))
		if got != tc.want {
			t.Errorf("code=%d body=%s: want %v got %v", tc.code, tc.body, tc.want, got)
		}
	}
}

// TestDo_Embedding_UsesEmbeddingURL verifies that when rc.EmbeddingBody is set,
// transport.Do() sends the request to /v1/embeddings (not /v1/chat/completions).
func TestDo_Embedding_UsesEmbeddingURL(t *testing.T) {
	var receivedPath string
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"object":"list","data":[{"object":"embedding","embedding":[0.1,0.2],"index":0}]}`))
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := model.NewRequestContext(5000)
	rc.EmbeddingBody = []byte(`{"model":"text-embedding-3-small","input":"hello world"}`)
	rc.CallType = "embedding"

	plan := withEmbeddingOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "sk-test",
		UpstreamModel: "text-embedding-3-large",
	})
	result := tr.Do(context.Background(), plan, rc)
	if !result.Success || result.StatusCode != 200 {
		t.Fatalf("expected success 200, got %d %v", result.StatusCode, result.Error)
	}
	if receivedPath != "/v1/embeddings" {
		t.Errorf("expected path=/v1/embeddings, got %s", receivedPath)
	}
}

// TestDo_Embedding_ModelSubstituted verifies that the upstream model name is substituted
// in the request body when rc.EmbeddingBody is set.
func TestDo_Embedding_ModelSubstituted(t *testing.T) {
	var receivedModel string
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		receivedModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"object":"list","data":[]}`))
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := model.NewRequestContext(5000)
	rc.EmbeddingBody = []byte(`{"model":"text-embedding-3-small","input":"hello"}`)
	rc.CallType = "embedding"

	plan := withEmbeddingOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "sk-test",
		UpstreamModel: "text-embedding-3-large",
	})
	tr.Do(context.Background(), plan, rc)
	if receivedModel != "text-embedding-3-large" {
		t.Errorf("expected upstream model text-embedding-3-large, got %q", receivedModel)
	}
}

// TestDo_Embedding_InputPreserved verifies that the input field is forwarded unchanged.
func TestDo_Embedding_InputPreserved(t *testing.T) {
	var receivedInput any
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		receivedInput = body["input"]
		w.Write([]byte(`{"object":"list","data":[]}`))
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := model.NewRequestContext(5000)
	rc.EmbeddingBody = []byte(`{"model":"text-embedding-3-small","input":"hello world"}`)
	rc.CallType = "embedding"

	plan := withEmbeddingOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "sk-test",
		UpstreamModel: "text-embedding-3-small",
	})
	tr.Do(context.Background(), plan, rc)
	if receivedInput != "hello world" {
		t.Errorf("expected input=hello world, got %v", receivedInput)
	}
}

// TestDo_Embedding_NilStdDoesNotPanic ensures that embedding requests with nil rc.Std
// (as produced by DecodeEmbeddingRequest) do not panic.
func TestDo_Embedding_NilStdDoesNotPanic(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"object":"list","data":[]}`))
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	rc := model.NewRequestContext(5000)
	rc.Std = nil // DecodeEmbeddingRequest never sets rc.Std
	rc.EmbeddingBody = []byte(`{"model":"text-embedding-3-small","input":"test"}`)

	plan := withEmbeddingOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "sk-test",
		UpstreamModel: "text-embedding-3-small",
	})
	// Should not panic.
	result := tr.Do(context.Background(), plan, rc)
	if result == nil {
		t.Error("expected non-nil result")
	}
}

func TestShouldFallback_ContextLengthExceeded(t *testing.T) {
	// IsContextLengthExceeded=true must trigger fallback regardless of status code
	r := &model.UpstreamResult{
		StatusCode:              400,
		IsContextLengthExceeded: true,
	}
	if !r.ShouldFallback() {
		t.Error("expected ShouldFallback()=true when IsContextLengthExceeded=true")
	}

	// Streamed result must NOT fallback even if context length exceeded
	streamed := &model.UpstreamResult{
		StatusCode:              400,
		Streamed:                true,
		IsContextLengthExceeded: true,
	}
	if streamed.ShouldFallback() {
		t.Error("expected ShouldFallback()=false for streamed result even with IsContextLengthExceeded")
	}

	// Regular 400 without IsContextLengthExceeded must still NOT fallback
	regular400 := &model.UpstreamResult{StatusCode: 400}
	if regular400.ShouldFallback() {
		t.Error("expected ShouldFallback()=false for regular 400")
	}
}

func TestHTTPTransport_ClientBucketsReuseSameHost(t *testing.T) {
	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})

	a1 := tr.clientSetForPlan(model.AttemptPlan{ProviderID: "openai", BaseURL: "https://api.openai.com/v1"})
	a2 := tr.clientSetForPlan(model.AttemptPlan{ProviderID: "openai", BaseURL: "https://api.openai.com/custom"})
	b1 := tr.clientSetForPlan(model.AttemptPlan{ProviderID: "openai", BaseURL: "https://other.openai.com/v1"})

	if a1 != a2 {
		t.Fatal("expected same host to reuse one client bucket")
	}
	if a1 == b1 {
		t.Fatal("expected different hosts to use different client buckets")
	}
}

func TestHTTPTransport_UpdateTimeoutsRebuildsBuckets(t *testing.T) {
	tr := newTestTransport(TransportOptions{
		TimeoutMs:           5000,
		StreamTimeoutMs:     9000,
		FirstTokenTimeoutMs: 1200,
	})
	before := tr.clientSetForPlan(model.AttemptPlan{ProviderID: "openai", BaseURL: "https://api.openai.com/v1"})
	if before.doClient.Timeout != 0 {
		t.Fatalf("non-stream client must rely on request deadline, got timeout %v", before.doClient.Timeout)
	}
	if before.doTransport.ResponseHeaderTimeout != 0 {
		t.Fatalf("non-stream response header must rely on request deadline, got timeout %v", before.doTransport.ResponseHeaderTimeout)
	}

	tr.UpdateTimeouts(7000, 11000, 2300)

	after := tr.clientSetForPlan(model.AttemptPlan{ProviderID: "openai", BaseURL: "https://api.openai.com/v1"})
	if after == before {
		t.Fatal("expected bucket client set to be rebuilt after timeout update")
	}
	if after.doClient.Timeout != 0 || after.doTransport.ResponseHeaderTimeout != 0 {
		t.Fatalf("runtime update restored hidden non-stream timeouts: client=%v headers=%v",
			after.doClient.Timeout, after.doTransport.ResponseHeaderTimeout)
	}
	opts := tr.CurrentOptions()
	if opts.TimeoutMs != 7000 || opts.StreamTimeoutMs != 11000 || opts.FirstTokenTimeoutMs != 2300 {
		t.Fatalf("updated options = (%d,%d,%d), want (7000,11000,2300)",
			opts.TimeoutMs, opts.StreamTimeoutMs, opts.FirstTokenTimeoutMs)
	}
}

// T82 (perf #13): TLS ClientSessionCache must be set on both do and
// stream transports so session resumption skips the full handshake on
// repeat connections. Cross-region upstreams (e.g. ap-* → openai us-*)
// pay ~100ms+ TLS handshake per cold connection without resumption.
// Single bool check is enough — actual session reuse is golang stdlib
// behavior we trust; we just ensure the cache wasn't accidentally
// dropped from the config.
func TestHTTPTransport_TLSConfig_HasSessionCache(t *testing.T) {
	tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
	cs := tr.clientSetForPlan(model.AttemptPlan{ProviderID: "openai", BaseURL: "https://api.openai.com/v1"})
	if cs.doTransport.TLSClientConfig == nil {
		t.Fatal("doTransport.TLSClientConfig must be set")
	}
	if cs.doTransport.TLSClientConfig.ClientSessionCache == nil {
		t.Error("doTransport TLS ClientSessionCache must be set (perf #13 — avoids 100ms+ cold-handshake on repeat upstream connections)")
	}
	if cs.streamTransport.TLSClientConfig == nil {
		t.Fatal("streamTransport.TLSClientConfig must be set")
	}
	if cs.streamTransport.TLSClientConfig.ClientSessionCache == nil {
		t.Error("streamTransport TLS ClientSessionCache must be set")
	}
	// Shared cache: both transports point at the same underlying tls.Config
	// in current code, so sessions resume across SSE / non-stream calls
	// to the same host. If a future refactor splits the configs apart,
	// the test still passes per-side — but losing the cache on either
	// side would catch.
}
