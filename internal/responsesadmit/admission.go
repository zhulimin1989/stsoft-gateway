package responsesadmit

import (
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/bridge/responseschat"
	"github.com/tokenplatform/gateway/internal/model"
)

const (
	FieldPreviousResponseID = "previous_response_id"
	FieldStore              = "store"
	FieldTruncation         = "truncation"

	FeatureBuiltinTools = "builtin_tools"
	FeatureVision       = "vision"
)

type Input struct {
	Bridge             string
	Store              bool
	PreviousResponseID bool
	Truncation         string
	Reasoning          bool
	BuiltinTools       bool
	Vision             bool
	// Items carries the decoder's FeatureInventory responses_item marks
	// (G6 raw-first): input[] item types outside the decoder's mapping
	// vocabulary that were admitted at decode time. Only populated when
	// GATEWAY_INGRESS_RAWFIRST_RESPONSES=raw_first — legacy/shadow modes
	// still reject at decode, so this stays empty and the decision is
	// unchanged. Never consulted for passthrough candidates: the planner
	// allows spec.Bridge=="" before admission runs (body semantics belong
	// to the upstream).
	Items []model.FeatureMark
}

type Decision struct {
	RejectedFields      []string
	UnsupportedFeatures []string
	// UnsupportedItems are the Input.Items marks the selected bridge cannot
	// map. Vocabulary is consumed from the bridge's own export
	// (responseschat.SupportsItemType) — the single source of truth
	// (design §2.4) — so teaching the bridge a new item type automatically
	// widens admission with no second list to update.
	UnsupportedItems  []model.FeatureMark
	FieldDispositions []model.FieldDisposition
}

func Decide(input Input) Decision {
	if input.Bridge == bindingspec.BridgeResponsesToChat {
		return decideResponsesToChat(input)
	}
	return decideCompatible(input)
}

func (d Decision) Admitted() bool {
	return len(d.RejectedFields) == 0 && len(d.UnsupportedFeatures) == 0 && len(d.UnsupportedItems) == 0
}

func (d Decision) PlannerReasonCode() string {
	switch {
	// Unknown items outrank stateful-field rejection: the legacy decoder
	// rejected them before any stateful check ran, so the raw-first
	// post-planner ordering preserves which error a mixed request sees.
	case len(d.UnsupportedItems) > 0:
		return model.ProtocolStrategyReasonUnsupportedResponsesItem
	case len(d.RejectedFields) > 0:
		return model.ProtocolStrategyReasonResponsesStatefulRequiresNative
	case len(d.UnsupportedFeatures) > 0:
		return model.ProtocolStrategyReasonUnsupportedResponsesFeature
	default:
		return ""
	}
}

func (d Decision) HasUnsupportedFeature(feature string) bool {
	for _, got := range d.UnsupportedFeatures {
		if got == feature {
			return true
		}
	}
	return false
}

// InputFromContext assembles the admission input from the request context.
// Single source (G6 R8): routing/protocol_strategy_enforce.go and
// dispatch/dispatch.go used to hand-copy this assembly, which was a drift
// hazard every time the vocabulary grew — both now call this.
func InputFromContext(rc *model.RequestContext, bridge string) Input {
	if rc == nil {
		return Input{Bridge: bridge}
	}
	input := Input{
		Bridge:       bridge,
		BuiltinTools: len(rc.Hints.BuiltinTools) > 0,
		Vision:       rc.RequestFeatures.HasVision || rc.HasVision,
		Reasoning:    rc.RequestFeatures.Reasoning,
		Items:        rc.FeatureInventory.MarksOf(model.FeatureKindResponsesItem),
	}
	if rc.Hints.PreviousResponseID != "" {
		input.PreviousResponseID = true
	}
	if rc.Std == nil {
		return input
	}
	input.PreviousResponseID = input.PreviousResponseID || rc.Std.PreviousResponseID != ""
	input.Store = rc.Std.Store != nil
	input.Truncation = rc.Std.Truncation
	input.Reasoning = input.Reasoning || rc.Std.ResolveReasoning() != nil
	return input
}

func decideResponsesToChat(input Input) Decision {
	decision := Decision{}
	decision.UnsupportedItems = unsupportedItemMarks(input.Items)
	if input.PreviousResponseID {
		decision.RejectedFields = append(decision.RejectedFields, FieldPreviousResponseID)
	}
	if input.Truncation == "auto" {
		decision.RejectedFields = append(decision.RejectedFields, FieldTruncation)
	}
	if input.BuiltinTools {
		decision.FieldDispositions = append(decision.FieldDispositions, model.FieldDisposition{
			Direction: model.FieldDirectionRequest,
			FieldPath: "$.tools",
			Action:    model.FieldActionDropped,
			Reason:    "builtin_tools_dropped",
		})
	}
	if input.Store {
		decision.FieldDispositions = append(decision.FieldDispositions, model.FieldDisposition{
			Direction: model.FieldDirectionRequest,
			FieldPath: "$.store",
			Action:    model.FieldActionDropped,
			Reason:    "store_dropped",
		})
	}
	if input.Reasoning {
		decision.FieldDispositions = append(decision.FieldDispositions, model.FieldDisposition{
			Direction:     model.FieldDirectionRequest,
			FieldPath:     "$.reasoning",
			Action:        model.FieldActionTranslated,
			Reason:        "reasoning_mapped",
			UpstreamValue: "$.reasoning_effort",
		})
	}
	return decision
}

func decideCompatible(input Input) Decision {
	decision := Decision{}
	// Compatible (no explicit bridge, non-native) synthesizes from rc.Std,
	// which cannot represent unknown items either — same vocabulary check,
	// same single source. The transport convert guard backstops this
	// fail-closed even if a plan slips through.
	decision.UnsupportedItems = unsupportedItemMarks(input.Items)
	if input.PreviousResponseID {
		decision.RejectedFields = append(decision.RejectedFields, FieldPreviousResponseID)
	}
	if input.Store {
		decision.RejectedFields = append(decision.RejectedFields, FieldStore)
	}
	if input.Truncation != "" {
		decision.RejectedFields = append(decision.RejectedFields, FieldTruncation)
	}
	if input.BuiltinTools {
		decision.UnsupportedFeatures = append(decision.UnsupportedFeatures, FeatureBuiltinTools)
	}
	return decision
}

func unsupportedItemMarks(items []model.FeatureMark) []model.FeatureMark {
	var out []model.FeatureMark
	for _, mark := range items {
		if !responseschat.SupportsItemType(mark.Value) {
			out = append(out, mark)
		}
	}
	return out
}
