package response

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// ── B1: create-path pollution guard (ADR-0017) ─────────────────────────────
//
// The Ark video task-create response is just {"id":"cgt-..."} — there are no
// tokens and no billable unit yet (billing happens at the succeeded poll).
// The video branch in ExtractUsage must emit an observational event: all
// token counters zero, TokenSource="video_task", video_operation=create.
// It must NEVER fall into the bytes/4 estimator.

func TestExtractUsage_VideoCreate_ObservationalZeroTokens(t *testing.T) {
	rc := &model.RequestContext{}
	rc.Capability = model.CapabilityVideoGeneration
	body := []byte(`{"id":"cgt-20260703-abcdef"}`)

	ExtractUsage(body, rc)

	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Errorf("token counters polluted: in=%d out=%d total=%d, want all 0",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "video_task" {
		t.Errorf("TokenSource=%q, want video_task", rc.TokenSource)
	}
	if got := rc.VendorExtras["video_operation"]; got != "create" {
		t.Errorf("VendorExtras[video_operation]=%q, want create", got)
	}
}

// A large no-usage body with a non-zero request BodySize is exactly the shape
// that drives the bytes/4 estimator on the chat path. The video branch must
// be immune: create events are observational, never estimated.
func TestExtractUsage_VideoCreate_NeverByteEstimated(t *testing.T) {
	rc := &model.RequestContext{}
	rc.Capability = model.CapabilityVideoGeneration
	rc.BodySize = 8192          // would yield InputTokens=2048 under bytes/4
	rc.ResponseSizeBytes = 4096 // would yield OutputTokens=1024 under bytes/4
	body := []byte(`{"id":"cgt-20260703-abcdef","note":"` + strings.Repeat("x", 4000) + `"}`)

	ExtractUsage(body, rc)

	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Fatalf("video create event was token-estimated: in=%d out=%d total=%d, want all 0 (TokenSource=%q)",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.TokenSource)
	}
	if rc.TokenSource == "estimated" || rc.TokenSource == "estimated_tokenizer" {
		t.Fatalf("TokenSource=%q — video branch fell into the estimator", rc.TokenSource)
	}
}

func TestExtractUsage_VideoCreate_UnparseableBodyDoesNotPanic(t *testing.T) {
	rc := &model.RequestContext{}
	rc.Capability = model.CapabilityVideoGeneration
	body := []byte(`not json {{{`)

	ExtractUsage(body, rc) // must not panic

	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Errorf("token counters polluted on unparseable body: in=%d out=%d total=%d",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "video_task" {
		t.Errorf("TokenSource=%q, want video_task", rc.TokenSource)
	}
}

// ── B2: terminal-state extraction pure function (for the T4 poll handler) ──

const arkVideoTaskSucceededFixture = `{
	"id": "cgt-20260703-abcdef",
	"model": "doubao-seedance-1-0-pro-250528",
	"status": "succeeded",
	"content": {"video_url": "https://ark-content.example.com/v.mp4"},
	"usage": {"completion_tokens": 108900, "total_tokens": 108900},
	"created_at": 1751500000,
	"updated_at": 1751500042,
	"duration": 5,
	"resolution": "1080p",
	"ratio": "16:9",
	"generate_audio": true,
	"framespersecond": 24
}`

const arkVideoTaskRunningFixture = `{
	"id": "cgt-20260703-abcdef",
	"model": "doubao-seedance-1-0-pro-250528",
	"status": "running",
	"created_at": 1751500000,
	"updated_at": 1751500010
}`

const arkVideoTaskFailedFixture = `{
	"id": "cgt-20260703-abcdef",
	"model": "doubao-seedance-1-0-pro-250528",
	"status": "failed",
	"error": {"code": "OutputVideoSensitiveContentDetected", "message": "output video failed moderation"},
	"created_at": 1751500000,
	"updated_at": 1751500042
}`

func TestExtractArkVideoTaskUsage_Succeeded(t *testing.T) {
	extras, status, terminal, billable := ExtractArkVideoTaskUsage([]byte(arkVideoTaskSucceededFixture))

	if status != "succeeded" {
		t.Fatalf("status=%q, want succeeded", status)
	}
	if !terminal || !billable {
		t.Fatalf("terminal=%v billable=%v, want true/true", terminal, billable)
	}
	want := map[string]string{
		"video_count":                "1",
		"video_duration_sec":         "5",
		"video_resolution":           "1080p",
		"video_ratio":                "16:9",
		"video_generate_audio":       "true",
		"upstream_total_tokens":      "108900",
		"upstream_completion_tokens": "108900",
	}
	for k, v := range want {
		if extras[k] != v {
			t.Errorf("extras[%q]=%q, want %q (extras=%v)", k, extras[k], v, extras)
		}
	}
}

// Fields absent upstream must be absent in extras — no fabricated values.
func TestExtractArkVideoTaskUsage_SucceededSparseFields(t *testing.T) {
	body := `{"id":"cgt-1","status":"succeeded","content":{"video_url":"https://a/v.mp4"}}`
	extras, status, terminal, billable := ExtractArkVideoTaskUsage([]byte(body))

	if status != "succeeded" || !terminal || !billable {
		t.Fatalf("status=%q terminal=%v billable=%v, want succeeded/true/true", status, terminal, billable)
	}
	if extras["video_count"] != "1" {
		t.Errorf("video_count=%q, want 1 (always present on succeeded)", extras["video_count"])
	}
	for _, k := range []string{
		"video_duration_sec", "video_resolution", "video_ratio",
		"video_generate_audio", "upstream_total_tokens", "upstream_completion_tokens",
	} {
		if _, ok := extras[k]; ok {
			t.Errorf("extras[%q] present (=%q) but upstream omitted the field — must not fabricate", k, extras[k])
		}
	}
}

func TestExtractArkVideoTaskUsage_Running(t *testing.T) {
	extras, status, terminal, billable := ExtractArkVideoTaskUsage([]byte(arkVideoTaskRunningFixture))

	if status != "running" {
		t.Fatalf("status=%q, want running", status)
	}
	if terminal || billable {
		t.Fatalf("terminal=%v billable=%v, want false/false", terminal, billable)
	}
	if len(extras) != 0 {
		t.Errorf("non-terminal poll must not emit extras, got %v", extras)
	}
}

func TestExtractArkVideoTaskUsage_Failed(t *testing.T) {
	extras, status, terminal, billable := ExtractArkVideoTaskUsage([]byte(arkVideoTaskFailedFixture))

	if status != "failed" {
		t.Fatalf("status=%q, want failed", status)
	}
	if !terminal {
		t.Fatal("failed is a terminal state")
	}
	if billable {
		t.Fatal("failed must not be billable")
	}
	if len(extras) != 0 {
		t.Errorf("failed poll must not emit billable extras, got %v", extras)
	}
}

func TestExtractArkVideoTaskUsage_CancelledAndExpiredAreTerminal(t *testing.T) {
	for _, st := range []string{"cancelled", "expired"} {
		body := `{"id":"cgt-1","status":"` + st + `"}`
		_, status, terminal, billable := ExtractArkVideoTaskUsage([]byte(body))
		if status != st {
			t.Errorf("status=%q, want %q", status, st)
		}
		if !terminal {
			t.Errorf("%s must be terminal", st)
		}
		if billable {
			t.Errorf("%s must not be billable", st)
		}
	}
}

func TestExtractArkVideoTaskUsage_QueuedNotTerminal(t *testing.T) {
	_, status, terminal, billable := ExtractArkVideoTaskUsage([]byte(`{"id":"cgt-1","status":"queued"}`))
	if status != "queued" || terminal || billable {
		t.Fatalf("status=%q terminal=%v billable=%v, want queued/false/false", status, terminal, billable)
	}
}

func TestExtractArkVideoTaskUsage_MalformedInput(t *testing.T) {
	for name, body := range map[string][]byte{
		"not json":   []byte(`not json {{{`),
		"empty":      nil,
		"no status":  []byte(`{"id":"cgt-1"}`),
		"non-object": []byte(`[1,2,3]`),
	} {
		extras, status, terminal, billable := ExtractArkVideoTaskUsage(body) // must not panic
		if status != "" || terminal || billable {
			t.Errorf("%s: status=%q terminal=%v billable=%v, want \"\"/false/false", name, status, terminal, billable)
		}
		if len(extras) != 0 {
			t.Errorf("%s: extras=%v, want empty", name, extras)
		}
	}
}
