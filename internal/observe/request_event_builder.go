package observe

import (
	"time"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/model"
)

func BuildRequestEvent(rc *model.RequestContext) *model.RequestEvent {
	if rc == nil {
		return nil
	}

	now := time.Now()
	finalFailure := rc.PanicValue != "" || rc.FailureDisconnect || rc.StatusCode >= 400
	status := "failure"
	if !finalFailure && rc.StatusCode >= 200 && rc.StatusCode < 400 {
		status = "success"
	}

	event := &model.RequestEvent{
		Version:    model.RequestEventVersion,
		EventType:  model.RequestEventType,
		EventID:    uuid.New().String(),
		RequestID:  rc.RequestID,
		OccurredAt: now,
		Base: model.RequestEventBase{
			ClientRequestID: rc.ClientRequestID,
			KeyID:           rc.KeyID,
			KeyType:         rc.KeyType,
			ParentKeyID:     rc.ParentKeyID,
			PolicyIDs:       cloneStringSlice(rc.PolicyIDs),
			AppName:         rc.AppName,
			SessionID:       rc.SessionID,
			EndUser:         rc.EndUser,
			RequesterIP:     rc.ClientIP,
			UserAgent:       rc.UserAgent,
			Labels:          cloneScopeLabels(rc),
		},
		Request: model.RequestEventRequest{
			Method:              rc.RequestMethod,
			APIPath:             rc.APIPath,
			CallType:            rc.CallType,
			InboundProtocol:     rc.InboundProtocol,
			ResponseContract:    rc.ResponseContract,
			Capability:          rc.Capability,
			RequestContract:     rc.RequestContract,
			RequestedModel:      requestedModel(rc),
			ServedModel:         rc.Model,
			ProviderID:          rc.ProviderID,
			UpstreamModel:       rc.UpstreamModel,
			UpstreamProtocol:    rc.UpstreamProtocol,
			ResolvedApiType:     rc.ExecutedApiType,
			AdapterBundle:       rc.ExecutedAdapterBundle,
			LegacyProtocol:      rc.ExecutedLegacyProtocol,
			UpstreamRequestID:   rc.UpstreamRequestID,
			UpstreamKeyID:       rc.UpstreamKeyID,
			UpstreamKeyAlias:    rc.UpstreamKeyAlias,
			CredentialSource:    rc.CredentialSource,
			DedicatedProviderID: rc.DedicatedProviderID,
			DecryptCacheHit:     dedicatedBoolPtr(rc, rc.DecryptCacheHit),
			DecryptError:        rc.DecryptError,
			FallbackToPool:      dedicatedBoolPtr(rc, rc.FallbackToPool),
			UpstreamStatus:      rc.UpstreamStatus,
			BodySize:            rc.BodySize,
			MessageCount:        rc.MessageCount,
			MaxTokens:           rc.MaxTokens,
			// P2-2 (2026-05-25, phase 1): observability only.
			// Default thresholds used here; publisher-tuned thresholds
			// will be wired in phase 2 alongside the per-class pool.
			LengthClass:        string(model.ClassifyRequestLength(rc.MaxTokens, model.LengthThresholds{})),
			IsStream:           rc.Stream,
			HasToolCalls:       rc.HasToolCalls,
			HasVision:          rc.HasVision,
			ModelParameters:    cloneAnyMap(rc.ModelParameters),
			RequestRequirement: cloneRequestRequirement(rc.RequestRequirement),
			Metadata:           cloneStringMap(rc.Metadata),
			Tags:               cloneStringSlice(rc.Tags),
			IdempotencyKey:     rc.IdempotencyKey,
			IsIdempotentReplay: rc.IsIdempotentReplay,
		},
		Usage: model.RequestEventUsage{
			// Audit Phase 4 (2026-05-24): RequestEventUsage no longer
			// carries QuotaSettlement / PolicyBindings (settlement is
			// authoritative on UsageEvent per §10.3), AuthCacheHit (audit
			// metadata moved to Attributes if needed), or UpstreamRetryAfterMs
			// (lives on Error only — internal double-write removed).
			// BUG-16 schema refactor (2026-05-21): token fields removed.
			// Tokens now live exclusively on UsageEvent (joined by
			// request_id). RequestEventUsage carries only request-LIFECYCLE
			// facts (status / finish_reason / disconnect / size / timing).
			Status:            status,
			StatusCode:        rc.StatusCode,
			FinishReason:      rc.FinishReason,
			DisconnectStage:   rc.DisconnectStage,
			ResponseSizeBytes: rc.ResponseSizeBytes,
			ResponsePath:      rc.ResponseTransformMode,
			PatchedFields:     cloneStringSlice(rc.ResponsePatchedFields),
			DroppedFields:     cloneStringSlice(rc.ResponseDroppedFields),
			TTFBMs:            rc.TTFBMs,
			StartedAt:         rc.StartTime.UnixNano(),
			EndedAt:           now.UnixNano(),
		},
		Decision: model.RequestEventDecision{
			Region:                          processRegionValue(),
			RoutingStrategy:                 rc.RoutingStrategy,
			RoutingReason:                   rc.RoutingReason,
			EffectiveProtocolStrategy:       rc.ProtocolStrategyTrace.EffectiveProtocolStrategy,
			EffectiveProtocolStrategySource: rc.ProtocolStrategyTrace.EffectiveProtocolStrategySource,
			EffectiveMaxAllowedLoss:         rc.ProtocolStrategyTrace.EffectiveMaxAllowedLoss,
			Bridge:                          rc.ProtocolStrategyTrace.Bridge,
			BridgeLossyTier:                 rc.ProtocolStrategyTrace.BridgeLossyTier,
			Degraded:                        rc.ProtocolStrategyTrace.Degraded,
			DegradationSource:               rc.ProtocolStrategyTrace.DegradationSource,
			ReasonCode:                      rc.ProtocolStrategyTrace.ReasonCode,
			ResolvedModel:                   rc.ResolvedModel,
			ModelResolution:                 rc.ModelResolution,
			AllowFallback:                   rc.AllowFallback,
			FallbackPolicySource:            rc.FallbackPolicy,
			IsFallback:                      rc.IsFallback,
			FallbackCount:                   rc.FallbackCount,
			FallbackReason:                  rc.FallbackReason,
			FallbackReasonChain:             append([]string(nil), rc.FallbackReasonChain...),
			ActualModel:                     rc.ActualModel,
			FallbackChain:                   append([]string(nil), rc.FallbackChain...),
			RerouteCount:                    rc.RerouteCount,
			RerouteChain:                    append([]string(nil), rc.RerouteChain...),
			PlansExhausted:                  rc.PlansExhausted,
			MatrixSkippedCount:              rc.MatrixSkippedCount,
			CBSkippedCount:                  rc.CBSkippedCount,
			PolicyGate:                      rc.PolicyGate.Clone(),
			ProviderGate:                    rc.ProviderGate.Clone(),
			MatchedPolicies:                 rc.MatchedPolicies.Summary(),
			Steps:                           append([]model.RequestEventDecisionStep(nil), rc.EventDecisionSteps...),
			Attempts:                        append([]model.RequestEventAttempt(nil), rc.EventAttempts...),
		},
		Alerts: append([]model.RequestEventAlert(nil), rc.EventAlerts...),
		Audit: model.RequestEventAudit{
			ProviderResponseHeaders: cloneStringMap(rc.ProviderResponseHeaders),
		},
		Trace: model.RequestEventTrace{
			IngressUs:     rc.Trace.IngressUs,
			AuthUs:        rc.Trace.AuthUs,
			RoutingUs:     rc.Trace.RoutingUs,
			FlowControlUs: rc.Trace.FlowControlUs,
			AdaptUs:       rc.Trace.AdaptUs,
			ForwardUs:     rc.Trace.ForwardUs,
			ResponseUs:    rc.Trace.ResponseUs,
			DispatchUs:    rc.Trace.DispatchUs,
		},
		RawBodyRefs:          append([]model.RawBodyRef(nil), rc.RawBodyRefs...),
		FieldDispositionRefs: cloneFieldDispositionRefs(rc.FieldDispositionRefs),
		FieldDispositions:    cloneFieldDispositionsWithRawBodyRefs(rc.FieldDispositions, rc.RawBodyRefs),
	}

	if rc.RoutePolicy != nil {
		event.Request.RoutePolicyStrategy = rc.RoutePolicy.Strategy
		event.Request.RoutePolicyProviders = cloneStringSlice(rc.RoutePolicy.PreferredProviders)
		event.Request.RoutePolicyAttempts = rc.RoutePolicy.MaxAttempts
		if rc.RoutePolicy.AllowFallback != nil {
			allowFallback := *rc.RoutePolicy.AllowFallback
			event.Request.RoutePolicyAllowFallback = &allowFallback
		}
		event.Request.RoutePolicyRequiredCapabilities = cloneStringSlice(rc.RoutePolicy.RequiredCapabilities)
		event.Request.RoutePolicyRequiredParams = cloneStringSlice(rc.RoutePolicy.RequiredParams)
		event.Request.RoutePolicyComplianceTags = cloneStringSlice(rc.RoutePolicy.ComplianceTags)
	}

	if finalFailure {
		// Audit Phase 4: Error subtree no longer mirrors gate results —
		// PolicyGate / ProviderGate / MatchedPolicies live on Decision.
		event.Error = &model.RequestEventError{
			Stage:                rc.FailureStage,
			ErrorSource:          rc.FailureErrorSource,
			Type:                 rc.FailureType,
			Code:                 rc.FailureCode,
			Message:              rc.FailureMessage,
			PanicValue:           rc.PanicValue,
			StackTrace:           rc.PanicStack,
			UpstreamStatusCode:   lastFailureAttemptStatusCode(rc),
			UpstreamRetryAfterMs: rc.UpstreamRetryAfterMs,
			UpstreamBody:         rc.UpstreamErrorBody,
			DisconnectDetected:   rc.FailureDisconnect,
			DisconnectReason:     rc.FailureReason,
			RejectAttrs:          cloneAnyMap(rc.FailureRejectAttrs),
		}
	}

	return event
}

func dedicatedBoolPtr(rc *model.RequestContext, value bool) *bool {
	if rc == nil || rc.CredentialSource != model.CredentialSourceDedicatedUpstream {
		return nil
	}
	v := value
	return &v
}

// lastFailureAttemptStatusCode returns the upstream-truthful status code
// for RequestEvent.Error.UpstreamStatusCode.
//
// BUG-8 (2026-05-21): rc.FailureUpstreamStatus is overwritten by
// multiple MarkFailure call sites — transport.go stamps the upstream's
// real 401, then responder.go later stamps the gateway's outbound 502
// from the translated APIError. The latest writer wins, so the field
// ended up reflecting the gateway's outbound code rather than the
// upstream's actual return — directly contradicting the field name
// (and contradicting EventAttempts[].StatusCode + ErrorEvent.StatusCode
// which both keep the true 401). Operators got confused, root-cause
// pointed the wrong way.
//
// Truth lives in EventAttempts — those are stamped once per real
// upstream call and never re-rewritten. Prefer the last failure
// attempt's StatusCode; fall back to rc.FailureUpstreamStatus only when
// no upstream attempt was made (routing-stage failures, planner errors,
// etc.) — that fallback case treats the field as "where the failure
// landed" rather than "upstream's return", which is what those code
// paths actually mean.
func lastFailureAttemptStatusCode(rc *model.RequestContext) int {
	if rc.FailureCode == model.CodeClientCancelled {
		// The attempt's 499 is synthesized by Gateway for a downstream
		// cancellation; no upstream response status exists.
		return 0
	}
	for i := len(rc.EventAttempts) - 1; i >= 0; i-- {
		a := rc.EventAttempts[i]
		if a.Status == "failure" && a.StatusCode > 0 {
			return a.StatusCode
		}
	}
	return rc.FailureUpstreamStatus
}

func BuildFormalOpsEvent(rc *model.RequestContext, source, operation, severity, message string, attrs map[string]any) *model.OpsEvent {
	event := &model.OpsEvent{
		Version:    model.OpsEventVersion,
		EventType:  model.OpsEventType,
		EventID:    uuid.New().String(),
		OccurredAt: time.Now(),
		Source:     source,
		Operation:  operation,
		Severity:   severity,
		Message:    message,
		Attributes: cloneAnyMap(attrs),
	}
	if rc != nil {
		event.ProviderID = rc.ProviderID
		// Audit Phase 6 (2026-05-24): OpsEvent.RequestID dropped. When a
		// platform event was triggered while servicing a specific request,
		// surface it via Attributes["request_id"] as weak correlation.
		if rc.RequestID != "" {
			if event.Attributes == nil {
				event.Attributes = map[string]any{}
			}
			event.Attributes["request_id"] = rc.RequestID
		}
		if len(rc.ScopeAttrs) > 0 || rc.TraceID != "" {
			event.Labels = cloneScopeLabels(rc)
		}
	}
	return event
}
