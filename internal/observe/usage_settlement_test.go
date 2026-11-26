package observe

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestUsageSemantic_ChineseAndUSOpenAICompat(t *testing.T) {
	cases := []struct {
		proto string
		want  string
	}{
		{bindingspec.OutboundOpenAI, model.UsageSemanticOpenAIChat},
		{bindingspec.OutboundDoubaoArk, model.UsageSemanticOpenAIChat},
		{bindingspec.OutboundGLM, model.UsageSemanticOpenAIChat},
		{bindingspec.OutboundAzureOpenAI, model.UsageSemanticOpenAIChat},
		{bindingspec.OutboundOpenAIResponses, model.UsageSemanticOpenAIResponses},
		{bindingspec.OutboundAnthropic, model.UsageSemanticAnthropic},
		{bindingspec.OutboundGemini, model.UsageSemanticGemini},
	}
	for _, tc := range cases {
		rc := &model.RequestContext{ExecutedOutboundProtocol: tc.proto, TokenSource: "estimated"}
		if got := usageSemantic(rc); got != tc.want {
			t.Fatalf("proto=%s semantic=%q want %q", tc.proto, got, tc.want)
		}
	}
}

func TestSettlementReason(t *testing.T) {
	t.Run("provider usage", func(t *testing.T) {
		rc := &model.RequestContext{TokenSource: "provider", TotalTokens: 12, SSEOutputChars: 4}
		if got := settlementReason(rc); got != model.SettlementReasonFinalUsagePresent {
			t.Fatalf("got %s", got)
		}
	})
	t.Run("client gone after chunks", func(t *testing.T) {
		rc := &model.RequestContext{
			TokenSource:     "estimated",
			SSEOutputChars:  20,
			StreamEndReason: model.StreamEndClientDisconnect,
		}
		if got := settlementReason(rc); got != model.SettlementReasonClientGoneAfterChunks {
			t.Fatalf("got %s", got)
		}
	})
	t.Run("server shutdown after chunks", func(t *testing.T) {
		rc := &model.RequestContext{
			TokenSource:     "estimated",
			SSEOutputChars:  20,
			StreamEndReason: model.StreamEndServerShutdown,
		}
		if got := settlementReason(rc); got != model.SettlementReasonServerShutdownAfterChunks {
			t.Fatalf("got %s", got)
		}
	})
	t.Run("normal end estimated", func(t *testing.T) {
		rc := &model.RequestContext{
			TokenSource:     "estimated",
			SSEOutputChars:  20,
			StreamEndReason: model.StreamEndNormal,
		}
		if got := settlementReason(rc); got != model.SettlementReasonStreamEndedEstimated {
			t.Fatalf("got %s", got)
		}
	})
	t.Run("eof missing usage", func(t *testing.T) {
		rc := &model.RequestContext{
			TokenSource:     "estimated",
			SSEOutputChars:  20,
			StreamEndReason: model.StreamEndParkedAfterFinish,
		}
		if got := settlementReason(rc); got != model.SettlementReasonUpstreamEOFMissingUsage {
			t.Fatalf("got %s", got)
		}
	})
	t.Run("no chunks", func(t *testing.T) {
		rc := &model.RequestContext{TokenSource: "estimated"}
		if got := settlementReason(rc); got != model.SettlementReasonNoChunksNoUsage {
			t.Fatalf("got %s", got)
		}
	})
}

func TestBuildUsageEvent_SemanticAndSettlementReason(t *testing.T) {
	rc := baseRC()
	rc.TokenSource = "provider"
	rc.ExecutedOutboundProtocol = bindingspec.OutboundDoubaoArk
	e := BuildUsageEvent(rc)
	if e.UsageSemantic != model.UsageSemanticOpenAIChat {
		t.Fatalf("UsageSemantic=%q want openai_chat", e.UsageSemantic)
	}
	if e.SettlementReason != model.SettlementReasonFinalUsagePresent {
		t.Fatalf("SettlementReason=%q want final_usage_present", e.SettlementReason)
	}
}
