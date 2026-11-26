package response

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// SanitizeErrorMessage gates customer-facing error Message text per the
// active disclosure policy. Resale (anonymized) must never let
// "upstream" / "provider" / "vendor" leak. Transparent / debug must
// pass through verbatim so SRE / debug clients see the engineering
// detail. Tests pin both modes plus the precise per-code mappings.

func resetSanitizeState(t *testing.T) {
	t.Helper()
	// Each test starts from the package default (anonymized) and may
	// override via setActiveDisclosureForTest.
	SetActiveDisclosure(configsync.AnonymizedDisclosure)
}

func setActiveDisclosureForTest(t *testing.T, mode string) {
	t.Helper()
	d := configsync.DisclosurePolicy{Mode: mode}.Resolve()
	SetActiveDisclosure(d)
	t.Cleanup(func() { SetActiveDisclosure(configsync.AnonymizedDisclosure) })
}

func TestSanitize_NilInput_ReturnsNil(t *testing.T) {
	if got := SanitizeErrorMessage(nil); got != nil {
		t.Errorf("nil input must return nil; got %+v", got)
	}
}

func TestSanitize_Anonymized_RewritesUpstreamUnavailable(t *testing.T) {
	resetSanitizeState(t)
	apiErr := &model.APIError{
		HTTPStatus: 502,
		Type:       "server_error",
		Code:       "upstream_unavailable",
		Message:    "Upstream provider is unavailable",
	}
	got := SanitizeErrorMessage(apiErr)
	if got.Message != "Service temporarily unavailable" {
		t.Errorf("Message: got %q want %q", got.Message, "Service temporarily unavailable")
	}
	// Code / Type / HTTPStatus must stay verbatim — customer code may
	// switch on Code.
	if got.Code != "upstream_unavailable" {
		t.Errorf("Code must be preserved; got %q", got.Code)
	}
	if got.Type != "server_error" {
		t.Errorf("Type must be preserved; got %q", got.Type)
	}
	if got.HTTPStatus != 502 {
		t.Errorf("HTTPStatus must be preserved; got %d", got.HTTPStatus)
	}
}

func TestSanitize_Anonymized_AllKnownCodes(t *testing.T) {
	resetSanitizeState(t)
	cases := []struct {
		code     string
		wantSafe string
	}{
		{"upstream_unavailable", "Service temporarily unavailable"},
		{"upstream_key_invalid", "Service temporarily unavailable"},
		{"upstream_response_too_large", "Response exceeded size limit"},
		{"upstream_error", "Service temporarily unavailable"},
		{"upstream_timeout", "Request timed out"},
		{"upstream_ttfb_timeout", "First token timed out"},
		{"upstream_stream_timeout", "Streaming response timed out"},
		{"response_transform_failed", "Failed to process service response"},
		{"no_available_provider", "Service temporarily unavailable"},
		{"no_keys_configured", "Service not configured for this model"},
		{"provider_circuit_open", "Service temporarily unavailable, please retry later"},
		{"keys_rate_limited", "Rate limit reached, please retry later"},
		{"session_affinity_unavailable", "Previous response is no longer available; please start a new turn"},
		{"overloaded", "Server is overloaded, please retry later"},
		{"limiter_unavailable", "Rate limiter temporarily unavailable, please retry shortly"},
		{"internal_error", "An internal error occurred"},
		{"upstream_http_error", "Service error"},
		{"responses_native_required", "Stateful Responses fields require a binding that supports server-side state; the current configuration only supports stateless mode"},
		{"responses_mode_header_retired", "X-Gateway-Responses-Mode header is retired. Native passthrough is configured server-side."},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			apiErr := &model.APIError{Code: tc.code, Message: "raw debug message with provider and upstream words"}
			got := SanitizeErrorMessage(apiErr)
			if got.Message != tc.wantSafe {
				t.Errorf("code=%s: got %q want %q", tc.code, got.Message, tc.wantSafe)
			}
			if hasLeakWord(got.Message) {
				t.Errorf("code=%s: anonymized message still leaks: %q", tc.code, got.Message)
			}
		})
	}
}

// 2026-05-26: keyword scrub was unreliable (missed snake_case internal
// ids, "circuit-open"-style concept phrases). White-list + status-class
// fallback replaces it: unknown Code with leaky message is forced to a
// status-class generic rather than having phrases surgically rewritten.
func TestSanitize_Anonymized_UnknownCode_5xx_ForcedGeneric(t *testing.T) {
	resetSanitizeState(t)
	apiErr := &model.APIError{
		HTTPStatus: 503,
		Code:       "totally_made_up_code",
		Message:    "No available provider for model: gpt-4o (key_route_cb_open)",
	}
	got := SanitizeErrorMessage(apiErr)
	if got.Message != "Service temporarily unavailable" {
		t.Errorf("unknown 5xx code must collapse to status-class generic; got %q", got.Message)
	}
	if hasLeakWord(got.Message) {
		t.Errorf("forced generic must not contain leak words; got %q", got.Message)
	}
	// Code preserved so client-side switch on Code keeps working.
	if got.Code != "totally_made_up_code" {
		t.Errorf("Code must survive sanitize; got %q", got.Code)
	}
}

func TestSanitize_Anonymized_UnknownCode_4xx_WithLeakWord_ForcedClassGeneric(t *testing.T) {
	resetSanitizeState(t)
	apiErr := &model.APIError{
		HTTPStatus: 403,
		Code:       "totally_made_up_4xx",
		Message:    "Upstream provider denied request",
	}
	got := SanitizeErrorMessage(apiErr)
	if got.Message != "Access denied" {
		t.Errorf("403 with leak word must collapse to status-class generic; got %q", got.Message)
	}
}

func TestSanitize_Anonymized_UnknownCode_4xx_CleanMessage_PassesThrough(t *testing.T) {
	// Hand-curated 4xx without leak words passes verbatim — actionable
	// detail (missing param name etc.) stays.
	resetSanitizeState(t)
	apiErr := &model.APIError{
		HTTPStatus: 400,
		Code:       "totally_made_up_4xx",
		Message:    "messages must not be empty",
	}
	got := SanitizeErrorMessage(apiErr)
	if got != apiErr {
		t.Errorf("clean 4xx must pass through verbatim (no allocation); got new pointer with message %q", got.Message)
	}
}

func TestSanitize_StatusClassGeneric_Mapping(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{401, "Authentication failed"},
		{403, "Access denied"},
		{404, "Resource not found"},
		{409, "Bad request"},
		{422, "Bad request"},
		{429, "Rate limit exceeded"},
		{500, "Service temporarily unavailable"},
		{502, "Service temporarily unavailable"},
		{503, "Service temporarily unavailable"},
		{504, "Service temporarily unavailable"},
		{0, "Bad request"},
	}
	for _, tc := range cases {
		if got := statusClassGeneric(tc.status); got != tc.want {
			t.Errorf("statusClassGeneric(%d): got %q want %q", tc.status, got, tc.want)
		}
	}
}

func TestSanitize_Anonymized_CleanMessage_PassesThrough(t *testing.T) {
	resetSanitizeState(t)
	apiErr := &model.APIError{
		Code:    "invalid_request",
		Message: "Request body must include model field",
	}
	got := SanitizeErrorMessage(apiErr)
	if got.Message != apiErr.Message {
		t.Errorf("clean message must pass through; got %q want %q", got.Message, apiErr.Message)
	}
	// Same pointer optimization — no allocation when no rewrite needed.
	if got != apiErr {
		t.Errorf("clean message must return same pointer to avoid allocation")
	}
}

func TestSanitize_TransparentMode_PassesUpstreamWordsThrough(t *testing.T) {
	setActiveDisclosureForTest(t, "transparent")
	apiErr := &model.APIError{
		Code:    "upstream_unavailable",
		Message: "Upstream provider is unavailable",
	}
	got := SanitizeErrorMessage(apiErr)
	if got.Message != "Upstream provider is unavailable" {
		t.Errorf("transparent mode must pass through; got %q", got.Message)
	}
	if got != apiErr {
		t.Errorf("transparent mode must return same pointer")
	}
}

func TestSanitize_DebugMode_PassesUpstreamWordsThrough(t *testing.T) {
	setActiveDisclosureForTest(t, "debug")
	apiErr := &model.APIError{
		Code:    "upstream_timeout",
		Message: "Request to upstream timed out",
	}
	got := SanitizeErrorMessage(apiErr)
	if got.Message != "Request to upstream timed out" {
		t.Errorf("debug mode must pass through; got %q", got.Message)
	}
}

func TestSanitize_AnonymizedMode_RejectsAllLeakingWords(t *testing.T) {
	// Defensive: every output across known + fallback paths must NOT
	// contain the four banned words. This is the "resale guarantee"
	// regression catcher.
	resetSanitizeState(t)
	samples := []string{
		"Upstream provider is unavailable",
		"No available provider for model: gpt-4o",
		"No available provider satisfies compliance tag: hipaa",
		"No available provider satisfies required capability: vision",
		"No available provider supports inbound protocol: anthropic",
		"No upstream keys configured for model: claude-3",
		"Provider temporarily unavailable (all_filtered)",
		"Upstream returned 502",
		"The previous response is pinned to an upstream session that is not currently available",
		"Failed to translate upstream response to client protocol",
		"Request to upstream timed out",
		"Upstream first token timeout",
		"Upstream streaming timeout",
	}
	for _, raw := range samples {
		apiErr := &model.APIError{Code: "x", Message: raw}
		got := SanitizeErrorMessage(apiErr)
		if hasLeakWord(got.Message) {
			t.Errorf("raw=%q sanitized=%q still contains leak word", raw, got.Message)
		}
	}
}

