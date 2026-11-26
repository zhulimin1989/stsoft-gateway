package providerusage

import (
	"encoding/json"
	"fmt"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// DecodeOpenAIResponse extracts the usage object from a non-streaming
// OpenAI-compatible response without collapsing an omitted counter into an
// authoritative zero. A nil result means that the provider omitted usage.
func DecodeOpenAIResponse(body []byte, outboundProtocol, source string) *model.ProviderUsageSnapshot {
	protocol := outboundProtocol
	if protocol == "" {
		protocol = bindingspec.OutboundOpenAI
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return &model.ProviderUsageSnapshot{
			OutboundProtocol: protocol,
			Source:           source,
			InvalidReason:    "response_invalid_json",
		}
	}
	raw, ok := envelope["usage"]
	if !ok {
		return nil
	}
	return DecodeOpenAIUsage(raw, protocol, source)
}

// DecodeOpenAIUsage captures the provider usage fact independently from the
// StandardUsage projection. OpenAI chat names the core dimensions
// prompt_tokens/completion_tokens while some compatible providers use the
// input_tokens/output_tokens aliases. Either spelling is accepted, but when a
// provider sends both they must agree.
//
// Cache reads are a subset of prompt/input tokens. OpenAI reports them at
// prompt_tokens_details.cached_tokens, Kimi/Moonshot at usage.cached_tokens,
// and DeepSeek at usage.prompt_cache_hit_tokens. Wire presence is retained
// even for an explicit zero. When more than one alias is present, every value
// must agree so provider-specific compatibility cannot hide contradictory
// billing evidence.
func DecodeOpenAIUsage(raw []byte, outboundProtocol, source string) *model.ProviderUsageSnapshot {
	protocol := outboundProtocol
	if protocol == "" {
		protocol = bindingspec.OutboundOpenAI
	}
	snapshot := &model.ProviderUsageSnapshot{
		OutboundProtocol: protocol,
		Source:           source,
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		snapshot.InvalidReason = "usage_invalid_json"
		return snapshot
	}
	snapshot.CanonicalUsagePayloadHash = canonicalUsagePayloadHash(raw)

	input, inputReported, validationErr := decodeOpenAITokenAliases(fields, "prompt_tokens", "input_tokens")
	output, outputReported, outputErr := decodeOpenAITokenAliases(fields, "completion_tokens", "output_tokens")
	validationErr = firstValidationError(validationErr, outputErr)
	total, totalReported, totalErr := decodeSafeToken(fields, "total_tokens", nil)
	validationErr = firstValidationError(validationErr, totalErr)
	cacheRead, cacheReadReported, cacheErr := decodeOpenAICacheRead(fields)
	validationErr = firstValidationError(validationErr, cacheErr)

	snapshot.InputTokens = input
	snapshot.OutputTokens = output
	snapshot.CacheReadInputTokens = cacheRead
	snapshot.PromptTokens = input
	snapshot.InputTokensReported = inputReported
	snapshot.OutputTokensReported = outputReported
	snapshot.CacheReadInputTokensReported = cacheReadReported
	snapshot.TotalTokensReported = totalReported

	if inputReported && outputReported {
		derivedTotal, ok := checkedSafeSum(input, output)
		if !ok {
			validationErr = firstValidationError(validationErr, fmt.Errorf("total_tokens exceeds JSON safe integer"))
		} else {
			snapshot.TotalTokens = derivedTotal
			if totalReported && total != derivedTotal {
				validationErr = firstValidationError(validationErr,
					fmt.Errorf("total_tokens mismatch: provider=%d derived=%d", total, derivedTotal))
			}
		}
	} else if totalReported {
		// Retain a partial provider fact for diagnostics. It is not promoted to
		// provider authority without both input and output presence bits.
		snapshot.TotalTokens = total
	}
	if cacheReadReported && inputReported && cacheRead > input {
		validationErr = firstValidationError(validationErr,
			fmt.Errorf("cached_tokens exceeds prompt/input tokens"))
	}
	if validationErr != nil {
		snapshot.InvalidReason = validationErr.Error()
		return snapshot
	}
	snapshot.ProviderUsageComplete = inputReported && outputReported
	return snapshot
}

func decodeOpenAITokenAliases(fields map[string]json.RawMessage, primary, alias string) (int, bool, error) {
	primaryValue, primaryPresent, primaryErr := decodeSafeToken(fields, primary, nil)
	aliasValue, aliasPresent, aliasErr := decodeSafeToken(fields, alias, nil)
	validationErr := firstValidationError(primaryErr, aliasErr)
	if validationErr == nil && primaryPresent && aliasPresent && primaryValue != aliasValue {
		validationErr = fmt.Errorf("%s and %s disagree", primary, alias)
	}
	if primaryPresent {
		return primaryValue, true, validationErr
	}
	return aliasValue, aliasPresent, validationErr
}

func decodeOpenAICacheRead(fields map[string]json.RawMessage) (int, bool, error) {
	topLevel, topLevelPresent, topLevelErr := decodeSafeToken(fields, "cached_tokens", nil)
	nested, nestedPresent, nestedErr := decodeNestedSafeToken(fields, "prompt_tokens_details", "cached_tokens", nil)
	deepSeek, deepSeekPresent, deepSeekErr := decodeSafeToken(fields, "prompt_cache_hit_tokens", nil)
	validationErr := firstValidationError(topLevelErr, nestedErr)
	validationErr = firstValidationError(validationErr, deepSeekErr)
	if validationErr == nil {
		switch {
		case nestedPresent && topLevelPresent && nested != topLevel:
			validationErr = fmt.Errorf("cache-read aliases disagree")
		case nestedPresent && deepSeekPresent && nested != deepSeek:
			validationErr = fmt.Errorf("cache-read aliases disagree")
		case topLevelPresent && deepSeekPresent && topLevel != deepSeek:
			validationErr = fmt.Errorf("cache-read aliases disagree")
		}
	}
	// Prefer the standard nested OpenAI field, followed by the Kimi top-level
	// spelling and then DeepSeek. Differing aliases are rejected above, so the
	// precedence only selects an identical value.
	if nestedPresent {
		return nested, true, validationErr
	}
	if topLevelPresent {
		return topLevel, true, validationErr
	}
	return deepSeek, deepSeekPresent, validationErr
}

func firstValidationError(current, candidate error) error {
	if current != nil {
		return current
	}
	return candidate
}
