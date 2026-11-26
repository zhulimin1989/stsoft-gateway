package response

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/jobid"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/tokencount"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// Responder handles Layer ⑥ response processing:
// extract usage → adapter parse → formatter convert → write headers → write body.
// Also writes idempotency cache if applicable.
// Design ref: 网关功能.md 六 — 响应处理层
type responderRuntime struct {
	disclosure       configsync.ResolvedDisclosure
	providerCodes    map[string]string
	responseFastPath bool
	rawBodyCapture   bool
	estimateOptions  tokencount.BoundedOptions
	// videoJobCodec wraps video_generation create response ids (ADR-0017);
	// nil = wrapping disabled, raw upstream id passes through with a warn.
	videoJobCodec *jobid.Codec
}

type Responder struct {
	adapters   *upstream.AdapterRegistry
	formatters *FormatterRegistry
	emitter    observe.EventEmitter
	rt         atomic.Pointer[responderRuntime]
}

// NewResponder creates a Responder with adapter and formatter registries.
// Defaults to anonymized disclosure (no provider info in responses) — call
// SetDisclosure to install a different mode.
func NewResponder(adapters *upstream.AdapterRegistry, formatters *FormatterRegistry) *Responder {
	r := &Responder{
		adapters:   adapters,
		formatters: formatters,
	}
	r.rt.Store(&responderRuntime{disclosure: configsync.AnonymizedDisclosure})
	return r
}

// SetDisclosure installs the resolved disclosure policy. Called from
// Dispatcher.SetDisclosurePolicy at startup and on every PlatformConfig
// hot reload. Hot-path code reads the runtime snapshot.
//
// Also mirrors into the package-level activeDisclosure (error_sanitize.go)
// so WriteProtocolError can sanitize error Messages without a Responder
// reference — keep both in lock-step or anonymized-mode customers will
// see leaky messages from paths that bypass the Responder (panic
// recovery, ingress decode-error, middleware-level rejects).
func (r *Responder) SetDisclosure(d configsync.ResolvedDisclosure) {
	r.updateRuntime(func(rt *responderRuntime) {
		rt.disclosure = d
	})
	SetActiveDisclosure(d)
}

// SetProviderCodes installs the provider UUID → code lookup table.
// Called from the config reload path with a copy of the current
// gw:providers Hash; passed map is taken over by the responder, the
// caller must not mutate it after this call.
func (r *Responder) SetProviderCodes(codes map[string]string) {
	r.updateRuntime(func(rt *responderRuntime) {
		rt.providerCodes = cloneStringMap(codes)
	})
}

// providerNameForMetadata returns the human-readable provider identifier
// for `metadata.provider_name` — the code (e.g. "openai") if known,
// otherwise the raw UUID as a last-resort fallback so something always
// shows up in debug mode.
func providerNameForMetadata(providerID string, providerCodes map[string]string) string {
	if providerID == "" {
		return ""
	}
	if code, ok := providerCodes[providerID]; ok && code != "" {
		return code
	}
	return providerID
}

// SetResponseFastPath toggles the same-protocol non-streaming response
// passthrough optimization. See the responseFastPath field doc for semantics.
// Wired on unconditionally at startup (the GATEWAY_DISPATCH_FAST_PATH global
// kill-switch was retired); per-response eligibility is the only gate.
func (r *Responder) SetResponseFastPath(enabled bool) {
	r.updateRuntime(func(rt *responderRuntime) {
		rt.responseFastPath = enabled
	})
}

func (r *Responder) SetRawBodyCapture(emitter observe.EventEmitter, enabled bool) {
	r.emitter = emitter
	r.updateRuntime(func(rt *responderRuntime) {
		rt.rawBodyCapture = enabled
	})
}

func (r *Responder) SetEstimateOptions(opts tokencount.BoundedOptions) {
	r.updateRuntime(func(rt *responderRuntime) {
		rt.estimateOptions = opts
	})
}

// canResponseFastPath returns true if a 2xx upstream response can be
// forwarded unchanged to the client. Mirrors the request-side eligibility
// check (same wire protocol, non-streamed, success status) without the
// model-name / forbidden-fields constraints — those only apply to inbound
// bodies; the upstream response is by construction valid for the upstream
// protocol, and same-wire upstream → inbound carries it through faithfully.
func (r *Responder) canResponseFastPath(rc *model.RequestContext, result *model.UpstreamResult, upstreamProtocolKey string) bool {
	if !r.runtime().responseFastPath {
		return false
	}
	if rc == nil || result == nil {
		return false
	}
	if result.StatusCode < 200 || result.StatusCode >= 400 {
		return false // only success path is eligible
	}
	if rc.InboundProtocol == "" || upstreamProtocolKey == "" {
		return false
	}
	upstreamProtocol := upstreamProtocolKey
	if upstreamProtocol == bindingspec.OutboundGemini {
		// Symmetrical to the request-side exclusion: Gemini's response shape
		// has fields that need normalization (e.g. promptTokenCount field
		// names) that downstream callers expect to be in the OpenAI form.
		return false
	}
	if upstreamProtocol == bindingspec.OutboundCohereV2 {
		// Cohere v2's response wire shape (tokens.input_tokens /
		// output_tokens nested + billed_units fallback) isn't recognized
		// by usage_extractor.go's usageData struct. Fast-path would
		// silently drop to ApplyByteEstimateFallback ("estimated"
		// TokenSource) and lose the provider-truthful token counts.
		// Force the adapter path (chat/cohere_v2.go ParseResponse)
		// which knows the shape. G3 (2026-05-22). Today this case is
		// also caught implicitly by SameWireProtocol (no inbound
		// protocol == cohere_v2), but making the disable explicit
		// hardens the contract against a future cohere inbound
		// endpoint flipping the implicit guard.
		return false
	}
	return bindingspec.SameWireProtocol(rc.InboundProtocol, upstreamProtocol)
}

func recordResponseFormatDisposition(rc *model.RequestContext, contract, upstreamProtocolKey string) {
	if rc == nil {
		return
	}
	protocolFrom := upstreamProtocolKey
	protocolTo := rc.InboundProtocol
	if protocolTo == "" {
		protocolTo = contract
	}
	action := model.FieldActionTranslated
	if bindingspec.SameWireProtocol(protocolTo, protocolFrom) {
		action = model.FieldActionNormalized
	}
	rc.RecordFieldDisposition(model.FieldDisposition{
		Direction:    model.FieldDirectionResponse,
		FieldPath:    "$",
		Action:       action,
		Reason:       "response_format",
		SourceStage:  "standard_response",
		TargetStage:  "client_response",
		ProtocolFrom: protocolFrom,
		ProtocolTo:   protocolTo,
		ProviderID:   rc.ProviderID,
		Feature:      contract,
		RawBodyKind:  "client_response",
	})
}

func (r *Responder) runtime() *responderRuntime {
	if r == nil {
		return &responderRuntime{disclosure: configsync.AnonymizedDisclosure}
	}
	if rt := r.rt.Load(); rt != nil {
		return rt
	}
	return &responderRuntime{disclosure: configsync.AnonymizedDisclosure}
}

func (r *Responder) updateRuntime(mutate func(*responderRuntime)) {
	if r == nil || mutate == nil {
		return
	}
	current := r.runtime()
	next := &responderRuntime{
		disclosure:       current.disclosure,
		providerCodes:    cloneStringMap(current.providerCodes),
		responseFastPath: current.responseFastPath,
		rawBodyCapture:   current.rawBodyCapture,
		estimateOptions:  current.estimateOptions,
		videoJobCodec:    current.videoJobCodec,
	}
	mutate(next)
	r.rt.Store(next)
}

// WriteResult processes a successful upstream result:
// extracts usage, converts through adapter→formatter chain, writes to client.
func (r *Responder) WriteResult(w http.ResponseWriter, rc *model.RequestContext, result *model.UpstreamResult) {
	rt := r.runtime()
	if result == nil {
		return
	}
	// Executor records the attempt before response adapters inspect a
	// non-streaming body. Finalize on every exit so IDs learned here are
	// attached to the final real attempt as well as request-level events.
	defer rc.FinalizeLastAttemptIdentity()
	observe.LogStep(rc, "==>", "处理上游响应", "start", map[string]any{
		"status":   result.StatusCode,
		"streamed": result.Streamed,
	})

	// Streaming responses are already written to w by transport — only set status.
	if result.Streamed {
		rc.StatusCode = result.StatusCode
		observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
			"status":      rc.StatusCode,
			"write_mode":  "stream",
			"streamed":    true,
			"content_len": rc.ResponseSizeBytes,
		})
		return
	}

	rc.StatusCode = result.StatusCode
	if result.StatusCode >= 200 && result.StatusCode < 400 && len(result.Body) > 0 {
		captureTopLevelResponseID(result.Body, rc)
	}

	if len(result.Body) == 0 {
		if result.StatusCode >= 400 {
			if model.IsClientCancellationResult(result) {
				// Transport and executor already classified the raw cause on rc.
				// Keep that context.Canceled evidence intact and only format the
				// protocol-specific downstream envelope here.
				if rc.FailureCode != model.CodeClientCancelled {
					rc.MarkFailure("client", "client_error", model.CodeClientCancelled, result.Error.Error(), model.StatusClientClosedRequest)
				}
				rc.StatusCode = model.StatusClientClosedRequest
				apiErr := model.ErrClientCancelled.WithRequestID(rc.RequestID)
				WriteResponseHeaders(w, rc, rt.disclosure)
				WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
				apiErr.Metadata = BuildErrorMetadata(rc, result, rt.disclosure, func(id string) string {
					return providerNameForMetadata(id, rt.providerCodes)
				})
				r.writeProtocolErrorCaptured(w, rc, rc.ResponseContract, apiErr)
				observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(apiErr.HTTPStatus), map[string]any{
					"status":     apiErr.HTTPStatus,
					"write_mode": "protocol_error",
					"error_code": apiErr.Code,
				})
				return
			}
			var localAPIError *model.APIError
			if errors.As(result.Error, &localAPIError) {
				apiErr := localAPIError.WithRequestID(rc.RequestID)
				rc.MarkFailure("response", apiErr.Type, apiErr.Code, apiErr.Message, apiErr.HTTPStatus)
				WriteResponseHeaders(w, rc, rt.disclosure)
				WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
				apiErr.Metadata = BuildErrorMetadata(rc, result, rt.disclosure, func(id string) string {
					return providerNameForMetadata(id, rt.providerCodes)
				})
				r.writeProtocolErrorCaptured(w, rc, rc.ResponseContract, apiErr)
				observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
					"status":     rc.StatusCode,
					"write_mode": "protocol_error",
				})
				return
			}
			// No body from upstream (connection failure, timeout, etc.).
			// Generate a structured error so the client gets useful information.
			msg := "upstream returned " + http.StatusText(result.StatusCode)
			rawUpstreamMsg := ""
			if result.Error != nil {
				rawUpstreamMsg = result.Error.Error()
				msg = rawUpstreamMsg
			}
			// In anonymized mode, the customer-facing message must not
			// leak upstream URL / IP. Go's net/http error format is
			// `Post "http://18.141.210.162:3000/...": context deadline
			// exceeded`, which betrays the supply chain. Replace with a
			// stable phrasing keyed on the original error class. The raw
			// message is still recorded internally on rc.FailureMessage
			// for SRE / portal request inspector access.
			if !rt.disclosure.ExposeUpstreamRawBody {
				msg = anonymizeUpstreamErrorMessage(rawUpstreamMsg, result.StatusCode)
			}
			// rc carries the original (un-anonymized) message for
			// telemetry and the request inspector. Customer response
			// uses the anonymized form via msg.
			internalMsg := rawUpstreamMsg
			if internalMsg == "" {
				internalMsg = "upstream returned " + http.StatusText(result.StatusCode)
			}
			// EX-14 (probe-021, 2026-05-23): empty body covers three
			// failure modes that ops need to distinguish:
			//   - 504 → upstream missed deadline (`upstream_timeout`)
			//   - 502 → connection refused / dropped / DNS fail
			//     (`upstream_unreachable`)
			//   - other 4xx/5xx with empty body → genuinely "got a status
			//     but no body" (`empty_error_body`, original meaning)
			// Previously every case fell into `empty_error_body`, masking
			// the high-signal timeout/network class and pointing
			// runbooks at the wrong place. The status code is the
			// already-classified signal here (transport.go sets 504 on
			// net.Error.Timeout() or context.DeadlineExceeded, 502 on
			// upstream send-side TCP error).
			emptyBodyCode := "empty_error_body"
			switch result.StatusCode {
			case http.StatusGatewayTimeout:
				emptyBodyCode = "upstream_timeout"
			case http.StatusBadGateway:
				emptyBodyCode = "upstream_unreachable"
			}
			rc.MarkFailure("response", "upstream_error", emptyBodyCode, internalMsg, result.StatusCode)
			WriteResponseHeaders(w, rc, rt.disclosure)
			WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
			emptyErr := &model.APIError{
				HTTPStatus: result.StatusCode,
				Type:       "server_error",
				Code:       "upstream_error",
				Message:    msg,
				RequestID:  rc.RequestID,
			}
			emptyErr.Metadata = BuildErrorMetadata(rc, result, rt.disclosure, func(id string) string {
				return providerNameForMetadata(id, rt.providerCodes)
			})
			r.writeProtocolErrorCaptured(w, rc, rc.ResponseContract, emptyErr)
			observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
				"status":     rc.StatusCode,
				"write_mode": "protocol_error",
			})
		}
		return
	}

	if result.StatusCode >= 400 {
		rc.UpstreamRetryAfterMs = result.RetryAfterMs
		apiErr := BuildProtocolAwareUpstreamErrorWithDisclosure(rc, result, rt.disclosure)
		rc.MarkFailure("response", apiErr.Type, apiErr.Code, apiErr.Message, apiErr.HTTPStatus)
		// Store upstream body BEFORE building metadata so the rc-based
		// path in BuildErrorMetadata sees the truncated form.
		if len(result.Body) > 0 {
			body := string(result.Body)
			if len(body) > 512 {
				body = body[:512] + "…"
			}
			rc.UpstreamErrorBody = body
		}
		apiErr.Metadata = BuildErrorMetadata(rc, result, rt.disclosure, func(id string) string {
			return providerNameForMetadata(id, rt.providerCodes)
		})
		WriteResponseHeaders(w, rc, rt.disclosure)
		WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
		r.writeProtocolErrorCaptured(w, rc, rc.ResponseContract, apiErr)
		if rc.ResponseSizeBytes == 0 {
			rc.ResponseSizeBytes = len(result.Body)
		}
		observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
			"status":         rc.StatusCode,
			"write_mode":     "upstream_error",
			"response_bytes": rc.ResponseSizeBytes,
		})
		return
	}

	// ADR-0017: video_generation create responses must never expose the
	// upstream task id — swap the top-level "id" for a gateway job id
	// BEFORE branching into any write mode (fast path / adapter chain /
	// passthrough), so every mode ships the wrapped body. Only 2xx bodies
	// reach this point (>=400 returned above), and video create responses
	// are buffered JSON (result.Streamed returned earlier).
	if rc.Capability == model.CapabilityVideoGeneration {
		r.wrapVideoCreateResult(rc, result, rt)
	}

	if rc.ResponseContract == model.ResponseContractRerank {
		r.writeRerankResult(w, rc, result, rt)
		return
	}

	// /v1/messages/count_tokens passthrough: the upstream response is
	// `{"input_tokens": N}` — gateway has nothing to transform here. The
	// chat-adapter ParseResponse would silently produce an empty
	// StandardResponse and the formatter would write empty
	// choices[]. Short-circuit to raw passthrough.
	if rc.ResponseContract == model.ResponseContractCountTokens {
		rc.ResponseTransformMode = "passthrough_count_tokens"
		WriteResponseHeaders(w, rc, rt.disclosure)
		WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
		WriteGatewayDiagnosticHeaders(w, rc, rt.disclosure.ExposeUpstreamStatus)
		// 非流响应 Content-Type 永远 application/json — 不透传上游 Header,
		// 防 Zhipu / 第三方代理错误标 text/event-stream 传染给客户端 (2026-05-22).
		// 流式响应在 result.Streamed=true 早就 return,不会走到这条路径.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(result.StatusCode)
		_, _ = w.Write(result.Body)
		if rt.rawBodyCapture {
			observe.EmitClientResponseRawBody(r.emitter, rc, result.StatusCode, "application/json", result.Body)
		}
		rc.ResponseSizeBytes = len(result.Body)
		observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
			"status":         rc.StatusCode,
			"write_mode":     "passthrough_count_tokens",
			"response_bytes": rc.ResponseSizeBytes,
		})
		return
	}

	// Try adapter → formatter chain. The response-side bundle must come from
	// the executed attempt's outbound protocol, not from provider_id or legacy
	// api_type hints; otherwise compatible providers can be formatted as the
	// wrong wire protocol.
	transformAttempted := false
	upstreamProtocolKey := rc.ExecutedOutboundProtocol
	if upstreamProtocolKey == "" {
		upstreamProtocolKey = rc.ProviderID
	}
	if shouldApplyResponseBridgeGate(rc) && rc.InboundProtocol != "" && rc.ExecutedOutboundProtocol != "" {
		policy := ResponseTransformPolicy{
			InboundProtocol:  rc.InboundProtocol,
			OutboundProtocol: rc.ExecutedOutboundProtocol,
			BridgeKind:       rc.ExecutedBridge,
		}
		if reason := policy.RejectReason(); reason != "" {
			rc.ResponseTransformMode = "transform_rejected"
			if rc.FailureRejectAttrs == nil {
				rc.FailureRejectAttrs = make(map[string]any, 4)
			}
			rc.FailureRejectAttrs["response_transform_reject_reason"] = reason
			rc.FailureRejectAttrs["response_transform_inbound_protocol"] = rc.InboundProtocol
			rc.FailureRejectAttrs["response_transform_upstream_protocol"] = rc.ExecutedOutboundProtocol
			rc.FailureRejectAttrs["response_transform_bridge"] = rc.ExecutedBridge
			apiErr := model.ErrResponseTransformFailed.WithMetadata(map[string]any{
				"reason":            reason,
				"inbound_protocol":  rc.InboundProtocol,
				"outbound_protocol": rc.ExecutedOutboundProtocol,
				"bridge":            rc.ExecutedBridge,
			})
			r.WriteError(w, rc, apiErr, "response")
			return
		}
	}
	if r.adapters != nil && r.formatters != nil {
		// Response fast path: same-wire-protocol 2xx → forward raw body
		// without ParseResponse → FormatResponse roundtrip. ExtractUsage
		// runs to populate token counts for billing. Loses session-affinity
		// response_id capture and FinishReason; those are observability-only
		// for the protocols this path serves (OpenAI / Anthropic chat).
		if r.canResponseFastPath(rc, result, upstreamProtocolKey) {
			rc.ResponseTransformMode = "fast_path"
			ExtractUsageWithOptions(result.Body, rc, rt.estimateOptions)
			if rc.ActualModel == "" {
				rc.ActualModel = rc.Model
			}
			bodyToWrite := result.Body
			patch := r.patchFastPathContract(rc, result.Body, upstreamProtocolKey, rt)
			if patch.Attempted {
				if patch.Failed {
					rc.ResponseTransformMode = "contract_patch_failed_raw_passthrough"
					slog.Warn("response contract patch failed; preserving raw fast-path body",
						"request_id", rc.RequestID,
						"client_request_id", rc.ClientRequestID,
						"key_id", rc.KeyID,
						"provider_id", rc.ProviderID,
						"upstream_protocol", upstreamProtocolKey,
						"error", patch.Err)
				} else if len(patch.Fields) > 0 {
					rc.ResponseTransformMode = "contract_patch"
					bodyToWrite = patch.Body
					rc.ResponsePatchedFields = append(rc.ResponsePatchedFields[:0], patch.Fields...)
				}
			}
			WriteResponseHeaders(w, rc, rt.disclosure)
			WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
			WriteActualModelHeader(w, rc, rt.disclosure.ExposeActualModel)
			WriteGatewayDiagnosticHeaders(w, rc, rt.disclosure.ExposeUpstreamStatus)
			// Fast path 非流响应 Content-Type 永远 application/json,见上面
			// passthrough_count_tokens 注释 (2026-05-22 Zhipu / 代理 bug 修复).
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(result.StatusCode)
			// Apply disclosure filter to the body before write — strips
			// system_fingerprint and rewrites model field per policy.
			// In passthrough preset (debug/transparent) this is a no-op
			// short-circuit. In anonymized mode this is the only place
			// the leak can be plugged for fast-path responses.
			filteredBody := FilterJSONResponseBody(bodyToWrite, rc, rt.disclosure)
			w.Write(filteredBody) //nolint:errcheck
			if rt.rawBodyCapture {
				observe.EmitClientResponseRawBody(r.emitter, rc, result.StatusCode, "application/json", filteredBody)
			}
			if rc.IdempotencyKey != "" {
				rc.ResponseBody = filteredBody
			}
			rc.ResponseSizeBytes = len(filteredBody)
			observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
				"status":         rc.StatusCode,
				"write_mode":     "fast_path",
				"response_bytes": rc.ResponseSizeBytes,
			})
			return
		}

		// Compatible/Emulated /v1/responses inbound parses via the provider's
		// standard response adapter into StandardResponse, then the configured
		// Responses formatter re-shapes it into a Responses envelope. Native
		// passthrough short-circuits above via the fast-path response.
		// Same binding-aware lookup as upstreamProtocolKey above.
		respAdapter := r.adapters.ResolveResponseAdapterForPlan(model.AttemptPlan{
			ProviderID:   rc.ProviderID,
			OutboundSpec: executedOutboundSpec(rc),
		})
		if respAdapter != nil {
			transformAttempted = true
			rc.ResponseTransformMode = "adapter_transform"
			stdResp, err := respAdapter.ParseResponse(result.Body)
			if err == nil && stdResp != nil {
				stdResp.Usage.Normalize()
				// task #103: capture upstream response id so the dispatch layer
				// can write Responses session affinity after WriteResult succeeds.
				if stdResp.ID != "" {
					rc.ResponseID = stdResp.ID
				}
				// Extract token usage from the normalized StandardResponse — this handles all
				// provider formats correctly (Anthropic input_tokens, Gemini promptTokenCount, etc.)
				// ExtractUsage(raw body) only understands OpenAI prompt_tokens/completion_tokens
				// and would return zero for Anthropic/Gemini, causing quota to roll back.
				applyUsageToRequestContext(rc, stdResp.Usage)
				// backlog #1: when upstream returns usage={0,0,0} (or omits it),
				// HasValues() above is false → applyUsageToRequestContext returns
				// early, leaving rc.TotalTokens=0. The downstream consumer then
				// short-circuits its deduction (input==output==0 → skip), giving
				// the customer a free request. Run the byte/4 fallback
				// (internal/tokencount) so the consumer always sees non-zero
				// counts when provider usage is missing or zero.
				if rc.TotalTokens == 0 && (rc.ProviderUsage == nil || !rc.ProviderUsage.IsCompleteAndValid()) {
					ApplyTokenizerFallbackWithOptions(context.Background(), rc, rc.Std, stdResp, result.Body, rt.estimateOptions)
				}
				if len(stdResp.Choices) > 0 && stdResp.Choices[0].FinishReason != "" && rc.FinishReason == "" {
					rc.FinishReason = stdResp.Choices[0].FinishReason
				}
				contract := rc.ResponseContract
				if contract == "" {
					contract = rc.InboundProtocol
				}
				formatter := r.formatters.Get(contract)
				if formatter != nil {
					formatted, err := formatter.FormatResponse(stdResp)
					if err == nil {
						recordResponseFormatDisposition(rc, contract, upstreamProtocolKey)
						WriteResponseHeaders(w, rc, rt.disclosure)
						WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
						WriteActualModelHeader(w, rc, rt.disclosure.ExposeActualModel)
						WriteGatewayDiagnosticHeaders(w, rc, rt.disclosure.ExposeUpstreamStatus)
						w.Header().Set("Content-Type", formatter.ContentType())
						w.WriteHeader(result.StatusCode)
						// Apply disclosure filter (system_fingerprint strip,
						// model field rewrite) before _gateway meta injection
						// so the meta sees the final body shape and the
						// stripped fields don't leak under any path.
						filtered := FilterJSONResponseBody(formatted, rc, rt.disclosure)
						// Record body only when needed for idempotency or raw capture.
						needRecordBody := rc.IdempotencyKey != "" || rt.rawBodyCapture
						rw := newResponseRecorder(w, needRecordBody)
						writeBodyWithGatewayMeta(rw, filtered, rc, rt.disclosure)
						if rt.rawBodyCapture {
							observe.EmitClientResponseRawBody(r.emitter, rc, result.StatusCode, formatter.ContentType(), rw.buf)
						}
						if rc.IdempotencyKey != "" {
							rc.ResponseBody = rw.buf
						}
						rc.ResponseSizeBytes = rw.n
						observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
							"status":         rc.StatusCode,
							"write_mode":     "formatted",
							"response_bytes": rc.ResponseSizeBytes,
							"content_type":   formatter.ContentType(),
						})
						return
					}
				}
			}
			slog.Warn("response formatting failed, passing through raw body",
				"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID)
		}
	}

	// Protocol contract guard: if a cross-protocol routing tried to
	// transform and failed, the raw upstream body is in the wrong wire
	// shape for the client. Return a structured 502 instead of silently
	// forwarding the wrong format. Same-protocol routings can fall
	// through — the raw body already matches the client's expectations.
	if transformAttempted && !inboundMatchesUpstream(rc.InboundProtocol, upstreamProtocolKey) {
		rc.ResponseTransformMode = "transform_fallback"
		if rc.StreamEndReason == "" {
			rc.StreamEndReason = model.StreamEndTransformError
		}
		slog.Warn("cross-protocol response transform failed, returning 502",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"inbound", rc.InboundProtocol,
			"provider", rc.ProviderID,
			"upstream_protocol", upstreamProtocolKey,
		)
		// Push transform-failure evidence into rc.FailureRejectAttrs so the
		// RequestEvent error block carries enough to answer "which
		// inbound/upstream protocol pair couldn't be translated" without
		// joining ProcessEvent / decision steps.
		if rc.FailureRejectAttrs == nil {
			rc.FailureRejectAttrs = make(map[string]any, 4)
		}
		rc.FailureRejectAttrs["response_transform_mode"] = "transform_fallback"
		rc.FailureRejectAttrs["response_transform_inbound_protocol"] = rc.InboundProtocol
		rc.FailureRejectAttrs["response_transform_upstream_protocol"] = upstreamProtocolKey
		rc.FailureRejectAttrs["response_transform_provider_id"] = rc.ProviderID
		r.WriteError(w, rc, model.ErrResponseTransformFailed, "response")
		return
	}

	// Passthrough: no adapter/formatter, or formatting failed.
	// Raw body is OpenAI-compatible, so ExtractUsage works here.
	// Only extract usage on success — error bodies produce spurious byte-based estimates.
	if rc.ResponseTransformMode == "" {
		if result.StatusCode >= 400 {
			rc.ResponseTransformMode = "passthrough_error"
		} else {
			rc.ResponseTransformMode = "passthrough"
		}
	}
	if result.StatusCode < 400 {
		ExtractUsageWithOptions(result.Body, rc, rt.estimateOptions)
		// Same-protocol passthrough means the upstream's logical model is
		// what served the request. Set ActualModel here so the header /
		// _gateway metadata reflect the truth on this code path too.
		if rc.ActualModel == "" {
			rc.ActualModel = rc.Model
		}
	}
	WriteResponseHeaders(w, rc, rt.disclosure)
	WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
	WriteActualModelHeader(w, rc, rt.disclosure.ExposeActualModel)
	// 最终 passthrough 非流响应 Content-Type 永远 application/json,见上面
	// passthrough_count_tokens 注释 (2026-05-22 Zhipu / 代理 bug 修复).
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(result.StatusCode)
	// Final passthrough write (transform-failed fallback or non-JSON
	// content). Apply disclosure filter so the same anonymized
	// guarantees hold even on this path.
	finalBody := FilterJSONResponseBody(result.Body, rc, rt.disclosure)
	w.Write(finalBody) //nolint:errcheck
	if rt.rawBodyCapture {
		observe.EmitClientResponseRawBody(r.emitter, rc, result.StatusCode, "application/json", finalBody)
	}
	if rc.IdempotencyKey != "" {
		// Cache the FILTERED body, not the raw upstream body. Replays
		// must apply the same disclosure guarantees the first response
		// did; caching result.Body would leak provider/model/
		// system_fingerprint on the second hit. See GW-1.
		rc.ResponseBody = finalBody
	}
	rc.ResponseSizeBytes = len(finalBody)
	observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
		"status":         rc.StatusCode,
		"write_mode":     "passthrough",
		"response_bytes": rc.ResponseSizeBytes,
	})
}

// captureTopLevelResponseID extracts the common top-level response object ID
// before the fast path can bypass ParseResponse. Decoding into a one-field
// envelope avoids materializing prompts/content/tool payloads. Adapter parsing
// later remains authoritative and may replace this value with its normalized
// StandardResponse.ID.
func captureTopLevelResponseID(body []byte, rc *model.RequestContext) {
	if rc == nil || len(body) == 0 {
		return
	}
	var envelope struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.ID != "" {
		rc.ResponseID = envelope.ID
	}
}

func shouldApplyResponseBridgeGate(rc *model.RequestContext) bool {
	if rc == nil {
		return false
	}
	if rc.Capability != "" && rc.Capability != model.CapabilityChat {
		return false
	}
	switch rc.ResponseContract {
	case model.ResponseContractEmbeddings, model.ResponseContractRerank, model.ResponseContractCountTokens:
		return false
	default:
		return true
	}
}

func (r *Responder) writeRerankResult(w http.ResponseWriter, rc *model.RequestContext, result *model.UpstreamResult, rt *responderRuntime) {
	if r.adapters == nil {
		r.WriteError(w, rc, model.ErrResponseTransformFailed, "response")
		return
	}
	adapter := r.adapters.ResolveRerankAdapterForPlan(model.AttemptPlan{
		ProviderID:   rc.ProviderID,
		OutboundSpec: executedOutboundSpec(rc),
	})
	if adapter == nil {
		slog.Warn("rerank response transform failed: no adapter",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"provider_id", rc.ProviderID,
			"upstream_protocol", rc.ExecutedOutboundProtocol,
		)
		r.WriteError(w, rc, model.ErrResponseTransformFailed, "response")
		return
	}
	parsed, err := adapter.ParseRerankResponse(result.Body)
	if err != nil {
		slog.Warn("rerank response transform failed",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"provider_id", rc.ProviderID,
			"upstream_protocol", rc.ExecutedOutboundProtocol,
			"error", err,
		)
		r.WriteError(w, rc, model.ErrResponseTransformFailed, "response")
		return
	}
	if parsed.Model == "" {
		parsed.Model = rc.Model
	}
	applyRerankUsageToRequestContext(rc, parsed.Usage)
	body, err := json.Marshal(parsed)
	if err != nil {
		r.WriteError(w, rc, model.ErrResponseTransformFailed, "response")
		return
	}

	rc.ResponseTransformMode = "rerank_transform"
	WriteResponseHeaders(w, rc, rt.disclosure)
	WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
	WriteActualModelHeader(w, rc, rt.disclosure.ExposeActualModel)
	WriteGatewayDiagnosticHeaders(w, rc, rt.disclosure.ExposeUpstreamStatus)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(result.StatusCode)
	filtered := FilterJSONResponseBody(body, rc, rt.disclosure)
	w.Write(filtered) //nolint:errcheck
	if rt.rawBodyCapture {
		observe.EmitClientResponseRawBody(r.emitter, rc, result.StatusCode, "application/json", filtered)
	}
	if rc.IdempotencyKey != "" {
		rc.ResponseBody = filtered
	}
	rc.ResponseSizeBytes = len(filtered)
	observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(result.StatusCode), map[string]any{
		"status":         rc.StatusCode,
		"write_mode":     "rerank_transform",
		"response_bytes": rc.ResponseSizeBytes,
	})
}

// inboundMatchesUpstream reports whether the inbound client protocol uses
// the same wire body shape as the upstream provider's protocol. When true,
// a raw upstream body is structurally compatible with what the client
// expects and the gateway can fall back to passthrough on transform
// failure. When false, raw passthrough would violate the protocol contract.
//
// The wire-compatibility mapping is owned by bindingspec so this package does
// not carry a parallel switch list that drifts whenever a protocol is added.
func inboundMatchesUpstream(inboundProtocol, upstreamProtocol string) bool {
	return bindingspec.SameWireProtocol(inboundProtocol, upstreamProtocol)
}

// WriteError writes a structured error response to the client. The stage
// parameter tells MarkFailure where in the pipeline the error originated
// (e.g. "routing" / "auth" / "dispatch" / "upstream" / "response" /
// "panic") so downstream ErrorEvent.fail_stage reflects the truth.
// Passing "" defaults to "response" to preserve legacy behaviour for
// callers that haven't been audited yet.
//
// Bug fix 2026-05-22: previously hardcoded stage="response" regardless
// of caller, which mis-labeled routing-stage errors like model_not_found
// (production ErrorEvent showed fail_stage="response" + latency_ms=1,
// directly contradicting the actual rejection point).
func (r *Responder) WriteError(w http.ResponseWriter, rc *model.RequestContext, apiErr *model.APIError, stage string) {
	rt := r.runtime()
	contract := model.ResponseContractChatCompletions
	if stage == "" {
		stage = "response"
	}
	if rc != nil {
		rc.StatusCode = apiErr.HTTPStatus
		rc.MarkFailure(stage, apiErr.Type, apiErr.Code, apiErr.Message, apiErr.HTTPStatus)
		if apiErr.HTTPStatus == http.StatusTooManyRequests && rc.UpstreamRetryAfterMs > 0 && apiErr.RetryAfter == 0 {
			copy := *apiErr
			copy.RetryAfter = int(retryAfterSecondsFromMs(rc.UpstreamRetryAfterMs))
			apiErr = &copy
		}
		WriteResponseHeaders(w, rc, rt.disclosure)
		WriteProviderHeader(w, rc.ProviderID, rt.disclosure.ExposeProviderName)
		if rc.ResponseContract != "" {
			contract = rc.ResponseContract
		}
	}
	r.writeProtocolErrorCaptured(w, rc, contract, apiErr)
	observe.LogStep(rc, "<==", "响应已写回客户端", responseWriteResult(apiErr.HTTPStatus), map[string]any{
		"status":     apiErr.HTTPStatus,
		"write_mode": "protocol_error",
		"error_code": apiErr.Code,
	})
}

func (r *Responder) writeProtocolErrorCaptured(w http.ResponseWriter, rc *model.RequestContext, contract string, apiErr *model.APIError) {
	rt := r.runtime()
	if rc == nil || !rt.rawBodyCapture {
		WriteProtocolError(w, contract, apiErr)
		return
	}
	cw := &protocolErrorCaptureWriter{ResponseWriter: w}
	WriteProtocolError(cw, contract, apiErr)
	contentType := cw.Header().Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	statusCode := cw.statusCode
	if statusCode == 0 && apiErr != nil {
		statusCode = apiErr.HTTPStatus
	}
	observe.EmitClientResponseRawBody(r.emitter, rc, statusCode, contentType, cw.body)
	rc.ResponseSizeBytes = len(cw.body)
}

type protocolErrorCaptureWriter struct {
	http.ResponseWriter
	statusCode int
	body       []byte
}

func (w *protocolErrorCaptureWriter) WriteHeader(statusCode int) {
	w.statusCode = statusCode
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *protocolErrorCaptureWriter) Write(p []byte) (int, error) {
	w.body = append(w.body, p...)
	return w.ResponseWriter.Write(p)
}

func responseWriteResult(status int) string {
	switch {
	case status >= 500:
		return "error"
	case status >= 400:
		return "reject"
	default:
		return "success"
	}
}

func executedOutboundSpec(rc *model.RequestContext) *model.OutboundSpec {
	if rc == nil {
		return nil
	}
	outboundProtocol := rc.ExecutedOutboundProtocol
	if outboundProtocol == "" {
		return nil
	}
	return &model.OutboundSpec{OutboundProtocol: outboundProtocol, Bridge: rc.ExecutedBridge}
}

// injectGatewayMeta injects a _gateway object into the usage field of a JSON response body.
// If the body cannot be parsed or rc is nil, the original body is returned unchanged.
// The _gateway extension provides routing and latency metadata for client-side observability.
//
// Implementation: scans for the "usage":{...} object in raw bytes and injects the
// _gateway fragment before its closing '}', avoiding full JSON decode/encode cycles.
//
// Safety: if ProviderID or UpstreamModel contain JSON special characters ('"' or '\'),
// the function falls back to returning the original body unchanged rather than
// producing invalid JSON.
// responseRecorder wraps an http.ResponseWriter to count bytes written and
// optionally buffer the body (for idempotency caching).
type responseRecorder struct {
	w      io.Writer
	n      int
	buf    []byte
	record bool
}

func newResponseRecorder(w io.Writer, record bool) *responseRecorder {
	return &responseRecorder{w: w, record: record}
}

func (r *responseRecorder) Write(p []byte) (int, error) {
	n, err := r.w.Write(p)
	r.n += n
	if r.record && n > 0 {
		r.buf = append(r.buf, p[:n]...)
	}
	return n, err
}

// writeBodyWithGatewayMeta writes the response body to w, injecting the
// _gateway fragment inside the "usage" object without allocating a new buffer.
// If there is no "usage" field the body is written as-is.
func writeBodyWithGatewayMeta(w io.Writer, body []byte, rc *model.RequestContext, disclosure configsync.ResolvedDisclosure) {
	if rc == nil || len(body) == 0 {
		w.Write(body) //nolint:errcheck
		return
	}

	gw, braceEnd := buildGatewayFragment(body, rc, disclosure)
	if braceEnd < 0 {
		w.Write(body) //nolint:errcheck
		return
	}
	w.Write(body[:braceEnd]) //nolint:errcheck
	w.Write(gw)              //nolint:errcheck
	w.Write(body[braceEnd:]) //nolint:errcheck
}

// buildGatewayFragment returns the _gateway JSON fragment and the insertion
// position (braceEnd inside the usage object). Returns braceEnd=-1 when no
// injection point is found.
func buildGatewayFragment(body []byte, rc *model.RequestContext, disclosure configsync.ResolvedDisclosure) ([]byte, int) {
	// M-6 (probe-037, 2026-05-23): in anonymized mode the customer is
	// promised a vendor-shape response. Skip _gateway injection entirely
	// — the block leaks fallback_count, policy_gate_*, provider_gate_*,
	// routing_strategy, matched_policy_total, ttfb_ms, etc., all of which
	// reveal the gateway's existence and internal architecture. Provider /
	// ModelID / UpstreamRequestID are already gated by ExposeProviderName
	// in buildGatewayMetaPayload, but the surrounding observability fields
	// were leaking unconditionally — this is the actual privacy issue.
	if !disclosure.ExposeProviderName {
		return nil, -1
	}
	latencyMs := time.Since(rc.StartTime).Milliseconds()
	metaJSON, err := json.Marshal(buildGatewayMetaPayload(rc, latencyMs, disclosure))
	if err != nil {
		return nil, -1
	}

	usageStart := bytes.Index(body, []byte(`"usage":`))
	if usageStart < 0 {
		return nil, -1
	}
	braceStart := bytes.IndexByte(body[usageStart:], '{')
	if braceStart < 0 {
		return nil, -1
	}
	braceStart += usageStart

	depth, braceEnd := 0, -1
	for i := braceStart; i < len(body); i++ {
		switch body[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				braceEnd = i
				goto found
			}
		}
	}
	return nil, -1

found:
	gw := make([]byte, 0, len(metaJSON)+13)
	gw = append(gw, `,"_gateway":`...)
	gw = append(gw, metaJSON...)
	return gw, braceEnd
}

func injectGatewayMeta(body []byte, rc *model.RequestContext, disclosure configsync.ResolvedDisclosure) []byte {
	if rc == nil || len(body) == 0 {
		return body
	}
	// M-6: skip injection in anonymized mode (see buildGatewayFragment).
	if !disclosure.ExposeProviderName {
		return body
	}

	latencyMs := time.Since(rc.StartTime).Milliseconds()

	metaJSON, err := json.Marshal(buildGatewayMetaPayload(rc, latencyMs, disclosure))
	if err != nil {
		return body
	}
	gw := make([]byte, 0, len(metaJSON)+13)
	gw = append(gw, `,"_gateway":`...)
	gw = append(gw, metaJSON...)

	// Locate the "usage":{...} object in the raw JSON body.
	usageStart := bytes.Index(body, []byte(`"usage":`))
	if usageStart < 0 {
		return body
	}

	// Find the opening '{' of the usage object (may have whitespace after the colon).
	braceStart := bytes.IndexByte(body[usageStart:], '{')
	if braceStart < 0 {
		return body
	}
	braceStart += usageStart

	// Walk forward to find the matching closing '}' using brace depth tracking.
	depth := 0
	braceEnd := -1
	for i := braceStart; i < len(body); i++ {
		switch body[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				braceEnd = i
				goto found
			}
		}
	}
	return body

found:
	// Build result: everything up to (not including) the closing '}', then the
	// _gateway fragment, then the closing '}' and the remainder of the body.
	result := make([]byte, 0, len(body)+len(gw))
	result = append(result, body[:braceEnd]...)
	result = append(result, gw...)
	result = append(result, body[braceEnd:]...)
	return result
}

type gatewayMeta struct {
	Provider                      string   `json:"provider,omitempty"`
	ModelID                       string   `json:"model_id,omitempty"`
	RequestModel                  string   `json:"request_model,omitempty"`
	LogicalModel                  string   `json:"logical_model,omitempty"`
	ActualModel                   string   `json:"actual_model,omitempty"`   // logical model that served (== logical_model when no fallback)
	FallbackChain                 []string `json:"fallback_chain,omitempty"` // ordered logical models attempted (only set when len > 1)
	RoutingStrategy               string   `json:"routing_strategy,omitempty"`
	RoutingReason                 string   `json:"routing_reason,omitempty"`
	FallbackCount                 int      `json:"fallback_count,omitempty"`
	FallbackReason                string   `json:"fallback_reason,omitempty"`
	TokenSource                   string   `json:"token_source,omitempty"`
	UpstreamRequestID             string   `json:"upstream_request_id,omitempty"`
	PolicyGateDecision            string   `json:"policy_gate_decision,omitempty"`
	PolicyGateFailedComponent     string   `json:"policy_gate_failed_component,omitempty"`
	PolicyGateCheckedComponents   []string `json:"policy_gate_checked_components,omitempty"`
	ProviderGateDecision          string   `json:"provider_gate_decision,omitempty"`
	ProviderGateFailedComponent   string   `json:"provider_gate_failed_component,omitempty"`
	ProviderGateCheckedComponents []string `json:"provider_gate_checked_components,omitempty"`
	MatchedPolicyTotal            int      `json:"matched_policy_total,omitempty"`
	LatencyMs                     int64    `json:"latency_ms"`
	TTFBMs                        int64    `json:"ttfb_ms,omitempty"`
}

// buildGatewayMetaPayload composes the gatewayMeta struct from rc state.
// Centralised so the two injection sites stay in sync.
//
// disclosure controls which provider-leaking fields are populated. In
// anonymized mode, Provider / ModelID / UpstreamRequestID are zeroed so
// the customer can't tell which upstream served them; observability
// fields (latency, fallback counts, policy gate decisions) are kept
// since they don't reveal upstream identity directly.
func buildGatewayMetaPayload(rc *model.RequestContext, latencyMs int64, disclosure configsync.ResolvedDisclosure) gatewayMeta {
	provider := ""
	modelID := ""
	upstreamRequestID := ""
	if disclosure.ExposeProviderName {
		provider = rc.ProviderID
		modelID = rc.UpstreamModel
		upstreamRequestID = rc.UpstreamRequestID
	}
	meta := gatewayMeta{
		Provider:                      provider,
		ModelID:                       modelID,
		RequestModel:                  rc.RequestedModel,
		LogicalModel:                  rc.Model,
		ActualModel:                   rc.ActualModel,
		RoutingStrategy:               rc.RoutingStrategy,
		RoutingReason:                 rc.RoutingReason,
		FallbackCount:                 rc.FallbackCount,
		FallbackReason:                rc.FallbackReason,
		TokenSource:                   rc.TokenSource,
		UpstreamRequestID:             upstreamRequestID,
		PolicyGateDecision:            rc.PolicyGate.Decision,
		PolicyGateFailedComponent:     rc.PolicyGate.FailedComponent,
		PolicyGateCheckedComponents:   append([]string(nil), rc.PolicyGate.CheckedComponents...),
		ProviderGateDecision:          rc.ProviderGate.Decision,
		ProviderGateFailedComponent:   rc.ProviderGate.FailedComponent,
		ProviderGateCheckedComponents: append([]string(nil), rc.ProviderGate.CheckedComponents...),
		MatchedPolicyTotal:            rc.PolicyGate.MatchedPolicyTotal,
		LatencyMs:                     latencyMs,
		TTFBMs:                        rc.TTFBMs,
	}
	// Only emit FallbackChain when there's actually a chain (>1 model);
	// for the common no-fallback case, omitting keeps payload minimal.
	if len(rc.FallbackChain) > 1 {
		meta.FallbackChain = rc.FallbackChain
	}
	return meta
}

func cloneStringMap(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func applyUsageToRequestContext(rc *model.RequestContext, usage model.StandardUsage) {
	if rc == nil {
		return
	}
	if usage.ProviderUsage != nil {
		rc.ProviderUsage = usage.ProviderUsage.Clone()
	}
	usage.Normalize()
	providerUsageAuthoritative := usage.ProviderUsage != nil && usage.ProviderUsage.IsCompleteAndValid()
	if !usage.HasValues() && !providerUsageAuthoritative {
		return
	}
	rc.InputTokens = usage.InputTokens
	rc.OutputTokens = usage.OutputTokens
	rc.TotalTokens = usage.TotalTokens
	// Phase 2 (2026-05-21): canonical-key SetTokenExtra calls retired.
	// Every adapter (openai.go / anthropic.go / gemini.go) now pushes
	// each observed token-field with its VENDOR-ORIGINAL wire key into
	// StandardUsage.TokenExtras directly — we just forward that map to
	// rc here. Gateway does not normalize; billing service maps
	// vendor key → tariff dimension on its side. See
	// docs/2026-05-21-schema-evolution-audit.md option B.
	for k, v := range usage.TokenExtras {
		rc.SetTokenExtra(k, v)
	}
	if len(usage.VendorExtras) > 0 {
		if rc.VendorExtras == nil {
			rc.VendorExtras = make(map[string]string, len(usage.VendorExtras))
		}
		for k, v := range usage.VendorExtras {
			rc.VendorExtras[k] = v
		}
	}
	if usage.ProviderUsage == nil || providerUsageAuthoritative {
		rc.TokenSource = "provider"
		rc.MarkProviderFieldSources()
	}
}

func applyRerankUsageToRequestContext(rc *model.RequestContext, usage model.RerankUsage) {
	if rc == nil {
		return
	}
	hasUsage := false
	if usage.SearchUnits > 0 {
		rc.SetTokenExtra("search_units", int64(usage.SearchUnits))
		hasUsage = true
	}
	if usage.PromptTokens > 0 {
		rc.InputTokens = usage.PromptTokens
		hasUsage = true
	}
	if usage.TotalTokens > 0 {
		rc.TotalTokens = usage.TotalTokens
		if rc.InputTokens == 0 && rc.OutputTokens == 0 {
			rc.InputTokens = usage.TotalTokens
		}
		hasUsage = true
	} else if rc.InputTokens > 0 || rc.OutputTokens > 0 {
		rc.TotalTokens = rc.InputTokens + rc.OutputTokens
		hasUsage = true
	}
	if hasUsage {
		rc.TokenSource = "provider"
		rc.MarkProviderFieldSources()
	}
}
