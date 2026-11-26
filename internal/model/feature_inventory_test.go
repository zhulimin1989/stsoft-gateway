package model

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// G6 commit A: FeatureInventory is the decoder-side "fact register" for
// request features the decoder recognizes as outside its mapping
// vocabulary (ADR-0009 raw-first). These tests pin the container
// semantics the后置 admission chain relies on: first-seen order,
// (Kind,Value) dedup with first Path retained, and cheap emptiness
// probes.

func TestFeatureInventory_AddDedupsByKindValue(t *testing.T) {
	var inv FeatureInventory
	if !inv.Empty() {
		t.Fatalf("zero-value inventory must be Empty")
	}

	if added := inv.Add(FeatureMark{Kind: FeatureKindResponsesItem, Value: "web_search_call", Path: "$.input[1]"}); !added {
		t.Fatalf("first Add must report newly added")
	}
	// Duplicate (Kind,Value): not re-added, first Path wins.
	if added := inv.Add(FeatureMark{Kind: FeatureKindResponsesItem, Value: "web_search_call", Path: "$.input[7]"}); added {
		t.Fatalf("duplicate (kind,value) must not be re-added")
	}
	if added := inv.Add(FeatureMark{Kind: FeatureKindResponsesItem, Value: "computer_call", Path: "$.input[3]"}); !added {
		t.Fatalf("distinct value must be added")
	}

	if inv.Empty() {
		t.Fatalf("inventory with marks must not be Empty")
	}
	if len(inv.Marks) != 2 {
		t.Fatalf("Marks len=%d, want 2 (deduped): %+v", len(inv.Marks), inv.Marks)
	}
	if inv.Marks[0].Path != "$.input[1]" {
		t.Fatalf("first-seen Path must win, got %q", inv.Marks[0].Path)
	}
	if got, want := inv.Values(FeatureKindResponsesItem), []string{"web_search_call", "computer_call"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Values=%v, want %v (first-seen order)", got, want)
	}
}

func TestFeatureInventory_KindFilters(t *testing.T) {
	var inv FeatureInventory
	inv.Add(FeatureMark{Kind: FeatureKindResponsesItem, Value: "web_search_call", Path: "$.input[0]"})
	inv.Add(FeatureMark{Kind: "gemini_part", Value: "executableCode", Path: "contents[2].parts[0]"})

	if got := inv.Values("gemini_part"); !reflect.DeepEqual(got, []string{"executableCode"}) {
		t.Fatalf("Values(gemini_part)=%v", got)
	}
	marks := inv.MarksOf(FeatureKindResponsesItem)
	if len(marks) != 1 || marks[0].Value != "web_search_call" {
		t.Fatalf("MarksOf(responses_item)=%+v", marks)
	}
	if got := inv.Values("no_such_kind"); got != nil {
		t.Fatalf("Values(no_such_kind)=%v, want nil", got)
	}
	if got := inv.MarksOf("no_such_kind"); got != nil {
		t.Fatalf("MarksOf(no_such_kind)=%v, want nil", got)
	}

	mark, ok := inv.First(FeatureKindResponsesItem)
	if !ok || mark.Value != "web_search_call" {
		t.Fatalf("First(responses_item)=%+v ok=%v", mark, ok)
	}
	if _, ok := inv.First("no_such_kind"); ok {
		t.Fatalf("First(no_such_kind) must report !ok")
	}
}

// G6 commit A: Reset() is a whole-struct replacement, so FeatureInventory
// resets to its zero value. Mirrors TestRequestContext_Reset_ClearsGateAssertion —
// a pooled RequestContext must never leak a previous request's marks into
// the next request's admission decisions.
func TestRequestContext_Reset_ClearsFeatureInventory(t *testing.T) {
	rc := NewRequestContext(1000)
	rc.FeatureInventory.Add(FeatureMark{Kind: FeatureKindResponsesItem, Value: "web_search_call", Path: "$.input[0]"})
	rc.Reset(1000)
	if !rc.FeatureInventory.Empty() {
		t.Fatalf("Reset must clear FeatureInventory, got %+v", rc.FeatureInventory)
	}
}

// ============================================================
// G6 commit C: 错误文案归位 (design §5 commit C).
//
// The legacy message blamed the "stateless responses_to_chat bridge" for
// EVERY unknown-item reject — including decode-time rejects on requests
// that would never route through that bridge. Commit C rewords the shared
// constructor to describe reality accurately (gateway request parsing does
// not yet support the item type; the bridge cannot map it either) without
// implying which path fired the reject and WITHOUT promising raw-first
// passthrough behavior. Code / HTTP status / type / param are unchanged.
// ============================================================

// Byte-lock for the reworded message. All four reject paths (ingress
// decode, dispatch planner-error mapping, dispatch final-selection
// contract, transport convert guard) build their error via this single
// constructor, so this lock IS the "four paths share one wording"
// guarantee at the source; the per-path tests re-assert the same bytes at
// each call site.
func TestUnsupportedResponsesItemTypeError_CommitCMessageBytes(t *testing.T) {
	err := UnsupportedResponsesItemTypeError("input[1].type", "web_search_call")
	if err.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("HTTPStatus=%d, want 400 (commit C must not touch status)", err.HTTPStatus)
	}
	if err.Type != "invalid_request_error" {
		t.Fatalf("Type=%q, want invalid_request_error (commit C must not touch type)", err.Type)
	}
	if err.Code != "unsupported_responses_item_type" {
		t.Fatalf("Code=%q, want unsupported_responses_item_type (commit C must not touch code)", err.Code)
	}
	if err.Param != "input[1].type" {
		t.Fatalf("Param=%q, want input[1].type (commit C must not touch param)", err.Param)
	}
	wantMsg := `unsupported_responses_item_type: Responses input item type "web_search_call" is not yet supported by gateway request parsing, and the responses_to_chat bridge cannot map it`
	if err.Message != wantMsg {
		t.Fatalf("Message drifted from commit C bytes:\n got: %q\nwant: %q", err.Message, wantMsg)
	}
	// The misleading legacy wording must not resurface: the reject also
	// fires on paths that never select the bridge.
	if strings.Contains(err.Message, "stateless") {
		t.Fatalf("message must not blame the 'stateless ... bridge' for non-bridge paths: %q", err.Message)
	}
	// No raw-first promises in the client-visible wording — whether a
	// native passthrough route exists is a deployment question, not a
	// property of this error.
	for _, forbidden := range []string{"raw_first", "raw-first", "passthrough"} {
		if strings.Contains(strings.ToLower(err.Message), forbidden) {
			t.Fatalf("message must not promise raw-first behavior (%q): %q", forbidden, err.Message)
		}
	}
}

// The FromMark wrapper must stay byte-identical to the base constructor —
// it is what the three post-planner paths call, while the decoder calls
// the base form with its own param string. Same origin, same bytes.
func TestUnsupportedResponsesItemTypeError_FromMarkSameBytes(t *testing.T) {
	mark := FeatureMark{Kind: FeatureKindResponsesItem, Value: "web_search_call", Path: "$.input[1]"}
	got := UnsupportedResponsesItemTypeErrorFromMark(mark)
	want := UnsupportedResponsesItemTypeError("input[1].type", "web_search_call")
	if got.HTTPStatus != want.HTTPStatus || got.Type != want.Type ||
		got.Code != want.Code || got.Param != want.Param || got.Message != want.Message {
		t.Fatalf("FromMark drifted from the base constructor:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestRequestContext_PoolRecycle_NoFeatureInventoryLeak(t *testing.T) {
	rc := NewRequestContext(1000)
	rc.FeatureInventory.Add(FeatureMark{Kind: FeatureKindResponsesItem, Value: "computer_call", Path: "$.input[2]"})
	ReleaseRequestContext(rc)
	for i := 0; i < 64; i++ {
		got := NewRequestContext(1000)
		if !got.FeatureInventory.Empty() {
			t.Fatalf("recycled RequestContext leaked FeatureInventory: %+v", got.FeatureInventory)
		}
		ReleaseRequestContext(got)
	}
}
