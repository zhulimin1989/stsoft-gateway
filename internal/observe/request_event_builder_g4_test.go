package observe

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// G4 P1 (R9): RequestEvent.Request carries adapter_bundle + legacy_protocol
// mirrored from the executed OutboundSpec (stashed on rc by the dispatch
// executor, like ExecutedOutboundProtocol). Dashboards regroup by these
// fields before P2 changes upstream_protocol values.
func TestBuildRequestEvent_FillsAdapterBundleAndLegacyProtocol(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-g4-fields"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.ExecutedAdapterBundle = "glm"
	rc.ExecutedLegacyProtocol = "glm_coding"

	event := BuildRequestEvent(rc)
	if event.Request.AdapterBundle != "glm" {
		t.Errorf("Request.AdapterBundle = %q, want glm", event.Request.AdapterBundle)
	}
	if event.Request.LegacyProtocol != "glm_coding" {
		t.Errorf("Request.LegacyProtocol = %q, want glm_coding", event.Request.LegacyProtocol)
	}
}

func TestBuildRequestEvent_OmitsAdapterBundleAndLegacyProtocolWhenEmpty(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-g4-empty"
	rc.StatusCode = 200
	rc.StartTime = time.Now()

	event := BuildRequestEvent(rc)
	if event.Request.AdapterBundle != "" || event.Request.LegacyProtocol != "" {
		t.Errorf("unset rc fields must stay empty on the event: bundle=%q legacy=%q",
			event.Request.AdapterBundle, event.Request.LegacyProtocol)
	}
}
