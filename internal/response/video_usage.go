package response

import (
	"encoding/json"
	"strconv"

	"github.com/tokenplatform/gateway/internal/model"
)

// ADR-0017: video generation is an async job — the create response carries no
// billable unit ({"id":"cgt-..."} only); billing happens when a poll observes
// status=succeeded. Two pieces live here:
//
//   - extractVideoUsage: the create-path pollution guard wired into
//     ExtractUsage (mirrors extractImageUsage, ADR-0013 precedent).
//   - ExtractArkVideoTaskUsage: the pure terminal-state extractor the T4 job
//     poll handler calls on every poll response.

// extractVideoUsage handles the video_generation capability branch of
// ExtractUsage. The Ark task-create response has no tokens and no billable
// unit yet, so the emitted UsageEvent is observational: all token counters
// stay zero, TokenSource="video_task" (peer of "image_count") tells the
// consumer this event is metered by the video job subsystem — never by
// tokens — and VendorExtras["video_operation"]="create" labels which video
// operation produced it. The create body must NEVER reach the bytes/4
// estimator: that would invent fake InputTokens/OutputTokens for a response
// that is a task id, and double-charge once the succeeded poll settles.
func extractVideoUsage(body []byte, rc *model.RequestContext) {
	if rc == nil {
		return
	}
	_ = body // create responses carry no billable fields; kept for symmetry/debug
	rc.SetVendorExtra("video_operation", "create")
	rc.TokenSource = "video_task"
}

// arkVideoTaskPollResponse mirrors the fields of Volcengine Ark's
// GET /contents/generations/tasks/{id} response that billing cares about.
// json.Number keeps upstream literals verbatim (no float mangling).
type arkVideoTaskPollResponse struct {
	Status        string       `json:"status"`
	Duration      *json.Number `json:"duration"`
	Resolution    string       `json:"resolution"`
	Ratio         string       `json:"ratio"`
	GenerateAudio *bool        `json:"generate_audio"`
	Usage         *struct {
		CompletionTokens *json.Number `json:"completion_tokens"`
		TotalTokens      *json.Number `json:"total_tokens"`
	} `json:"usage"`
}

// ExtractArkVideoTaskUsage parses an Ark video task poll response body.
// terminal: status ∈ {succeeded,failed,cancelled,expired}; billable: status==succeeded.
//
// On succeeded, extras carries the billing dimensions the upstream actually
// returned — video_count is always "1" (one task produces one video), the
// rest (video_duration_sec / video_resolution / video_ratio /
// video_generate_audio / upstream_total_tokens / upstream_completion_tokens)
// are included only when present upstream; absent fields are absent keys,
// never fabricated values. Non-JSON input / missing status yields
// ("", false) without panicking — the caller treats it as a non-terminal
// poll it cannot interpret.
func ExtractArkVideoTaskUsage(body []byte) (extras map[string]string, status string, terminal bool, billable bool) {
	var resp arkVideoTaskPollResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, "", false, false
	}
	status = resp.Status
	switch status {
	case "succeeded", "failed", "cancelled", "expired":
		// terminal states — fall through to the billable split below.
	default:
		return nil, status, false, false
	}
	if status != "succeeded" {
		return nil, status, true, false
	}

	extras = map[string]string{"video_count": "1"}
	if resp.Duration != nil {
		extras["video_duration_sec"] = resp.Duration.String()
	}
	if resp.Resolution != "" {
		extras["video_resolution"] = resp.Resolution
	}
	if resp.Ratio != "" {
		extras["video_ratio"] = resp.Ratio
	}
	if resp.GenerateAudio != nil {
		extras["video_generate_audio"] = strconv.FormatBool(*resp.GenerateAudio)
	}
	if resp.Usage != nil {
		if resp.Usage.TotalTokens != nil {
			extras["upstream_total_tokens"] = resp.Usage.TotalTokens.String()
		}
		if resp.Usage.CompletionTokens != nil {
			extras["upstream_completion_tokens"] = resp.Usage.CompletionTokens.String()
		}
	}
	return extras, status, true, true
}
