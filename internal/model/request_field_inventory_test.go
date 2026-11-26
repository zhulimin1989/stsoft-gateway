package model

import (
	"sort"
	"testing"
)

func TestKnownRequestFields_CoversModeledParams(t *testing.T) {
	known := KnownRequestFields()
	// A representative sample of params the gateway DOES model. If any of
	// these is missing, reflection or a json tag regressed.
	for _, f := range []string{
		"model", "messages", "tools", "tool_choice", "parallel_tool_calls",
		"response_format", "stream", "stream_options", "n", "logprobs",
		"logit_bias", "seed", "reasoning", "top_k",
	} {
		if _, ok := known[f]; !ok {
			t.Errorf("modeled request field %q missing from KnownRequestFields()", f)
		}
	}
}

// This is the executable field inventory (the "线"). It pins EXACTLY which
// fields of a representative cross-vendor body the gateway does not model and
// would drop on the convert path. When someone adds a field to
// StandardRequest, it leaves this set automatically and the test fails until
// the expectation is updated — forcing a conscious decision instead of a
// silent drop or a guess at the vendor field universe.
func TestUnmodeledRequestFields_PinsCrossVendorGaps(t *testing.T) {
	body := []byte(`{
		"model": "x",
		"messages": [],
		"tools": [],
		"tool_choice": "auto",
		"parallel_tool_calls": false,
		"response_format": {"type":"json_object"},

		"service_tier": "auto",
		"modalities": ["text","audio"],
		"audio": {"voice":"alloy"},
		"prediction": {"type":"content"},
		"web_search_options": {},

		"provider": {"order":["openai"]},
		"models": ["a","b"],
		"route": "fallback",
		"plugins": [{"id":"web"}],
		"transforms": ["middle-out"]
	}`)
	got := UnmodeledRequestFields(body)
	sort.Strings(got)
	want := []string{
		// standard-but-unmodeled (candidates to model if there is demand)
		"audio", "modalities", "prediction", "service_tier", "web_search_options",
		// vendor control-plane (must NEVER be modeled — adapt protocols not vendors)
		"models", "plugins", "provider", "route", "transforms",
	}
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("unmodeled field set mismatch:\n got=%v\nwant=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("unmodeled field set mismatch:\n got=%v\nwant=%v", got, want)
		}
	}
}

func TestUnmodeledRequestFields_AllModeled_ReturnsNil(t *testing.T) {
	body := []byte(`{"model":"x","messages":[],"tools":[],"parallel_tool_calls":true}`)
	if got := UnmodeledRequestFields(body); len(got) != 0 {
		t.Fatalf("fully-modeled body must report no unmodeled fields, got %v", got)
	}
}

func TestUnmodeledRequestFields_MalformedReturnsNil(t *testing.T) {
	if got := UnmodeledRequestFields([]byte(`not json`)); got != nil {
		t.Fatalf("malformed body must return nil (decoder's concern), got %v", got)
	}
}
