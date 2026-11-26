package observe

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// G6 commit A: gw_ingress_feature_mark_total answers "which unmapped
// request features are actually arriving on the wire" (shadow data for the
// raw-first migration). The value label must stay bounded: item types come
// from client input, so anything outside the known vocabulary buckets to
// "other" instead of minting unbounded label values.
func TestRecordIngressFeatureMark_KnownValueLabel(t *testing.T) {
	before := testutil.ToFloat64(ingressFeatureMarkTotal.WithLabelValues("responses_item", "web_search_call"))
	RecordIngressFeatureMark("responses_item", "web_search_call")
	after := testutil.ToFloat64(ingressFeatureMarkTotal.WithLabelValues("responses_item", "web_search_call"))
	if after != before+1 {
		t.Fatalf("counter delta=%v, want 1", after-before)
	}
}

func TestRecordIngressFeatureMark_UnknownValueBucketsToOther(t *testing.T) {
	before := testutil.ToFloat64(ingressFeatureMarkTotal.WithLabelValues("responses_item", "other"))
	RecordIngressFeatureMark("responses_item", "totally_made_up_type_xyz")
	after := testutil.ToFloat64(ingressFeatureMarkTotal.WithLabelValues("responses_item", "other"))
	if after != before+1 {
		t.Fatalf("unknown value must bucket to other; delta=%v, want 1", after-before)
	}
}

func TestRecordIngressFeatureMark_EmptyInputsDefensive(t *testing.T) {
	before := testutil.ToFloat64(ingressFeatureMarkTotal.WithLabelValues("unknown", "other"))
	RecordIngressFeatureMark("", "")
	after := testutil.ToFloat64(ingressFeatureMarkTotal.WithLabelValues("unknown", "other"))
	if after != before+1 {
		t.Fatalf("empty kind/value must record unknown/other; delta=%v, want 1", after-before)
	}
}
