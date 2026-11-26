package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// G6 ingress raw-first shadow metrics (design/G6-ingress-raw-first.md §3/§5).
//
// ingressFeatureMarkTotal counts decoder FeatureInventory registrations —
// "a client sent a request feature outside the decoder's mapping
// vocabulary". Commit A wires it at the EXISTING hard-reject points with
// behavior unchanged (shadow semantics: still reject, additionally count),
// so one week of real traffic answers "what is the现网 occurrence rate and
// distribution of unknown items/parts" BEFORE any behavior flips.
//
// Label bounding: kind is a closed set (model.FeatureKind*). value comes
// from client input and would otherwise be unbounded — anything outside the
// known vocabulary below buckets to "other" (the FeatureMark itself keeps
// the true value for DecisionTrace / error params; only the metric label is
// clamped).
var ingressFeatureMarkTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_ingress_feature_mark_total",
	Help: "Decoder feature-inventory registrations (G6 raw-first shadow data): request features outside the decoder mapping vocabulary, by kind and bounded value.",
}, []string{"kind", "value"})

// ingressRawFirstDivergenceTotal counts requests where the raw-first
// three-state switch's NEW behavior diverges from the legacy behavior:
//   - mode="shadow":    behavior stayed legacy (rejected) but raw-first
//     would have admitted this request.
//   - mode="raw_first": behavior is the new admit but legacy would have
//     rejected this request.
//
// This is the design §4 rollback trigger metric — a sustained non-zero
// shadow count quantifies the blast radius before flipping raw_first; a
// spike after flipping tells ops exactly how much traffic the flip is
// carrying (and `legacy_reject` rollback instantly restores old behavior).
var ingressRawFirstDivergenceTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_ingress_rawfirst_divergence_total",
	Help: "Requests whose raw-first outcome diverges from the legacy decode-time rejection, by inbound protocol and active switch mode.",
}, []string{"protocol", "mode"})

// knownFeatureMarkValues bounds the metric value label. Sourced from the
// OpenAI Responses API item-type vocabulary that the gateway's stateless
// bridge does NOT map, plus the Gemini part fields the decoder recognizes
// but does not model (kind=gemini_part; unmodeled Gemini field names are
// client-controlled and clamp to "other"). Keep this list additive-only;
// missing entries degrade gracefully to "other".
var knownFeatureMarkValues = map[string]struct{}{
	"executableCode":          {},
	"codeExecutionResult":     {},
	"web_search_call":         {},
	"file_search_call":        {},
	"computer_call":           {},
	"computer_call_output":    {},
	"code_interpreter_call":   {},
	"local_shell_call":        {},
	"local_shell_call_output": {},
	"mcp_call":                {},
	"mcp_list_tools":          {},
	"mcp_approval_request":    {},
	"mcp_approval_response":   {},
	"image_generation_call":   {},
	"item_reference":          {},
	"custom_tool_call":        {},
	"custom_tool_call_output": {},
}

// RecordIngressFeatureMark increments the feature-mark counter with a
// bounded value label. Call once per newly registered (kind,value) mark —
// FeatureInventory.Add's dedup return keeps per-request increments honest.
func RecordIngressFeatureMark(kind, value string) {
	if _, ok := knownFeatureMarkValues[value]; !ok {
		value = "other"
	}
	ingressFeatureMarkTotal.WithLabelValues(unknownIfEmpty(kind), value).Inc()
}

// RecordIngressRawFirstDivergence increments the divergence counter once
// per request whose legacy-vs-raw-first outcome differs under the given
// switch mode ("shadow" or "raw_first").
func RecordIngressRawFirstDivergence(protocol, mode string) {
	ingressRawFirstDivergenceTotal.WithLabelValues(unknownIfEmpty(protocol), unknownIfEmpty(mode)).Inc()
}
