package ingress

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/tokenplatform/gateway/internal/model"
)

// ============================================================
// G6 ingress raw-first (design/G6-ingress-raw-first.md §5 commit A/B)
//
// Commit A: the decoder's unknown-item hard reject keeps today's exact
// behavior AND registers the fact (FeatureInventory + shadow metric).
// Commit B: GATEWAY_INGRESS_RAWFIRST_RESPONSES three-state switch.
// ============================================================

func gatherCounterValue(t *testing.T, name string, labels map[string]string) float64 {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			if counterLabelsMatch(m, labels) {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func counterLabelsMatch(m *dto.Metric, want map[string]string) bool {
	got := make(map[string]string, len(m.GetLabel()))
	for _, lp := range m.GetLabel() {
		got[lp.GetName()] = lp.GetValue()
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

const rawFirstUnknownItemBody = `{
	"model": "gpt-4o",
	"input": [
		{"type": "message", "role": "user", "content": "search the docs"},
		{"type": "web_search_call", "id": "ws_1", "status": "completed"}
	]
}`

func decodeResponsesHTTP(t *testing.T, body string) (*model.RequestContext, error) {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	return DecodeResponsesRequest(r)
}

// Commit A regression lock: with the switch unset the decoder rejects
// exactly like today — 400 unsupported_responses_item_type with the exact
// param the pre-G6 decoder produced. The MESSAGE string was deliberately
// reworded by commit C (错误文案归位): the legacy text blamed the
// "stateless responses_to_chat bridge" even on paths that never route
// through the bridge. Code / status / type / param are untouched; the
// message byte-lock below pins the commit C wording (shared constructor,
// see model.UnsupportedResponsesItemTypeError).
func TestDecodeResponses_UnknownItem_DefaultLegacyReject_ExactError(t *testing.T) {
	rc, err := decodeResponsesHTTP(t, rawFirstUnknownItemBody)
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
	if apiErr.Code != "unsupported_responses_item_type" {
		t.Fatalf("Code=%q, want unsupported_responses_item_type", apiErr.Code)
	}
	if apiErr.Param != "input[1].type" {
		t.Fatalf("Param=%q, want input[1].type", apiErr.Param)
	}
	wantMsg := `unsupported_responses_item_type: Responses input item type "web_search_call" is not yet supported by gateway request parsing, and the responses_to_chat bridge cannot map it`
	if apiErr.Message != wantMsg {
		t.Fatalf("Message drifted from commit C bytes:\n got: %q\nwant: %q", apiErr.Message, wantMsg)
	}
}

// Commit A: the reject additionally registers the shadow metric so the
// raw-first migration can quantify "what would we have admitted" on real
// traffic BEFORE flipping any behavior.
func TestDecodeResponses_UnknownItem_LegacyReject_RecordsFeatureMarkMetric(t *testing.T) {
	labels := map[string]string{"kind": "responses_item", "value": "web_search_call"}
	before := gatherCounterValue(t, "gw_ingress_feature_mark_total", labels)
	if _, err := decodeResponsesHTTP(t, rawFirstUnknownItemBody); err == nil {
		t.Fatalf("expected legacy reject")
	}
	after := gatherCounterValue(t, "gw_ingress_feature_mark_total", labels)
	if after != before+1 {
		t.Fatalf("gw_ingress_feature_mark_total delta=%v, want 1", after-before)
	}
}

// ---------- Commit B: GATEWAY_INGRESS_RAWFIRST_RESPONSES three-state ----------

func TestResponsesRawFirstModeFromEnv(t *testing.T) {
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
		t.Setenv(ingressRawFirstResponsesEnv, tc.env)
		if got := responsesRawFirstMode(); got != tc.want {
			t.Fatalf("responsesRawFirstMode(%q)=%q, want %q", tc.env, got, tc.want)
		}
	}
}

// Regression lock ④ (shadow): behavior == legacy byte-for-byte, plus the
// divergence metric records that raw-first WOULD have admitted the request.
func TestDecodeResponses_UnknownItem_ShadowMode_RejectsAndCountsDivergence(t *testing.T) {
	t.Setenv(ingressRawFirstResponsesEnv, "shadow")
	labels := map[string]string{"protocol": "responses", "mode": "shadow"}
	before := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", labels)

	rc, err := decodeResponsesHTTP(t, rawFirstUnknownItemBody)
	if rc != nil || err == nil {
		t.Fatalf("shadow mode must keep legacy reject, got rc=%v err=%v", rc, err)
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "unsupported_responses_item_type" || apiErr.Param != "input[1].type" {
		t.Fatalf("shadow reject drifted from legacy error: %+v", err)
	}

	after := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", labels)
	if after != before+1 {
		t.Fatalf("shadow divergence delta=%v, want 1", after-before)
	}
}

// Regression lock ② (decoder half): raw_first admits the request, registers
// the fact, and keeps RawBody byte-identical (the passthrough truth).
func TestDecodeResponses_UnknownItem_RawFirstMode_AdmitsAndRegisters(t *testing.T) {
	t.Setenv(ingressRawFirstResponsesEnv, "raw_first")
	divLabels := map[string]string{"protocol": "responses", "mode": "raw_first"}
	markLabels := map[string]string{"kind": "responses_item", "value": "web_search_call"}
	divBefore := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", divLabels)
	markBefore := gatherCounterValue(t, "gw_ingress_feature_mark_total", markLabels)

	rc, err := decodeResponsesHTTP(t, rawFirstUnknownItemBody)
	if err != nil {
		t.Fatalf("raw_first must admit: %v", err)
	}
	if string(rc.RawBody) != rawFirstUnknownItemBody {
		t.Fatalf("RawBody must stay byte-identical to the client body")
	}
	marks := rc.FeatureInventory.MarksOf(model.FeatureKindResponsesItem)
	if len(marks) != 1 || marks[0].Value != "web_search_call" || marks[0].Path != "$.input[1]" {
		t.Fatalf("FeatureInventory=%+v, want one web_search_call mark at $.input[1]", rc.FeatureInventory)
	}
	// The unknown item is not representable in rc.Std — it is skipped from
	// the derived messages (raw passthrough carries it; the convert guard
	// rejects any path that would lose it). No decode-time "stripped"
	// disposition is recorded: the decoder registers facts, the executing
	// layer records dispositions (design R7).
	if len(rc.Std.Messages) != 1 || rc.Std.Messages[0].Role != "user" {
		t.Fatalf("Std.Messages=%+v, want the single user message", rc.Std.Messages)
	}
	if rc.Hints.MsgCount != 1 {
		t.Fatalf("Hints.MsgCount=%d, want 1", rc.Hints.MsgCount)
	}
	for _, d := range rc.FieldDispositions {
		if d.FieldPath == "$.input[1]" {
			t.Fatalf("decoder must not record a disposition for the admitted unknown item: %+v", d)
		}
	}

	if after := gatherCounterValue(t, "gw_ingress_rawfirst_divergence_total", divLabels); after != divBefore+1 {
		t.Fatalf("raw_first divergence delta=%v, want 1", after-divBefore)
	}
	if after := gatherCounterValue(t, "gw_ingress_feature_mark_total", markLabels); after != markBefore+1 {
		t.Fatalf("feature mark metric must fire in raw_first too; delta=%v", after-markBefore)
	}
}

func TestDecodeResponses_RawFirstMode_MultipleUnknownTypesAllRegistered(t *testing.T) {
	t.Setenv(ingressRawFirstResponsesEnv, "raw_first")
	body := `{
		"model": "gpt-4o",
		"input": [
			{"type": "message", "role": "user", "content": "hi"},
			{"type": "web_search_call", "id": "ws_1"},
			{"type": "computer_call", "id": "cc_1"},
			{"type": "web_search_call", "id": "ws_2"}
		]
	}`
	rc, err := decodeResponsesHTTP(t, body)
	if err != nil {
		t.Fatalf("raw_first must admit: %v", err)
	}
	values := rc.FeatureInventory.Values(model.FeatureKindResponsesItem)
	if len(values) != 2 || values[0] != "web_search_call" || values[1] != "computer_call" {
		t.Fatalf("Values=%v, want deduped [web_search_call computer_call]", values)
	}
}

// Honest boundary (deferred to Phase R2): input deriving ZERO std messages
// still rejects even under raw_first — the decoder keeps the A类 "input
// must yield content" floor. Pinned so lifting it later is a deliberate,
// tested decision.
func TestDecodeResponses_RawFirstMode_AllUnknownItemsStillInvalidInput(t *testing.T) {
	t.Setenv(ingressRawFirstResponsesEnv, "raw_first")
	body := `{"model":"gpt-4o","input":[{"type":"web_search_call","id":"ws_1"}]}`
	rc, err := decodeResponsesHTTP(t, body)
	if rc != nil || err == nil {
		t.Fatalf("all-unknown input must still reject (Phase R2 scope), got rc=%v err=%v", rc, err)
	}
	if !errors.Is(err, model.ErrInvalidInput) {
		t.Fatalf("err=%v, want ErrInvalidInput", err)
	}
}

// Default-mode lock: with the env unset the raw_first-only branches are
// unreachable — rc.FeatureInventory can only ever be non-empty when the
// operator explicitly flipped the switch.
func TestDecodeResponses_SupportedInput_InventoryEmptyInAllModes(t *testing.T) {
	body := `{"model":"gpt-4o","input":[{"type":"message","role":"user","content":"hi"}]}`
	for _, mode := range []string{"", "shadow", "raw_first"} {
		t.Setenv(ingressRawFirstResponsesEnv, mode)
		rc, err := decodeResponsesHTTP(t, body)
		if err != nil {
			t.Fatalf("mode=%q decode failed: %v", mode, err)
		}
		if !rc.FeatureInventory.Empty() {
			t.Fatalf("mode=%q inventory must be empty for fully-mapped input: %+v", mode, rc.FeatureInventory)
		}
	}
}
