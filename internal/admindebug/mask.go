package admindebug

import (
	"slices"
	"strings"
)

// Sensitive substrings that, when found in JSON keys (case-insensitive),
// trigger value redaction. Conservative: any field whose name hints at
// secret material gets masked even if we're not 100% sure it's secret —
// false positives only waste display space; false negatives leak.
//
// `ciphertext` matches KeyPoolEntry.Ciphertext — the field is *named*
// after the encrypted form, but in Stub/dev mode kms.FormatForGateway
// returns plaintext, so the gateway's in-memory snapshot can carry the
// raw upstream API key. Masking by name (not by value content) is the
// safe default: production-mode kms output still gets redacted, dev-mode
// plaintext doesn't leak through the debug UI.
//
// BUG-9 (2026-05-21): the previous bare "token" hint was too greedy —
// substring match folded prompt_tokens / completion_tokens / total_tokens
// / max_tokens / token_source / cached_tokens / reasoning_tokens (token
// COUNT fields and observability metadata, not secret material) into the
// redaction set, blanking out the usage data analytics dashboards depend
// on. Replaced with explicit secret-token field name patterns; the
// observability `*_tokens` plurals + `token_source` are safelisted via
// safeTokenFieldHints below.
var sensitiveKeyHints = []string{
	"api_key",
	"apikey",
	"ciphertext",
	"plaintext",
	"hmac_secret",
	"hmac",
	"jwt_secret",
	"private_key",
	"client_secret",
	"password",
	"access_token",
	"refresh_token",
	"id_token",
	"session_token",
	"auth_token",
	"oauth_token",
	"csrf_token",
	"xsrf_token",
	"bearer",
	"signature",
}

// safeTokenFieldHints are token-related field names that are NOT secret
// material — they're observability metadata (token counts, source
// classification) and must always render unmasked in the debug UI.
// Match wins over sensitiveKeyHints (checked first in IsSensitiveKey).
//
// Keep this list narrow: it's an explicit allowlist of well-known
// vendor-published count field names. Adding entries here means "I
// guarantee no secret material ever lands in a field with this name".
var safeTokenFieldHints = []string{
	"prompt_tokens",            // OpenAI / Anthropic / Zhipu / Gemini usage
	"completion_tokens",        // OpenAI usage
	"output_tokens",            // Anthropic usage
	"input_tokens",             // Anthropic usage
	"total_tokens",             // OpenAI usage
	"max_tokens",               // request param (Anthropic / OpenAI legacy)
	"max_completion_tokens",    // OpenAI Chat Completions
	"max_output_tokens",        // OpenAI Responses / Gemini generationConfig
	"max_input_tokens",         // less common but used by some adapters
	"cached_tokens",            // OpenAI prompt-cache breakdown
	"reasoning_tokens",         // OpenAI o1/o3 reasoning usage
	"thoughts_token_count",     // Gemini thinking models
	"cached_content_token_count", // Gemini cache breakdown
	"prompt_tokens_details",    // OpenAI nested object
	"completion_tokens_details", // OpenAI nested object
	"input_tokens_details",     // Anthropic / Responses nested
	"output_tokens_details",    // ditto
	"cache_creation_input_tokens", // Anthropic cache breakdown
	"cache_read_input_tokens",  // Anthropic cache breakdown
	"token_source",             // gateway observability: provider | estimated
	"tokens_in",                // less common alias
	"tokens_out",               // less common alias
}

// maskValue returns "***<len=N>" for a sensitive string. For short
// values (<=8 chars) we hide everything; longer values show first 4 +
// last 4 to help operators tell rotations apart while leaking no usable
// bytes.
func maskValue(v string) string {
	if len(v) == 0 {
		return ""
	}
	if len(v) <= 8 {
		return "***<len=" + itoa(len(v)) + ">"
	}
	return v[:4] + "..." + v[len(v)-4:] + "<len=" + itoa(len(v)) + ">"
}

// IsSensitiveKey returns true when a JSON field name should be masked.
// Match is case-insensitive substring against sensitiveKeyHints — so
// fields like "encrypted_api_key" / "EncryptedAPIKey" / "kms.hmac_secret"
// all match.
//
// BUG-9 (2026-05-21): safeTokenFieldHints is checked FIRST — well-known
// observability fields like prompt_tokens / token_source bypass the
// substring scan even if a future broad hint would otherwise match them.
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(key)
	if slices.Contains(safeTokenFieldHints, k) {
		return false
	}
	for _, hint := range sensitiveKeyHints {
		if strings.Contains(k, hint) {
			return true
		}
	}
	return false
}

// MaskJSONInPlace walks any object/array structure and replaces values
// whose key matches sensitiveKeyHints with a masked form. Mutates m.
// Pass json.Unmarshal output (map[string]any / []any) — no struct
// reflection needed.
func MaskJSONInPlace(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, sub := range x {
			if IsSensitiveKey(k) {
				if s, ok := sub.(string); ok {
					x[k] = maskValue(s)
					continue
				}
				// Non-string sensitive value (rare) — replace with a marker.
				x[k] = "***<non-string-redacted>"
				continue
			}
			x[k] = MaskJSONInPlace(sub)
		}
		return x
	case []any:
		for i, sub := range x {
			x[i] = MaskJSONInPlace(sub)
		}
		return x
	default:
		return v
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[pos:])
}
