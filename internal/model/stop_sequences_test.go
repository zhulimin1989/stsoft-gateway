package model

import (
	"encoding/json"
	"testing"
)

// B-05/B-14 (2026-05-23 P-73): `stop` field must accept BOTH `string` and
// `array<string>` per OpenAI spec, and enforce a 4-element cap on the array.
// Previously the gateway typed it as `[]string` so `json.Unmarshal` rejected
// `{"stop":"STOP"}` with a misleading "Request body is not valid JSON" error.
// A custom UnmarshalJSON on a `StopSequences` named type makes both shapes
// work, enforces the cap, and keeps the underlying slice ergonomics intact.
func TestStopSequences_UnmarshalJSON_AcceptsAllValidShapes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"string scalar", `"STOP"`, []string{"STOP"}},
		{"string with newline", `"User:\n"`, []string{"User:\n"}},
		{"array single", `["END"]`, []string{"END"}},
		{"array max 4", `["a","b","c","d"]`, []string{"a", "b", "c", "d"}},
		{"empty string", `""`, nil},
		{"empty array", `[]`, nil},
		{"null literal", `null`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got StopSequences
			if err := json.Unmarshal([]byte(tc.in), &got); err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.in, err)
			}
			if !sliceEqualString([]string(got), tc.want) {
				t.Errorf("Unmarshal(%s) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestStopSequences_UnmarshalJSON_RejectsInvalidShapes(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"array of 5 over cap", `["a","b","c","d","e"]`},
		{"array of 100", `["a","b","c","d","e","f","g"]`},
		{"non-string element", `["a",42,"b"]`},
		{"all numbers", `[1,2,3]`},
		{"number scalar", `42`},
		{"bool scalar", `true`},
		{"object", `{"match":"x"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got StopSequences
			if err := json.Unmarshal([]byte(tc.in), &got); err == nil {
				t.Errorf("Unmarshal(%s) should fail but got %v", tc.in, got)
			}
		})
	}
}

// Embedded StandardRequest field — verify the field still feeds the existing
// `[]string`-typed downstream sites (convert/anthropic, convert/gemini, etc.)
// after the type change.
func TestStandardRequest_StopFieldRoundTripsAsSlice(t *testing.T) {
	body := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}],"stop":"DONE"}`)
	var req StandardRequest
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(req.Stop) != 1 || req.Stop[0] != "DONE" {
		t.Errorf("expected req.Stop == [DONE], got %v", req.Stop)
	}
	// Underlying type must still be assignable to []string for downstream
	// convert sites — cast via []string(...) compiles.
	asSlice := []string(req.Stop)
	if len(asSlice) != 1 {
		t.Errorf("[]string conversion lost data: %v", asSlice)
	}
}

func sliceEqualString(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
