package chat

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// Azure implements protocol.ChatAdapter for the Azure OpenAI deployment
// model. Wire-level idiosyncrasies vs. plain OpenAI:
//
//   - URL: `{baseURL}/openai/deployments/{deployment-id}/chat/completions?api-version=<ver>`.
//     The deployment ID lives in the path, so URL composition can't dedupe
//     by tail-matching the way JoinURL does for static suffixes — we use
//     StripBaseSuffix to defensively normalise the base.
//   - Auth: `api-key: <key>` header (NOT `Authorization: Bearer ...`).
//     Entra ID tokens are out of scope for now (task #101 follow-up).
//   - Body: same OpenAI Chat Completions schema BUT Azure renames
//     `max_completion_tokens` → `max_tokens` on the wire — see
//     remapMaxTokens below.
//   - Response + SSE: byte-for-byte OpenAI — delegated to embedded
//     chat.OpenAI.
//
// Issue ref: docs/2026-05-11-gateway-enterprise-gap-analysis.md §4.5
// (Azure api-version 配置化 待启动 — handled via plan.APIVersion).
type Azure struct {
	*OpenAI
}

func NewAzure() *Azure { return &Azure{OpenAI: NewOpenAI()} }

var (
	_ protocol.ChatAdapter        = (*Azure)(nil)
	_ protocol.RawChatPassthrough = (*Azure)(nil)
	_ protocol.MultiChat          = (*Azure)(nil)
)

func (a *Azure) Name() string { return "azure_openai_chat" }

func (a *Azure) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	body, err := translatedChatRequestBody(plan, std, bindingspec.TranslatorStandardToOpenAI)
	if err != nil {
		return nil, err
	}
	body, err = remapAzureMaxTokens(body)
	if err != nil {
		return nil, err
	}
	return a.BuildRequestRaw(plan, body)
}

func (a *Azure) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	apiVersion := plan.APIVersion
	if apiVersion == "" {
		apiVersion = "2024-02-01"
	}
	method, url := azureRequestTarget(plan, apiVersion)

	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("api-key", plan.APIKey)
	return req, nil
}

func azureRequestTarget(plan model.AttemptPlan, apiVersion string) (string, string) {
	plan.APIVersion = apiVersion
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:        http.MethodPost,
		DefaultPathPrefix:    "/openai/deployments/{upstream_model}",
		DefaultPathTemplate:  "/chat/completions",
		DefaultQueryTemplate: "api-version={api_version}",
		StripBaseSuffix:      "/openai",
	})
}

// remapAzureMaxTokens swaps the OpenAI-modern field name back to the legacy
// one Azure still accepts. Without this, a request that arrives at gateway
// with `max_completion_tokens` (the o1-series naming) silently caps to
// Azure's default because the field is ignored.
func remapAzureMaxTokens(body []byte) ([]byte, error) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if value, ok := payload["max_completion_tokens"]; ok {
		payload["max_tokens"] = value
		delete(payload, "max_completion_tokens")
	}
	return json.Marshal(payload)
}
