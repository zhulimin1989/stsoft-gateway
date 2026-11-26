package response

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestResponder_ClientCancellationPreservesTransportCauseAndCode(t *testing.T) {
	responder := NewResponder(nil, nil)
	rc := &model.RequestContext{
		RequestID:        "req-client-cancel",
		ResponseContract: model.ResponseContractAnthropic,
	}
	rc.MarkFailure("client", "client_error", "client_cancelled", context.Canceled.Error(), 499)
	result := &model.UpstreamResult{
		StatusCode: 499,
		Error:      context.Canceled,
		NoRetry:    true,
	}
	rr := httptest.NewRecorder()

	responder.WriteResult(rr, rc, result)

	if rr.Code != 499 {
		t.Fatalf("status=%d, want 499", rr.Code)
	}
	if rc.StatusCode != 499 {
		t.Fatalf("request status=%d, want 499", rc.StatusCode)
	}
	if rc.FailureStage != "client" || rc.FailureErrorSource != "client" ||
		rc.FailureType != "client_error" || rc.FailureCode != "client_cancelled" {
		t.Fatalf("failure=%s/%s/%s source=%s, want client/client_error/client_cancelled source=client",
			rc.FailureStage, rc.FailureType, rc.FailureCode, rc.FailureErrorSource)
	}
	if rc.FailureMessage != context.Canceled.Error() {
		t.Fatalf("failure message=%q, want original transport cause %q", rc.FailureMessage, context.Canceled.Error())
	}
	if rc.FailureCode == "empty_error_body" {
		t.Fatal("client cancellation was overwritten by empty_error_body")
	}

	var payload struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode Anthropic error envelope: %v; body=%s", err, rr.Body.String())
	}
	if payload.Type != "error" || payload.Error.Code != "client_cancelled" {
		t.Fatalf("unexpected Anthropic cancellation envelope: %+v", payload)
	}
}
