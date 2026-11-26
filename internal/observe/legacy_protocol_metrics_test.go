package observe

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestRecordLegacyVendorProtocolNormalized_BoundedLabels(t *testing.T) {
	legacyVendorProtocolNormalized.Reset()

	RecordLegacyVendorProtocolNormalized("glm_coding")
	RecordLegacyVendorProtocolNormalized("glm_coding")
	RecordLegacyVendorProtocolNormalized("azure_openai")
	RecordLegacyVendorProtocolNormalized("")

	expected := strings.TrimSpace(`
# HELP gw_legacy_vendor_protocol_normalized_total Legacy vendor protocol values normalized to a pure dialect at binding load (G4 D2); zero for two weeks in prod is the Phase 3 enum-deletion gate.
# TYPE gw_legacy_vendor_protocol_normalized_total counter
gw_legacy_vendor_protocol_normalized_total{value="azure_openai"} 1
gw_legacy_vendor_protocol_normalized_total{value="glm_coding"} 2
gw_legacy_vendor_protocol_normalized_total{value="unknown"} 1
`)
	if err := testutil.CollectAndCompare(legacyVendorProtocolNormalized, strings.NewReader(expected+"\n")); err != nil {
		t.Errorf("metric mismatch: %v", err)
	}
}
