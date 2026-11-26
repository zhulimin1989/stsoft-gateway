package responses

import (
	"encoding/json"
	"testing"
)

func TestInputItemDecodesReasoningSummary(t *testing.T) {
	var items []InputItem
	if err := json.Unmarshal([]byte(`[
		{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"inspect repository"}]}
	]`), &items); err != nil {
		t.Fatalf("unmarshal input items: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items len=%d, want 1", len(items))
	}
	if string(items[0].Summary) != `[{"type":"summary_text","text":"inspect repository"}]` {
		t.Fatalf("summary=%s, want decoded summary raw message", items[0].Summary)
	}
}
