package responseschat

// Bridge item-type capability table — SINGLE SOURCE OF TRUTH (G6,
// design/G6-ingress-raw-first.md §2.4).
//
// responsesadmit consumes this export to decide whether a bridge/compatible
// candidate can carry a decoder-registered FeatureInventory mark, instead
// of hand-copying a second whitelist (which is exactly the decoder-
// whitelist drift problem G6 retires). If TranslateRequest ever learns a
// new item type, extend supportedItemTypes in the same change —
// TestSupportedItemTypes_MatchTranslateRequestBehavior pins the list
// against the actual switch behavior in both directions.
//
// Loss semantics per supported type (the bridge's own decisions[] records
// the authoritative disposition at execution time):
//   - "", "message", "text", "input_text": mapped to chat messages
//     (lossless modulo role normalization).
//   - "function_call", "function_call_output": mapped to chat tool spans;
//     orphans/duplicates are dropped WITH decisions (drop_with_trace, not
//     reject).
//   - "reasoning": stripped or forwarded per reasoning_content field
//     disposition; strip is recorded as a decision.
//
// Anything outside this set makes TranslateRequest reject with
// unsupported_responses_item_type (fail-closed, request.go).
var supportedItemTypes = []string{
	"",
	"message",
	"text",
	"input_text",
	"function_call",
	"function_call_output",
	"reasoning",
}

// SupportedItemTypes returns the Responses input[] item types the stateless
// responses_to_chat bridge can map. Callers must not mutate the result.
func SupportedItemTypes() []string {
	out := make([]string, len(supportedItemTypes))
	copy(out, supportedItemTypes)
	return out
}

// SupportsItemType reports whether the bridge maps the given item type.
func SupportsItemType(typ string) bool {
	for _, got := range supportedItemTypes {
		if got == typ {
			return true
		}
	}
	return false
}
