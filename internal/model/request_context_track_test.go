package model

import (
	"reflect"
	"testing"
)

// --------------------------------------------------------------------------
// PR-22T.2: TrackAttempt — reroute vs degrade dimension split.
//
// Each test names the production bug it prevents: the audit-cited
// "fallback was overloaded" — observability couldn't distinguish
// "switched models" from "tried sibling keys on the same model".
// --------------------------------------------------------------------------

func mkPlan(provider, key, logicalModel string) AttemptPlan {
	return AttemptPlan{
		ProviderID:   provider,
		KeyID:        key,
		LogicalModel: logicalModel,
	}
}

// Bug it prevents: first attempt accidentally counted as reroute, inflating
// the counter from the very first request.
func TestTrackAttempt_FirstAttempt_NoRerouteOrDegrade(t *testing.T) {
	rc := &RequestContext{}
	rc.TrackAttempt(mkPlan("p1", "k1", "modelA"))

	if rc.RerouteCount != 0 {
		t.Errorf("first attempt must not count as reroute; got RerouteCount=%d", rc.RerouteCount)
	}
	if rc.FallbackCount != 0 {
		t.Errorf("first attempt is primary, FallbackCount must be 0; got %d", rc.FallbackCount)
	}
	if !reflect.DeepEqual(rc.FallbackChain, []string{"modelA"}) {
		t.Errorf("FallbackChain: want [modelA], got %v", rc.FallbackChain)
	}
	if rc.RerouteChain != nil {
		t.Errorf("RerouteChain must be empty on first attempt; got %v", rc.RerouteChain)
	}
}

// Bug it prevents (CENTRAL): two attempts on the same model get counted
// as fallback, hiding "we cycled keys on the same model" pattern.
// Reroute = different provider/key, same logical model.
func TestTrackAttempt_SameModelDifferentProvider_IsReroute(t *testing.T) {
	rc := &RequestContext{}
	rc.TrackAttempt(mkPlan("p1", "k1", "modelA"))
	rc.TrackAttempt(mkPlan("p2", "k2", "modelA"))

	if rc.RerouteCount != 1 {
		t.Errorf("RerouteCount: want 1, got %d", rc.RerouteCount)
	}
	if !reflect.DeepEqual(rc.RerouteChain, []string{"p2:k2"}) {
		t.Errorf("RerouteChain: want [p2:k2], got %v", rc.RerouteChain)
	}
	if rc.FallbackCount != 0 {
		t.Errorf("same model = no degrade; FallbackCount=%d", rc.FallbackCount)
	}
	if !reflect.DeepEqual(rc.FallbackChain, []string{"modelA"}) {
		t.Errorf("FallbackChain shouldn't grow on same-model reroute; got %v", rc.FallbackChain)
	}
}

// Bug it prevents: only the most-recent reroute appears in the chain,
// losing intermediate hops needed for debugging "which keys did we
// burn before giving up?".
func TestTrackAttempt_MultipleReroutes_AllHopsRecorded(t *testing.T) {
	rc := &RequestContext{}
	rc.TrackAttempt(mkPlan("p1", "k1", "modelA"))
	rc.TrackAttempt(mkPlan("p2", "k2", "modelA"))
	rc.TrackAttempt(mkPlan("p3", "k3", "modelA"))

	if rc.RerouteCount != 2 {
		t.Errorf("RerouteCount: want 2, got %d", rc.RerouteCount)
	}
	if !reflect.DeepEqual(rc.RerouteChain, []string{"p2:k2", "p3:k3"}) {
		t.Errorf("RerouteChain: want [p2:k2 p3:k3], got %v", rc.RerouteChain)
	}
}

// Bug it prevents (CENTRAL): degrade counted as reroute, hiding the fact
// that the request had to switch to a cheaper model.
func TestTrackAttempt_DifferentModel_IsDegrade(t *testing.T) {
	rc := &RequestContext{}
	rc.TrackAttempt(mkPlan("p1", "k1", "modelA"))
	rc.TrackAttempt(mkPlan("p2", "k2", "modelB"))

	if rc.RerouteCount != 0 {
		t.Errorf("cross-model = no reroute; got RerouteCount=%d", rc.RerouteCount)
	}
	if rc.FallbackCount != 1 {
		t.Errorf("FallbackCount: want 1, got %d", rc.FallbackCount)
	}
	if !reflect.DeepEqual(rc.FallbackChain, []string{"modelA", "modelB"}) {
		t.Errorf("FallbackChain: want [modelA modelB], got %v", rc.FallbackChain)
	}
}

// Bug it prevents: reroute counter resets when degrading to a new model.
// Spec: reroute is cumulative across the whole request — answers "total
// number of provider/key hops on top of the primary attempt".
func TestTrackAttempt_MixedRerouteAndDegrade_BothCumulative(t *testing.T) {
	rc := &RequestContext{}
	rc.TrackAttempt(mkPlan("p1", "k1", "modelA"))
	rc.TrackAttempt(mkPlan("p2", "k2", "modelA")) // reroute on A
	rc.TrackAttempt(mkPlan("p3", "k3", "modelB")) // degrade A→B
	rc.TrackAttempt(mkPlan("p4", "k4", "modelB")) // reroute on B

	if rc.RerouteCount != 2 {
		t.Errorf("RerouteCount: want 2 (both reroute hops), got %d", rc.RerouteCount)
	}
	if !reflect.DeepEqual(rc.RerouteChain, []string{"p2:k2", "p4:k4"}) {
		t.Errorf("RerouteChain: want [p2:k2 p4:k4], got %v", rc.RerouteChain)
	}
	if rc.FallbackCount != 1 {
		t.Errorf("FallbackCount: want 1 (one degrade A→B), got %d", rc.FallbackCount)
	}
	if !reflect.DeepEqual(rc.FallbackChain, []string{"modelA", "modelB"}) {
		t.Errorf("FallbackChain: want [modelA modelB], got %v", rc.FallbackChain)
	}
}

// Bug it prevents: nil receiver panics on programmatic synthesis paths
// (tests, dry-run dispatch). Should be a safe no-op.
func TestTrackAttempt_NilReceiver_NoPanic(t *testing.T) {
	var rc *RequestContext
	rc.TrackAttempt(mkPlan("p1", "k1", "modelA"))
}
