package conformance

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestKimiK26FixedSamplingFixture(t *testing.T) {
	fixture := loadFixtureForTest(t, "testdata/kimi_k26_fixed_sampling.json")
	var std model.StandardRequest
	if err := json.Unmarshal(fixture.Request.ClientBody, &std); err != nil {
		t.Fatalf("unmarshal client_body as StandardRequest: %v", err)
	}
	upstreamBody, err := convert.StandardToOpenAI(&std, convert.Options{
		UpstreamModel:      fixture.Model,
		RequestParamPolicy: fixture.Request.RequestParamPolicy,
	})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}
	dispositions := dispositionsFromOpenAIDecisions(&std, fixture)
	unexplained := UnexplainedRemovedTopLevelFields(fixture.Request.ClientBody, upstreamBody, dispositions)
	if len(unexplained) != 0 {
		t.Fatalf("unexplained removed fields: %v dispositions=%+v upstream=%s", unexplained, dispositions, upstreamBody)
	}
	removed := RemovedTopLevelFields(fixture.Request.ClientBody, upstreamBody)
	want := append([]string(nil), fixture.Request.ExpectedRemovedFields...)
	sort.Strings(want)
	if !reflect.DeepEqual(removed, want) {
		t.Fatalf("removed fields=%v, want %v; upstream=%s", removed, want, upstreamBody)
	}
}

func TestRequestParamPolicyEvidenceFixture(t *testing.T) {
	paths := []string{
		"testdata/evidence_kimi_temperature_omit.json",
		"testdata/evidence_kimi_temperature_normalize.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			var std model.StandardRequest
			if err := json.Unmarshal(fixture.Request.ClientBody, &std); err != nil {
				t.Fatalf("unmarshal client_body as StandardRequest: %v", err)
			}
			got := dispositionsFromOpenAIDecisions(&std, fixture)
			if !reflect.DeepEqual(got, fixture.Request.ExpectedEvidence) {
				t.Fatalf("evidence mismatch\ngot:  %+v\nwant: %+v", got, fixture.Request.ExpectedEvidence)
			}
		})
	}
}

func TestOpenAICompatibleRequestPresentFieldsFixtures(t *testing.T) {
	paths := []string{
		"testdata/kimi_k26_tools_stream_usage.json",
		"testdata/glm_tools_stream_usage.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			var std model.StandardRequest
			if err := json.Unmarshal(fixture.Request.ClientBody, &std); err != nil {
				t.Fatalf("unmarshal client_body as StandardRequest: %v", err)
			}
			upstreamBody, err := convert.StandardToOpenAI(&std, convert.Options{UpstreamModel: fixture.Model})
			if err != nil {
				t.Fatalf("StandardToOpenAI: %v", err)
			}
			for _, field := range fixture.Request.ExpectedPresentFields {
				if !topLevelFieldExists(upstreamBody, field) {
					t.Fatalf("expected upstream field %q to be present; upstream=%s", field, upstreamBody)
				}
			}
		})
	}
}

func TestFixtureValidator_CoverageGate(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredProviders: []string{"moonshot", "zhipu"},
		RequiredScenarios: []string{"fixed_sampling_defaults", "tools_stream_usage", "field_disposition_evidence"},
	})
	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
	if result.Checked == 0 {
		t.Fatal("expected at least one fixture")
	}
}

func topLevelFieldExists(body []byte, field string) bool {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil {
		return false
	}
	_, ok := object[field]
	return ok
}

func TestFixtureValidator_ReportsMissingScenario(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredScenarios: []string{"missing_scenario"},
	})
	if !containsFailure(result.Failures, "missing required scenario: missing_scenario") {
		t.Fatalf("expected missing scenario failure, got %v", result.Failures)
	}
}

func loadFixtureForTest(t *testing.T, path string) Fixture {
	t.Helper()
	fixture, err := LoadFixtureFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func containsFailure(failures []string, want string) bool {
	for _, failure := range failures {
		if strings.Contains(failure, want) {
			return true
		}
	}
	return false
}

func dispositionsFromOpenAIDecisions(std *model.StandardRequest, fixture Fixture) []model.FieldDisposition {
	decisions := convert.EvaluateOpenAIRequestParamPolicy(std, fixture.Request.RequestParamPolicy)
	out := make([]model.FieldDisposition, 0, len(decisions))
	inboundProtocol := fixture.InboundProtocol
	if inboundProtocol == "" {
		inboundProtocol = "openai"
	}
	for _, decision := range decisions {
		if decision.Action == capabilityprofile.ParamPolicyActionPreserve {
			continue
		}
		out = append(out, model.FieldDisposition{
			Direction:     model.FieldDirectionRequest,
			FieldPath:     decision.FieldPath,
			Action:        fieldActionFromParamPolicyAction(decision.Action),
			Reason:        "request_param_policy",
			SourceStage:   "client_request",
			TargetStage:   "upstream_request",
			ProtocolFrom:  inboundProtocol,
			ProtocolTo:    fixture.OutboundProtocol,
			ProviderID:    fixture.Provider,
			Param:         decision.Param,
			PolicySource:  "request_param_policy." + decision.Param,
			PolicyRef:     "request_param_policy." + decision.Param,
			ClientValue:   decision.ClientValue,
			UpstreamValue: upstreamValueFromDecision(decision),
		})
	}
	return out
}

func fieldActionFromParamPolicyAction(action string) string {
	switch action {
	case capabilityprofile.ParamPolicyActionOmit, capabilityprofile.ParamPolicyActionOmitWithWarning:
		return model.FieldActionOmitted
	case capabilityprofile.ParamPolicyActionNormalize, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
		return model.FieldActionNormalized
	case capabilityprofile.ParamPolicyActionReject:
		return model.FieldActionRejected
	default:
		return action
	}
}

func upstreamValueFromDecision(decision convert.RequestParamPolicyDecision) string {
	switch decision.Action {
	case capabilityprofile.ParamPolicyActionNormalize, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
		return decision.Policy.FixedValue
	case capabilityprofile.ParamPolicyActionOmit, capabilityprofile.ParamPolicyActionOmitWithWarning:
		return ""
	default:
		return decision.ClientValue
	}
}
