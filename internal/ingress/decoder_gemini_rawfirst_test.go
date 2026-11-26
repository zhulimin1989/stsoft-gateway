package ingress

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// ============================================================
// G6 commit D — gemini part 后置 (design/G6-ingress-raw-first.md §3 Phase G,
// §5 commit D). Mirrors the R1 responses pattern:
//
//   mode=legacy_reject (default): executableCode / codeExecutionResult /
//     unknown part fields → decode-time 400 unsupported_gemini_part,
//     byte-for-byte today's error, PLUS FeatureInventory registration and
//     the shadow metric (kind=gemini_part).
//   mode=shadow: identical 400, plus the divergence metric counts
//     "raw-first would have admitted this request" (upper bound — decode
//     aborts at the first offending part).
//   mode=raw_first: no decode-time 400 — the offending part types fold
//     into the EXISTING GeminiNativeParts marker, so the transport's
//     established post-planner reject (gemini_native_parts_require_
//     passthrough) owns rejection on every non-raw path, and gemini
//     same-wire raw passthrough forwards the client bytes verbatim.
// ============================================================

const geminiRawFirstExecCodeBody = `{"contents":[{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]}]}`

func decodeGeminiHTTP(t *testing.T, body string) (*model.RequestContext, error) {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	return DecodeGeminiRequest(r, "gemini-1.5-pro")
}

// Default-mode regression lock: with the switch unset the decoder behavior
// is byte-for-byte today's — 400 unsupported_gemini_part with the exact
// param and message the pre-commit-D decoder produced.
func TestDecodeGemini_UnsupportedPart_DefaultLegacyReject_ExactError(t *testing.T) {
	rc, err := decodeGeminiHTTP(t, geminiRawFirstExecCodeBody)
	if rc != nil || err == nil {
		t.Fatalf("expected reject, got rc=%v err=%v", rc, err)
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err type=%T, want *model.APIError", err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("HTTPStatus=%d, want 400", apiErr.HTTPStatus)
	}
	if apiErr.Type != "invalid_request_error" {
		t.Fatalf("Type=%q, want invalid_request_error", apiErr.Type)
	}
	if apiErr.Code != "unsupported_gemini_part" {
		t.Fatalf("Code=%q, want unsupported_gemini_part", apiErr.Code)
	}
	if apiErr.Param != "contents[0].parts[0].executableCode" {
		t.Fatalf("Param=%q, want contents[0].parts[0].executableCode", apiErr.Param)
	}
	wantMsg := `unsupported_gemini_part: Gemini part executableCode is not yet modeled by the gateway`
	if apiErr.Message != wantMsg {
		t.Fatalf("Message drifted from legacy bytes:\n got: %q\nwant: %q", apiErr.Message, wantMsg)
	}
}

// Commit D fact registration: the legacy reject additionally registers the
// shadow metric so real traffic quantifies the unknown-part distribution
// BEFORE any behavior flips (same as R1 commit A for responses).
func TestDecodeGemini_UnsupportedPart_LegacyReject_RecordsFeatureMarkMetric(t *testing.T) {
	labels := map[string]string{"kind": "gemini_part", "value": "executableCode"}
	before := gatherCounterValue(t, "gw_ingress_feature_mark_total", labels)
	if _, err := decodeGeminiHTTP(t, geminiRawFirstExecCodeBody); err == nil {
		t.Fatalf("expected legacy reject")
	}
	after := gatherCounterValue(t, "gw_ingress_feature_mark_total", labels)
	if after != before+1 {
		t.Fatalf("gw_ingress_feature_mark_total delta=%v, want 1", after-before)
	}
}

// The three-state parse is the SAME function R1 landed, generalized to take
// the env name — this matrix locks the gemini wrapper end-to-end (unset /
// boolean-ish / bogus values must stay on legacy_reject).
func TestGeminiRawFirstModeFromEnv(t *testing.T) {
	cases := []struct {
		env  string
		want string
	}{
		{"", rawFirstModeLegacyReject},
		{"legacy_reject", rawFirstModeLegacyReject},
		{"off", rawFirstModeLegacyReject},
		{"0", rawFirstModeLegacyReject},
		{"false", rawFirstModeLegacyReject},
		{"disabled", rawFirstModeLegacyReject},
		{"shadow", rawFirstModeShadow},
		{"SHADOW", rawFirstModeShadow},
		{"raw_first", rawFirstModeRawFirst},
		{"RAW_FIRST", rawFirstModeRawFirst},
		{" raw_first ", rawFirstModeRawFirst},
		{"totally-bogus", rawFirstModeLegacyReject},
		{"on", rawFirstModeLegacyReject}, // ambiguous boolean-ish values stay safe
	}
	for _, tc := range cases {
		t.Setenv(ingressRawFirstGeminiEnv, tc.env)
		if got := geminiRawFirstMode(); got != tc.want {
			t.Fatalf("geminiRawFirstMode(%q)=%q, want %q", tc.env, got, tc.want)
		}
	}
}

// The responses switch must NOT leak onto the gemini decoder: per-protocol
// switches stay independent (design §3).
func TestDecodeGemini_ResponsesSwitchDoesNotAffectGemini(t *testing.T) {
	t.Setenv(ingressRawFirstResponsesEnv, "raw_first")
	t.Setenv(ingressRawFirstGeminiEnv, "")
	rc, err := decodeGeminiHTTP(t, geminiRawFirstExecCodeBody)
	if rc != nil || err == nil {
		t.Fatalf("gemini must stay on legacy_reject when only the responses switch is flipped, got rc=%v err=%v", rc, err)
	}
}

// Shadow: behavior == legacy byte-for-byte, plus the divergence metric
// records that raw-first WOULD have admitted the request.
func TestDecodeGemini_UnsupportedPart_ShadowMode_RejectsAndCountsDivergence(t *testing.T) {
	t.Setenv(ingressRawFirstGeminiEnv, "shadow")
	labels := map[string]string{"protocol": "gemini", "mode": "shadow"}
	before := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", labels)

	rc, err := decodeGeminiHTTP(t, geminiRawFirstExecCodeBody)
	if rc != nil || err == nil {
		t.Fatalf("shadow mode must keep legacy reject, got rc=%v err=%v", rc, err)
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "unsupported_gemini_part" || apiErr.Param != "contents[0].parts[0].executableCode" {
		t.Fatalf("shadow reject drifted from legacy error: %+v", err)
	}

	after := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", labels)
	if after != before+1 {
		t.Fatalf("shadow divergence delta=%v, want 1", after-before)
	}
}

// raw_first admits the request, registers the fact, folds the part type
// into the existing GeminiNativeParts marker (the transport's established
// post-planner reject / raw passthrough own the outcome), and keeps
// RawBody byte-identical.
func TestDecodeGemini_UnsupportedPart_RawFirstMode_AdmitsAndFoldsIntoNativeParts(t *testing.T) {
	t.Setenv(ingressRawFirstGeminiEnv, "raw_first")
	divLabels := map[string]string{"protocol": "gemini", "mode": "raw_first"}
	markLabels := map[string]string{"kind": "gemini_part", "value": "executableCode"}
	divBefore := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", divLabels)
	markBefore := gatherCounterValue(t, "gw_ingress_feature_mark_total", markLabels)

	rc, err := decodeGeminiHTTP(t, geminiRawFirstExecCodeBody)
	if err != nil {
		t.Fatalf("raw_first must admit: %v", err)
	}
	if string(rc.RawBody) != geminiRawFirstExecCodeBody {
		t.Fatalf("RawBody must stay byte-identical to the client body")
	}
	marks := rc.FeatureInventory.MarksOf(model.FeatureKindGeminiPart)
	if len(marks) != 1 || marks[0].Value != "executableCode" || marks[0].Path != "contents[0].parts[0].executableCode" {
		t.Fatalf("FeatureInventory=%+v, want one executableCode mark at contents[0].parts[0].executableCode", rc.FeatureInventory)
	}
	if !rc.GeminiNativeParts.RequiresPassthrough {
		t.Fatalf("GeminiNativeParts.RequiresPassthrough=false, want true (folds into the existing post-planner reject)")
	}
	if len(rc.GeminiNativeParts.Types) != 1 || rc.GeminiNativeParts.Types[0] != "executableCode" {
		t.Fatalf("GeminiNativeParts.Types=%v, want [executableCode]", rc.GeminiNativeParts.Types)
	}
	// The part is not representable in rc.Std — no decode-time disposition
	// is recorded; strip/drop/reject facts belong to the executing layer
	// (design R7): raw passthrough carries the part verbatim, the transport
	// reject point records its own disposition.
	for _, d := range rc.FieldDispositions {
		if strings.Contains(d.FieldPath, "parts") {
			t.Fatalf("decoder must not record a disposition for the admitted part: %+v", d)
		}
	}

	if after := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", divLabels); after != divBefore+1 {
		t.Fatalf("raw_first divergence delta=%v, want 1", after-divBefore)
	}
	if after := gatherCounterValue(t, "gw_ingress_feature_mark_total", markLabels); after != markBefore+1 {
		t.Fatalf("feature mark metric must fire in raw_first too; delta=%v", after-markBefore)
	}
}

// Unknown (未建模) part fields admit the same way; the metric value label
// clamps to "other" (client-controlled, unbounded) while the mark keeps the
// true field name for traces.
func TestDecodeGemini_RawFirstMode_UnknownFieldPartAdmitsAndClampsMetric(t *testing.T) {
	t.Setenv(ingressRawFirstGeminiEnv, "raw_first")
	body := `{"contents":[{"role":"user","parts":[{"unexpectedNativePart":{"value":"keep me"}}]}]}`
	otherLabels := map[string]string{"kind": "gemini_part", "value": "other"}
	otherBefore := gatherCounterValue(t, "gw_ingress_feature_mark_total", otherLabels)

	rc, err := decodeGeminiHTTP(t, body)
	if err != nil {
		t.Fatalf("raw_first must admit unknown part fields: %v", err)
	}
	marks := rc.FeatureInventory.MarksOf(model.FeatureKindGeminiPart)
	if len(marks) != 1 || marks[0].Value != "unexpectedNativePart" || marks[0].Path != "contents[0].parts[0].unexpectedNativePart" {
		t.Fatalf("FeatureInventory=%+v, want one unexpectedNativePart mark", rc.FeatureInventory)
	}
	if !rc.GeminiNativeParts.RequiresPassthrough {
		t.Fatalf("unknown part must fold into GeminiNativeParts")
	}
	if len(rc.GeminiNativeParts.Types) != 1 || rc.GeminiNativeParts.Types[0] != "unexpectedNativePart" {
		t.Fatalf("GeminiNativeParts.Types=%v, want [unexpectedNativePart]", rc.GeminiNativeParts.Types)
	}
	if after := gatherCounterValue(t, "gw_ingress_feature_mark_total", otherLabels); after != otherBefore+1 {
		t.Fatalf("unknown field metric must clamp to value=other; delta=%v", after-otherBefore)
	}
}

// Multiple offending fields across parts: all registered (deduped), all
// folded into GeminiNativeParts alongside the already-marked native types.
func TestDecodeGemini_RawFirstMode_MultipleUnsupportedFieldsAllRegistered(t *testing.T) {
	t.Setenv(ingressRawFirstGeminiEnv, "raw_first")
	body := `{"contents":[` +
		`{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}},{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1\n"}}]},` +
		`{"role":"user","parts":[{"functionResponse":{"name":"f","response":{}}},{"executableCode":{"language":"PYTHON","code":"print(2)"}}]}` +
		`]}`
	rc, err := decodeGeminiHTTP(t, body)
	if err != nil {
		t.Fatalf("raw_first must admit: %v", err)
	}
	values := rc.FeatureInventory.Values(model.FeatureKindGeminiPart)
	if len(values) != 2 || values[0] != "executableCode" || values[1] != "codeExecutionResult" {
		t.Fatalf("Values=%v, want deduped [executableCode codeExecutionResult]", values)
	}
	// First-seen path wins on the dedup.
	if mark, _ := rc.FeatureInventory.First(model.FeatureKindGeminiPart); mark.Path != "contents[0].parts[0].executableCode" {
		t.Fatalf("first mark path=%q, want contents[0].parts[0].executableCode", mark.Path)
	}
	// Folded set merges with the pre-existing native passthrough types
	// (functionResponse), sorted per the existing marker contract.
	wantTypes := []string{"codeExecutionResult", "executableCode", "functionResponse"}
	if len(rc.GeminiNativeParts.Types) != len(wantTypes) {
		t.Fatalf("Types=%v, want %v", rc.GeminiNativeParts.Types, wantTypes)
	}
	for i, want := range wantTypes {
		if rc.GeminiNativeParts.Types[i] != want {
			t.Fatalf("Types=%v, want %v", rc.GeminiNativeParts.Types, wantTypes)
		}
	}
}

// systemInstruction parts go through the same scan — legacy param today,
// mark path in raw_first.
func TestDecodeGemini_SystemInstructionUnsupportedPart_BothModes(t *testing.T) {
	body := `{"systemInstruction":{"parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]},` +
		`"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

	t.Setenv(ingressRawFirstGeminiEnv, "")
	_, err := decodeGeminiHTTP(t, body)
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) || apiErr.Param != "systemInstruction.parts[0].executableCode" {
		t.Fatalf("legacy reject param drifted: %+v", err)
	}

	t.Setenv(ingressRawFirstGeminiEnv, "raw_first")
	rc, err := decodeGeminiHTTP(t, body)
	if err != nil {
		t.Fatalf("raw_first must admit: %v", err)
	}
	mark, ok := rc.FeatureInventory.First(model.FeatureKindGeminiPart)
	if !ok || mark.Path != "systemInstruction.parts[0].executableCode" {
		t.Fatalf("mark=%+v ok=%v, want systemInstruction path", mark, ok)
	}
	if !rc.GeminiNativeParts.RequiresPassthrough {
		t.Fatalf("systemInstruction unsupported part must fold into GeminiNativeParts")
	}
}

// R1 divergence semantics carried over: raw_first counts divergence ONLY
// when the request is actually admitted — a later A-class failure (numeric
// range) must not count.
func TestDecodeGemini_RawFirstMode_LaterRejectDoesNotCountDivergence(t *testing.T) {
	t.Setenv(ingressRawFirstGeminiEnv, "raw_first")
	labels := map[string]string{"protocol": "gemini", "mode": "raw_first"}
	before := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", labels)
	body := `{"contents":[{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]}],` +
		`"generationConfig":{"temperature":9.9}}`
	rc, err := decodeGeminiHTTP(t, body)
	if rc != nil || err == nil {
		t.Fatalf("out-of-range temperature must still reject, got rc=%v err=%v", rc, err)
	}
	if after := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", labels); after != before {
		t.Fatalf("divergence must not count non-admitted requests; delta=%v", after-before)
	}
}

// Default-mode lock: fully-mapped input decodes identically in all three
// modes — empty inventory, and the pre-existing GeminiNativeParts marker
// semantics (functionCall et al.) untouched.
func TestDecodeGemini_SupportedInput_InventoryEmptyInAllModes(t *testing.T) {
	body := `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"SF"}}}]},` +
		`{"role":"user","parts":[{"text":"hi"}]}]}`
	for _, mode := range []string{"", "shadow", "raw_first"} {
		t.Setenv(ingressRawFirstGeminiEnv, mode)
		rc, err := decodeGeminiHTTP(t, body)
		if err != nil {
			t.Fatalf("mode=%q decode failed: %v", mode, err)
		}
		if !rc.FeatureInventory.Empty() {
			t.Fatalf("mode=%q inventory must be empty for fully-mapped input: %+v", mode, rc.FeatureInventory)
		}
		if !rc.GeminiNativeParts.RequiresPassthrough || len(rc.GeminiNativeParts.Types) != 1 || rc.GeminiNativeParts.Types[0] != "functionCall" {
			t.Fatalf("mode=%q pre-existing native part marker drifted: %+v", mode, rc.GeminiNativeParts)
		}
	}
}
