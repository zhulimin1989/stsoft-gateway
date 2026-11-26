package ingress

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestLegacyCapabilityFromCallType(t *testing.T) {
	cases := map[string]string{
		"chat":              bindingspec.CapabilityChat,
		"zhipu_chat":        bindingspec.CapabilityChat,
		"zhipu_coding_chat": bindingspec.CapabilityChat,
		"embedding":         bindingspec.CapabilityEmbeddings,
		"zhipu_embedding":   bindingspec.CapabilityEmbeddings,
		"rerank":            bindingspec.CapabilityRerank,
		"count_tokens":      bindingspec.CapabilityCountTokens,
		"":                  "",
		"unknown_type":      "",
	}
	for callType, want := range cases {
		if got := legacyCapabilityFromCallType(callType); got != want {
			t.Errorf("legacyCapabilityFromCallType(%q)=%q, want %q", callType, got, want)
		}
	}
}

func TestCapabilityShadowMismatch(t *testing.T) {
	cases := []struct {
		name         string
		callType     string
		capability   string
		wantMismatch bool
		wantLegacy   string
		wantGot      string
	}{
		// Agreement: every real decoder wires CallType and Capability consistently.
		{"chat agrees", "chat", "chat", false, "", ""},
		{"embedding->embeddings agrees", "embedding", "embeddings", false, "", ""},
		{"zhipu chat agrees", "zhipu_coding_chat", "chat", false, "", ""},
		{"count_tokens agrees", "count_tokens", "count_tokens", false, "", ""},
		// Skip when either side unknown - shadow only fires on real disagreement.
		{"empty calltype skipped", "", "chat", false, "", ""},
		{"empty capability skipped", "chat", "", false, "", ""},
		{"unknown calltype skipped", "image", "chat", false, "", ""},
		// Genuine mismatch: decoder declared a Capability inconsistent with CallType.
		{"chat vs embeddings mismatch", "chat", "embeddings", true, "chat", "embeddings"},
		{"embedding vs rerank mismatch", "embedding", "rerank", true, "embeddings", "rerank"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc := &model.RequestContext{CallType: c.callType, Capability: c.capability}
			legacy, got, mismatch := capabilityShadowMismatch(rc)
			if mismatch != c.wantMismatch {
				t.Fatalf("mismatch=%v, want %v (legacy=%q got=%q)", mismatch, c.wantMismatch, legacy, got)
			}
			if mismatch && (legacy != c.wantLegacy || got != c.wantGot) {
				t.Errorf("legacy=%q got=%q, want legacy=%q got=%q", legacy, got, c.wantLegacy, c.wantGot)
			}
		})
	}
}

func TestRecordCapabilityShadow_CountsOnlyMismatch(t *testing.T) {
	before := CapabilityShadowMismatchCount()
	recordCapabilityShadow(&model.RequestContext{CallType: "chat", Capability: "chat"}) // agree -> no bump
	if CapabilityShadowMismatchCount() != before {
		t.Fatalf("agreement bumped the counter: %d -> %d", before, CapabilityShadowMismatchCount())
	}
	recordCapabilityShadow(&model.RequestContext{CallType: "chat", Capability: "embeddings"}) // mismatch -> bump
	if CapabilityShadowMismatchCount() != before+1 {
		t.Fatalf("mismatch did not bump the counter: %d -> %d", before, CapabilityShadowMismatchCount())
	}
}
