package routing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestClassifySample_SuccessIsOK(t *testing.T) {
	r := &model.UpstreamResult{Success: true, StatusCode: 200, Latency: 150 * time.Millisecond}
	s := ClassifySample(r, SampleSignals{TTFBMs: 80})
	if s.Class != SampleOK {
		t.Fatalf("class = %v, want OK", s.Class)
	}
	if s.LatencyMs != 150 {
		t.Fatalf("latency = %d, want 150", s.LatencyMs)
	}
	if s.TTFBMs != 80 {
		t.Fatalf("ttfb = %d, want 80", s.TTFBMs)
	}
}

func TestClassifySample_TimeoutFromContextDeadline(t *testing.T) {
	r := &model.UpstreamResult{Success: false, Error: context.DeadlineExceeded, Latency: 5 * time.Second}
	s := ClassifySample(r, SampleSignals{})
	if s.Class != SampleTimeout {
		t.Fatalf("class = %v, want Timeout", s.Class)
	}
}

func TestClassifySample_Timeout_HTTPStatus504(t *testing.T) {
	r := &model.UpstreamResult{Success: false, StatusCode: 504, Latency: time.Second}
	s := ClassifySample(r, SampleSignals{})
	if s.Class != SampleTimeout {
		t.Fatalf("class = %v, want Timeout", s.Class)
	}
}

func TestClassifySample_4xxIsClientFail(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404, 422} {
		r := &model.UpstreamResult{Success: false, StatusCode: code}
		s := ClassifySample(r, SampleSignals{})
		if s.Class != SampleClientFail {
			t.Fatalf("status %d class = %v, want ClientFail", code, s.Class)
		}
	}
}

func TestClassifySample_429And5xxAreProviderFail(t *testing.T) {
	for _, code := range []int{429, 500, 502, 503} {
		r := &model.UpstreamResult{Success: false, StatusCode: code}
		s := ClassifySample(r, SampleSignals{TTFBMs: 60})
		if s.Class != SampleProviderFail {
			t.Fatalf("status %d class = %v, want ProviderFail", code, s.Class)
		}
		if s.TTFBMs != 60 {
			t.Fatalf("status %d ttfb = %d, want 60 (provider_fail preserves ttfb)", code, s.TTFBMs)
		}
	}
}

func TestClassifySample_StreamMidDisconnect(t *testing.T) {
	r := &model.UpstreamResult{Success: false, StatusCode: 200, Streamed: true}
	s := ClassifySample(r, SampleSignals{TTFBMs: 80, DisconnectStage: "stream_mid"})
	if s.Class != SampleStreamMidDisconnect {
		t.Fatalf("class = %v, want StreamMidDisconnect", s.Class)
	}
	if s.TTFBMs != 80 {
		t.Fatalf("ttfb = %d, want 80", s.TTFBMs)
	}
}

func TestClassifySample_StreamStartDisconnect(t *testing.T) {
	r := &model.UpstreamResult{Success: false, Streamed: true}
	s := ClassifySample(r, SampleSignals{DisconnectStage: "stream_start"})
	if s.Class != SampleStreamStartDisconnect {
		t.Fatalf("class = %v, want StreamStartDisconnect", s.Class)
	}
}

func TestClassifySample_NetworkErrorIsProviderFail(t *testing.T) {
	r := &model.UpstreamResult{Success: false, Error: errors.New("dial tcp: connection refused")}
	s := ClassifySample(r, SampleSignals{})
	if s.Class != SampleProviderFail {
		t.Fatalf("class = %v, want ProviderFail (network errors are provider attributable)", s.Class)
	}
}

func TestShadowSampleRecorder_NotesAliasAndRecordsToStore(t *testing.T) {
	store := NewLatencyLocalStore()
	aliases := NewAliasRegistry()
	rec := NewShadowSampleRecorder(store, aliases)

	plan := model.AttemptPlan{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	result := &model.UpstreamResult{Success: true, StatusCode: 200, Latency: 200 * time.Millisecond}

	rec.RecordAttempt(plan, result, "gpt-4o", SampleSignals{TTFBMs: 100})

	// Alias registered.
	if alias, ok := aliases.AliasOf(Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}); !ok || alias != "gpt-4o" {
		t.Fatalf("alias = %q,%v; want gpt-4o,true", alias, ok)
	}
	// Sample landed in store.
	dirty := store.SnapshotDirty()
	if len(dirty) != 1 {
		t.Fatalf("dirty scopes = %d, want 1", len(dirty))
	}
}

func TestShadowSampleRecorder_NilResultIsNoOp(t *testing.T) {
	store := NewLatencyLocalStore()
	aliases := NewAliasRegistry()
	rec := NewShadowSampleRecorder(store, aliases)
	rec.RecordAttempt(model.AttemptPlan{ProviderID: "x"}, nil, "alias", SampleSignals{})
	if len(store.SnapshotDirty()) != 0 {
		t.Fatal("nil result must not record anything")
	}
}

func TestShadowSampleRecorder_EmptyAliasStillRecordsSample(t *testing.T) {
	// Until the planner has resolved a model_alias, we still want the
	// sample in the local store so the flusher can publish it once the
	// alias becomes known. The alias registry stays empty in this case.
	store := NewLatencyLocalStore()
	aliases := NewAliasRegistry()
	rec := NewShadowSampleRecorder(store, aliases)

	rec.RecordAttempt(
		model.AttemptPlan{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"},
		&model.UpstreamResult{Success: true, Latency: 100 * time.Millisecond, StatusCode: 200},
		"",
		SampleSignals{},
	)
	if len(store.SnapshotDirty()) != 1 {
		t.Fatalf("recorder must accept missing alias and still buffer the sample")
	}
}
