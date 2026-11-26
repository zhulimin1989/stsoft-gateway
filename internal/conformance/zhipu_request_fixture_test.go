package conformance

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	chatprotocol "github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestGLMStreamingToolsInjectToolStreamFixture(t *testing.T) {
	fixture := loadFixtureForTest(t, "testdata/glm_streaming_tools_tool_stream.json")
	var std model.StandardRequest
	if err := json.Unmarshal(fixture.Request.ClientBody, &std); err != nil {
		t.Fatalf("unmarshal client_body as StandardRequest: %v", err)
	}
	req, err := chatprotocol.NewZhipu().BuildRequest(model.AttemptPlan{
		ProviderID:    fixture.Provider,
		UpstreamModel: fixture.Model,
		BaseURL:       "https://open.bigmodel.cn",
		APIKey:        "plain-token",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundGLM,
			PathPrefix:       "/api/paas/v4",
			PathTemplate:     "/chat/completions",
			AuthScheme:       bindingspec.AuthBearer,
			TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
		},
	}, &std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	upstreamBody, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read upstream body: %v", err)
	}
	for _, field := range fixture.Request.ExpectedPresentFields {
		if !topLevelFieldExists(upstreamBody, field) {
			t.Fatalf("expected upstream field %q to be present; upstream=%s", field, upstreamBody)
		}
	}
}
