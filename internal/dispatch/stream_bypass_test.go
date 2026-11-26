package dispatch

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// shouldBypassStreamTransform trace-based fallback: the retired legacy
// "passthrough_only" strategy value must no longer act as a bypass switch —
// only an actual native_passthrough decision (reason code) does. ADR-0014
// legacy retirement: legacy values fail closed at credential validation and
// can never reach a dispatch plan, so honoring them here was dead code.
func TestShouldBypassStreamTransform_TraceFallback(t *testing.T) {
	// Same-wire (openai profile) pair that is NOT a raw native passthrough
	// pair and carries a real translator, so the decision falls through to
	// the ProtocolStrategyTrace check.
	newPlan := func(trace model.ProtocolStrategyTrace) model.AttemptPlan {
		return model.AttemptPlan{
			OutboundSpec: &model.OutboundSpec{
				OutboundProtocol: bindingspec.OutboundGLM,
				TranslatorKey:    "glm_chat",
			},
			ProtocolStrategyTrace: trace,
		}
	}
	rc := model.NewRequestContext(100)
	rc.InboundProtocol = bindingspec.InboundOpenAI

	t.Run("legacy passthrough_only value no longer triggers bypass", func(t *testing.T) {
		plan := newPlan(model.ProtocolStrategyTrace{EffectiveProtocolStrategy: "passthrough_only"})
		if shouldBypassStreamTransform(rc, plan) {
			t.Fatal("retired legacy passthrough_only must not bypass the stream transform")
		}
	})

	t.Run("native_passthrough reason code triggers bypass", func(t *testing.T) {
		plan := newPlan(model.ProtocolStrategyTrace{
			EffectiveProtocolStrategy: model.DedicatedProtocolStrategyPassthrough,
			ReasonCode:                model.ProtocolStrategyReasonNativePassthrough,
		})
		if !shouldBypassStreamTransform(rc, plan) {
			t.Fatal("native_passthrough decision must bypass the stream transform")
		}
	})
}
