package response

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-27 #66 reproducer: a production capability_not_supported error
// leaked metadata.provider_id="zhipu-3cacc94918f1" + inbound_protocol to
// the client. SanitizeErrorMessage only guards the Message field; the
// Metadata map had no single-funnel filter, so dispatch.go routing
// errors that call apiErr.WithMetadata(...) bypassed the disclosure
// gate entirely.
//
// Post-fix contract: SanitizeErrorMetadata is a deny-by-default reverse
// white-list, hooked into WriteProtocolError next to SanitizeErrorMessage.

func TestSanitizeErrorMetadata_Anonymized_StripsInternalKeys(t *testing.T) {
	SetActiveDisclosure(configsync.AnonymizedDisclosure)
	in := map[string]any{
		"request_id":         "req-1",
		"missing_capability": "tools",
		"missing_param":      "reasoning_effort",
		"reject_stage":       "binding_admission",
		"provider_id":        "zhipu-3cacc94918f1", // 🔴 must drop
		"inbound_protocol":   "anthropic",          // 🔴 must drop
		"unusable_reason":    "decrypt_failed",     // 🔴 must drop
		"provider_name":      "zhipu",              // gated by ExposeProviderName (off here)
		"upstream_status":    500,                  // now always allowed (bare int)
		"upstream_raw":       "boom",               // gated (off)
	}
	out := SanitizeErrorMetadata(in)

	// Allowed
	for _, k := range []string{"request_id", "missing_capability", "missing_param", "reject_stage"} {
		if _, ok := out[k]; !ok {
			t.Errorf("safe key %q must survive sanitize; got %+v", k, out)
		}
	}
	if got, ok := out["upstream_status"]; !ok || got != 500 {
		t.Errorf("upstream_status must survive with its integer value; got %+v", out)
	}
	// Stripped
	for _, k := range []string{"provider_id", "inbound_protocol", "unusable_reason", "provider_name", "upstream_raw"} {
		if _, ok := out[k]; ok {
			t.Errorf("internal/gated key %q must be stripped in anonymized mode; got %+v", k, out)
		}
	}
}

func TestSanitizeErrorMetadata_DisclosureGatedKeys(t *testing.T) {
	// With ExposeProviderName on (but still not full debug), provider_name
	// passes; provider_id never does (it's an internal UUID, never
	// white-listed under any mode short of full debug passthrough).
	d := configsync.AnonymizedDisclosure
	d.ExposeProviderName = true
	SetActiveDisclosure(d)
	defer SetActiveDisclosure(configsync.AnonymizedDisclosure)

	out := SanitizeErrorMetadata(map[string]any{
		"provider_name": "zhipu",
		"provider_id":   "zhipu-3cacc94918f1",
	})
	if _, ok := out["provider_name"]; !ok {
		t.Errorf("provider_name must pass when ExposeProviderName=true; got %+v", out)
	}
	if _, ok := out["provider_id"]; ok {
		t.Errorf("provider_id is an internal UUID and must never pass via gate; got %+v", out)
	}
}

func TestSanitizeErrorMetadata_DebugMode_Passthrough(t *testing.T) {
	// ExposeUpstreamStatus is the canonical "debug/transparent" proxy
	// (same as SanitizeErrorMessage). Everything passes verbatim.
	SetActiveDisclosure(configsync.ResolvedDisclosure{
		ExposeProviderName:    true,
		ExposeUpstreamStatus:  true,
		ExposeUpstreamRawBody: true,
	})
	defer SetActiveDisclosure(configsync.AnonymizedDisclosure)

	in := map[string]any{"provider_id": "zhipu-x", "inbound_protocol": "anthropic"}
	out := SanitizeErrorMetadata(in)
	if _, ok := out["provider_id"]; !ok {
		t.Errorf("debug mode must pass provider_id verbatim; got %+v", out)
	}
	if _, ok := out["inbound_protocol"]; !ok {
		t.Errorf("debug mode must pass inbound_protocol verbatim; got %+v", out)
	}
}

func TestSanitizeErrorMetadata_NilAndEmpty(t *testing.T) {
	SetActiveDisclosure(configsync.AnonymizedDisclosure)
	if got := SanitizeErrorMetadata(nil); got != nil {
		t.Errorf("nil in → nil out; got %+v", got)
	}
	if got := SanitizeErrorMetadata(map[string]any{}); got != nil {
		t.Errorf("empty in → nil out; got %+v", got)
	}
	// All-internal map collapses to nil so the omitempty JSON tag elides
	// an empty metadata object.
	if got := SanitizeErrorMetadata(map[string]any{"provider_id": "x"}); got != nil {
		t.Errorf("all-internal map → nil out; got %+v", got)
	}
}

// TestWriteProtocolError_Anthropic_StripsProviderIDMetadata is the
// end-to-end pin: the exact production leak shape (Anthropic envelope,
// capability_not_supported, provider_id in metadata) must NOT reach the
// client wire in anonymized mode.
func TestWriteProtocolError_Anthropic_StripsProviderIDMetadata(t *testing.T) {
	SetActiveDisclosure(configsync.AnonymizedDisclosure)
	apiErr := &model.APIError{
		HTTPStatus: http.StatusUnprocessableEntity,
		Type:       "invalid_request_error",
		Code:       "capability_not_supported",
		Message:    "Requested feature is not supported by any available route for this model",
		RequestID:  "d4aedd9b-18b4-4f55-8fc0-ff537dcfe801",
		Metadata: map[string]any{
			"missing_capability": "tools",
			"inbound_protocol":   "anthropic",
			"provider_id":        "zhipu-3cacc94918f1",
		},
	}
	rec := httptest.NewRecorder()
	WriteProtocolError(rec, model.ResponseContractAnthropic, apiErr)

	body := rec.Body.Bytes()
	if bytes.Contains(body, []byte("zhipu-3cacc94918f1")) {
		t.Fatalf("provider_id leaked to client wire: %s", body)
	}
	if bytes.Contains(body, []byte("provider_id")) {
		t.Fatalf("provider_id key leaked to client wire: %s", body)
	}

	// missing_capability is customer-actionable and must survive.
	var payload struct {
		Error struct {
			Code     string         `json:"code"`
			Metadata map[string]any `json:"metadata"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v body=%s", err, body)
	}
	if payload.Error.Metadata["missing_capability"] != "tools" {
		t.Errorf("missing_capability must survive; got metadata=%+v", payload.Error.Metadata)
	}
	if _, leaked := payload.Error.Metadata["provider_id"]; leaked {
		t.Errorf("provider_id present in decoded metadata: %+v", payload.Error.Metadata)
	}
}
