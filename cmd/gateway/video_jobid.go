package main

import (
	"log/slog"
	"os"

	"github.com/tokenplatform/gateway/internal/jobid"
)

// buildVideoJobIDCodec loads the ADR-0017 §4 video job id codec from
// environment configuration:
//
//	GATEWAY_VIDEO_JOBID_SECRETS     kid1:<base64>,kid2:<base64>
//	GATEWAY_VIDEO_JOBID_ACTIVE_KID  kid used to sign new job ids
//
// Fail-closed contract: any missing / malformed configuration returns nil —
// never panics and never blocks non-video traffic. A nil codec makes the
// video poll route answer 503 video_jobs_unavailable and the create-response
// id wrapping skip with a warn (raw upstream id passes through).
func buildVideoJobIDCodec() *jobid.Codec {
	spec := os.Getenv("GATEWAY_VIDEO_JOBID_SECRETS")
	activeKID := os.Getenv("GATEWAY_VIDEO_JOBID_ACTIVE_KID")
	if spec == "" || activeKID == "" {
		slog.Info("video job id codec not configured; video job routes fail closed",
			"secrets_set", spec != "",
			"active_kid_set", activeKID != "")
		return nil
	}
	codec, err := jobid.NewCodecFromSpec(spec, activeKID)
	if err != nil {
		slog.Warn("video job id codec misconfigured; video job routes fail closed",
			"error", err)
		return nil
	}
	slog.Info("video job id codec configured", "active_kid", activeKID)
	return codec
}
