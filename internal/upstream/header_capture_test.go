package upstream

import (
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestCaptureProviderResponseMeta_RequestIDAliases(t *testing.T) {
	headers := http.Header{}
	headers.Set("Request-Id", "anth-123")
	headers.Set("Retry-After", "2")
	headers.Set("X-RateLimit-Remaining-Requests", "9")

	rc := &model.RequestContext{}
	selected := captureProviderResponseMeta(headers, rc)

	if rc.UpstreamRequestID != "anth-123" {
		t.Fatalf("expected upstream request id from Request-Id, got %q", rc.UpstreamRequestID)
	}
	if selected["Request-Id"] != "anth-123" {
		t.Fatalf("expected Request-Id preserved in selected headers, got %+v", selected)
	}
	if selected[http.CanonicalHeaderKey("X-RateLimit-Remaining-Requests")] != "9" {
		t.Fatalf("expected rate limit header preserved, got %+v", selected)
	}
}

func TestCaptureProviderResponseMeta_RequestIDPriorityAndPreservation(t *testing.T) {
	headers := http.Header{}
	headers.Set("X-Request-Id", "x-request-123")
	headers.Set("Request-Id", "request-123")
	headers.Set("Anthropic-Request-Id", "anthropic-123")

	rc := &model.RequestContext{}
	selected := captureProviderResponseMeta(headers, rc)

	if rc.UpstreamRequestID != "anthropic-123" {
		t.Fatalf("UpstreamRequestID=%q, want highest-priority Anthropic-Request-Id", rc.UpstreamRequestID)
	}
	for key, want := range map[string]string{
		"Anthropic-Request-Id": "anthropic-123",
		"Request-Id":           "request-123",
		"X-Request-Id":         "x-request-123",
	} {
		if got := selected[key]; got != want {
			t.Errorf("selected[%q]=%q, want %q; all=%+v", key, got, want, selected)
		}
	}
}

func TestCaptureProviderResponseMeta_RequestIDPriorityFallsBackDeterministically(t *testing.T) {
	tests := []struct {
		name    string
		headers http.Header
		want    string
	}{
		{
			name: "request-id before x-request-id",
			headers: http.Header{
				"Request-Id":   []string{"request-123"},
				"X-Request-Id": []string{"x-request-123"},
			},
			want: "request-123",
		},
		{
			name:    "x-request-id final fallback",
			headers: http.Header{"X-Request-Id": []string{"x-request-123"}},
			want:    "x-request-123",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i := 0; i < 100; i++ { // map iteration order must never affect identity
				rc := &model.RequestContext{}
				captureProviderResponseMeta(tt.headers, rc)
				if rc.UpstreamRequestID != tt.want {
					t.Fatalf("iteration %d: UpstreamRequestID=%q, want %q", i, rc.UpstreamRequestID, tt.want)
				}
			}
		})
	}
}
