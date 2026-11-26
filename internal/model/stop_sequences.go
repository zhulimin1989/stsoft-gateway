package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
)

// stopParamErr builds a 400 invalid_param APIError with param=stop. Centralized
// so each branch of StopSequences.UnmarshalJSON emits the same envelope shape;
// decoder.go:30 errors.As pass-through (B-08) propagates the field name to
// SDK clients.
func stopParamErr(format string, args ...any) *APIError {
	return &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_param",
		Message:    fmt.Sprintf(format, args...),
		Param:      "stop",
	}
}

// StopSequences is the typed wrapper around the OpenAI `stop` field, which per
// spec accepts EITHER a single string OR an array of up to 4 strings. Custom
// `UnmarshalJSON` normalizes both forms into a `[]string` slice and enforces
// the 4-element cap at decode time so downstream code (convert/, routing/)
// can treat it uniformly.
//
// Defined as `[]string` underneath so existing call sites that read the slice
// (range / len / index) keep working unchanged. Assignment from `[]string`
// requires an explicit `StopSequences(x)` cast; assignment to `[]string`
// requires `[]string(s.Stop)`. Both are 2-character changes at 3 known sites
// (convert/anthropic.go, convert/gemini.go, ingress/decoder_gemini.go).
//
// B-05 (2026-05-23 P-73): historically `Stop []string` rejected the scalar
// `"STOP"` form at `json.Unmarshal` time with a misleading
// "Request body is not valid JSON" error — every SDK using the legal `stop:
// "User:"` shorthand got 400'd.
//
// B-14 (2026-05-23): the array cap of 4 was not enforced — `stop:
// ["a","b","c","d","e"]` silently passed through.
type StopSequences []string

// UnmarshalJSON accepts:
//   - JSON `null` → nil slice
//   - JSON `""`  → nil slice (empty string treated as unset)
//   - JSON `"X"` → []string{"X"}
//   - JSON `["a","b",...]` of up to 4 strings → []string{...}
//
// Rejects: numbers, booleans, objects, arrays containing non-string elements,
// arrays of more than 4 elements.
func (s *StopSequences) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = nil
		return nil
	}
	// Single string form.
	if trimmed[0] == '"' {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return stopParamErr("stop: %s", err.Error())
		}
		if str == "" {
			*s = nil
			return nil
		}
		*s = StopSequences{str}
		return nil
	}
	// Array of strings form.
	if trimmed[0] == '[' {
		var arr []string
		if err := json.Unmarshal(data, &arr); err != nil {
			// `json.Unmarshal` rejects mixed-type arrays (e.g. ["a",42])
			// with a *json.UnmarshalTypeError — surface as a meaningful
			// validation error rather than the generic "invalid JSON".
			return stopParamErr("stop: each element must be a string")
		}
		if len(arr) > 4 {
			return stopParamErr("stop: max 4 stop sequences allowed, got %d", len(arr))
		}
		if len(arr) == 0 {
			*s = nil
			return nil
		}
		*s = StopSequences(arr)
		return nil
	}
	return stopParamErr("stop: must be string or array of strings")
}
