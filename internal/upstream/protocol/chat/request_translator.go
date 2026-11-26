package chat

import (
	"fmt"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/convert/bridges"
	"github.com/tokenplatform/gateway/internal/model"
)

// translatedChatRequestBody is the chat-capability execution point for
// OutboundSpec.TranslatorKey. Empty/passthrough means "use this adapter's
// default converter" for the structured StandardRequest path; byte-for-byte
// passthrough is handled separately by BuildRequestRaw.
func translatedChatRequestBody(plan model.AttemptPlan, std *model.StandardRequest, defaultTranslator string) ([]byte, error) {
	translator := defaultTranslator
	if plan.OutboundSpec != nil {
		switch plan.OutboundSpec.TranslatorKey {
		case "", bindingspec.TranslatorPassthrough:
			// Keep the adapter's native StandardRequest converter.
		default:
			translator = plan.OutboundSpec.TranslatorKey
		}
	}
	if !chatTranslatorAllowed(defaultTranslator, translator) {
		return nil, fmt.Errorf("translator_adapter_mismatch: translator=%s adapter_default=%s", translator, defaultTranslator)
	}
	if plan.OutboundSpec != nil && plan.OutboundSpec.Bridge == bindingspec.BridgeAnthropicToOpenAIChat {
		if defaultTranslator != bindingspec.TranslatorStandardToOpenAI {
			return nil, fmt.Errorf("bridge_adapter_mismatch: bridge=%s adapter_default=%s", plan.OutboundSpec.Bridge, defaultTranslator)
		}
		return bridges.AnthropicToOpenAIChat(std, bridges.AnthropicToOpenAIChatOptions{
			UpstreamModel:           plan.UpstreamModel,
			RequestFieldDisposition: requestFieldDisposition(plan),
			RequestParamPolicy:      requestParamPolicy(plan),
			CompatibilityMode:       compatibilityMode(plan),
		})
	}
	if translator == bindingspec.TranslatorResponsesToChat {
		if defaultTranslator != bindingspec.TranslatorStandardToOpenAI {
			return nil, fmt.Errorf("responses_to_chat_adapter_mismatch: adapter_default=%s", defaultTranslator)
		}
		return convert.ResponsesToOpenAIChat(std, convert.Options{
			UpstreamModel:           plan.UpstreamModel,
			RequestFieldDisposition: requestFieldDisposition(plan),
			RequestParamPolicy:      requestParamPolicy(plan),
			CompatibilityMode:       compatibilityMode(plan),
		})
	}
	switch translator {
	case bindingspec.TranslatorStandardToOpenAI:
		return convert.StandardToOpenAI(std, convert.Options{
			UpstreamModel:           plan.UpstreamModel,
			RequestFieldDisposition: requestFieldDisposition(plan),
			RequestParamPolicy:      requestParamPolicy(plan),
			CompatibilityMode:       compatibilityMode(plan),
		})
	case bindingspec.TranslatorStandardToAnthropic:
		return convert.StandardToAnthropic(std, convert.Options{
			UpstreamModel:     plan.UpstreamModel,
			UpstreamMaxOutput: plan.MaxOutput,
		})
	case bindingspec.TranslatorStandardToGemini:
		return convert.StandardToGemini(std, convert.Options{UpstreamModel: plan.UpstreamModel})
	case bindingspec.TranslatorStandardToOpenAIResponses:
		return convert.StandardToOpenAIResponses(std, convert.Options{UpstreamModel: plan.UpstreamModel})
	default:
		return nil, fmt.Errorf("translator_not_implemented: %s", translator)
	}
}

func requestParamPolicy(plan model.AttemptPlan) map[string]capabilityprofile.RequestParamPolicy {
	if plan.OutboundSpec == nil {
		return nil
	}
	return plan.OutboundSpec.RequestParamPolicy
}

func compatibilityMode(plan model.AttemptPlan) *capabilityprofile.CompatibilityMode {
	if plan.OutboundSpec == nil {
		return nil
	}
	return plan.OutboundSpec.CompatibilityMode
}

func requestFieldDisposition(plan model.AttemptPlan) map[string]string {
	if plan.OutboundSpec == nil {
		return nil
	}
	return plan.OutboundSpec.RequestFieldDisposition
}

func chatTranslatorAllowed(defaultTranslator, translator string) bool {
	if translator == defaultTranslator {
		return true
	}
	switch defaultTranslator {
	case bindingspec.TranslatorStandardToOpenAI, bindingspec.TranslatorStandardToAnthropic, bindingspec.TranslatorStandardToGemini:
		return translator == bindingspec.TranslatorResponsesToChat
	default:
		return false
	}
}
