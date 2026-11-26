package responseschat

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// G6 commit B (design/G6-ingress-raw-first.md §2.4): the bridge exports its
// own item-type vocabulary as the SINGLE SOURCE OF TRUTH — responsesadmit
// consumes SupportedItemTypes()/SupportsItemType instead of hand-copying a
// second whitelist (which would resurrect the decoder-whitelist drift
// problem). These tests pin that the exported list matches what
// TranslateRequest actually maps, in both directions.

func TestSupportedItemTypes_MatchTranslateRequestBehavior(t *testing.T) {
	for _, typ := range SupportedItemTypes() {
		if !SupportsItemType(typ) {
			t.Fatalf("SupportsItemType(%q)=false for an exported supported type", typ)
		}
		body := requestBodyWithItemType(typ)
		_, _, _, err := TranslateRequest([]byte(body), Options{UpstreamModel: "gpt-4o"})
		if err == nil {
			continue
		}
		var bridgeErr *Error
		if errors.As(err, &bridgeErr) && bridgeErr.Code == codeUnsupportedResponsesItem {
			t.Fatalf("exported supported type %q rejected by TranslateRequest as unsupported: %v", typ, err)
		}
		t.Fatalf("supported type %q failed TranslateRequest for an unexpected reason: %v", typ, err)
	}
}

func TestSupportsItemType_UnknownTypeRejectedByTranslateRequest(t *testing.T) {
	const unknown = "web_search_call"
	if SupportsItemType(unknown) {
		t.Fatalf("SupportsItemType(%q)=true, but the stateless bridge cannot map it", unknown)
	}
	body := fmt.Sprintf(`{"model":"gpt-4o","input":[
		{"type":"message","role":"user","content":"hi"},
		{"type":%q,"id":"ws_1","status":"completed"}
	]}`, unknown)
	_, _, _, err := TranslateRequest([]byte(body), Options{UpstreamModel: "gpt-4o"})
	var bridgeErr *Error
	if !errors.As(err, &bridgeErr) || bridgeErr.Code != codeUnsupportedResponsesItem {
		t.Fatalf("TranslateRequest err=%v, want %s", err, codeUnsupportedResponsesItem)
	}
	if bridgeErr.Param != "input[1].type" {
		t.Fatalf("Param=%q, want input[1].type", bridgeErr.Param)
	}
}

// requestBodyWithItemType builds a minimal valid Responses request whose
// input[] exercises the given item type. Every body carries a plain user
// message so TranslateRequest's "at least one message" floor is satisfied
// regardless of how the type under test is handled (mapped / stripped /
// dropped).
func requestBodyWithItemType(typ string) string {
	var item string
	switch typ {
	case "":
		item = `{"role":"user","content":"typeless message item"}`
	case "function_call":
		return `{"model":"gpt-4o","input":[
			{"type":"message","role":"user","content":"hi"},
			{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":"ok"}
		]}`
	case "function_call_output":
		return `{"model":"gpt-4o","input":[
			{"type":"message","role":"user","content":"hi"},
			{"type":"function_call","call_id":"call_2","name":"lookup","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_2","output":"ok"}
		]}`
	case "reasoning":
		item = `{"type":"reasoning","summary":[]}`
	default:
		item = fmt.Sprintf(`{"type":%q,"role":"user","content":"typed message item"}`, typ)
	}
	return strings.Join([]string{
		`{"model":"gpt-4o","input":[{"type":"message","role":"user","content":"hi"},`,
		item,
		`]}`,
	}, "")
}
