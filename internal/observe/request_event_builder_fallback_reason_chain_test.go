package observe

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Audit [F][2] 2026-05-24: ensure builder copies rc.FallbackReasonChain
// into the emitted RequestEventDecision and that the deep-copy means
// downstream mutation can't bleed back into rc.

func TestBuildRequestEvent_PopulatesFallbackReasonChain(t *testing.T) {
	rc := &model.RequestContext{
		RequestID: "req-1",
	}
	rc.AppendFallbackReason("upstream_5xx")
	rc.AppendFallbackReason("primary_exhausted")

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("BuildRequestEvent returned nil")
	}
	want := []string{"upstream_5xx", "primary_exhausted"}
	if !reflect.DeepEqual(event.Decision.FallbackReasonChain, want) {
		t.Errorf("event.Decision.FallbackReasonChain: want %v, got %v",
			want, event.Decision.FallbackReasonChain)
	}
}

func TestBuildRequestEvent_FallbackReasonChain_DeepCopy(t *testing.T) {
	rc := &model.RequestContext{
		RequestID: "req-1",
	}
	rc.AppendFallbackReason("upstream_5xx")
	rc.AppendFallbackReason("upstream_429")

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("BuildRequestEvent returned nil")
	}
	// Mutating the event's slice must not affect rc — the builder MUST
	// have appended into a fresh slice via append([]string(nil), ...).
	event.Decision.FallbackReasonChain[0] = "tampered"
	if rc.FallbackReasonChain[0] != "upstream_5xx" {
		t.Errorf("rc.FallbackReasonChain leaked the underlying slice; got %v after event mutation",
			rc.FallbackReasonChain)
	}
}

func TestBuildRequestEvent_EmptyFallbackReasonChain_OmittedInJSON(t *testing.T) {
	// Common case: primary served on first attempt → no fallback,
	// chain is nil. JSON output MUST NOT carry the field (omitempty
	// keeps payload minimal for the 95% success path).
	rc := &model.RequestContext{
		RequestID: "req-1",
		Model:     "gpt-4o",
	}
	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("BuildRequestEvent returned nil")
	}
	if len(event.Decision.FallbackReasonChain) != 0 {
		t.Fatalf("expected empty chain on success, got %v", event.Decision.FallbackReasonChain)
	}

	raw, err := json.Marshal(event.Decision)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "fallback_reason_chain") {
		t.Errorf("empty chain must be omitted from JSON; got payload: %s", raw)
	}
}
