package ingress

// Video job pinned poll channel (ADR-0017 §4/§5/§6/§9).
//
// GET /api/v3/contents/generations/tasks/{id} is a body-less, model-less
// poll: the standard decoder→planner pipeline has nothing to work with, so
// the route resolves everything from the HMAC-verified job id payload and
// executes a single pinned upstream attempt — no planner, no failover, no
// circuit-breaker feedback. Mirrors handleDedicatedModels' hand-rolled GET
// passthrough shape (auth chain reuse, provider resolve, raw HTTP).
//
// Fail-closed: with no codec configured (GATEWAY_VIDEO_JOBID_SECRETS /
// GATEWAY_VIDEO_JOBID_ACTIVE_KID unset or malformed) the route answers
// 503 video_jobs_unavailable and never touches Redis or the upstream.

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/jobid"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	respkg "github.com/tokenplatform/gateway/internal/response"
)

// VideoJobRedis is the narrow slice of infra.RedisClient the video job
// route needs (billing exactly-once claim + poll interval bucket). Field-
// typed as a minimal interface — same discipline as authFailureRecorder —
// so tests inject a tiny fake instead of the 19-method RedisClient surface.
type VideoJobRedis interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) (any, error)
}

// VideoUsageExtractor mirrors response.ExtractArkVideoTaskUsage — the
// signature is locked with the T5 branch but the function does not exist
// on this branch yet, so the route takes it as an injected dependency.
// Production wiring passes the real extractor once T5 lands; a nil
// extractor means terminal polls return the response without billing
// (warn-logged so the missing wiring is visible).
type VideoUsageExtractor func(body []byte) (extras map[string]string, status string, terminal bool, billable bool)

const (
	// videoWireArk is the only upstream wire this route can execute.
	videoWireArk = "ark"
	// videoArkAPIPrefix joins provider.BaseURL and bindingspec.ArkVideoTaskPath.
	videoArkAPIPrefix = "/api/v3"
	// videoBillTTLSeconds bounds the billing claim key: 14 days, comfortably
	// past the 7-day job id expiry, so a re-poll can never re-bill.
	videoBillTTLSeconds = 1209600
	// videoPollIntervalSeconds is the per-job minimum poll interval.
	videoPollIntervalSeconds = 2
)

// videoSetNXScript implements SET key value NX EX ttl via Eval — the
// infra.RedisClient interface has no native SetNX; Lua false (key already
// held) surfaces as infra.ErrRedisNil.
const videoSetNXScript = `return redis.call('SET', KEYS[1], ARGV[1], 'NX', 'EX', ARGV[2])`

// videoRedisSetNX returns (acquired, error). acquired=false with nil error
// means another holder owns the key.
func videoRedisSetNX(ctx context.Context, r VideoJobRedis, key, value string, ttlSeconds int) (bool, error) {
	res, err := r.Eval(ctx, videoSetNXScript, []string{key}, value, ttlSeconds)
	if err != nil {
		if errors.Is(err, infra.ErrRedisNil) {
			return false, nil
		}
		return false, err
	}
	return res != nil, nil
}

func videoJobError(status int, code, message string) *model.APIError {
	typ := "server_error"
	switch status {
	case http.StatusForbidden:
		typ = "permission_error"
	case http.StatusGone, http.StatusBadRequest:
		typ = "invalid_request_error"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	}
	return &model.APIError{HTTPStatus: status, Type: typ, Code: code, Message: message}
}

// handleVideoJobTask is the pinned poll entry point.
func (s *Server) handleVideoJobTask(w http.ResponseWriter, r *http.Request) {
	rc := model.NewRequestContext(s.defaultTimeout())
	defer model.ReleaseRequestContext(rc)
	applyHTTPMetadata(rc, r)
	populateClientContext(r, rc)
	rc.RequestMethod = r.Method
	rc.APIPath = r.URL.Path

	// G7: stamp the gate assertion before the chain runs, mirroring
	// handleModels (exact-match static pattern; fallback covers direct-
	// handler tests that bypass the mux).
	pattern := r.Pattern
	if pattern == "" {
		pattern = r.Method + " " + r.URL.Path
	}
	s.stampGateAssertion(rc, pattern)
	if s.dispatcher != nil {
		defer s.dispatcher.ReleaseConcurrency(r.Context(), rc)
	}
	if s.authChain != nil {
		if err := s.authChain.Check(r, rc); err != nil {
			s.writeVideoAuthError(w, r, rc, err)
			return
		}
	}
	tracked, drainErr := s.beginRefundDrain(r.Context(), rc)
	if drainErr != nil {
		s.writeModelsError(w, r, rc, drainErr)
		return
	}
	if tracked {
		defer s.endRefundDrain(rc)
	}

	// Fail-closed: codec unconfigured → the whole feature is off.
	if s.videoJobCodec == nil {
		s.writeModelsError(w, r, rc, videoJobError(http.StatusServiceUnavailable,
			"video_jobs_unavailable", "Video job polling is not available"))
		return
	}

	id := r.PathValue("id")
	payload, err := s.videoJobCodec.DecodeAndVerify(id, time.Now())
	if err != nil {
		s.writeVideoJobIDError(w, r, rc, id, err)
		return
	}
	if payload.Wire != videoWireArk {
		slog.Warn("video job id wire mismatch",
			"request_id", rc.RequestID, "job_id_hash", jobid.Hash(id), "wire", payload.Wire)
		s.writeModelsError(w, r, rc, videoJobError(http.StatusForbidden,
			"invalid_job_id", "Invalid job id"))
		return
	}

	// Tenant scope binding: the id must have been minted for THIS
	// (product, user, inbound key). Secret selection follows the id's kid
	// so key rotation cannot orphan old ids. Log only the id hash — the
	// full id is a bearer credential for the poll route.
	kid, _ := jobid.KIDFromID(id)
	scopeSecret, ok := s.videoJobCodec.SecretFor(kid)
	if !ok {
		// Unreachable after DecodeAndVerify, kept as a defensive guard.
		s.writeModelsError(w, r, rc, videoJobError(http.StatusForbidden,
			"invalid_job_id", "Invalid job id"))
		return
	}
	want := jobid.ScopeHash(scopeSecret, rc.ProductID, rc.UserID, rc.KeyID)
	if subtle.ConstantTimeCompare([]byte(want), []byte(payload.ScopeHash)) != 1 {
		slog.Warn("video job id scope mismatch — possible cross-tenant probe",
			"request_id", rc.RequestID,
			"job_id_hash", jobid.Hash(id),
			"key_id", rc.KeyID,
			"product_id", rc.ProductID)
		s.writeModelsError(w, r, rc, videoJobError(http.StatusForbidden,
			"invalid_job_id", "Invalid job id"))
		return
	}

	hash := jobid.Hash(id)

	// Per-job minimum poll interval (create/poll分桶最小实现). Redis
	// unavailable → fail open: throttling is best-effort protection, not
	// a correctness gate.
	if s.videoJobRedis != nil {
		acquired, err := videoRedisSetNX(r.Context(), s.videoJobRedis,
			"video:poll:"+hash, rc.RequestID, videoPollIntervalSeconds)
		if err != nil {
			slog.Warn("video poll throttle redis unavailable; failing open",
				"request_id", rc.RequestID, "error", err)
		} else if !acquired {
			apiErr := videoJobError(http.StatusTooManyRequests,
				"video_poll_rate_limited", "Poll interval for this job is 2 seconds")
			apiErr.RetryAfter = videoPollIntervalSeconds
			s.writeModelsError(w, r, rc, apiErr)
			return
		}
	}

	// Pinned attempt — resolve provider + credential from the payload,
	// bypassing the planner entirely.
	if s.providerResolver == nil {
		s.writeModelsError(w, r, rc, videoJobError(http.StatusServiceUnavailable,
			"upstream_provider_unavailable", "Upstream provider is unavailable"))
		return
	}
	provider, ok := s.providerResolver.Resolve(payload.ProviderID)
	if !ok || strings.TrimSpace(provider.BaseURL) == "" || (provider.Status != "" && provider.Status != "active") {
		s.writeModelsError(w, r, rc, videoJobError(http.StatusServiceUnavailable,
			"upstream_provider_unavailable", "Upstream provider is unavailable"))
		return
	}
	key, ok := s.keyPool.KeyByID(payload.ProviderID, payload.UpKeyRef)
	if !ok || key.Plaintext == "" {
		// Not billed, no circuit-breaker feedback — config drift, not
		// upstream failure.
		s.writeModelsError(w, r, rc, videoJobError(http.StatusServiceUnavailable,
			"upstream_credential_unavailable", "Upstream credential is unavailable"))
		return
	}

	rc.ProviderID = payload.ProviderID
	rc.Model = payload.Model
	rc.UpstreamModel = payload.Model
	rc.UpstreamKeyID = key.ID
	rc.Capability = model.CapabilityVideoGeneration

	target := strings.TrimRight(provider.BaseURL, "/") + videoArkAPIPrefix + bindingspec.ArkVideoTaskPath(payload.UpTaskID)
	upstreamReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		s.writeModelsError(w, r, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
		return
	}
	upstreamReq.Header.Set("Authorization", "Bearer "+key.Plaintext)
	upstreamReq.Header.Set("Accept", "application/json")

	upstreamResp, err := s.dedicatedModelsHTTPClient().Do(upstreamReq)
	if err != nil {
		s.writeModelsError(w, r, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
		return
	}
	defer func() { _ = upstreamResp.Body.Close() }()
	maxBodyBytes := maxDedicatedModelsBodyBytes(s.cfg)
	body, readErr := io.ReadAll(io.LimitReader(upstreamResp.Body, maxBodyBytes+1))
	if readErr != nil {
		s.writeModelsError(w, r, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
		return
	}
	if int64(len(body)) > maxBodyBytes {
		s.writeModelsError(w, r, rc, model.ErrUpstreamResponseTooLarge.WithRequestID(rc.RequestID))
		return
	}

	rc.StatusCode = upstreamResp.StatusCode

	// Non-2xx: map the status verbatim and pass the body through
	// (401/403/404/429/5xx). Deliberately NO circuit-breaker / cooling
	// feedback — a 404 means the upstream forgot the task, not that the
	// provider is unhealthy.
	if upstreamResp.StatusCode < 200 || upstreamResp.StatusCode >= 300 {
		ct := upstreamResp.Header.Get("Content-Type")
		if ct == "" {
			ct = "application/json"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		respkg.WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)
		w.WriteHeader(upstreamResp.StatusCode)
		_, _ = w.Write(body)
		return
	}

	// 2xx: swap the upstream task id (cgt-*) back to the gateway job id the
	// client presented. The upstream id must never leak (ADR-0017 §5).
	outBody, swapped := replaceTopLevelID(body, id)
	if !swapped {
		slog.Warn("video poll response id swap skipped (non-JSON or no id field)",
			"request_id", rc.RequestID, "job_id_hash", hash)
	}

	s.maybeBillVideoPoll(r.Context(), rc, id, hash, body)

	respkg.WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)
	w.Header().Set("X-Gateway-Content-Delivery", "direct-url")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
	w.WriteHeader(upstreamResp.StatusCode)
	_, _ = w.Write(outBody)
}

// maybeBillVideoPoll emits the terminal UsageEvent exactly once per job.
// Correctness ladder (Phase 1 decisions, ADR-0017 §6):
//   - extractor absent  → skip + warn (integration not wired yet)
//   - not terminal / not billable → skip silently
//   - Redis absent/down → skip + warn. Emitting without a reachable dedupe
//     claim risks double-charging on the next poll; Phase 1 prefers
//     under-billing (宁漏勿重).
//   - SETNX lost → another poll already billed; return response only.
func (s *Server) maybeBillVideoPoll(ctx context.Context, rc *model.RequestContext, id, hash string, upstreamBody []byte) {
	if s.videoUsageExtractor == nil {
		slog.Warn("video usage extractor not wired; terminal polls will not bill",
			"request_id", rc.RequestID, "job_id_hash", hash)
		return
	}
	extras, status, terminal, billable := s.videoUsageExtractor(upstreamBody)
	if !terminal || !billable {
		return
	}
	if s.videoJobRedis == nil {
		slog.Warn("video billing skipped: redis not configured (宁漏勿重)",
			"request_id", rc.RequestID, "job_id_hash", hash)
		return
	}
	acquired, err := videoRedisSetNX(ctx, s.videoJobRedis,
		"video:bill:"+hash, rc.RequestID, videoBillTTLSeconds)
	if err != nil {
		slog.Warn("video billing skipped: redis unavailable (宁漏勿重)",
			"request_id", rc.RequestID, "job_id_hash", hash, "error", err)
		return
	}
	if !acquired {
		return // already billed by an earlier terminal poll
	}
	if s.emitter == nil {
		slog.Warn("video billing claim acquired but no emitter configured",
			"request_id", rc.RequestID, "job_id_hash", hash)
		return
	}

	// Token counters stay zero — video bills by task extras, TokenSource
	// marks the metering scheme (same pattern as image_count, ADR-0013).
	rc.TokenSource = "video_task"
	for k, v := range extras {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			rc.SetTokenExtra(k, n)
		} else {
			rc.SetVendorExtra(k, v)
		}
	}
	rc.SetVendorExtra("video_operation", "poll")
	if status != "" {
		rc.SetVendorExtra("video_task_status", status)
	}
	s.emitter.EmitUsage(observe.BuildUsageEvent(rc))
	observe.LogStep(rc, "<==", "视频任务终态计费", "emit", map[string]any{
		"job_id_hash": hash,
		"status":      status,
	})
}

// writeVideoJobIDError maps jobid.DecodeAndVerify sentinel errors to the
// ADR-0017 failure matrix. Client-facing message stays uniform ("Invalid
// job id") for every 403 class so probes cannot distinguish malformed /
// bad-signature / unknown-kid / wrong-kind; logs carry the class.
func (s *Server) writeVideoJobIDError(w http.ResponseWriter, r *http.Request, rc *model.RequestContext, id string, err error) {
	status := http.StatusForbidden
	code := "invalid_job_id"
	message := "Invalid job id"
	if errors.Is(err, jobid.ErrExpired) {
		status = http.StatusGone
		code = "job_expired"
		message = "Job id has expired"
	}
	slog.Warn("video job id rejected",
		"request_id", rc.RequestID,
		"job_id_hash", jobid.Hash(id),
		"error", err)
	s.writeModelsError(w, r, rc, videoJobError(status, code, message))
}

// writeVideoAuthError mirrors handleModels' auth-failure handling: feed the
// brute-force detector for credential-invalid classes, honor upstream
// Retry-After on 429, and write the protocol-aware error envelope.
func (s *Server) writeVideoAuthError(w http.ResponseWriter, r *http.Request, rc *model.RequestContext, err error) {
	apiErr, ok := err.(*model.APIError)
	if !ok {
		respkg.WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)
		respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrInternal.WithRequestID(rc.RequestID))
		return
	}
	if s.abuseDetector != nil && auth.ShouldRecordAuthFailure(apiErr) {
		s.abuseDetector.RecordAuthFailureWithRequest(r.Context(), rc.ClientIP, rc.RequestID, rc.ClientRequestID, rc.KeyID)
	}
	if apiErr.HTTPStatus == http.StatusTooManyRequests && rc.UpstreamRetryAfterMs > 0 && apiErr.RetryAfter == 0 {
		cp := *apiErr
		cp.RetryAfter = int((rc.UpstreamRetryAfterMs + 999) / 1000)
		apiErr = &cp
	}
	respkg.WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)
	respkg.WriteProtocolErrorForPath(w, r.URL.Path, apiErr.WithRequestID(rc.RequestID))
}

// replaceTopLevelID rewrites the top-level "id" of a JSON object body to
// newID, preserving every other byte of the document as-is (RawMessage
// round-trip). Returns (body, false) unchanged when the body is not a JSON
// object or has no string "id".
func replaceTopLevelID(body []byte, newID string) ([]byte, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return body, false
	}
	if _, ok := obj["id"]; !ok {
		return body, false
	}
	encoded, err := json.Marshal(newID)
	if err != nil {
		return body, false
	}
	obj["id"] = encoded
	out, err := json.Marshal(obj)
	if err != nil {
		return body, false
	}
	return out, true
}
