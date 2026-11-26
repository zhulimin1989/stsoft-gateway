package observe

import (
	"regexp"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/buildinfo"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestBuildUsageEvent_ProjectsIndependentProviderEvidenceContract(t *testing.T) {
	oldSHA := buildinfo.CommitSHA
	buildinfo.CommitSHA = "0123456789abcdef0123456789abcdef01234567"
	t.Cleanup(func() { buildinfo.CommitSHA = oldSHA })

	rc := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.RequestID = "req-contract"
	rc.StartTime = time.Now().Add(-time.Second)
	rc.StatusCode = 200
	rc.ProviderID = "zhipu-anthropic"
	rc.Model = "glm-5.2"
	rc.UpstreamModel = "glm-5.2"
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.TokenSource = "provider"
	rc.InputTokens = 140602
	rc.OutputTokens = 165
	rc.TotalTokens = 140767
	rc.StreamEndReason = model.StreamEndNormal
	rc.SSETerminalFrameSeen = true
	rc.ProviderAccountRef = "provider-account-zhipu-overseas-1"
	rc.ProviderUsage = &model.ProviderUsageSnapshot{
		OutboundProtocol:                 "anthropic",
		Source:                           model.UsageEvidenceSourceProviderTerminal,
		ProviderUsageComplete:            true,
		TerminalUsageObserved:            true,
		TerminalOutputTokensReported:     true,
		InputTokens:                      250,
		OutputTokens:                     165,
		CacheReadInputTokens:             140352,
		CacheCreationInputTokens:         0,
		PromptTokens:                     140602,
		TotalTokens:                      140767,
		InputTokensReported:              true,
		OutputTokensReported:             true,
		CacheReadInputTokensReported:     true,
		CacheCreationInputTokensReported: true,
	}
	rc.SSETerminalUsage = rc.ProviderUsage

	event := BuildUsageEvent(rc)
	if event.UsageEvidence == nil || event.UsageEvidence.Status != model.UsageEvidenceStatusComplete {
		t.Fatalf("usage evidence=%+v, want complete", event.UsageEvidence)
	}
	wantDimensions := []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}
	if got := event.UsageEvidence.DimensionsPresent; !sameStringSlice(got, wantDimensions) {
		t.Fatalf("dimensions_present=%v, want %v", got, wantDimensions)
	}
	if event.ProducerBuildSHA != buildinfo.CommitSHA {
		t.Fatalf("producer_build_sha=%q", event.ProducerBuildSHA)
	}
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(event.ProviderUsageHash) {
		t.Fatalf("provider_usage_hash=%q", event.ProviderUsageHash)
	}
	if event.StreamEndReason != model.StreamEndNormal || event.ProviderAccountRef != "provider-account-zhipu-overseas-1" {
		t.Fatalf("stream/account=%q/%q", event.StreamEndReason, event.ProviderAccountRef)
	}

	// The hash is derived from the independent provider snapshot, not the
	// final UsageEvent projection. Simulate the historical projection bug.
	originalHash := event.ProviderUsageHash
	rc.InputTokens = 140352
	event = BuildUsageEvent(rc)
	if event.ProviderUsageHash != originalHash {
		t.Fatalf("hash changed with event projection: before=%q after=%q", originalHash, event.ProviderUsageHash)
	}
}

func TestBuildUsageEvent_PartialProviderSnapshotRequiresReconciliation(t *testing.T) {
	rc := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.StartTime = time.Now()
	rc.StatusCode = 200
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.TokenSource = "estimated_tokenizer"
	rc.ProviderUsage = &model.ProviderUsageSnapshot{
		OutboundProtocol:             "anthropic",
		Source:                       model.UsageEvidenceSourceProviderResponse,
		OutputTokens:                 10,
		OutputTokensReported:         true,
		CacheReadInputTokensReported: true,
	}

	event := BuildUsageEvent(rc)
	if event.UsageEvidence == nil || event.UsageEvidence.Source != model.UsageEvidenceSourceProviderResponse || event.UsageEvidence.Status != model.UsageEvidenceStatusPartial {
		t.Fatalf("usage evidence=%+v, want provider_response/partial", event.UsageEvidence)
	}
	if event.ProviderReconciliationRequired == nil || !*event.ProviderReconciliationRequired {
		t.Fatalf("reconciliation=%v, want true", event.ProviderReconciliationRequired)
	}
}

func sameStringSlice(a, b []string) bool {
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
