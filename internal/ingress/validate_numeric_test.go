package ingress

import (
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// BUG-2 (2026-05-22 probe): inbound numeric parameters (temperature, top_p,
// n, max_tokens, penalty, top_logprobs) must be range-checked at the gateway
// boundary so illegal values get a 400 invalid_param BEFORE they ever reach
// upstream. probe-2x reproduced cases like temperature=999, top_p=-1,
// n=999999 being forwarded verbatim — some upstreams 500'd, some silently
// accepted then misbehaved. Define a per-protocol NumericProfile (temperature
// range differs between OpenAI/Anthropic/Gemini) and a shared
// ValidateStandardRequest function that decoders call after they finish
// parsing.

func mustFloat(v float64) *float64 { return &v }
func mustInt(v int) *int           { return &v }

// TestValidateStandardRequest_Temperature_PerProtocolRange pins per-protocol
// temperature limits. OpenAI / Responses / Gemini accept [0,2]; Anthropic
// [0,1]. The same temperature value can be valid under one profile and
// invalid under another.
func TestValidateStandardRequest_Temperature_PerProtocolRange(t *testing.T) {
	tests := []struct {
		name    string
		profile NumericProfile
		val     float64
		wantErr bool
	}{
		// OpenAI / Responses / Gemini: [0, 2]
		{"openai_temp_zero", NumericProfileOpenAI, 0, false},
		{"openai_temp_one", NumericProfileOpenAI, 1.0, false},
		{"openai_temp_two", NumericProfileOpenAI, 2.0, false},
		{"openai_temp_negative", NumericProfileOpenAI, -0.1, true},
		{"openai_temp_above_two", NumericProfileOpenAI, 2.1, true},
		{"openai_temp_huge", NumericProfileOpenAI, 999, true},

		{"responses_temp_two", NumericProfileResponses, 2.0, false},
		{"responses_temp_above_two", NumericProfileResponses, 2.5, true},

		{"gemini_temp_two", NumericProfileGemini, 2.0, false},
		{"gemini_temp_above_two", NumericProfileGemini, 2.5, true},

		// Anthropic: [0, 1]
		{"anthropic_temp_zero", NumericProfileAnthropic, 0, false},
		{"anthropic_temp_one", NumericProfileAnthropic, 1.0, false},
		{"anthropic_temp_half", NumericProfileAnthropic, 0.5, false},
		{"anthropic_temp_above_one", NumericProfileAnthropic, 1.1, true},
		{"anthropic_temp_negative", NumericProfileAnthropic, -0.5, true},
		// Anthropic profile must REJECT a value that would pass OpenAI.
		{"anthropic_rejects_openai_valid", NumericProfileAnthropic, 1.5, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &model.StandardRequest{Temperature: mustFloat(tt.val)}
			err := ValidateStandardRequest(req, tt.profile)
			if (err != nil) != tt.wantErr {
				t.Errorf("got err=%v, wantErr=%v", err, tt.wantErr)
			}
			if tt.wantErr && err != nil {
				var apiErr *model.APIError
				if !errors.As(err, &apiErr) {
					t.Errorf("expected *model.APIError, got %T", err)
				} else {
					if apiErr.HTTPStatus != 400 {
						t.Errorf("expected 400, got %d", apiErr.HTTPStatus)
					}
					if apiErr.Param != "temperature" {
						t.Errorf("expected Param=temperature, got %q", apiErr.Param)
					}
				}
			}
		})
	}
}

func TestValidateStandardRequest_TopP_ZeroToOne(t *testing.T) {
	// top_p is universal [0,1] across all protocols.
	tests := []struct {
		val     float64
		wantErr bool
	}{
		{0, false},
		{0.5, false},
		{1.0, false},
		{-0.01, true},
		{1.01, true},
		{2.0, true},
	}
	for _, tt := range tests {
		req := &model.StandardRequest{TopP: mustFloat(tt.val)}
		err := ValidateStandardRequest(req, NumericProfileOpenAI)
		if (err != nil) != tt.wantErr {
			t.Errorf("top_p=%v: got err=%v, wantErr=%v", tt.val, err, tt.wantErr)
		}
	}
}

func TestValidateStandardRequest_N_Range(t *testing.T) {
	// n must be >=1 and <=128 (defensive cap; OpenAI doc says up to 128).
	tests := []struct {
		val     int
		wantErr bool
	}{
		{1, false},
		{4, false},
		{128, false},
		{0, true},
		{-1, true},
		{129, true},
		{999999, true}, // probe-2x repro
	}
	for _, tt := range tests {
		req := &model.StandardRequest{N: mustInt(tt.val)}
		err := ValidateStandardRequest(req, NumericProfileOpenAI)
		if (err != nil) != tt.wantErr {
			t.Errorf("n=%v: got err=%v, wantErr=%v", tt.val, err, tt.wantErr)
		}
	}
}

func TestValidateStandardRequest_PenaltyRange(t *testing.T) {
	tests := []struct {
		field   string
		val     float64
		wantErr bool
	}{
		// frequency_penalty / presence_penalty: [-2, 2]
		{"frequency_penalty", 0, false},
		{"frequency_penalty", -2, false},
		{"frequency_penalty", 2, false},
		{"frequency_penalty", -2.01, true},
		{"frequency_penalty", 2.01, true},
		{"presence_penalty", 1.5, false},
		{"presence_penalty", -3, true},
	}
	for _, tt := range tests {
		req := &model.StandardRequest{}
		switch tt.field {
		case "frequency_penalty":
			req.FrequencyPenalty = mustFloat(tt.val)
		case "presence_penalty":
			req.PresencePenalty = mustFloat(tt.val)
		}
		err := ValidateStandardRequest(req, NumericProfileOpenAI)
		if (err != nil) != tt.wantErr {
			t.Errorf("%s=%v: got err=%v, wantErr=%v", tt.field, tt.val, err, tt.wantErr)
		}
	}
}

func TestValidateStandardRequest_TopLogprobs(t *testing.T) {
	// top_logprobs must be in [0, 20].
	tests := []struct {
		val     int
		wantErr bool
	}{
		{0, false},
		{5, false},
		{20, false},
		{-1, true},
		{21, true},
	}
	for _, tt := range tests {
		req := &model.StandardRequest{TopLogProbs: mustInt(tt.val)}
		err := ValidateStandardRequest(req, NumericProfileOpenAI)
		if (err != nil) != tt.wantErr {
			t.Errorf("top_logprobs=%v: got err=%v, wantErr=%v", tt.val, err, tt.wantErr)
		}
	}
}

func TestValidateStandardRequest_MaxTokensPositive(t *testing.T) {
	tests := []struct {
		val     int
		wantErr bool
	}{
		{1, false},
		{100, false},
		{0, false}, // 0 means "absent" per current StandardRequest.MaxTokens omitempty semantics
		{-1, true},
		{-100, true},
	}
	for _, tt := range tests {
		req := &model.StandardRequest{MaxTokens: tt.val}
		err := ValidateStandardRequest(req, NumericProfileOpenAI)
		if (err != nil) != tt.wantErr {
			t.Errorf("max_tokens=%d: got err=%v, wantErr=%v", tt.val, err, tt.wantErr)
		}
	}
}

func TestValidateStandardRequest_AllNilFieldsPass(t *testing.T) {
	// Empty request (all numeric pointers nil, int zero) → no error.
	req := &model.StandardRequest{Model: "gpt-4o"}
	if err := ValidateStandardRequest(req, NumericProfileOpenAI); err != nil {
		t.Errorf("expected nil error for all-nil numeric fields, got %v", err)
	}
}

func TestValidateStandardRequest_NilRequest(t *testing.T) {
	// Nil-safety: caller must not crash.
	if err := ValidateStandardRequest(nil, NumericProfileOpenAI); err != nil {
		t.Errorf("expected nil error for nil request, got %v", err)
	}
}

// TestValidateStandardRequest_ReturnedErrorShape pins the API error shape:
// type=invalid_request_error, code=invalid_param, Param is the field name,
// Message contains the legal range hint.
func TestValidateStandardRequest_ReturnedErrorShape(t *testing.T) {
	req := &model.StandardRequest{Temperature: mustFloat(5.0)}
	err := ValidateStandardRequest(req, NumericProfileOpenAI)
	if err == nil {
		t.Fatal("expected error for temperature=5.0")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.HTTPStatus != 400 {
		t.Errorf("expected status 400, got %d", apiErr.HTTPStatus)
	}
	if apiErr.Type != "invalid_request_error" {
		t.Errorf("expected type invalid_request_error, got %q", apiErr.Type)
	}
	if apiErr.Code != "invalid_param" {
		t.Errorf("expected code invalid_param, got %q", apiErr.Code)
	}
	if apiErr.Param != "temperature" {
		t.Errorf("expected param temperature, got %q", apiErr.Param)
	}
}
