package providerusage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// MaxJSONSafeInteger is the largest integer represented exactly by the JSON
// Number consumers used by Billing (2^53-1). Reject earlier in Gateway so a
// valid Go int cannot silently lose precision after serialization.
const MaxJSONSafeInteger int64 = 1<<53 - 1

// DecodeAnthropicResponse extracts and validates the top-level usage object.
// A nil result means the provider omitted usage entirely.
func DecodeAnthropicResponse(body []byte, source string) *model.ProviderUsageSnapshot {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return &model.ProviderUsageSnapshot{
			OutboundProtocol: bindingspec.OutboundAnthropic,
			Source:           source,
			InvalidReason:    "response_invalid_json",
		}
	}
	raw, ok := envelope["usage"]
	if !ok {
		return nil
	}
	return DecodeAnthropicUsage(raw, source)
}

// DecodeAnthropicUsage is the single presence-aware decoder shared by the
// adapter and same-wire fast path. Anthropic's input_tokens is fresh input;
// cache read/create are separate cumulative dimensions, so prompt is their
// checked sum (never a subtraction).
func DecodeAnthropicUsage(raw []byte, source string) *model.ProviderUsageSnapshot {
	snapshot := &model.ProviderUsageSnapshot{
		OutboundProtocol: bindingspec.OutboundAnthropic,
		Source:           source,
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		snapshot.InvalidReason = "usage_invalid_json"
		return snapshot
	}
	snapshot.CanonicalUsagePayloadHash = canonicalUsagePayloadHash(raw)

	var validationErr error
	snapshot.InputTokens, snapshot.InputTokensReported, validationErr = decodeSafeToken(fields, model.UsageDimensionInputTokens, validationErr)
	snapshot.OutputTokens, snapshot.OutputTokensReported, validationErr = decodeSafeToken(fields, model.UsageDimensionOutputTokens, validationErr)
	snapshot.CacheReadInputTokens, snapshot.CacheReadInputTokensReported, validationErr = decodeSafeToken(fields, model.UsageDimensionCacheReadInputTokens, validationErr)
	snapshot.CacheCreationInputTokens, snapshot.CacheCreationInputTokensReported, validationErr = decodeSafeToken(fields, model.UsageDimensionCacheCreationInputTokens, validationErr)

	providerTotal, totalPresent, totalErr := decodeSafeToken(fields, "total_tokens", validationErr)
	if validationErr == nil {
		validationErr = totalErr
	}
	snapshot.TotalTokensReported = totalPresent
	snapshot.PricedTokenExtras = make(map[string]int, 4)
	validationErr = decodeAnthropicPricedExtras(fields, snapshot, validationErr)

	allRequired := snapshot.InputTokensReported && snapshot.OutputTokensReported &&
		snapshot.CacheReadInputTokensReported && snapshot.CacheCreationInputTokensReported
	if validationErr == nil {
		prompt, ok := checkedSafeSum(snapshot.InputTokens, snapshot.CacheReadInputTokens, snapshot.CacheCreationInputTokens)
		if !ok {
			validationErr = fmt.Errorf("prompt_tokens exceeds JSON safe integer")
		} else {
			total, ok := checkedSafeSum(prompt, snapshot.OutputTokens)
			if !ok {
				validationErr = fmt.Errorf("total_tokens exceeds JSON safe integer")
			} else {
				snapshot.PromptTokens = prompt
				snapshot.TotalTokens = total
				if totalPresent && providerTotal != total {
					validationErr = fmt.Errorf("total_tokens mismatch: provider=%d derived=%d", providerTotal, total)
				}
			}
		}
	}
	if validationErr != nil {
		snapshot.InvalidReason = validationErr.Error()
		return snapshot
	}
	snapshot.ProviderUsageComplete = allRequired
	return snapshot
}

func canonicalUsagePayloadHash(raw []byte) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return ""
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(digest[:])
}

func decodeAnthropicPricedExtras(fields map[string]json.RawMessage, snapshot *model.ProviderUsageSnapshot, previous error) error {
	known := []struct {
		parent string
		field  string
		key    string
	}{
		{"cache_creation", "ephemeral_5m_input_tokens", "anthropic_ephemeral_5m_input_tokens"},
		{"cache_creation", "ephemeral_1h_input_tokens", "anthropic_ephemeral_1h_input_tokens"},
		{"server_tool_use", "web_search_requests", "anthropic_web_search_requests"},
	}
	validationErr := previous
	for _, item := range known {
		value, present, err := decodeNestedSafeToken(fields, item.parent, item.field, validationErr)
		if validationErr == nil {
			validationErr = err
		}
		if present {
			snapshot.PricedTokenExtras[item.key] = value
		}
	}
	value, present, err := decodeSafeToken(fields, "container_use_input_tokens", validationErr)
	if validationErr == nil {
		validationErr = err
	}
	if present {
		snapshot.PricedTokenExtras["anthropic_container_use_input_tokens"] = value
	}
	if raw, ok := fields["service_tier"]; ok {
		var tier string
		if err := json.Unmarshal(raw, &tier); err != nil {
			if validationErr == nil {
				validationErr = fmt.Errorf("service_tier is not a string")
			}
		} else {
			snapshot.PricedStringExtras = map[string]string{"service_tier": tier}
		}
	}
	if len(snapshot.PricedTokenExtras) == 0 {
		snapshot.PricedTokenExtras = nil
	}
	return validationErr
}

func decodeNestedSafeToken(fields map[string]json.RawMessage, parent, child string, previous error) (int, bool, error) {
	rawParent, ok := fields[parent]
	if !ok {
		return 0, false, previous
	}
	var nested map[string]json.RawMessage
	if err := json.Unmarshal(rawParent, &nested); err != nil {
		if previous != nil {
			return 0, false, previous
		}
		return 0, false, fmt.Errorf("%s is not an object", parent)
	}
	return decodeSafeToken(nested, child, previous)
}

func decodeSafeToken(fields map[string]json.RawMessage, name string, previous error) (int, bool, error) {
	raw, present := fields[name]
	if !present {
		return 0, false, previous
	}
	if previous != nil {
		return 0, true, previous
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return 0, true, fmt.Errorf("%s is not an integer: %w", name, err)
	}
	number, ok := value.(json.Number)
	if !ok {
		return 0, true, fmt.Errorf("%s is not an integer", name)
	}
	parsed, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil {
		return 0, true, fmt.Errorf("%s is not an integer: %w", name, err)
	}
	if parsed < 0 {
		return 0, true, fmt.Errorf("%s is negative", name)
	}
	if parsed > MaxJSONSafeInteger {
		return 0, true, fmt.Errorf("%s exceeds JSON safe integer", name)
	}
	if parsed > int64(math.MaxInt) {
		return 0, true, fmt.Errorf("%s exceeds Go int range", name)
	}
	return int(parsed), true, nil
}

func checkedSafeSum(values ...int) (int, bool) {
	total := 0
	for _, value := range values {
		if value < 0 || int64(value) > MaxJSONSafeInteger-int64(total) {
			return 0, false
		}
		total += value
	}
	return total, true
}
