package admindebug

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIsSensitiveKey(t *testing.T) {
	sensitive := []string{
		"api_key", "API_KEY", "encrypted_api_key", "apiKey",
		"hmac_secret", "HMACSecret", "hmac",
		"jwt_secret", "client_secret", "password",
		"access_token", "Bearer", "signature",
		"ciphertext", "Ciphertext", "plaintext",
	}
	for _, k := range sensitive {
		if !IsSensitiveKey(k) {
			t.Errorf("%q should be flagged sensitive", k)
		}
	}
	safe := []string{
		"id", "name", "code", "base_url", "auth_type",
		"status", "provider_id", "model_id", "scope_attrs",
	}
	for _, k := range safe {
		if IsSensitiveKey(k) {
			t.Errorf("%q should NOT be flagged sensitive", k)
		}
	}
}

// BUG-9 (2026-05-21): the previous bare "token" substring hint masked
// every field whose name contained that letter sequence — including
// the *_tokens / max_tokens / token_source observability metadata.
// Those fields carry no secret material; the safelist must short-circuit
// before the substring scan runs.
func TestIsSensitiveKey_TokenObservabilityFieldsArePassThrough(t *testing.T) {
	observability := []string{
		"prompt_tokens", "completion_tokens", "total_tokens",
		"input_tokens", "output_tokens",
		"max_tokens", "max_completion_tokens", "max_output_tokens", "max_input_tokens",
		"cached_tokens", "reasoning_tokens",
		"cache_creation_input_tokens", "cache_read_input_tokens",
		"thoughts_token_count", "cached_content_token_count",
		"prompt_tokens_details", "completion_tokens_details",
		"input_tokens_details", "output_tokens_details",
		"token_source", "tokens_in", "tokens_out",
	}
	for _, k := range observability {
		if IsSensitiveKey(k) {
			t.Errorf("%q is observability metadata, must NOT be masked (regression: substring of 'token' was too greedy)", k)
		}
		// Mixed case also resolves through ToLower.
		if IsSensitiveKey(strings.ToUpper(k)) {
			t.Errorf("%q (upper) should not be masked either", strings.ToUpper(k))
		}
	}
}

// Negative guard: real secret-token field names still get masked.
// Hits sensitiveKeyHints "access_token" / "id_token" / "refresh_token"
// / "session_token" / "auth_token" / "oauth_token" / "csrf_token" /
// "xsrf_token" / "bearer". Substring match also catches prefixed
// variants like "client_access_token".
func TestIsSensitiveKey_RealSecretTokensStillMasked(t *testing.T) {
	secrets := []string{
		"access_token", "ACCESS_TOKEN", "client_access_token",
		"refresh_token", "id_token", "session_token",
		"auth_token", "oauth_token", "csrf_token", "xsrf_token",
		"bearer", "BearerToken", "x-bearer",
	}
	for _, k := range secrets {
		if !IsSensitiveKey(k) {
			t.Errorf("%q is real secret material, MUST be masked", k)
		}
	}
}

func TestMaskValue(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"short", "***<len=5>"},
		{"sk-12345", "***<len=8>"},
		{"sk-1234567890", "sk-1...7890<len=13>"},
		{"a_very_long_secret_token_xyz", "a_ve..._xyz<len=28>"},
	}
	for _, c := range cases {
		if got := maskValue(c.in); got != c.want {
			t.Errorf("maskValue(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestMaskJSONInPlace_NestedSecrets(t *testing.T) {
	raw := `{
		"id": "openai",
		"api_key": "sk-1234567890abcdef",
		"meta": {
			"hmac_secret": "topsecret_dont_leak",
			"safe_field": "visible"
		},
		"pool": [
			{"key_id": "k1", "encrypted_api_key": "AKfX9D"},
			{"key_id": "k2", "encrypted_api_key": "AKfXabcdefghijkl"}
		]
	}`
	var v any
	_ = json.Unmarshal([]byte(raw), &v)
	MaskJSONInPlace(v)
	out, _ := json.Marshal(v)
	s := string(out)

	for _, leaked := range []string{
		"sk-1234567890abcdef",
		"topsecret_dont_leak",
		"AKfXabcdefghijkl",
	} {
		if strings.Contains(s, leaked) {
			t.Errorf("leaked sensitive value %q in output: %s", leaked, s)
		}
	}
	for _, kept := range []string{
		"\"id\":\"openai\"",
		"visible",
		"k1", "k2",
	} {
		if !strings.Contains(s, kept) {
			t.Errorf("expected %q to be preserved, output: %s", kept, s)
		}
	}
}
