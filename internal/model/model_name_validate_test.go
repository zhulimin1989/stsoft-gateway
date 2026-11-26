package model

import (
	"errors"
	"testing"
)

// --------------------------------------------------------------------------
// PR-22Z: ValidateClientModelName — bare names only, no provider prefix.
//
// Each test names the production bug it prevents.
// --------------------------------------------------------------------------

// Bug it prevents: client sends "openai/gpt-4o" expecting LiteLLM-style
// routing; gateway accepts it and tries to look up a literal model named
// "openai/gpt-4o" — fails with model_not_found, but the error doesn't
// explain the actual issue (the prefix syntax). Worse: if someone has
// registered an alias with that key, it silently works on one path and
// not another.
func TestValidateClientModelName_RejectsProviderPrefix(t *testing.T) {
	cases := []string{
		"openai/gpt-4o",
		"anthropic/claude-3-5-sonnet",
		"gemini/gemini-2.0-flash",
		"vendor/some/nested",   // multi-slash also rejected
		"/leading-slash",        // leading slash rejected
		"trailing/",             // trailing slash rejected
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateClientModelName(name)
			if err == nil {
				t.Fatalf("name %q must be rejected, got nil", name)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("want *APIError, got %T", err)
			}
			if apiErr != ErrModelHasProviderPrefix {
				t.Errorf("want ErrModelHasProviderPrefix, got %+v", apiErr)
			}
		})
	}
}

// Bug it prevents: validator over-rejects bare model names that happen to
// contain dashes / dots / colons (e.g. "gpt-4o-2024-08-06",
// "claude-3.5-sonnet"). Only '/' triggers rejection.
func TestValidateClientModelName_AcceptsBareNames(t *testing.T) {
	cases := []string{
		"gpt-4o",
		"gpt-4o-2024-08-06",
		"claude-3-5-sonnet",
		"gemini-2.0-flash",
		"deepseek-chat",
		"moonshot-v1-128k",
		"glm-4-32b",
		"qwen-max:latest", // colon allowed
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateClientModelName(name); err != nil {
				t.Errorf("bare name %q must be accepted, got %v", name, err)
			}
		})
	}
}

// Bug it prevents: empty string treated as "has slash" or panics. Empty
// is its own concern (handled by the per-decoder "model is required"
// check) — this validator must return nil for empty.
func TestValidateClientModelName_EmptyIsNotAPrefix(t *testing.T) {
	if err := ValidateClientModelName(""); err != nil {
		t.Errorf("empty name must not be rejected here; got %v", err)
	}
}
