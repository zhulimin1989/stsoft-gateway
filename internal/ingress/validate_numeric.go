package ingress

import (
	"fmt"
	"math"

	"github.com/tokenplatform/gateway/internal/model"
)

// BUG-2 (2026-05-22 probe): inbound numeric parameters used to flow upstream
// verbatim. probe-2x showed values like temperature=999, top_p=-1, n=999999
// being forwarded — some upstreams returned 500s, some silently misbehaved.
// We now range-check at the gateway boundary so illegal values fail fast
// with a deterministic 400 invalid_param before the upstream ever sees them.
//
// NumericProfile parameterises the per-protocol differences. Today the only
// per-protocol difference is temperature's upper bound (OpenAI/Gemini/Responses
// accept [0,2]; Anthropic accepts [0,1]). All other ranges (top_p, n, penalties,
// top_logprobs, max_tokens) are universal across protocols today; future
// per-protocol drift can be added here without changing the call sites.

// NumericProfile identifies the inbound protocol so the validator can apply
// the protocol's own legal numeric range. Keep this enum small —
// proliferation usually means a constant should be a field of the profile.
type NumericProfile int

const (
	// NumericProfileOpenAI matches the OpenAI Chat Completions / Embeddings
	// surface. Temperature [0, 2].
	NumericProfileOpenAI NumericProfile = iota
	// NumericProfileResponses is the OpenAI Responses-API surface. Same
	// temperature range as OpenAI Chat (Responses is a re-skin, not a
	// re-spec). Distinct enum value so future drift is one-line.
	NumericProfileResponses
	// NumericProfileAnthropic matches Anthropic Messages. Temperature [0, 1].
	NumericProfileAnthropic
	// NumericProfileGemini matches Gemini generateContent. Temperature [0, 2].
	NumericProfileGemini
)

// temperatureMax returns the upper bound of `temperature` for the profile.
// Lower bound is universally 0.
func (p NumericProfile) temperatureMax() float64 {
	switch p {
	case NumericProfileAnthropic:
		return 1.0
	case NumericProfileOpenAI, NumericProfileResponses, NumericProfileGemini:
		return 2.0
	default:
		return 2.0
	}
}

// Defensive caps. These match each provider's documented upper bound today,
// and trip a deterministic 400 instead of forwarding wild values upstream.
const (
	// nMax: OpenAI documents n up to 128. Beyond that the cost amplification
	// would also be an output-size DoS lever (see BUG-10 sibling).
	nMax = 128
	// topLogProbsMax: OpenAI documents top_logprobs up to 20.
	topLogProbsMax = 20
	// penaltyAbs: frequency_penalty + presence_penalty are [-2, 2].
	penaltyAbs = 2.0
)

// ValidateStandardRequest range-checks the numeric parameters of req
// against profile and returns the first violation as a 400 invalid_param
// APIError (Param set to the offending JSON field name). nil req is a
// no-op so call sites can validate optimistically.
//
// Call AFTER the decoder has finished parsing the body but BEFORE auth /
// dispatch — reviewer note "decoder 之后、auth 前". In practice each
// DecodeXxxRequest function calls this just before returning a successful
// RequestContext.
func ValidateStandardRequest(req *model.StandardRequest, profile NumericProfile) error {
	if req == nil {
		return nil
	}

	if req.Temperature != nil {
		tmax := profile.temperatureMax()
		if err := checkFloatRange(*req.Temperature, 0, tmax, "temperature"); err != nil {
			return err
		}
	}
	if req.TopP != nil {
		if err := checkFloatRange(*req.TopP, 0, 1, "top_p"); err != nil {
			return err
		}
	}
	if req.N != nil {
		if err := checkIntRange(*req.N, 1, nMax, "n"); err != nil {
			return err
		}
	}
	if req.FrequencyPenalty != nil {
		if err := checkFloatRange(*req.FrequencyPenalty, -penaltyAbs, penaltyAbs, "frequency_penalty"); err != nil {
			return err
		}
	}
	if req.PresencePenalty != nil {
		if err := checkFloatRange(*req.PresencePenalty, -penaltyAbs, penaltyAbs, "presence_penalty"); err != nil {
			return err
		}
	}
	if req.TopLogProbs != nil {
		if err := checkIntRange(*req.TopLogProbs, 0, topLogProbsMax, "top_logprobs"); err != nil {
			return err
		}
	}
	// MaxTokens is an int (no pointer); zero is the "absent" sentinel under
	// `json:omitempty`, so we only validate positive vs negative here. The
	// per-model upper bound is enforced later by the planner against
	// ModelCatalog.MaxOutputTokens (BUG-2 sibling per-model cap commit).
	if req.MaxTokens < 0 {
		return invalidParam("max_tokens", fmt.Sprintf("max_tokens must be > 0, got %d", req.MaxTokens))
	}
	return nil
}

func checkFloatRange(v, lo, hi float64, field string) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return invalidParam(field, fmt.Sprintf("%s must be a finite number", field))
	}
	if v < lo || v > hi {
		return invalidParam(field, fmt.Sprintf("%s must be in [%g, %g], got %g", field, lo, hi, v))
	}
	return nil
}

func checkIntRange(v, lo, hi int, field string) error {
	if v < lo || v > hi {
		return invalidParam(field, fmt.Sprintf("%s must be in [%d, %d], got %d", field, lo, hi, v))
	}
	return nil
}

func invalidParam(field, message string) error {
	// Build a fresh APIError per call so the caller can WriteError / wrap
	// without mutating a package-level sentinel. Pattern matches the rest
	// of internal/model/errors.go's invalid_request_error 400 shape.
	return &model.APIError{
		HTTPStatus: 400,
		Type:       "invalid_request_error",
		Code:       "invalid_param",
		Message:    message,
		Param:      field,
	}
}
