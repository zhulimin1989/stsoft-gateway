package upstream

import (
	"context"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// StaticResultTransport always returns a fixed result. Used in tests.
type StaticResultTransport struct {
	Result *model.UpstreamResult
}

func (t *StaticResultTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	return t.Result
}

func (t *StaticResultTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return t.Result
}
