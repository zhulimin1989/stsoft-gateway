package observe

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestRecordScopedCBTransition_BoundedLabels(t *testing.T) {
	scopedCBTransitions.Reset()

	RecordScopedCBTransition("pm", "closed", "open")
	RecordScopedCBTransition("pe", "closed", "open")
	RecordScopedCBTransition("pe", "open", "half_open")

	expected := strings.TrimSpace(`
# HELP gw_scoped_cb_transitions_total Scoped circuit-breaker state transitions, by scope (kr/am/pm/pe) and from/to state.
# TYPE gw_scoped_cb_transitions_total counter
gw_scoped_cb_transitions_total{from="closed",scope="pe",to="open"} 1
gw_scoped_cb_transitions_total{from="closed",scope="pm",to="open"} 1
gw_scoped_cb_transitions_total{from="open",scope="pe",to="half_open"} 1
`)
	if err := testutil.CollectAndCompare(scopedCBTransitions, strings.NewReader(expected+"\n")); err != nil {
		t.Errorf("metric mismatch: %v", err)
	}
}

func TestRecordScopedCBTransition_IgnoresNoOps(t *testing.T) {
	scopedCBTransitions.Reset()

	// Same-state transitions shouldn't increment — that would just be
	// noise in operator dashboards.
	RecordScopedCBTransition("pm", "open", "open")
	RecordScopedCBTransition("", "closed", "open")
	RecordScopedCBTransition("pm", "", "open")
	RecordScopedCBTransition("pm", "closed", "")

	if got := testutil.CollectAndCount(scopedCBTransitions); got != 0 {
		t.Errorf("no-op transitions should not increment; got %d series", got)
	}
}
