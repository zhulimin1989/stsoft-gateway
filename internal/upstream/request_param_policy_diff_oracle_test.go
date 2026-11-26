package upstream

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestRequestParamPolicy_RawBodyDiffOracleExplainsOmittedFields(t *testing.T) {
	rawClient := []byte(`{"model":"kimi-k2.6","messages":[{"role":"user","content":"hi"}],"temperature":0.7,"top_p":1}`)
	temperature := 0.7
	topP := 1.0
	rc := &model.RequestContext{
		RawBody:         rawClient,
		InboundProtocol: "openai",
		Std: &model.StandardRequest{
			Model:       "kimi-k2.6",
			Temperature: &temperature,
			TopP:        &topP,
			Messages:    []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		},
	}
	policy := map[string]capabilityprofile.RequestParamPolicy{
		"temperature": fixedSamplingPolicyForUpstreamTest("1"),
		"top_p":       fixedSamplingPolicyForUpstreamTest("0.95"),
	}
	plan := model.AttemptPlan{
		ProviderID: "moonshot",
		OutboundSpec: &model.OutboundSpec{
			BindingName:        "kimi-openai-chat",
			OutboundProtocol:   "openai",
			RequestParamPolicy: policy,
		},
	}
	recordRequestParamPolicyDispositions(rc, plan)
	upstreamBody, err := convert.StandardToOpenAI(rc.Std, convert.Options{
		UpstreamModel:      "kimi-k2.6",
		RequestParamPolicy: policy,
	})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}

	unexplained := unexplainedRemovedTopLevelFields(rawClient, upstreamBody, rc.FieldDispositions)
	if len(unexplained) != 0 {
		t.Fatalf("unexplained removed fields: %v; dispositions=%+v upstream=%s", unexplained, rc.FieldDispositions, upstreamBody)
	}
}

func fixedSamplingPolicyForUpstreamTest(fixed string) capabilityprofile.RequestParamPolicy {
	return capabilityprofile.RequestParamPolicy{
		Category:         capabilityprofile.ParamPolicyCategorySampling,
		UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
		FixedValue:       fixed,
		OnEqual:          capabilityprofile.ParamPolicyActionOmit,
		OnMismatch:       capabilityprofile.ParamPolicyActionOmitWithWarning,
	}
}

func unexplainedRemovedTopLevelFields(clientBody, upstreamBody []byte, dispositions []model.FieldDisposition) []string {
	var client, upstream map[string]json.RawMessage
	if err := json.Unmarshal(clientBody, &client); err != nil {
		return nil
	}
	if err := json.Unmarshal(upstreamBody, &upstream); err != nil {
		return nil
	}
	explained := map[string]struct{}{}
	for _, d := range dispositions {
		if d.Direction != model.FieldDirectionRequest || d.FieldPath == "" {
			continue
		}
		if len(d.FieldPath) > 2 && d.FieldPath[:2] == "$." {
			explained[d.FieldPath[2:]] = struct{}{}
		}
	}
	var out []string
	for field := range client {
		if _, stillPresent := upstream[field]; stillPresent {
			continue
		}
		if _, ok := explained[field]; !ok {
			out = append(out, field)
		}
	}
	return out
}
