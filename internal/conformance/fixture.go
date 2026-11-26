package conformance

import (
	"encoding/json"
	"sort"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

type Fixture struct {
	Provider         string            `json:"provider,omitempty"`
	Model            string            `json:"model,omitempty"`
	InboundProtocol  string            `json:"inbound_protocol,omitempty"`
	OutboundProtocol string            `json:"outbound_protocol,omitempty"`
	Profiles         []string          `json:"profiles,omitempty"`
	Scenario         string            `json:"scenario,omitempty"`
	Request          RequestFixture    `json:"request,omitempty"`
	Response         ResponseFixture   `json:"response,omitempty"`
	Stream           StreamFixture     `json:"stream,omitempty"`
	Admission        AdmissionFixture  `json:"admission,omitempty"`
	Config           ConfigFixture     `json:"config,omitempty"`
	Validation       ValidationFixture `json:"validation,omitempty"`
}

type RequestFixture struct {
	ClientBody            json.RawMessage                                 `json:"client_body,omitempty"`
	RequestParamPolicy    map[string]capabilityprofile.RequestParamPolicy `json:"request_param_policy,omitempty"`
	ExpectedRemovedFields []string                                        `json:"expected_removed_fields,omitempty"`
	ExpectedPresentFields []string                                        `json:"expected_present_fields,omitempty"`
	ExpectedEvidence      []model.FieldDisposition                        `json:"expected_evidence,omitempty"`
}

type ResponseFixture struct {
	RawBody                  json.RawMessage   `json:"raw_body,omitempty"`
	ExpectedReasoningContent string            `json:"expected_reasoning_content,omitempty"`
	ExpectedReasoningDetails json.RawMessage   `json:"expected_reasoning_details,omitempty"`
	ExpectedTokenExtras      map[string]int64  `json:"expected_token_extras,omitempty"`
	ExpectedVendorExtras     map[string]string `json:"expected_vendor_extras,omitempty"`
}

type StreamFixture struct {
	RawEvents                []string         `json:"raw_events,omitempty"`
	ExpectedTextDeltas       []string         `json:"expected_text_deltas,omitempty"`
	ExpectedReasoningDeltas  []string         `json:"expected_reasoning_deltas,omitempty"`
	ExpectedToolCallDeltas   []ToolCallDelta  `json:"expected_tool_call_deltas,omitempty"`
	ExpectedUsageTokenExtras map[string]int64 `json:"expected_usage_token_extras,omitempty"`
	ExpectUsageOnlyEvent     bool             `json:"expect_usage_only_event,omitempty"`
	ExpectDone               bool             `json:"expect_done,omitempty"`
}

type ToolCallDelta struct {
	Index     int    `json:"index,omitempty"`
	ID        string `json:"id,omitempty"`
	Type      string `json:"type,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type AdmissionFixture struct {
	Binding          AdmissionBinding         `json:"binding,omitempty"`
	Requirement      model.RequestRequirement `json:"requirement,omitempty"`
	ExpectedDecision string                   `json:"expected_decision,omitempty"`
	ExpectedReason   string                   `json:"expected_reason,omitempty"`
	ExpectedParam    string                   `json:"expected_param,omitempty"`
	ExpectedFeature  string                   `json:"expected_feature,omitempty"`
}

type AdmissionBinding struct {
	Name                   string                                    `json:"name,omitempty"`
	OutboundProtocol       string                                    `json:"outbound_protocol,omitempty"`
	TranslatorKey          string                                    `json:"translator_key,omitempty"`
	CapabilityProfiles     []string                                  `json:"capability_profiles,omitempty"`
	SupportedFeatures      []string                                  `json:"supported_features,omitempty"`
	UnsupportedFeatures    []string                                  `json:"unsupported_features,omitempty"`
	SupportedParams        []string                                  `json:"supported_params,omitempty"`
	UnsupportedParams      []string                                  `json:"unsupported_params,omitempty"`
	ParamConstraints       map[string][]string                       `json:"param_constraints,omitempty"`
	FeatureConstraints     map[string]string                         `json:"feature_constraints,omitempty"`
	CombinationConstraints []capabilityprofile.CombinationConstraint `json:"combination_constraints,omitempty"`
	RequestFields          map[string]string                         `json:"request_fields,omitempty"`
	ResponseFields         map[string]string                         `json:"response_fields,omitempty"`
}

type ConfigFixture struct {
	ModelCatalog         map[string]configsync.ModelCatalogEntry `json:"model_catalog,omitempty"`
	Routes               map[string]configsync.RouteConfig       `json:"routes,omitempty"`
	Providers            map[string]configsync.ProviderInfo      `json:"providers,omitempty"`
	RequestContext       ConfigRequestContext                    `json:"request_context,omitempty"`
	ExpectedOutboundSpec ExpectedOutboundSpec                    `json:"expected_outbound_spec,omitempty"`
}

type ConfigRequestContext struct {
	Model           string `json:"model,omitempty"`
	InboundProtocol string `json:"inbound_protocol,omitempty"`
	Capability      string `json:"capability,omitempty"`
	RequestContract string `json:"request_contract,omitempty"`
}

type ExpectedOutboundSpec struct {
	BindingName             string            `json:"binding_name,omitempty"`
	OutboundProtocol        string            `json:"outbound_protocol,omitempty"`
	PathPrefix              string            `json:"path_prefix,omitempty"`
	PathTemplate            string            `json:"path_template,omitempty"`
	AuthScheme              string            `json:"auth_scheme,omitempty"`
	TranslatorKey           string            `json:"translator_key,omitempty"`
	RequestFields           map[string]string `json:"request_fields,omitempty"`
	ResponseFields          map[string]string `json:"response_fields,omitempty"`
	RequestParamFixedValues map[string]string `json:"request_param_fixed_values,omitempty"`
	RequestParamActions     map[string]string `json:"request_param_actions,omitempty"`
	OpenAIClientDefaults    *bool             `json:"openai_client_defaults,omitempty"`
}

type ValidationFixture struct {
	Provider              configsync.ProviderInfo `json:"provider,omitempty"`
	ExpectedValid         bool                    `json:"expected_valid,omitempty"`
	ExpectedErrorContains string                  `json:"expected_error_contains,omitempty"`
}

// UnexplainedRemovedTopLevelFields returns client top-level fields that were
// absent from the upstream body and not explained by request FieldDisposition
// evidence. It is the small oracle behind request conformance fixtures.
func UnexplainedRemovedTopLevelFields(clientBody, upstreamBody []byte, dispositions []model.FieldDisposition) []string {
	removed := RemovedTopLevelFields(clientBody, upstreamBody)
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
	for _, field := range removed {
		if _, ok := explained[field]; !ok {
			out = append(out, field)
		}
	}
	return out
}

func RemovedTopLevelFields(clientBody, upstreamBody []byte) []string {
	var client, upstream map[string]json.RawMessage
	if err := json.Unmarshal(clientBody, &client); err != nil {
		return nil
	}
	if err := json.Unmarshal(upstreamBody, &upstream); err != nil {
		return nil
	}
	var out []string
	for field := range client {
		if _, stillPresent := upstream[field]; !stillPresent {
			out = append(out, field)
		}
	}
	sort.Strings(out)
	return out
}
