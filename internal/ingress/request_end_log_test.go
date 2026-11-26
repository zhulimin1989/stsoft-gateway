package ingress

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestRequestEndLogCarriesProductForRouting5xx(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	rc := &model.RequestContext{
		RequestID:       "req-product-alert",
		ProductID:       "pc_payg",
		UserID:          "user-123",
		ScopeAttrs: map[string]string{
			"usr.product_name": "CodingPlan Pro",
			"usr.product_slug": "coding",
		},
		StatusCode:      http.StatusServiceUnavailable,
		FailureStage:    "routing",
		FailureType:     "server_error",
		FailureCode:     "keys_rate_limited",
		APIPath:         "/v1/messages",
		RequestMethod:   http.MethodPost,
		InboundProtocol: "anthropic",
		RequestedModel:  "kimi-k3",
		StartTime:       time.Now(),
	}

	(&Server{}).logRequestEnd(rc, requestResult(rc))

	var record map[string]any
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatalf("decode request.end log: %v", err)
	}
	if record["level"] != "WARN" {
		t.Fatalf("level = %v, want WARN", record["level"])
	}
	if record["step_code"] != "request.end" {
		t.Fatalf("step_code = %v, want request.end", record["step_code"])
	}
	if record["product_id"] != "pc_payg" {
		t.Fatalf("product_id = %v, want pc_payg", record["product_id"])
	}
	if record["product_name"] != "CodingPlan Pro" {
		t.Fatalf("product_name = %v, want CodingPlan Pro", record["product_name"])
	}
	if record["product_slug"] != "coding" {
		t.Fatalf("product_slug = %v, want coding", record["product_slug"])
	}
	if record["user_id"] != "user-123" {
		t.Fatalf("user_id = %v, want user-123", record["user_id"])
	}
	if record["status"] != float64(http.StatusServiceUnavailable) || record["fail_code"] != "keys_rate_limited" {
		t.Fatalf("unexpected routing 5xx fields: %+v", record)
	}
}

func TestRequestEndProductSlug(t *testing.T) {
	if got := requestEndProductSlug(map[string]string{
		"usr.product_slug": "coding",
		"product_slug":     "legacy-coding",
	}); got != "coding" {
		t.Fatalf("requestEndProductSlug prefers usr.product_slug: got %q", got)
	}
	if got := requestEndProductSlug(map[string]string{"product_slug": "payg"}); got != "payg" {
		t.Fatalf("requestEndProductSlug fallback = %q, want payg", got)
	}
}

func TestRequestEndProductName(t *testing.T) {
	if got := requestEndProductName(map[string]string{
		"usr.product_name": "CodingPlan Pro",
		"product_name":     "Legacy CodingPlan",
	}); got != "CodingPlan Pro" {
		t.Fatalf("requestEndProductName prefers usr.product_name: got %q", got)
	}
	if got := requestEndProductName(map[string]string{"product_name": "Pay As You Go"}); got != "Pay As You Go" {
		t.Fatalf("requestEndProductName fallback = %q, want Pay As You Go", got)
	}
}
