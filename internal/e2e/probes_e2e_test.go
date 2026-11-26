package e2e

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/ingress"
)

// Probe endpoints don't forward upstream traffic, but they are still part of
// the public contract surface. These tests pin path, status, content-type and
// response-body shape so future middleware/refactors don't accidentally break
// readiness/liveness observability.

func TestE2E_LiveProbe_Contract(t *testing.T) {
	srv := ingress.NewServer(testGatewayConfig(), nil, nil)
	gateway := newIPv4TestServer(t, srv.Handler())
	defer gateway.Close()

	resp, err := http.Get(gateway.URL + "/live")
	if err != nil {
		t.Fatalf("live request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %q", ct)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["status"] != "ok" {
		t.Fatalf("expected status=ok, got %+v", payload)
	}
}

func TestE2E_ReadyProbe_Contract(t *testing.T) {
	srv := ingress.NewServer(testGatewayConfig(), nil, nil)
	gateway := newIPv4TestServer(t, srv.Handler())
	defer gateway.Close()

	resp, err := http.Get(gateway.URL + "/ready")
	if err != nil {
		t.Fatalf("ready request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %q", ct)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["status"] == "" {
		t.Fatalf("expected non-empty status, got %+v", payload)
	}
}

func TestE2E_HealthProbe_Contract(t *testing.T) {
	srv := ingress.NewServer(testGatewayConfig(), nil, nil)
	gateway := newIPv4TestServer(t, srv.Handler())
	defer gateway.Close()

	resp, err := http.Get(gateway.URL + "/health")
	if err != nil {
		t.Fatalf("health request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %q", ct)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["status"] != "ok" {
		t.Fatalf("expected status=ok, got %+v", payload)
	}
	if _, ok := payload["active_connections"]; !ok {
		t.Fatalf("expected active_connections field, got %+v", payload)
	}
}
