package observe

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestRecordStreamUsageSource_NormalEstimatedOpenAIAlertsAndCounts(t *testing.T) {
	rc := &model.RequestContext{
		Stream:          true,
		TokenSource:     "estimated",
		StreamEndReason: model.StreamEndNormal,
	}
	counter := streamUsageSourceTotal.WithLabelValues("p1", "openai", "estimated", model.StreamEndNormal)
	before := testutil.ToFloat64(counter)

	RecordStreamUsageSource(rc, "p1", "openai")

	if got := testutil.ToFloat64(counter); got != before+1 {
		t.Fatalf("metric=%v, want %v", got, before+1)
	}
	if len(rc.EventAlerts) != 1 || rc.EventAlerts[0].Code != "normal_stream_estimated" {
		t.Fatalf("alerts=%+v, want normal_stream_estimated", rc.EventAlerts)
	}
}

func TestRecordStreamUsageSource_ProviderOrInterruptedDoesNotFalseAlert(t *testing.T) {
	tests := []struct {
		name   string
		source string
		end    string
	}{
		{name: "provider normal", source: "provider", end: model.StreamEndNormal},
		{name: "estimated interrupted", source: "estimated", end: model.StreamEndTruncated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := &model.RequestContext{Stream: true, TokenSource: tt.source, StreamEndReason: tt.end}
			RecordStreamUsageSource(rc, "p1", "openai")
			if len(rc.EventAlerts) != 0 {
				t.Fatalf("unexpected alerts: %+v", rc.EventAlerts)
			}
		})
	}
}
