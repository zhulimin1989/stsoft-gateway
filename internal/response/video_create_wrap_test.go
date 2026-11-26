package response

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/jobid"
	"github.com/tokenplatform/gateway/internal/model"
)

var videoWrapSecret = []byte("video-create-wrap-secret-32-byte")

func videoWrapCodec(t *testing.T) *jobid.Codec {
	t.Helper()
	codec, err := jobid.NewCodec(map[string][]byte{"kw1": videoWrapSecret}, "kw1")
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	return codec
}

func videoCreateRC() *model.RequestContext {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-create-1"
	rc.Capability = model.CapabilityVideoGeneration
	rc.InboundProtocol = "ark"
	rc.ExecutedOutboundProtocol = "ark"
	rc.Model = "seedance-1-0-pro"
	rc.ProviderID = "ark-prov"
	rc.UpstreamKeyID = "uk-77"
	rc.KeyID = "key-1"
	rc.ProductID = "prod-1"
	rc.UserID = "user-1"
	return rc
}

func TestVideoCreateWrap_ReplacesIDWithJobID(t *testing.T) {
	codec := videoWrapCodec(t)
	r := NewResponder(nil, nil)
	r.SetVideoJobCodec(codec)

	rc := videoCreateRC()
	defer model.ReleaseRequestContext(rc)
	w := httptest.NewRecorder()
	r.WriteResult(w, rc, &model.UpstreamResult{
		StatusCode: 200,
		Body:       []byte(`{"id":"cgt-20260703-xyz","status":"queued"}`),
	})

	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "cgt-") {
		t.Fatalf("upstream task id leaked: %s", w.Body.String())
	}
	var resp struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("client body not JSON: %v", err)
	}
	if !strings.HasPrefix(resp.ID, jobid.Prefix) {
		t.Fatalf("client id = %q, want video_ prefix", resp.ID)
	}
	if resp.Status != "queued" {
		t.Fatalf("status field = %q, want queued (other fields must survive)", resp.Status)
	}

	payload, err := codec.DecodeAndVerify(resp.ID, time.Now())
	if err != nil {
		t.Fatalf("job id not decodable: %v", err)
	}
	if payload.UpTaskID != "cgt-20260703-xyz" {
		t.Fatalf("UpTaskID = %q", payload.UpTaskID)
	}
	if payload.Wire != "ark" || payload.ProviderID != "ark-prov" ||
		payload.Model != "seedance-1-0-pro" || payload.UpKeyRef != "uk-77" {
		t.Fatalf("payload routing facts = %+v", payload)
	}
	wantScope := jobid.ScopeHash(videoWrapSecret, "prod-1", "user-1", "key-1")
	if payload.ScopeHash != wantScope {
		t.Fatalf("ScopeHash = %q, want %q", payload.ScopeHash, wantScope)
	}
	if payload.EXP-payload.IAT != int64(7*24*time.Hour/time.Second) {
		t.Fatalf("EXP-IAT = %d, want 7d", payload.EXP-payload.IAT)
	}
}

func TestVideoCreateWrap_FastPathAlsoWrapped(t *testing.T) {
	codec := videoWrapCodec(t)
	r := NewResponder(nil, nil)
	r.SetVideoJobCodec(codec)
	r.SetResponseFastPath(true)

	rc := videoCreateRC()
	defer model.ReleaseRequestContext(rc)
	w := httptest.NewRecorder()
	r.WriteResult(w, rc, &model.UpstreamResult{
		StatusCode: 200,
		Body:       []byte(`{"id":"cgt-20260703-fast","status":"queued"}`),
	})
	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "cgt-") {
		t.Fatalf("fast path leaked upstream id: %s", w.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body: %v", err)
	}
	if _, err := codec.DecodeAndVerify(resp.ID, time.Now()); err != nil {
		t.Fatalf("fast path id not decodable: %v", err)
	}
}

func TestVideoCreateWrap_NoCodecPassesThrough(t *testing.T) {
	r := NewResponder(nil, nil)
	rc := videoCreateRC()
	defer model.ReleaseRequestContext(rc)
	w := httptest.NewRecorder()
	r.WriteResult(w, rc, &model.UpstreamResult{
		StatusCode: 200,
		Body:       []byte(`{"id":"cgt-unwrapped","status":"queued"}`),
	})
	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	// Fail-closed contract: unconfigured codec skips wrapping (warn-logged),
	// raw body passes through so create traffic keeps working.
	if !strings.Contains(w.Body.String(), "cgt-unwrapped") {
		t.Fatalf("unconfigured codec must pass raw body: %s", w.Body.String())
	}
}

func TestVideoCreateWrap_NonVideoCapabilityUntouched(t *testing.T) {
	codec := videoWrapCodec(t)
	r := NewResponder(nil, nil)
	r.SetVideoJobCodec(codec)
	rc := videoCreateRC()
	rc.Capability = model.CapabilityChat // not video
	defer model.ReleaseRequestContext(rc)
	w := httptest.NewRecorder()
	r.WriteResult(w, rc, &model.UpstreamResult{
		StatusCode: 200,
		Body:       []byte(`{"id":"chatcmpl-1","object":"chat.completion","usage":{"total_tokens":1}}`),
	})
	if !strings.Contains(w.Body.String(), "chatcmpl-1") {
		t.Fatalf("non-video response must be untouched: %s", w.Body.String())
	}
}

func TestVideoCreateWrap_Non2xxPassesThrough(t *testing.T) {
	codec := videoWrapCodec(t)
	r := NewResponder(nil, nil)
	r.SetVideoJobCodec(codec)
	rc := videoCreateRC()
	defer model.ReleaseRequestContext(rc)
	w := httptest.NewRecorder()
	r.WriteResult(w, rc, &model.UpstreamResult{
		StatusCode: 400,
		Body:       []byte(`{"error":{"code":"InvalidParameter","message":"bad ratio"}}`),
	})
	if w.Code != 400 {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	if strings.Contains(w.Body.String(), "video_") {
		t.Fatalf("error path must not mint job ids: %s", w.Body.String())
	}
}
