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
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}

	errObj := body["error"]
	if errObj["code"] != "invalid_request" {
		t.Errorf("expected code invalid_request, got %v", errObj["code"])
	}
	if errObj["type"] != "invalid_request_error" {
		t.Errorf("expected type invalid_request_error, got %v", errObj["type"])
	}
	if errObj["message"] == nil || errObj["message"] == "" {
		t.Error("expected non-empty message")
	}
}

func TestWriteError_ContentType(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, ErrNotFound)
	if w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("expected application/json, got %s", w.Header().Get("Content-Type"))
	}
}

func TestWriteErrorWithRC_FillsRequestID(t *testing.T) {
	w := httptest.NewRecorder()
	rc := NewRequestContext(60000)
	rc.RequestID = "req-test-123"
	WriteErrorWithRC(w, ErrInvalidJSON, rc)

	var body map[string]map[string]any
	json.NewDecoder(w.Body).Decode(&body)
	if body["error"]["request_id"] != "req-test-123" {
		t.Errorf("expected request_id=req-test-123, got %v", body["error"]["request_id"])
	}
}

func TestAPIError_WithRequestID(t *testing.T) {
	err := ErrInvalidJSON.WithRequestID("req-999")
	if err.RequestID != "req-999" {
		t.Errorf("expected req-999, got %s", err.RequestID)
	}
	// Original should not be modified
	if ErrInvalidJSON.RequestID != "" {
		t.Error("original error should not be mutated")
	}
}

func TestAPIError_WithParam(t *testing.T) {
	err := ErrMissingModel.WithParam("model")
	if err.Param != "model" {
		t.Errorf("expected model, got %s", err.Param)
	}
}

func TestAPIError_Error(t *testing.T) {
	s := ErrMissingAPIKey.Error()
	if s == "" {
		t.Error("expected non-empty error string")
	}
}

// 验证设计规范要求的所有错误码都存在
func TestAllDesignErrorCodes(t *testing.T) {
	codes := map[string]*APIError{
		// 400
		"invalid_request":       ErrInvalidJSON,
		"missing_param":         ErrMissingModel,
		"invalid_param":         ErrEmptyMessages,
		"model_not_found":       ErrModelNotFound,
		"payload_too_large":     ErrPayloadTooLarge,
		// 401
		"missing_api_key":       ErrMissingAPIKey,
		"invalid_api_key":       ErrInvalidAPIKey,
		"api_key_expired":       ErrKeyExpired,
		"api_key_revoked":       ErrKeyRevoked,
		// 403
		"key_suspended":         ErrKeySuspended,
		"ip_blocked":            ErrIPNotAllowed,
		"model_not_allowed":     ErrModelNotAllowed,
		// 409
		"idempotency_conflict":  ErrIdempotencyConflict,
		// 422
		"context_length_exceeded": ErrContextLengthExceeded,
		"unsupported_param":     ErrUnsupportedParam,
		// 429
		"rpm_exceeded":          ErrRPMExceeded,
		"tpm_exceeded":          ErrTPMExceeded,
		"concurrency_exceeded":  ErrConcurrencyExceeded,
		// 500
		"internal_error":        ErrInternal,
		// 502
		"upstream_unavailable":  ErrUpstreamUnavailable,
		"upstream_key_invalid":  ErrUpstreamKeyInvalid,
		// 504
		"upstream_timeout":      ErrUpstreamTimeout,
		"upstream_ttfb_timeout": ErrUpstreamTTFBTimeout,
		"upstream_stream_timeout": ErrUpstreamStreamTimeout,
	}

	for expectedCode, err := range codes {
		if err.Code != expectedCode {
			t.Errorf("error code mismatch: expected %s, got %s", expectedCode, err.Code)
		}
		if err.Type == "" {
			t.Errorf("error %s missing type", expectedCode)
		}
		if err.Message == "" {
			t.Errorf("error %s missing message", expectedCode)
		}
		if err.HTTPStatus == 0 {
			t.Errorf("error %s missing HTTP status", expectedCode)
		}
	}
}

// G7 ProductContext admission: pin the wire shape of the mismatch error.
// 403 permission_error family (same class as model_not_allowed) — a valid
// credential denied for THIS gate. The client-facing message must stay
// generic: internal product IDs travel via decision events / slog only.
func TestErrProductContextMismatch_Shape(t *testing.T) {
	e := ErrProductContextMismatch
	if e.HTTPStatus != http.StatusForbidden {
		t.Errorf("HTTPStatus: got %d want 403", e.HTTPStatus)
	}
	if e.Type != "permission_error" {
		t.Errorf("Type: got %q want permission_error", e.Type)
	}
	if e.Code != "product_context_mismatch" {
		t.Errorf("Code: got %q want product_context_mismatch", e.Code)
	}
	if e.Message == "" {
		t.Error("Message must not be empty")
	}
	if e.Metadata != nil {
		t.Error("Metadata must stay nil on the sentinel — gate details go to decision events, never the wire")
	}
}

// 验证 HTTP 状态码映射
func TestErrorHTTPStatusMapping(t *testing.T) {
	tests := []struct {
		err    *APIError
		status int
	}{
		{ErrInvalidJSON, 400},
		{ErrMissingAPIKey, 401},
		{ErrKeySuspended, 403},
		{ErrMethodNotAllowed, 405},
		{ErrIdempotencyConflict, 409},
		{ErrContextLengthExceeded, 422},
		{ErrRPMExceeded, 429},
		{ErrInternal, 500},
		{ErrUpstreamUnavailable, 502},
		{ErrUpstreamTimeout, 504},
	}

	for _, tt := range tests {
		if tt.err.HTTPStatus != tt.status {
			t.Errorf("%s: expected HTTP %d, got %d", tt.err.Code, tt.status, tt.err.HTTPStatus)
		}
	}
}
