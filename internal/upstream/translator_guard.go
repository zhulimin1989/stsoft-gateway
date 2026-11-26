package upstream

import (
	"fmt"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// validateTranslatorKeyForExecution is the transport-side guard that connects
// planner-stamped TranslatorKey to the adapter that will actually build the
// request. Empty/passthrough stay allowed for legacy same-wire bindings; an
// explicit converting translator must match the outbound adapter family.
func validateTranslatorKeyForExecution(plan model.AttemptPlan) error {
	if plan.OutboundSpec == nil {
		return nil
	}
	translator := plan.OutboundSpec.TranslatorKey
	if translator == "" || translator == bindingspec.TranslatorPassthrough {
		return nil
	}
	for _, allowed := range allowedTranslatorsForOutbound(plan.OutboundSpec.OutboundProtocol) {
		if translator == allowed {
			return nil
		}
	}
	return fmt.Errorf("translator_outbound_mismatch: translator=%s outbound_protocol=%s", translator, plan.OutboundSpec.OutboundProtocol)
}

func allowedTranslatorsForOutbound(outboundProtocol string) []string {
	switch outboundProtocol {
	case bindingspec.OutboundOpenAI, bindingspec.OutboundGLM, bindingspec.OutboundGLMCoding,
		bindingspec.OutboundDoubaoArk, bindingspec.OutboundAzureOpenAI:
		return []string{bindingspec.TranslatorStandardToOpenAI, bindingspec.TranslatorResponsesToChat}
	case bindingspec.OutboundAnthropic:
		return []string{bindingspec.TranslatorStandardToAnthropic, bindingspec.TranslatorResponsesToChat}
	case bindingspec.OutboundGemini:
		return []string{bindingspec.TranslatorStandardToGemini, bindingspec.TranslatorResponsesToChat}
	case bindingspec.OutboundOpenAIResponses:
		return []string{bindingspec.TranslatorStandardToOpenAIResponses}
	default:
		return nil
	}
}
