package response

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// TestSSEDisclosureWriter_InjectFinalUsageIfNeeded_Passthrough guards against
// the regression where SSEDisclosureWriter masks the inner SSETransformWriter's
// InjectFinalUsageIfNeeded method. The transport probes the outermost writer
// via a type assertion; without an explicit forwarder the assertion fails and
// the synthetic usage chunk is silently dropped.
func TestSSEDisclosureWriter_InjectFinalUsageIfNeeded_Passthrough(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()
	rc := &model.RequestContext{
		UpstreamModel: "gpt-4o",
		InputTokens:   10,
		OutputTokens:  5,
		TotalTokens:   15,
	}
	tw := NewSSETransformWriter(rec, parser, formatter, rc)
	dw := NewSSEDisclosureWriter(tw, rc, configsync.AnonymizedDisclosure)

	// Type assertion must succeed through the disclosure wrapper.
	injector, ok := any(dw).(interface{ InjectFinalUsageIfNeeded() error })
	if !ok {
		t.Fatalf("SSEDisclosureWriter must expose InjectFinalUsageIfNeeded")
	}
	if err := injector.InjectFinalUsageIfNeeded(); err != nil {
		t.Fatalf("inject final usage: %v", err)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `"usage"`) {
		t.Fatalf("expected synthetic usage chunk via wrapper, got %q", body)
	}
}
