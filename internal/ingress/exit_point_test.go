package ingress

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// deriveExitPoint is the central "where did the request end" classifier
// emitted on every 请求结束 log + UsageEvent. Tests pin each branch so
// ops dashboards can rely on a stable set of values.

func TestDeriveExitPoint_NilRC_Unknown(t *testing.T) {
	if got := deriveExitPoint(nil); got != "unknown.unknown" {
		t.Errorf("got %q want unknown.unknown", got)
	}
}

func TestDeriveExitPoint_UpstreamSuccess(t *testing.T) {
	rc := &model.RequestContext{StatusCode: 200}
	if got := deriveExitPoint(rc); got != "upstream.success" {
		t.Errorf("got %q want upstream.success", got)
	}
}

func TestDeriveExitPoint_2xxBoundary(t *testing.T) {
	// 200/201/204 all count as success.
	for _, code := range []int{200, 201, 204, 299} {
		rc := &model.RequestContext{StatusCode: code}
		if got := deriveExitPoint(rc); got != "upstream.success" {
			t.Errorf("code=%d: got %q want upstream.success", code, got)
		}
	}
	// 300+ are not success.
	rc := &model.RequestContext{StatusCode: 301}
	if got := deriveExitPoint(rc); got == "upstream.success" {
		t.Errorf("3xx must NOT classify as success; got %q", got)
	}
}

func TestDeriveExitPoint_AuthReject(t *testing.T) {
	rc := &model.RequestContext{
		StatusCode:  401,
		FailureStage: "auth",
		FailureCode:  "invalid_api_key",
	}
	if got := deriveExitPoint(rc); got != "auth.invalid_api_key" {
		t.Errorf("got %q want auth.invalid_api_key", got)
	}
}

func TestDeriveExitPoint_RoutingReject(t *testing.T) {
	rc := &model.RequestContext{
		StatusCode:  503,
		FailureStage: "routing",
		FailureCode:  "no_available_provider",
	}
	if got := deriveExitPoint(rc); got != "routing.no_available_provider" {
		t.Errorf("got %q want routing.no_available_provider", got)
	}
}

func TestDeriveExitPoint_UpstreamError(t *testing.T) {
	rc := &model.RequestContext{
		StatusCode:  502,
		FailureStage: "upstream",
		FailureCode:  "upstream_http_error",
	}
	if got := deriveExitPoint(rc); got != "upstream.upstream_http_error" {
		t.Errorf("got %q want upstream.upstream_http_error", got)
	}
}

func TestDeriveExitPoint_IdempotentReplay_BeatsFailureStage(t *testing.T) {
	// idempotent replay served from cache — even if a FailureStage was
	// left over from a previous attempt, the replay path wins.
	rc := &model.RequestContext{
		IsIdempotentReplay: true,
		StatusCode:         200,
		FailureStage:       "auth", // shouldn't surface
	}
	if got := deriveExitPoint(rc); got != "ingress.idempotent_replay" {
		t.Errorf("got %q want ingress.idempotent_replay", got)
	}
}

func TestDeriveExitPoint_PanicRecovered(t *testing.T) {
	rc := &model.RequestContext{
		StatusCode:   500,
		FailureStage: "panic",
		FailureCode:  "panic",
	}
	if got := deriveExitPoint(rc); got != "panic.panic" {
		t.Errorf("got %q want panic.panic", got)
	}
}

// Failure recorded but code blank — synthesize "unknown" so the field
// is never blank and ops dashboards can spot the misclassified case.
func TestDeriveExitPoint_StageOnlyNoCode(t *testing.T) {
	rc := &model.RequestContext{
		StatusCode:   500,
		FailureStage: "upstream",
	}
	if got := deriveExitPoint(rc); got != "upstream.unknown" {
		t.Errorf("got %q want upstream.unknown", got)
	}
}
