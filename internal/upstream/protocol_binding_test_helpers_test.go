package upstream

import "github.com/tokenplatform/gateway/internal/model"

func withOpenAIOutboundSpec(plan model.AttemptPlan) model.AttemptPlan {
	if plan.ProviderID == "" {
		plan.ProviderID = "openai"
	}
	if plan.OutboundSpec == nil {
		plan.OutboundSpec = &model.OutboundSpec{
			BindingName:      "openai-chat-test",
			OutboundProtocol: "openai",
			PathPrefix:       "/v1",
			Method:           "POST",
			PathTemplate:     "/chat/completions",
			AuthScheme:       "bearer",
			TranslatorKey:    "passthrough",
		}
	}
	return plan
}

func withResponsesOutboundSpec(plan model.AttemptPlan) model.AttemptPlan {
	if plan.ProviderID == "" {
		plan.ProviderID = "openai"
	}
	plan.OutboundSpec = &model.OutboundSpec{
		BindingName:      "openai-responses-test",
		OutboundProtocol: "openai_responses",
		PathPrefix:       "/v1",
		Method:           "POST",
		PathTemplate:     "/responses",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
	}
	return plan
}

func withAnthropicOutboundSpec(plan model.AttemptPlan) model.AttemptPlan {
	if plan.ProviderID == "" {
		plan.ProviderID = "anthropic"
	}
	plan.OutboundSpec = &model.OutboundSpec{
		BindingName:      "anthropic-messages-test",
		OutboundProtocol: "anthropic",
		PathPrefix:       "/v1",
		Method:           "POST",
		PathTemplate:     "/messages",
		AuthScheme:       "x-api-key",
		TranslatorKey:    "passthrough",
	}
	return plan
}

func withGeminiOutboundSpec(plan model.AttemptPlan) model.AttemptPlan {
	if plan.ProviderID == "" {
		plan.ProviderID = "gemini"
	}
	plan.OutboundSpec = &model.OutboundSpec{
		BindingName:      "gemini-generate-test",
		OutboundProtocol: "gemini",
		PathPrefix:       "/v1beta",
		Method:           "POST",
		PathTemplate:     "/models/{upstream_model}:{action}",
		AuthScheme:       "google-key",
		TranslatorKey:    "passthrough",
	}
	return plan
}

func withEmbeddingOutboundSpec(plan model.AttemptPlan) model.AttemptPlan {
	plan = withOpenAIOutboundSpec(plan)
	plan.OutboundSpec.BindingName = "openai-embedding-test"
	plan.OutboundSpec.PathTemplate = "/embeddings"
	return plan
}
