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

func TestAnonymizedErrorResponse_ExposesOnlyUpstreamStatus(t *testing.T) {
	const (
		providerName = "AcmeVendor-Sensitive"
		providerID   = "provider-internal-7f96f2"
		upstreamURL  = "http://198.51.100.42:8443/private"
		upstreamIP   = "198.51.100.42"
		internalID   = "upstream-request-internal-42"
		upstreamKey  = "sk-upstream-secret-42"
		rawMessage   = "AcmeVendor-Sensitive rejected sk-upstream-secret-42"
	)

	cases := []struct {
		name           string
		upstreamStatus int
	}{
		{name: "upstream 503", upstreamStatus: http.StatusServiceUnavailable},
		{name: "upstream 401 remains hidden behind generic gateway error", upstreamStatus: http.StatusUnauthorized},
		{name: "upstream 403 remains hidden behind generic gateway error", upstreamStatus: http.StatusForbidden},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setActiveDisclosureForTest(t, "anonymized")
			rawBody := []byte(`{"error":{"message":"AcmeVendor-Sensitive rejected sk-upstream-secret-42","url":"http://198.51.100.42:8443/private","internal_id":"upstream-request-internal-42"}}`)
			rc := &model.RequestContext{
				ProviderID:        providerID,
				UpstreamErrorBody: string(rawBody),
			}
			result := &model.UpstreamResult{
				StatusCode: tc.upstreamStatus,
				Body:       rawBody,
			}

			apiErr := BuildProtocolAwareUpstreamErrorWithDisclosure(rc, result, configsync.AnonymizedDisclosure)
			providerLookupCalled := false
			metadata := BuildErrorMetadata(rc, result, configsync.AnonymizedDisclosure, func(string) string {
				providerLookupCalled = true
				return providerName
			})
			if providerLookupCalled {
				t.Fatal("provider name lookup must remain gated off in anonymized mode")
			}
			if len(metadata) != 1 || metadata["upstream_status"] != tc.upstreamStatus {
				t.Fatalf("populate must emit only the integer upstream_status; got %+v", metadata)
			}
			// Exercise the final reverse whitelist with hostile metadata too.
			metadata["provider_name"] = providerName
			metadata["provider_id"] = providerID
			metadata["upstream_raw"] = string(rawBody)
			metadata["upstream_url"] = upstreamURL
			metadata["upstream_ip"] = upstreamIP
			metadata["internal_id"] = internalID
			metadata["upstream_key"] = upstreamKey
			apiErr.Metadata = metadata

			rec := httptest.NewRecorder()
			WriteProtocolError(rec, model.ResponseContractChatCompletions, apiErr)
			body := rec.Body.Bytes()

			if rec.Code != http.StatusBadGateway {
				t.Errorf("client HTTP status=%d want %d; body=%s", rec.Code, http.StatusBadGateway, body)
			}
			var payload struct {
				Error struct {
					Code     string                     `json:"code"`
					Message  string                     `json:"message"`
					Metadata map[string]json.RawMessage `json:"metadata"`
				} `json:"error"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("decode response: %v body=%s", err, body)
			}
			rawStatus, ok := payload.Error.Metadata["upstream_status"]
			if !ok {
				t.Fatalf("metadata.upstream_status missing; body=%s", body)
			}
			if len(payload.Error.Metadata) != 1 {
				t.Errorf("wire metadata must contain only upstream_status; got %+v body=%s", payload.Error.Metadata, body)
			}
			var gotStatus int
			if err := json.Unmarshal(rawStatus, &gotStatus); err != nil {
				t.Fatalf("metadata.upstream_status must be a JSON number: %v raw=%s body=%s", err, rawStatus, body)
			}
			if gotStatus != tc.upstreamStatus {
				t.Errorf("metadata.upstream_status=%d want %d; body=%s", gotStatus, tc.upstreamStatus, body)
			}
			if payload.Error.Code != "upstream_unavailable" {
				t.Errorf("error.code=%q want upstream_unavailable; body=%s", payload.Error.Code, body)
			}
			if payload.Error.Message != "Service temporarily unavailable" {
				t.Errorf("error.message=%q want generic message; body=%s", payload.Error.Message, body)
			}

			for _, forbidden := range []string{
				`"provider_name"`, `"provider_id"`, `"upstream_raw"`, `"upstream_url"`,
				`"upstream_ip"`, `"internal_id"`, `"upstream_key"`,
				providerName, providerID, rawMessage, upstreamURL, upstreamIP, internalID, upstreamKey,
			} {
				if bytes.Contains(body, []byte(forbidden)) {
					t.Errorf("sensitive value %q leaked to client; body=%s", forbidden, body)
				}
			}
			t.Logf("anonymized upstream %d response JSON: %s", tc.upstreamStatus, body)
		})
	}
}

func TestBuildErrorMetadata_OmitsUninitializedStatus(t *testing.T) {
	// Keep the legacy disclosure flag on so this catches removal of the
	// new >0 guard independently of the old disclosure gate.
	d := configsync.ResolvedDisclosure{ExposeUpstreamStatus: true}
	meta := BuildErrorMetadata(&model.RequestContext{}, &model.UpstreamResult{}, d, nil)
	if _, ok := meta["upstream_status"]; ok {
		t.Fatalf("uninitialized upstream status must be omitted; got %+v", meta)
	}
}

func TestSanitizeErrorMetadata_Anonymized_OnlyUpstreamStatusSurvives(t *testing.T) {
	setActiveDisclosureForTest(t, "anonymized")
	out := SanitizeErrorMetadata(map[string]any{
		"upstream_status": 503,
		"provider_id":     "provider-internal-x",
		"provider_name":   "AcmeVendor-Sensitive",
		"upstream_raw":    "sensitive raw error",
	})
	if len(out) != 1 || out["upstream_status"] != 503 {
		t.Fatalf("only upstream_status must survive; got %+v", out)
	}
}
