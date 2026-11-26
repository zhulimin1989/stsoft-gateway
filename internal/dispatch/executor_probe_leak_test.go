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

// PR-22Y: when transport panics mid-attempt the executor's deferred
// recover() must release the half-open probe lease before re-panicking;
// otherwise the probe slot stays pinned and the CB layer can never close.

type panickingTransport struct{}

func (panickingTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	panic("simulated upstream client panic")
}

func (panickingTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	panic("simulated upstream client panic")
}

func TestExecutor_PanicMidAttempt_ReleasesProbeLease(t *testing.T) {
	e := newTestExecutor(panickingTransport{})
	e.minDeadlineMs = 0

	// Tight CB so we can deterministically arrange the half-open state.
	tight := runtime.CBConfig{
		Window: 5, FailThreshold: 1, MinRequests: 1,
		RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1,
	}
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		KeyRoute:               tight,
		ProviderModel:          tight,
		ProviderEndpt:          tight,
		PromoteToProviderModel: 10,
		PromoteToProviderEndpt: 10,
	})
	e.SetScopedCB(cb)

	rc := model.NewRequestContext(60000)
	plan := model.AttemptPlan{
		ProviderID:    "openai",
		KeyID:         "key-alpha",
		LogicalModel:  "gpt-4o",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://localhost",
	}

	// Put the keyRoute into HalfOpen so TryAcquireProbes actually
	// consumes a probe slot (otherwise lease would be all-false and the
	// test wouldn't observe a leak path).
	cb.SetStateFromRemote("kr", runtime.KeyRouteScope(plan), runtime.StateHalfOpen)

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected the panicking transport to re-panic out of TryPlans")
		}
		// After panic recovery the keyRoute probe slot must be free again.
		// We can prove that by acquiring another probe — if the previous
		// one wasn't released, TryAcquireProbes returns false with
		// ProbeLimit=1.
		lease, ok := cb.TryAcquireProbes(plan)
		if !ok {
			t.Fatal("probe slot was NOT released after panic — half-open lease leaked")
		}
		// Tidy: release the probe we just took to leave the CB clean.
		lease.Release(cb, plan)
	}()

	e.TryPlans(context.Background(), []model.AttemptPlan{plan}, rc, httptest.NewRecorder())
	t.Fatal("unreachable — panicking transport must propagate")
}
