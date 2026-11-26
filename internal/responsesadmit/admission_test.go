package responsesadmit

import (
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecide_ResponsesToChatAdmittedSubset(t *testing.T) {
	tests := []struct {
		name                    string
		input                   Input
		wantFields              []string
		wantUnsupportedFeatures []string
		wantDispositions        []model.FieldDisposition
		wantPlannerReason       string
	}{
		{
			name:  "stateless text admitted",
			input: Input{Bridge: bindingspec.BridgeResponsesToChat},
		},
		{
			name:  "store presence admitted as gateway hint",
			input: Input{Bridge: bindingspec.BridgeResponsesToChat, Store: true},
			wantDispositions: []model.FieldDisposition{{
				Direction: model.FieldDirectionRequest,
				FieldPath: "$.store",
				Action:    model.FieldActionDropped,
				Reason:    "store_dropped",
			}},
		},
		{
			name:  "reasoning admitted as chat-compatible effort",
			input: Input{Bridge: bindingspec.BridgeResponsesToChat, Reasoning: true},
			wantDispositions: []model.FieldDisposition{{
				Direction:     model.FieldDirectionRequest,
				FieldPath:     "$.reasoning",
				Action:        model.FieldActionTranslated,
				Reason:        "reasoning_mapped",
				UpstreamValue: "$.reasoning_effort",
			}},
		},
		{
			name:              "previous response id requires native",
			input:             Input{Bridge: bindingspec.BridgeResponsesToChat, PreviousResponseID: true},
			wantFields:        []string{"previous_response_id"},
			wantPlannerReason: model.ProtocolStrategyReasonResponsesStatefulRequiresNative,
		},
		{
			name:              "truncation auto requires native",
			input:             Input{Bridge: bindingspec.BridgeResponsesToChat, Truncation: "auto"},
			wantFields:        []string{"truncation"},
			wantPlannerReason: model.ProtocolStrategyReasonResponsesStatefulRequiresNative,
		},
		{
			name:  "truncation disabled is an admitted no-op",
			input: Input{Bridge: bindingspec.BridgeResponsesToChat, Truncation: "disabled"},
		},
		{
			name:  "builtin tools admitted and marked for downstream drop",
			input: Input{Bridge: bindingspec.BridgeResponsesToChat, BuiltinTools: true},
			wantDispositions: []model.FieldDisposition{{
				Direction: model.FieldDirectionRequest,
				FieldPath: "$.tools",
				Action:    model.FieldActionDropped,
				Reason:    "builtin_tools_dropped",
			}},
		},
		{
			name:  "vision is not a responses admission hard reject",
			input: Input{Bridge: bindingspec.BridgeResponsesToChat, Vision: true},
		},
		{
			name:       "hard reject still wins over lossy disposition",
			input:      Input{Bridge: bindingspec.BridgeResponsesToChat, PreviousResponseID: true, BuiltinTools: true},
			wantFields: []string{"previous_response_id"},
			wantDispositions: []model.FieldDisposition{{
				Direction: model.FieldDirectionRequest,
				FieldPath: "$.tools",
				Action:    model.FieldActionDropped,
				Reason:    "builtin_tools_dropped",
			}},
			wantPlannerReason: model.ProtocolStrategyReasonResponsesStatefulRequiresNative,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(tt.input)
			if !reflect.DeepEqual(got.RejectedFields, tt.wantFields) {
				t.Fatalf("RejectedFields=%v, want %v", got.RejectedFields, tt.wantFields)
			}
			if !reflect.DeepEqual(got.UnsupportedFeatures, tt.wantUnsupportedFeatures) {
				t.Fatalf("UnsupportedFeatures=%v, want %v", got.UnsupportedFeatures, tt.wantUnsupportedFeatures)
			}
			if !reflect.DeepEqual(got.FieldDispositions, tt.wantDispositions) {
				t.Fatalf("FieldDispositions=%+v, want %+v", got.FieldDispositions, tt.wantDispositions)
			}
			if got.PlannerReasonCode() != tt.wantPlannerReason {
				t.Fatalf("PlannerReasonCode=%q, want %q", got.PlannerReasonCode(), tt.wantPlannerReason)
			}
			if got.Admitted() != (tt.wantPlannerReason == "") {
				t.Fatalf("Admitted=%v, want %v", got.Admitted(), tt.wantPlannerReason == "")
			}
		})
	}
}

func TestDecide_CompatibleNoBridgeStillRejectsStoreAsStateful(t *testing.T) {
	got := Decide(Input{Store: true})
	if !reflect.DeepEqual(got.RejectedFields, []string{"store"}) {
		t.Fatalf("RejectedFields=%v, want [store]", got.RejectedFields)
	}
	if got.PlannerReasonCode() != model.ProtocolStrategyReasonResponsesStatefulRequiresNative {
		t.Fatalf("PlannerReasonCode=%q, want %q", got.PlannerReasonCode(), model.ProtocolStrategyReasonResponsesStatefulRequiresNative)
	}
}
