package response

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestResponderUpstreamErrorDoesNotLogResponseBody(t *testing.T) {
	const secret = "TOP-SECRET-UPSTREAM-RESPONSE-BODY"
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	responder := NewResponder(nil, nil)
	rc := &model.RequestContext{
		RequestID:        "req-log-redaction",
		ResponseContract: model.ResponseContractAnthropic,
		InboundProtocol:  "anthropic",
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusBadRequest,
		Body:       []byte(`{"error":{"message":"` + secret + `"}}`),
	}

	responder.WriteResult(httptest.NewRecorder(), rc, result)

	if strings.Contains(logs.String(), secret) {
		t.Fatalf("responder slog leaked upstream response body: %s", logs.String())
	}
	if strings.Contains(logs.String(), `"msg":"response_body"`) {
		t.Fatalf("responder emitted forbidden response_body log: %s", logs.String())
	}
}
