package response

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-27 #68 reproducer: production OpenAI-flat envelope had three
// issues when upstream returned 4xx (non-401/403, non-429):
//
//   1. type=server_error paired with HTTPStatus=400 — OpenAI SDKs match
//      on type to pick BadRequestError vs APIError; the mismatch broke
//      client-side classification.
//   2. code=upstream_client_error — the literal "upstream" leaks the
//      gateway-relay architecture; SanitizeErrorMessage scrubs Message
//      but Code passes through verbatim.
//   3. error.request_id + error.metadata.request_id — same value written
//      twice; envelope-level RequestID is canonical, metadata copy is
//      redundant.
//
// Pinned by the tests below; also asserts that the 200/429/401/500
// status families stay unchanged so this isn't a behavior-class shift.

func TestStandardizeUpstreamError_4xx_TypeIsInvalidRequest(t *testing.T) {
	for _, st := range []int{400, 404, 422} {
		err := StandardizeUpstreamError(st)
		if err == nil {
			t.Fatalf("status %d: got nil APIError", st)
		}
		if err.Type != "invalid_request_error" {
			t.Errorf("status %d: Type=%q want invalid_request_error", st, err.Type)
		}
		if strings.Contains(err.Code, "upstream") {
			t.Errorf("status %d: Code=%q must not contain 'upstream' (leak word)", st, err.Code)
		}
	}
}

func TestStandardizeUpstreamError_OtherStatusFamilies_Unchanged(t *testing.T) {
	// 429 routes to ErrRPMExceeded; 401/403 → ErrUpstreamUnavailable;
	// 5xx → ErrUpstreamUnavailable; 200 → nil. Pin to guard against the
	// 4xx fix accidentally shifting other branches.
	if e := StandardizeUpstreamError(200); e != nil {
		t.Errorf("status 200 must be nil; got %+v", e)
	}
	if e := StandardizeUpstreamError(429); e == nil || e.Type != "rate_limit_error" {
		t.Errorf("status 429: got %+v want rate_limit_error", e)
	}
	if e := StandardizeUpstreamError(401); e == nil || e.HTTPStatus != http.StatusBadGateway {
		t.Errorf("status 401 must hide behind 502 (upstream auth not exposed); got %+v", e)
	}
	if e := StandardizeUpstreamError(500); e == nil || e.HTTPStatus != http.StatusBadGateway {
		t.Errorf("status 500 must map to 502 upstream_unavailable; got %+v", e)
	}
}

// TestWriteProtocolError_Upstream4xx_OpenAIFlat_NoRequestIDDuplication
// pins the end-to-end envelope shape: error.request_id present at
// envelope level, error.metadata MUST NOT carry a request_id copy.
// SanitizeErrorMetadata's white-list keeps request_id as a tolerated
// defensive entry, but BuildErrorMetadata must stop putting it there to
// begin with.
func TestWriteProtocolError_Upstream4xx_OpenAIFlat_NoRequestIDDuplication(t *testing.T) {
	SetActiveDisclosure(configsync.AnonymizedDisclosure)
	rc := &model.RequestContext{RequestID: "ec6e3038-d837-42a0-b7f5-4882f92d8dd4"}
	result := &model.UpstreamResult{StatusCode: 400, Body: []byte(`{"error":{"message":"bad","type":"invalid_request_error"}}`)}

	apiErr := BuildProtocolAwareUpstreamErrorWithDisclosure(rc, result, configsync.AnonymizedDisclosure)
	apiErr.Metadata = BuildErrorMetadata(rc, result, configsync.AnonymizedDisclosure, nil)

	rec := httptest.NewRecorder()
	WriteProtocolError(rec, model.ResponseContractChatCompletions, apiErr)

	var payload struct {
		Error struct {
			Type      string         `json:"type"`
			Code      string         `json:"code"`
			Message   string         `json:"message"`
			RequestID string         `json:"request_id"`
			Metadata  map[string]any `json:"metadata"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}

	// 1. type aligns with HTTPStatus 400
	if payload.Error.Type != "invalid_request_error" {
		t.Errorf("type=%q want invalid_request_error", payload.Error.Type)
	}
	// 2. code no longer leaks "upstream"
	if strings.Contains(payload.Error.Code, "upstream") {
		t.Errorf("code=%q must not contain 'upstream' leak word", payload.Error.Code)
	}
	// 3. request_id at envelope level
	if payload.Error.RequestID != "ec6e3038-d837-42a0-b7f5-4882f92d8dd4" {
		t.Errorf("envelope-level request_id missing; got %q", payload.Error.RequestID)
	}
	// 3 (cont'd). request_id NOT duplicated in metadata
	if _, hasDup := payload.Error.Metadata["request_id"]; hasDup {
		t.Errorf("metadata.request_id must not duplicate envelope-level; got metadata=%+v", payload.Error.Metadata)
	}
}

func TestBuildErrorMetadata_DoesNotAddRequestID(t *testing.T) {
	rc := &model.RequestContext{RequestID: "req-1"}
	meta := BuildErrorMetadata(rc, nil, configsync.AnonymizedDisclosure, nil)
	if _, ok := meta["request_id"]; ok {
		t.Errorf("BuildErrorMetadata must not seed metadata.request_id; envelope-level is canonical. got %+v", meta)
	}
	// With no provider / status / raw disclosure, the map should now be
	// nil entirely (omitempty elides it).
	if meta != nil {
		t.Errorf("with all-off disclosure, meta should be nil; got %+v", meta)
	}
}
