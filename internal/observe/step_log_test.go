package observe

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestIsSensitiveLogKey(t *testing.T) {
	tests := []struct {
		key  string
		want bool
	}{
		{key: "api_key", want: true},
		{key: "APIKEY", want: true},
		{key: "authorization", want: true},
		{key: "access_token", want: true},
		{key: "requested_model", want: false},
		{key: "upstream_key_id", want: false},
		{key: "total_tokens", want: false},
	}

	for _, tt := range tests {
		if got := isSensitiveLogKey(tt.key); got != tt.want {
			t.Fatalf("isSensitiveLogKey(%q)=%v, want %v", tt.key, got, tt.want)
		}
	}
}

func TestShouldSkipLogAttrKey(t *testing.T) {
	tests := []struct {
		key  string
		want bool
	}{
		{key: "requested_model", want: true},
		{key: "provider", want: true},
		{key: "upstream_key_id", want: true},
		{key: "product_id", want: true},
		{key: "api_key", want: true},
		{key: "resolved_model", want: false},
		{key: "fallback_policy_source", want: false},
	}

	for _, tt := range tests {
		if got := shouldSkipLogAttrKey(tt.key); got != tt.want {
			t.Fatalf("shouldSkipLogAttrKey(%q)=%v, want %v", tt.key, got, tt.want)
		}
	}
}

func TestStepCode(t *testing.T) {
	tests := []struct {
		step string
		want string
	}{
		{step: "请求进入网关", want: "ingress.request_enter"},
		{step: "路由规划", want: "routing.plan_finish"},
		{step: "解析 provider profile 与 adapter bundle", want: "dispatch.provider_binding"},
		{step: "执行 IP 白名单 检查", want: "auth.checker"},
		{step: "未知步骤", want: ""},
	}

	for _, tt := range tests {
		if got := stepCode(tt.step); got != tt.want {
			t.Fatalf("stepCode(%q)=%q, want %q", tt.step, got, tt.want)
		}
	}
}

func TestLogStepInjectsStepFieldsAndSkipsSensitiveAttrs(t *testing.T) {
	prev := slog.Default()
	var buf bytes.Buffer
	// Handler must accept Debug — "start" markers are intentionally
	// emitted at Debug level (noise-reduction 2026-05-25); the default
	// JSON handler with nil opts filters Debug out.
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	rc := &model.RequestContext{
		RequestID:       "req-1",
		APIPath:         "/v1/chat/completions",
		RequestMethod:   "POST",
		InboundProtocol: "openai",
		RequestedModel:  "gpt-4o",
		ProductID:       "pc_payg",
	}

	LogStep(rc, "==>", "请求进入网关", "start", map[string]any{
		"api_key": "secret",
		"decoder": "openai-chat",
	})

	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("unmarshal log record: %v", err)
	}
	if got := record["step"]; got != "请求进入网关" {
		t.Fatalf("step=%v, want 请求进入网关", got)
	}
	if got := record["step_code"]; got != "ingress.request_enter" {
		t.Fatalf("step_code=%v, want ingress.request_enter", got)
	}
	if _, ok := record["api_key"]; ok {
		t.Fatalf("api_key should be skipped")
	}
	if got := record["decoder"]; got != "openai-chat" {
		t.Fatalf("decoder=%v, want openai-chat", got)
	}
	if got := record["product_id"]; got != "pc_payg" {
		t.Fatalf("product_id=%v, want pc_payg", got)
	}
}

func TestDecisionStepCode(t *testing.T) {
	tests := []struct {
		stage     string
		component string
		want      string
	}{
		{stage: "ingress", component: "request_decode", want: "ingress.request_decode"},
		{stage: "auth", component: "unified_policy_gate", want: "auth.policy_gate"},
		{stage: "routing", component: "planner", want: "routing.plan_finish"},
		{stage: "flow_control", component: "provider_account_concurrency", want: "flow_control.provider_account_concurrency"},
	}

	for _, tt := range tests {
		if got := decisionStepCode(tt.stage, tt.component); got != tt.want {
			t.Fatalf("decisionStepCode(%q,%q)=%q, want %q", tt.stage, tt.component, got, tt.want)
		}
	}
}
