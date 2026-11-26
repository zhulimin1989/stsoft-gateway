package observe

import "github.com/tokenplatform/gateway/internal/model"

// RequestEventEmitter is the optional extension EventEmitter
// implementations declare when they accept full RequestEvents. EventEmitter
// itself only requires Usage/Error/Gateway; richer sinks expose this
// extension interface so callers can route events conditionally via type
// assertion (see MultiEventEmitter).
type RequestEventEmitter interface {
	EmitRequest(event *model.RequestEvent)
}

// OpsEventEmitter is the OpsEvent counterpart to RequestEventEmitter.
type OpsEventEmitter interface {
	EmitOps(event *model.OpsEvent)
}

type RawBodyEventEmitter interface {
	EmitRawBody(event *model.RawBodyEvent)
}

func EmitRequestEvent(emitter EventEmitter, event *model.RequestEvent) {
	if emitter == nil || event == nil {
		return
	}
	if target, ok := emitter.(RequestEventEmitter); ok {
		target.EmitRequest(event)
	}
}

func EmitOpsEvent(emitter EventEmitter, event *model.OpsEvent) {
	if emitter == nil || event == nil {
		return
	}
	if target, ok := emitter.(OpsEventEmitter); ok {
		target.EmitOps(event)
	}
}

func EmitRawBodyEvent(emitter EventEmitter, event *model.RawBodyEvent) {
	if emitter == nil || event == nil {
		return
	}
	if target, ok := emitter.(RawBodyEventEmitter); ok {
		target.EmitRawBody(event)
	}
}

func RecordDecision(rc *model.RequestContext, stage, component, result, detail string, priority model.EventPriority, attrs map[string]any) {
	if rc == nil {
		return
	}
	rc.AddDecisionStep(stage, component, decisionStepCode(stage, component), result, detail, priority, attrs)
}

func RecordAttempt(rc *model.RequestContext, plan model.AttemptPlan, attemptIndex int, result *model.UpstreamResult, endReason string) {
	if rc == nil {
		return
	}
	rc.AddAttempt(plan, attemptIndex, result, endReason)
}

func RecordAlert(rc *model.RequestContext, stage, typ, code, severity, message string, attrs map[string]any) {
	if rc == nil {
		return
	}
	rc.AddAlert(stage, typ, code, severity, message, attrs)
}
