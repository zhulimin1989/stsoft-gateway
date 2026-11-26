package dispatch

import (
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestWrapStreamWriter_PopulatesResponseHeadersBeforeStreaming(t *testing.T) {
	rec := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.RequestID = "req-stream-1"
	rc.ProviderID = "openai"
	rc.Model = "gpt-4o"
	rc.RequestedModel = "gpt-4o"
	rc.RoutingStrategy = "priority"
	rc.RoutingReason = "model_default"
	rc.Hints.DroppedBuiltinTools = []string{"web_search_preview", "code_interpreter", "web_search_preview"}

	exec := &Executor{}
	_ = exec.wrapStreamWriter(rec, rc, model.AttemptPlan{
		ProviderID:   "openai",
		LogicalModel: "gpt-4o",
	}, model.ResponseContractResponses, configsync.AnonymizedDisclosure)

	if got := rec.Header().Get("X-Model-ID"); got != "gpt-4o" {
		t.Fatalf("X-Model-ID = %q, want gpt-4o", got)
	}
	if got := rec.Header().Get("X-Request-ID"); got != "req-stream-1" {
		t.Fatalf("X-Request-ID = %q, want req-stream-1", got)
	}
	if got := rec.Header().Get("X-Routing-Strategy"); got != "priority" {
		t.Fatalf("X-Routing-Strategy = %q, want priority", got)
	}
	if got := rec.Header().Get("X-Gateway-Dropped-Tools"); got != "web_search_preview,code_interpreter" {
		t.Fatalf("X-Gateway-Dropped-Tools = %q, want web_search_preview,code_interpreter", got)
	}
}
