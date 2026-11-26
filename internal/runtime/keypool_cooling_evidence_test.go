package runtime

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/clock"
)

func TestKeyPoolState_CoolingEvidence_RecordsAndExposes(t *testing.T) {
	clk := clock.NewFake(time.Unix(1700000000, 0))
	s := NewKeyPoolStateWithClock(nil, clk)

	pre := s.KeyCoolingEvidence("k-1")
	if pre["evidence_source"] != "cooling_lookup_no_local_record" {
		t.Errorf("pre evidence_source = %v, want cooling_lookup_no_local_record", pre["evidence_source"])
	}

	s.RecordRateLimited("k-1", 47*time.Second)
	got := s.KeyCoolingEvidence("k-1")

	if got["evidence_source"] != "key_cooling_local" {
		t.Errorf("evidence_source after RecordRateLimited = %v", got["evidence_source"])
	}
	if got["cooling_key_id"] != "k-1" {
		t.Errorf("cooling_key_id = %v", got["cooling_key_id"])
	}
	if got["cooling_remaining_sec"] != 47 {
		t.Errorf("cooling_remaining_sec = %v, want 47", got["cooling_remaining_sec"])
	}
	if _, ok := got["cooling_until"]; !ok {
		t.Error("cooling_until missing — operator can't tell when cooling ends")
	}
}

func TestKeyPoolState_CoolingEvidence_AfterExpiryReturnsAbsent(t *testing.T) {
	clk := clock.NewFake(time.Unix(1700000000, 0))
	s := NewKeyPoolStateWithClock(nil, clk)
	s.RecordRateLimited("k-2", 2*time.Second)
	clk.Advance(5 * time.Second) // past the cooldown window
	// Triggers the cleanup branch inside IsKeyCooling — call it first
	// (this is the realistic order: planner calls IsKeyCooling, then if
	// false, evidence is unused; if true, evidence is fetched).
	_ = s.IsKeyCooling("k-2")
	got := s.KeyCoolingEvidence("k-2")
	if got["evidence_source"] != "cooling_lookup_no_local_record" {
		t.Errorf("post-expiry evidence_source = %v, want cooling_lookup_no_local_record", got["evidence_source"])
	}
}
