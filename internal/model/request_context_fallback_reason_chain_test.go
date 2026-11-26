package model

import (
	"reflect"
	"testing"
)

// Audit [F][2] 2026-05-24: FallbackReason scalar lost cascade failure
// context (primary policy-rejected → secondary 429 → tertiary 5xx
// would surface as a single "upstream_5xx"). FallbackReasonChain
// preserves the full per-attempt log.

func TestAppendFallbackReason_SingleReason_SetsScalarAndChain(t *testing.T) {
	rc := &RequestContext{}
	rc.AppendFallbackReason("upstream_5xx")

	if rc.FallbackReason != "upstream_5xx" {
		t.Errorf("FallbackReason: want upstream_5xx, got %q", rc.FallbackReason)
	}
	if !reflect.DeepEqual(rc.FallbackReasonChain, []string{"upstream_5xx"}) {
		t.Errorf("FallbackReasonChain: want [upstream_5xx], got %v", rc.FallbackReasonChain)
	}
}

func TestAppendFallbackReason_MultipleDistinct_OrderedChain(t *testing.T) {
	rc := &RequestContext{}
	rc.AppendFallbackReason("upstream_5xx")
	rc.AppendFallbackReason("primary_exhausted")
	rc.AppendFallbackReason("upstream_429")

	want := []string{"upstream_5xx", "primary_exhausted", "upstream_429"}
	if !reflect.DeepEqual(rc.FallbackReasonChain, want) {
		t.Errorf("FallbackReasonChain: want %v, got %v", want, rc.FallbackReasonChain)
	}
	// scalar carries the last reason.
	if rc.FallbackReason != "upstream_429" {
		t.Errorf("scalar FallbackReason should track last: want upstream_429, got %q", rc.FallbackReason)
	}
}

func TestAppendFallbackReason_ConsecutiveDuplicates_NotCoalesced(t *testing.T) {
	// Three identical reasons = three failed attempts of the same kind.
	// The chain MUST keep all three so consumers can count "we burned 3
	// attempts on the same 5xx pattern" — coalescing would erase that.
	rc := &RequestContext{}
	rc.AppendFallbackReason("upstream_5xx")
	rc.AppendFallbackReason("upstream_5xx")
	rc.AppendFallbackReason("upstream_5xx")

	want := []string{"upstream_5xx", "upstream_5xx", "upstream_5xx"}
	if !reflect.DeepEqual(rc.FallbackReasonChain, want) {
		t.Errorf("consecutive duplicates must be preserved; want %v, got %v", want, rc.FallbackReasonChain)
	}
}

func TestAppendFallbackReason_EmptyReason_NoOp(t *testing.T) {
	rc := &RequestContext{}
	rc.AppendFallbackReason("upstream_5xx")
	rc.AppendFallbackReason("") // must not clear or grow

	if rc.FallbackReason != "upstream_5xx" {
		t.Errorf("empty append must not mutate scalar; got %q", rc.FallbackReason)
	}
	if !reflect.DeepEqual(rc.FallbackReasonChain, []string{"upstream_5xx"}) {
		t.Errorf("empty append must not grow chain; got %v", rc.FallbackReasonChain)
	}
}

func TestAppendFallbackReason_NilReceiver_NoOp(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("nil receiver must not panic; got %v", r)
		}
	}()
	var rc *RequestContext
	rc.AppendFallbackReason("upstream_5xx")
}

func TestRequestContext_Reset_ClearsFallbackReasonChain(t *testing.T) {
	rc := &RequestContext{}
	rc.AppendFallbackReason("upstream_5xx")
	rc.AppendFallbackReason("primary_exhausted")

	rc.Reset(1000)

	if rc.FallbackReasonChain != nil {
		t.Errorf("Reset must clear FallbackReasonChain; got %v", rc.FallbackReasonChain)
	}
	if rc.FallbackReason != "" {
		t.Errorf("Reset must clear FallbackReason; got %q", rc.FallbackReason)
	}
}
