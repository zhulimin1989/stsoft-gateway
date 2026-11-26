package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/runtime"
)

type streamMidStampTransport struct{}

func (streamMidStampTransport) Do(_ context.Context, _ model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult {
	rc.DisconnectStage = "stream_mid"
	return &model.UpstreamResult{StatusCode: http.StatusInternalServerError}
}

func (streamMidStampTransport) Stream(_ context.Context, _ model.AttemptPlan, rc *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	rc.DisconnectStage = "stream_mid"
	return &model.UpstreamResult{StatusCode: http.StatusInternalServerError}
}

// PR-22AH: the executor's CB callback must be the RC-aware variant so a
// mid-stream abort signalled via rc.DisconnectStage (not the
// UpstreamResult.Streamed flag) classifies as StreamMidAbort and DOES NOT
// charge the key-route. Pre-PR-22AH the executor called the non-RC
// HandleResult, so any code path that surfaced "stream_mid" only on rc
// (and not on the result) would land in TransientServer and open the CB
// on a request the executor was already barred from retrying.

func TestExecutor_StreamMidAbortFromRC_DoesNotChargeCB(t *testing.T) {
	transport := streamMidStampTransport{}
	e := newTestExecutor(transport)
	e.minDeadlineMs = 0

	// Real ScopedCB so we can observe whether the keyRoute layer got
	// charged for the first attempt.
	tight := runtime.CBConfig{
		Window: 5, FailThreshold: 1, MinRequests: 1,
		RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1,
	}
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		KeyRoute:               tight,
		ProviderModel:          tight,
		ProviderEndpt:          tight,
		PromoteToProviderModel: 10, // disable promotion during this test
		PromoteToProviderEndpt: 10,
	})
	e.SetScopedCB(cb)

	rc := model.NewRequestContext(60000)

	plans := []model.AttemptPlan{{
		ProviderID:    "openai",
		KeyID:         "key-alpha",
		LogicalModel:  "gpt-4o",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://localhost",
	}}

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	// With the RC-aware CB call, the 500 + rc.DisconnectStage="stream_mid"
	// classifies as StreamMidAbort → no CB charge. The key-route layer
	// must remain healthy.
	scopeKey := runtime.KeyRouteScope(plans[0])
	if !cb.IsKeyHealthy(model.ModelRoute{ProviderID: "openai", BaseURL: "http://localhost", UpstreamName: "gpt-4o"},
		model.PoolKey{ID: "key-alpha"}) {
		t.Fatalf("stream_mid disconnect must NOT open keyRoute CB; scope=%q state=%v",
			scopeKey, cb)
	}
}
