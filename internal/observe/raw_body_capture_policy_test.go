package observe

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"gopkg.in/yaml.v3"
)

func TestRuntimeRawBodyCapturePolicy_ShouldCapture_Table(t *testing.T) {
	policy := NewRuntimeRawBodyCapturePolicy(infra.RawBodyCapturePolicy{
		CaptureClientRequest:      true,
		CaptureUpstreamRequest:    true,
		CaptureUpstreamResponse:   true,
		CaptureClientResponse:     true,
		SampleRatePermille:        1000,
		CaptureSuccess:            true,
		CaptureFailures:           true,
		TenantLabelKey:            "tenant_label",
		TenantAllowlist:           []string{"tenant-a"},
		GuaranteedCaptureTenants:  []string{"vip-tenant"},
		GuaranteedCaptureProducts: []string{"vip-product"},
		IncludePaths:              []string{"/v1/chat"},
		ExcludePaths:              []string{"/v1/chat/private"},
	})

	rc := &model.RequestContext{
		RequestID: "req-1",
		ScopeAttrs: map[string]string{
			"tenant_label": "tenant-a",
			"product_id":   "basic-product",
		},
	}

	cases := []struct {
		name   string
		kind   model.RawBodyCaptureKind
		path   string
		status int
		want   bool
	}{
		{"client_request_ok", model.RawBodyCaptureClientRequest, "/v1/chat/completions", 0, true},
		{"upstream_response_ok", model.RawBodyCaptureUpstreamResponse, "/v1/chat/completions", 200, true},
		{"excluded_path_blocks", model.RawBodyCaptureClientResponse, "/v1/chat/private", 200, false},
		{"non_included_path_blocks", model.RawBodyCaptureClientResponse, "/v1/other", 200, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := policy.ShouldCapture(tc.kind, rc, tc.path, tc.status)
			if got != tc.want {
				t.Fatalf("ShouldCapture(%s, %q, %d) = %v, want %v", tc.kind, tc.path, tc.status, got, tc.want)
			}
		})
	}
}

func TestRuntimeRawBodyCapturePolicy_DeterministicSampling(t *testing.T) {
	policy := NewRuntimeRawBodyCapturePolicy(infra.RawBodyCapturePolicy{
		CaptureClientRequest: true,
		SampleRatePermille:   500,
		CaptureSuccess:       true,
		CaptureFailures:      true,
		TenantLabelKey:       "tenant_label",
		IncludePaths:         []string{"/v1/chat"},
	})
	rc := &model.RequestContext{
		RequestID: "req-sample-1",
		ScopeAttrs: map[string]string{
			"tenant_label": "tenant-a",
		},
	}
	first := policy.ShouldCapture(model.RawBodyCaptureClientRequest, rc, "/v1/chat/completions", 0)
	second := policy.ShouldCapture(model.RawBodyCaptureClientRequest, rc, "/v1/chat/completions", 0)
	if first != second {
		t.Fatalf("sampling decision must be stable for same request_id, got %v and %v", first, second)
	}
}

func TestRuntimeRawBodyCapturePolicy_TenantDenyAndFailures(t *testing.T) {
	denyPolicy := mustRuntimePolicy(t, `
capture_client_response: true
sample_rate_permille: 1000
capture_success: true
capture_failures: true
tenant_label_key: tenant_label
tenant_denylist: [tenant-b]
include_paths: [/v1/chat]
`)
	rc := &model.RequestContext{
		RequestID: "req-deny",
		ScopeAttrs: map[string]string{
			"tenant_label": "tenant-b",
		},
	}
	if denyPolicy.ShouldCapture(model.RawBodyCaptureClientResponse, rc, "/v1/chat/completions", 200) {
		t.Fatal("tenant denylist should block capture")
	}

	failPolicy := mustRuntimePolicy(t, `
capture_client_response: true
sample_rate_permille: 1000
capture_success: true
capture_failures: false
tenant_label_key: tenant_label
include_paths: [/v1/chat]
`)
	rc = &model.RequestContext{
		RequestID: "req-fail",
		ScopeAttrs: map[string]string{
			"tenant_label": "tenant-a",
		},
	}
	if failPolicy.ShouldCapture(model.RawBodyCaptureClientResponse, rc, "/v1/chat/completions", 500) {
		t.Fatal("failures=false should block 5xx capture")
	}
}

func mustRuntimePolicy(t *testing.T, yamlText string) *RuntimeRawBodyCapturePolicy {
	t.Helper()
	var cfg infra.RawBodyCapturePolicy
	if err := yaml.Unmarshal([]byte(yamlText), &cfg); err != nil {
		t.Fatalf("unmarshal policy: %v", err)
	}
	return NewRuntimeRawBodyCapturePolicy(cfg)
}

func TestRuntimeRawBodyCapturePolicy_GuaranteedBypassesSampling(t *testing.T) {
	policy := NewRuntimeRawBodyCapturePolicy(infra.RawBodyCapturePolicy{
		CaptureClientRequest:      true,
		SampleRatePermille:        0,
		CaptureSuccess:            true,
		CaptureFailures:           true,
		TenantLabelKey:            "tenant_label",
		GuaranteedCaptureTenants:  []string{"vip-tenant"},
		GuaranteedCaptureProducts: []string{"vip-product"},
	})
	rc := &model.RequestContext{
		RequestID: "req-guaranteed",
		ScopeAttrs: map[string]string{
			"tenant_label": "vip-tenant",
			"product_id":   "vip-product",
		},
	}
	if !policy.ShouldCapture(model.RawBodyCaptureClientRequest, rc, "/v1/chat/completions", 0) {
		t.Fatal("guaranteed capture should bypass sampling")
	}
	if !policy.GuaranteedCapture(model.RawBodyCaptureClientRequest, rc, "/v1/chat/completions", 0) {
		t.Fatal("guaranteed capture flag should be observable for queue-pressure bypass")
	}
}
