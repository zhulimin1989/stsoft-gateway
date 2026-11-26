package upstream

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

type brokenRequestAdapter struct{}

func (a *brokenRequestAdapter) BuildRequest(model.AttemptPlan, *model.StandardRequest) (*http.Request, error) {
	return nil, errors.New("build request failed")
}

func (a *brokenRequestAdapter) Name() string { return "broken_request" }

type apiErrorRequestAdapter struct{}

func (a *apiErrorRequestAdapter) BuildRequest(model.AttemptPlan, *model.StandardRequest) (*http.Request, error) {
	return nil, model.ErrEmbeddingBatchNotSupported
}

func (a *apiErrorRequestAdapter) Name() string { return "api_error_request" }

func TestTransport_NetworkErrorReturnsRetryable5xx(t *testing.T) {
	tr := newTestTransport(TransportOptions{TimeoutMs: 100, FirstTokenTimeoutMs: 100})
	rc := testRC()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       "http://" + addr,
		APIKey:        "k",
		UpstreamModel: "gpt-4o",
	}), rc)

	if result.Success {
		t.Fatal("expected upstream network error")
	}
	if result.StatusCode != http.StatusServiceUnavailable && result.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected retryable 503/504, got %d", result.StatusCode)
	}
	if result.Error == nil {
		t.Fatal("expected underlying transport error")
	}
	if !result.ShouldFallback() {
		t.Fatal("expected network error result to be fallbackable")
	}
}

func TestTransport_RequestDeadlineTimeoutMapped(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(80 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[]}`))
	}))
	defer up.Close()

	tr := newTestTransport(TransportOptions{
		TimeoutMs:           2_000,
		FirstTokenTimeoutMs: 2_000,
	})
	rc := testRC()
	rc.Deadline = time.Now().Add(20 * time.Millisecond)

	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		UpstreamModel: "gpt-4o",
	}), rc)

	if result.Success {
		t.Fatal("expected timeout failure")
	}
	if result.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 504, got %d", result.StatusCode)
	}
	if result.Error == nil {
		t.Fatal("expected timeout error to be recorded")
	}
	// 2026-05-26 #48: post-fix, timeout after the upstream accepted the
	// connection is NOT fallbackable. The body may have been flushed and
	// the upstream may have started generating — falling back to another
	// provider would double-execute the customer's request. NoRetry is
	// forced for any error that isn't a known connection-phase failure
	// (DNS / dial / TLS handshake / connection refused).
	if !result.NoRetry {
		t.Fatal("post-server-accept timeout must force NoRetry=true (idempotency guard #48)")
	}
	if result.ShouldFallback() {
		t.Fatal("post-server-accept timeout must NOT permit cross-provider fallback (#48)")
	}
}

func TestTransport_RequestBuildErrorReturns503(t *testing.T) {
	reg := NewAdapterRegistry()
	reg.RegisterProtocolBundle("openai", ProtocolAdapterBundle{Request: &brokenRequestAdapter{}})
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, reg)
	rc := testRC()

	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       "http://example.invalid",
		UpstreamModel: "broken-model",
		APIKey:        "test-key", // bypass empty-plaintext safety net (2af3888)
	}), rc)

	if result.Success {
		t.Fatal("expected build-request failure")
	}
	if result.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", result.StatusCode)
	}
	if result.Error == nil {
		t.Fatal("expected underlying build-request error")
	}
	if result.ShouldFallback() {
		t.Fatal("build-request failures are local config errors, not retryable — ShouldFallback must be false")
	}
	if !result.NoRetry {
		t.Fatal("expected NoRetry=true for build-request failure")
	}
}

func TestStream_RequestBuildErrorReturns503(t *testing.T) {
	reg := NewAdapterRegistry()
	reg.RegisterProtocolBundle("openai", ProtocolAdapterBundle{Request: &brokenRequestAdapter{}})
	tr := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 100}, reg)
	rc := testRC()
	rc.Std.Stream = true

	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       "http://example.invalid",
		UpstreamModel: "broken-model",
		APIKey:        "test-key", // bypass empty-plaintext safety net (2af3888)
	}), rc, httptest.NewRecorder())

	if result.Success {
		t.Fatal("expected build-request failure")
	}
	if result.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", result.StatusCode)
	}
	if result.Error == nil {
		t.Fatal("expected underlying build-request error")
	}
	if result.ShouldFallback() {
		t.Fatal("build-request failures are local config errors, not retryable — ShouldFallback must be false")
	}
	if !result.NoRetry {
		t.Fatal("expected NoRetry=true for build-request failure")
	}
}

func TestTransport_RequestBuildAPIErrorReturnsClient4xx(t *testing.T) {
	reg := NewAdapterRegistry()
	reg.RegisterProtocolBundle("openai", ProtocolAdapterBundle{Request: &apiErrorRequestAdapter{}})
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, reg)
	rc := testRC()

	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       "http://example.invalid",
		UpstreamModel: "broken-model",
		APIKey:        "test-key", // bypass empty-plaintext safety net (2af3888)
	}), rc)

	if result.Success {
		t.Fatal("expected build-request API error")
	}
	if result.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", result.StatusCode)
	}
	var apiErr *model.APIError
	if !errors.As(result.Error, &apiErr) {
		t.Fatalf("expected APIError, got %T", result.Error)
	}
	if apiErr.Code != "invalid_param" {
		t.Fatalf("expected invalid_param, got %+v", apiErr)
	}
	if result.ShouldFallback() {
		t.Fatal("client build-request errors must not trigger fallback")
	}
	if !result.NoRetry {
		t.Fatal("expected NoRetry=true for build-request API error")
	}
}
