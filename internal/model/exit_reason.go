package model

// ExitReason is the single categorical field that classifies the
// terminal state of a request. One request → one ExitReason; consumed
// by cold-path UsageEvent / RequestEvent SQL aggregation in
// control-server.
//
// Design ref: docs/2026-05-15-stream-lifecycle-and-exit-reason-design.md §3.
//
// Five top-level families (completed_* / rejected_* / upstream_* /
// stream_* / gateway_*); 25 sub-classes total. The values are stable
// strings — schema_contract_test locks them so renames trigger a
// pinned-vector failure across the control-server consumer.
type ExitReason string

const (
	// ── completed_* ── streaming or non-streaming completed naturally
	ExitCompletedNormal        ExitReason = "completed_normal"
	ExitCompletedLength        ExitReason = "completed_length"
	ExitCompletedToolCalls     ExitReason = "completed_tool_calls"
	ExitCompletedContentFilter ExitReason = "completed_content_filter"

	// ── rejected_* ── admission denied (no upstream call made)
	ExitRejectedBlocklist      ExitReason = "rejected_blocklist"
	ExitRejectedRateLimit      ExitReason = "rejected_rate_limit"
	ExitRejectedAuthInvalid    ExitReason = "rejected_auth_invalid"
	ExitRejectedPermission     ExitReason = "rejected_permission"
	ExitRejectedQuota          ExitReason = "rejected_quota"
	ExitRejectedNoRoute        ExitReason = "rejected_no_route"
	ExitRejectedDispatchBudget ExitReason = "rejected_dispatch_budget"

	// ── upstream_* ── upstream attempt(s) failed with no successful retry
	ExitUpstream5xx             ExitReason = "upstream_5xx"
	ExitUpstream4xx             ExitReason = "upstream_4xx"
	ExitUpstream429             ExitReason = "upstream_429"
	ExitUpstreamAuth            ExitReason = "upstream_auth"
	ExitUpstreamTimeout         ExitReason = "upstream_timeout"
	ExitUpstreamNetwork         ExitReason = "upstream_network"
	ExitUpstreamContextExceeded ExitReason = "upstream_context_exceeded"
	ExitUpstreamContentFilter   ExitReason = "upstream_content_filter"

	// ── stream_* ── failure occurred mid-stream (bytes already sent)
	ExitStreamMidProviderAbort  ExitReason = "stream_mid_provider_abort"
	ExitStreamMidClientAbort    ExitReason = "stream_mid_client_abort"
	ExitStreamMidTransformError ExitReason = "stream_mid_transform_error"

	// ── gateway_* ── gateway-internal failure
	ExitGatewayTransformError    ExitReason = "gateway_transform_error"
	ExitGatewayInternalError     ExitReason = "gateway_internal_error"
	ExitGatewayDeadlineExhausted ExitReason = "gateway_deadline_exhausted"

	// ── fallback sentinel ── derive function couldn't classify; metric
	// alerts on this and dashboards filter it out separately so it's
	// loud rather than silent.
	ExitUnknown ExitReason = "unknown"
)

// AllExitReasons is the closed set the schema_contract_test pins.
// Updating this list = updating the wire contract = control-server
// release coupling.
var AllExitReasons = []ExitReason{
	ExitCompletedNormal,
	ExitCompletedLength,
	ExitCompletedToolCalls,
	ExitCompletedContentFilter,
	ExitRejectedBlocklist,
	ExitRejectedRateLimit,
	ExitRejectedAuthInvalid,
	ExitRejectedPermission,
	ExitRejectedQuota,
	ExitRejectedNoRoute,
	ExitRejectedDispatchBudget,
	ExitUpstream5xx,
	ExitUpstream4xx,
	ExitUpstream429,
	ExitUpstreamAuth,
	ExitUpstreamTimeout,
	ExitUpstreamNetwork,
	ExitUpstreamContextExceeded,
	ExitUpstreamContentFilter,
	ExitStreamMidProviderAbort,
	ExitStreamMidClientAbort,
	ExitStreamMidTransformError,
	ExitGatewayTransformError,
	ExitGatewayInternalError,
	ExitGatewayDeadlineExhausted,
	ExitUnknown,
}

// DeriveExitReason computes the single ExitReason for a finalized
// RequestContext. Pure function; reads only rc fields and is safe to
// call from finalizer / event_builder.
//
// Precedence (most specific first):
//  1. Gateway-internal panics / deadline → gateway_*
//  2. Streaming mid-stream failures → stream_*
//  3. Admission rejections (no upstream attempt) → rejected_*
//  4. Upstream attempt result → upstream_* or completed_*
//
// M1 contract: callers must ensure DeriveExitReason is invoked AFTER all
// terminal fields are populated (FailureStage, FailureCode, StatusCode,
// FinishReason, StreamEndReason, DisconnectStage). Returning ExitUnknown
// is a real signal that the taxonomy missed a path — exit_reason_test
// enumerates the known scenarios to catch this in CI.
func DeriveExitReason(rc *RequestContext) ExitReason {
	if rc == nil {
		return ExitUnknown
	}
	// Layer 1 — gateway-internal failure trumps everything
	if rc.PanicValue != "" || rc.FailureType == "panic" {
		return ExitGatewayInternalError
	}
	if isDeadlineExhausted(rc) {
		return ExitGatewayDeadlineExhausted
	}
	// Layer 2 — mid-stream failures
	if rc.LifecycleState.At(LifecycleStreamingBody) || rc.DisconnectStage == "stream_mid" {
		switch rc.StreamEndReason {
		case StreamEndClientDisconnect:
			return ExitStreamMidClientAbort
		case StreamEndProviderError:
			return ExitStreamMidProviderAbort
		case StreamEndTransformError:
			return ExitStreamMidTransformError
		case StreamEndIdleTimeout, StreamEndHardTimeout:
			return ExitStreamMidProviderAbort
		case StreamEndParkedAfterFinish:
			// Upstream finished semantically; connection park is not a mid-stream abort.
			return completedReasonFromFinish(rc.FinishReason)
		case StreamEndNormal, StreamEndUsageFallback, "":
			return completedReasonFromFinish(rc.FinishReason)
		}
	}
	// Layer 3 — admission failures
	if reason, ok := rejectedReasonFromContext(rc); ok {
		return reason
	}
	// Layer 4 — successful upstream attempt
	if rc.FailureStage == "" && rc.StatusCode >= 200 && rc.StatusCode < 300 {
		return completedReasonFromFinish(rc.FinishReason)
	}
	// Layer 5 — upstream attempt failed
	return upstreamReasonFromStatus(rc)
}

func isDeadlineExhausted(rc *RequestContext) bool {
	if rc.FailureCode == "deadline_exhausted" || rc.FailureCode == "request_timeout" {
		return true
	}
	if rc.FailureType == "timeout" && rc.FailureStage == "flow_control" {
		return true
	}
	return false
}

func completedReasonFromFinish(finish string) ExitReason {
	switch finish {
	case "length":
		return ExitCompletedLength
	case "tool_calls":
		return ExitCompletedToolCalls
	case "content_filter":
		return ExitCompletedContentFilter
	case "stop", "":
		return ExitCompletedNormal
	}
	return ExitCompletedNormal
}

// rejectedReasonFromContext checks whether the request never reached a
// successful upstream attempt because admission denied it. Returns false
// for the "we did attempt upstream but it failed" path (the upstream_*
// layer handles that).
//
// Signals:
//   - FailureStage="ingress"|"auth"|"routing"|"flow_control"
//   - FailureCode from APIError.Code populated by the failed checker
func rejectedReasonFromContext(rc *RequestContext) (ExitReason, bool) {
	if rc.FailureStage == "" {
		return "", false
	}
	switch rc.FailureStage {
	case "ingress":
		switch rc.FailureCode {
		case "ip_blocked", "key_revoked", "abuse_blocked":
			return ExitRejectedBlocklist, true
		case "rate_limited", "platform_rate_limited", "ip_rate_limited":
			return ExitRejectedRateLimit, true
		}
		return ExitRejectedBlocklist, true
	case "auth":
		switch rc.FailureCode {
		case "invalid_key", "auth_invalid", "key_not_found", "key_validation_failed":
			return ExitRejectedAuthInvalid, true
		case "model_not_allowed", "ip_not_whitelisted", "expired",
			"suspended", "revoked", "guardrail_violation":
			return ExitRejectedPermission, true
		case "quota_exceeded", "balance_insufficient", "amount_reserve_failed",
			"allowance_denied":
			return ExitRejectedQuota, true
		case "rate_limited", "tenant_rate_limited", "key_rate_limited":
			return ExitRejectedRateLimit, true
		}
		return ExitRejectedAuthInvalid, true
	case "routing":
		return ExitRejectedNoRoute, true
	case "flow_control":
		if isDeadlineExhausted(rc) {
			return ExitGatewayDeadlineExhausted, true
		}
		return ExitRejectedDispatchBudget, true
	}
	return "", false
}

// upstreamReasonFromStatus picks the upstream_* sub-class based on the
// status code and supplementary signals on rc.
func upstreamReasonFromStatus(rc *RequestContext) ExitReason {
	switch {
	case rc.FailureCode == "context_length_exceeded":
		return ExitUpstreamContextExceeded
	case rc.FailureCode == "content_filter" || rc.FailureCode == "content_policy":
		return ExitUpstreamContentFilter
	case rc.StatusCode == 401 || rc.StatusCode == 403:
		return ExitUpstreamAuth
	case rc.StatusCode == 408 || rc.StatusCode == 504 ||
		rc.FailureType == "timeout":
		return ExitUpstreamTimeout
	case rc.StatusCode == 429:
		return ExitUpstream429
	case rc.StatusCode >= 500 && rc.StatusCode < 600:
		return ExitUpstream5xx
	case rc.StatusCode >= 400 && rc.StatusCode < 500:
		return ExitUpstream4xx
	case rc.StatusCode == 0 && rc.FailureStage == "dispatch":
		// No HTTP exchange happened — DNS / TLS / connect failed.
		return ExitUpstreamNetwork
	}
	return ExitUnknown
}
