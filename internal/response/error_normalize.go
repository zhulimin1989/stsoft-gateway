package response

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// PR-22S.1 — ProviderErrorNormalizer
//
// Single source of truth for converting an upstream HTTP response into a
// structured NormalizedError. The 14-class model.ErrorClass taxonomy drives
// fallback + circuit-breaker decisions (see internal/dispatch and
// internal/runtime/scoped_cb); Normalize is what fills those classes from
// raw provider responses correctly, including scope detection (key /
// account / provider) that's central to the audit-cited 429-misrouting
// risk.
//
// Per-bundle wire shapes:
//   openai     {error: {type, code, message, param}}
//   anthropic  {type:"error", error: {type, message}}
//   gemini     {error: {code:int, status, message}}
//   others     keyword fallback (current default behaviour)
//
// Adding a bundle is a 1-file change here + a corresponding adapter case
// in normalize_byBundle().

// Scope / NormalizedError types live in model (see internal/model/error_normalize.go);
// re-exported here so existing call sites keep working without churn.
type Scope = model.Scope
type NormalizedError = model.NormalizedError

const (
	ScopeKey      = model.ScopeKey
	ScopeProvider = model.ScopeProvider
	ScopeModel    = model.ScopeModel
	ScopeRequest  = model.ScopeRequest
	ScopeNone     = model.ScopeNone
)

// ErrorBodyDecoder fills the provider-specific fields on NormalizedError
// (ProviderCode / ProviderType / Message). It runs BEFORE classifyByStatus;
// the latter then combines the decoded fields with HTTP status + headers
// to pick the final ErrorClass + Scope.
//
// Decoders MUST be tolerant: if the body doesn't decode (non-JSON, partial
// body, unexpected shape) just leave fields zero — classifyByStatus falls
// back to status-only classification, which is the documented "unknown
// bundle" path.
type ErrorBodyDecoder func(ne *NormalizedError, body []byte)

var decoderRegistry = map[string]ErrorBodyDecoder{}

// RegisterDecoder wires a bundle key to its error-body decoder. Called from
// init() of each per-bundle decoder. Calling twice with the same key
// overwrites silently (last writer wins) — adding a bundle should mean ONE
// registration, not several conflicting ones.
//
// Adding a new bundle:
//
//	func init() {
//	    RegisterDecoder("future_bundle", decodeFutureBundle)
//	}
//
// Existing callers (Normalize, classifyByStatus) need no change.
func RegisterDecoder(bundleKey string, decoder ErrorBodyDecoder) {
	if bundleKey == "" || decoder == nil {
		return
	}
	decoderRegistry[strings.ToLower(strings.TrimSpace(bundleKey))] = decoder
}

// fallbackDecoder is used when a bundle has no registered decoder. Most
// providers cargo-cult OpenAI's {error:{type,code,message}} envelope, so
// the OpenAI decoder is the safest default — bundles that genuinely need
// something else MUST register their own.
//
// Set in init() after the OpenAI decoder is registered, so this stays in
// sync with whatever the OpenAI cluster gets.
var fallbackDecoder ErrorBodyDecoder

func init() {
	// OpenAI cluster — most public providers cargo-cult the OpenAI envelope.
	// Register the shared decoder under every alias so lookup is O(1) and
	// adding a new alias is one line below.
	for _, k := range []string{
		"openai",
		"openai_responses",
		"azure",
		"doubao",
		"zhipu",
		"glm",
		"cohere_v2",
	} {
		RegisterDecoder(k, decodeOpenAIError)
	}
	RegisterDecoder("anthropic", decodeAnthropicError)
	RegisterDecoder("gemini", decodeGeminiError)
	fallbackDecoder = decodeOpenAIError
}

// Normalize turns (bundle, status, headers, body) into a NormalizedError.
// Pure function; no I/O. Safe to call from any layer.
//
//	bundle  — adapter bundle key (provider profile's AdapterBundle field,
//	          e.g. "openai" / "anthropic" / "gemini"). Unknown bundles get
//	          the keyword-fallback path so a never-seen-before provider
//	          still classifies correctly.
//	status  — HTTP status of the upstream response.
//	headers — upstream response headers (Retry-After matters; rest unused
//	          for now). nil safe.
//	body    — upstream response body. May be empty; truncated at 4 KiB
//	          internally to bound CPU on pathologically large errors.
func Normalize(bundle string, status int, headers http.Header, body []byte) *NormalizedError {
	ne := &NormalizedError{}
	// Capture Retry-After regardless of bundle — every provider that
	// supports it follows the HTTP spec for this header.
	if headers != nil {
		ne.RetryAfterMs = parseRetryAfterMs(headers.Get("Retry-After"))
	}

	// Success short-circuit before any body decode.
	if status >= 200 && status < 300 {
		ne.Class = model.ErrClassNone
		return ne
	}

	if len(body) > 4096 {
		body = body[:4096]
	}

	decoder, ok := decoderRegistry[strings.ToLower(strings.TrimSpace(bundle))]
	if !ok {
		decoder = fallbackDecoder
	}
	if decoder != nil {
		decoder(ne, body)
	}

	classifyByStatus(ne, status, body)
	return ne
}

// NormalizeWithDisposition is Normalize plus response-side FieldDisposition
// evidence. Use it on the hot response/error path where a RequestContext is
// available; keep Normalize pure for tests and callers that only need the
// classification value.
func NormalizeWithDisposition(bundle string, status int, headers http.Header, body []byte, rc *model.RequestContext) *NormalizedError {
	ne := Normalize(bundle, status, headers, body)
	if rc != nil && ne != nil && ne.Class != model.ErrClassNone {
		rc.RecordFieldDisposition(model.FieldDisposition{
			Direction:     model.FieldDirectionResponse,
			FieldPath:     "$.error",
			Action:        model.FieldActionNormalized,
			Reason:        "error_normalize",
			SourceStage:   "upstream_response",
			TargetStage:   "request_context",
			ProtocolFrom:  rc.EndpointApiType,
			ProtocolTo:    rc.InboundProtocol,
			ProviderID:    rc.ProviderID,
			Param:         string(ne.Class),
			ClientValue:   ne.ProviderCode,
			UpstreamValue: ne.ProviderType,
			RawBodyKind:   "upstream_response",
		})
	}
	return ne
}

// classifyByStatus is the second pass after per-bundle decode. Per-bundle
// decode fills ProviderCode/Type/Message; classifyByStatus uses those PLUS
// status + Retry-After to pick the final ErrorClass + Scope + Retryable.
func classifyByStatus(ne *NormalizedError, status int, body []byte) {
	lower := strings.ToLower(string(body))
	codeLower := strings.ToLower(ne.ProviderCode)
	typeLower := strings.ToLower(ne.ProviderType)
	msgLower := strings.ToLower(ne.Message)

	switch {
	case status == 401:
		// PR-22AU+AW+AY: account-disabled wording used to branch to
		// AuthAccountDisabled. The class is gone (no per-account
		// fallback layer to escalate to) so every 401 collapses to
		// AuthInvalidKey — "skip this key, try the next one".
		ne.Class = model.ErrClassAuthInvalidKey
		ne.Scope = ScopeKey
		ne.Retryable = false

	case status == 403:
		// Same collapse: every 403 means "this key can't proceed".
		// invalid_api_key vs geo/billing wording no longer fork because
		// there's no accountModel layer for the latter to feed.
		ne.Class = model.ErrClassAuthInvalidKey
		ne.Scope = ScopeKey
		ne.Retryable = false

	case status == 429:
		// Scope detection priority (highest specificity first):
		// 1. Provider-wide keyword OR RetryAfter ≥ 60s OR account/org
		//    keyword → ScopeProvider, RateLimitProvider (account-scoped
		//    throttles got folded in — see [[account-abandoned]]).
		// 2. Default → ScopeKey, RateLimitKey.
		ne.Retryable = true
		if containsAny(msgLower, "provider quota", "global rate limit", "global tpm", "tpm exhausted globally") ||
			containsAny(codeLower, "provider_quota_exceeded") ||
			ne.RetryAfterMs >= 60_000 ||
			containsAny(msgLower, "organization rate limit", "org rate limit", "account rate limit", "monthly limit") ||
			containsAny(codeLower, "organization_rate_limit", "account_rate_limit") {
			ne.Class = model.ErrClassRateLimitProvider
			ne.Scope = ScopeProvider
			return
		}
		ne.Class = model.ErrClassRateLimitKey
		ne.Scope = ScopeKey

	case status == 404:
		ne.Scope = ScopeRequest
		if containsAny(codeLower, "model_not_found", "model_unknown") ||
			containsAny(msgLower, "model not found", "unknown model", "no such model") {
			ne.Class = model.ErrClassModelUnavailable
			ne.Scope = ScopeModel
			return
		}
		ne.Class = model.ErrClassTerminalClient

	case status == 400 || status == 422:
		ne.Scope = ScopeRequest
		if containsAny(codeLower, "context_length_exceeded", "max_tokens_exceeded") ||
			containsAny(typeLower, "context_length_exceeded") ||
			containsAny(msgLower, "maximum context length", "context length exceeded",
				"too many tokens", "prompt is too long") {
			ne.Class = model.ErrClassContextExceeded
			return
		}
		if containsAny(codeLower, "content_policy_violation", "content_filter") ||
			containsAny(msgLower, "content policy", "safety", "moderation", "harmful") {
			ne.Class = model.ErrClassTerminalContent
			return
		}
		// Body-level keyword fallback when per-bundle decode didn't
		// surface a code (e.g. body is non-JSON or unknown shape).
		if containsAny(lower, "context_length", "maximum context length") {
			ne.Class = model.ErrClassContextExceeded
			return
		}
		ne.Class = model.ErrClassTerminalClient

	case status == 408 || status == 504:
		ne.Class = model.ErrClassTransientNetwork
		ne.Scope = ScopeProvider
		ne.Retryable = true

	case status >= 500 && status < 600:
		ne.Class = model.ErrClassTransientServer
		ne.Scope = ScopeProvider
		ne.Retryable = true

	case status >= 400 && status < 500:
		// 405 / 409 / 410 / 415 / 423 — genuine client misuse.
		ne.Class = model.ErrClassTerminalClient
		ne.Scope = ScopeRequest

	default:
		ne.Class = model.ErrClassTransientServer
		ne.Retryable = true
	}
}

func parseRetryAfterMs(v string) int64 {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	secs, err := strconv.ParseInt(v, 10, 64)
	if err == nil && secs > 0 {
		return secs * 1000
	}
	if ts, err := http.ParseTime(v); err == nil {
		ms := time.Until(ts).Milliseconds()
		if ms > 0 {
			return ms
		}
	}
	return 0
}

// ---------------- per-bundle decoders ----------------

// decodeOpenAIError handles {error:{type,code,message,param}} — also used
// as the fallback for unknown bundles (most providers cargo-cult OpenAI).
func decodeOpenAIError(ne *NormalizedError, body []byte) {
	var env struct {
		Error struct {
			Type    string          `json:"type"`
			Code    json.RawMessage `json:"code"`
			Message string          `json:"message"`
			Param   string          `json:"param"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil {
		return
	}
	ne.ProviderType = env.Error.Type
	ne.Message = env.Error.Message
	// Code may be string or number — handle both.
	if len(env.Error.Code) > 0 {
		var s string
		if json.Unmarshal(env.Error.Code, &s) == nil {
			ne.ProviderCode = s
		} else {
			ne.ProviderCode = strings.Trim(string(env.Error.Code), `"`)
		}
	}
}

// decodeAnthropicError handles {type:"error",error:{type,message}}.
func decodeAnthropicError(ne *NormalizedError, body []byte) {
	var env struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil {
		return
	}
	ne.ProviderType = env.Error.Type
	ne.Message = env.Error.Message
}

// decodeGeminiError handles {error:{code:int,status:string,message:string}}.
// Note: Status field carries the semantic code (e.g. "RESOURCE_EXHAUSTED")
// — mapped to ProviderCode so cross-bundle code paths can use a single
// field. The numeric code mirrors HTTP status, ignored here.
func decodeGeminiError(ne *NormalizedError, body []byte) {
	var env struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil {
		return
	}
	ne.ProviderCode = env.Error.Status
	ne.Message = env.Error.Message
}

func containsAny(haystack string, needles ...string) bool {
	if haystack == "" {
		return false
	}
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}
