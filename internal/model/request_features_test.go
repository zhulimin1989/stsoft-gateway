package model

import "testing"

// TestRequestContext_BindingFields_ZeroValue asserts the PR3.1 orthogonalised
// fields start empty on a fresh RequestContext.
func TestRequestContext_BindingFields_ZeroValue(t *testing.T) {
	rc := &RequestContext{}
	if rc.Capability != "" {
		t.Errorf("Capability zero value = %q, want empty", rc.Capability)
	}
	if rc.RequestContract != "" {
		t.Errorf("RequestContract zero value = %q, want empty", rc.RequestContract)
	}
	if (rc.RequestFeatures != RequestFeatures{}) {
		t.Errorf("RequestFeatures zero value = %+v, want zero struct", rc.RequestFeatures)
	}
}

// TestRequestContext_BindingFields_Assignment round-trips the new fields.
func TestRequestContext_BindingFields_Assignment(t *testing.T) {
	rc := &RequestContext{}
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"
	rc.RequestFeatures = RequestFeatures{
		Stream:            true,
		HasTools:          true,
		HasVision:         true,
		Reasoning:         true,
		JSONMode:          true,
		ResponsesStateful: true,
	}

	if rc.Capability != "chat" || rc.RequestContract != "chat_completions" {
		t.Errorf("assignment lost: cap=%q contract=%q", rc.Capability, rc.RequestContract)
	}
	f := rc.RequestFeatures
	if !f.Stream || !f.HasTools || !f.HasVision || !f.Reasoning || !f.JSONMode || !f.ResponsesStateful {
		t.Errorf("RequestFeatures assignment lost a field: %+v", f)
	}
}

// TestRequestContext_Reset_ClearsBindingFields proves the pooled rc does not
// leak the new fields across requests (Reset re-zeroes the whole struct).
func TestRequestContext_Reset_ClearsBindingFields(t *testing.T) {
	rc := &RequestContext{}
	rc.Capability = "embeddings"
	rc.RequestContract = "embeddings"
	rc.RequestFeatures = RequestFeatures{Stream: true, JSONMode: true}

	rc.Reset(1000)

	if rc.Capability != "" || rc.RequestContract != "" {
		t.Errorf("Reset did not clear binding fields: cap=%q contract=%q", rc.Capability, rc.RequestContract)
	}
	if (rc.RequestFeatures != RequestFeatures{}) {
		t.Errorf("Reset did not clear RequestFeatures: %+v", rc.RequestFeatures)
	}
}
