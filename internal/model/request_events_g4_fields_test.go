package model

import (
	"encoding/json"
	"strings"
	"testing"
)

// G4 R9 observability groundwork (design/G4-wire-purity-migration.md §7
// commit 4): request/attempt events carry adapter_bundle + legacy_protocol
// so dashboards can re-key from upstream_protocol BEFORE Phase 2 flips the
// GLM coding line's outbound protocol to pure "openai". Nothing populates
// the fields yet — they must be omitempty so today's wire payloads are
// byte-identical.
func TestRequestEventAdapterBundleLegacyProtocol_SerializeWhenSet(t *testing.T) {
	event := RequestEvent{
		Request: RequestEventRequest{
			AdapterBundle:  "glm",
			LegacyProtocol: "glm_coding",
		},
		Decision: RequestEventDecision{
			Attempts: []RequestEventAttempt{{
				AttemptIndex:   0,
				AdapterBundle:  "glm",
				LegacyProtocol: "glm_coding",
			}},
		},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(payload)
	for _, want := range []string{`"adapter_bundle":"glm"`, `"legacy_protocol":"glm_coding"`} {
		if strings.Count(body, want) != 2 { // once on request, once on the attempt
			t.Fatalf("payload must carry %s on both request and attempt; payload=%s", want, body)
		}
	}
}

func TestRequestEventAdapterBundleLegacyProtocol_OmittedWhenEmpty(t *testing.T) {
	event := RequestEvent{
		Decision: RequestEventDecision{
			Attempts: []RequestEventAttempt{{AttemptIndex: 0}},
		},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(payload)
	for _, banned := range []string{"adapter_bundle", "legacy_protocol"} {
		if strings.Contains(body, banned) {
			t.Fatalf("empty %s must be omitted from the wire (fields are unpopulated today); payload=%s", banned, body)
		}
	}
}
