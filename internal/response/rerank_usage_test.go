package response

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestApplyRerankUsageToRequestContext_SearchUnits(t *testing.T) {
	rc := &model.RequestContext{}

	applyRerankUsageToRequestContext(rc, model.RerankUsage{SearchUnits: 3})

	if got := rc.TokenExtras["search_units"]; got != 3 {
		t.Fatalf("TokenExtras[search_units]=%d, want 3; all=%+v", got, rc.TokenExtras)
	}
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Fatalf("search_units must not be projected as tokens: input=%d output=%d total=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider", rc.TokenSource)
	}
}

func TestApplyRerankUsageToRequestContext_TotalTokensDefaultsToInputSide(t *testing.T) {
	rc := &model.RequestContext{}

	applyRerankUsageToRequestContext(rc, model.RerankUsage{TotalTokens: 42})

	if rc.InputTokens != 42 || rc.OutputTokens != 0 || rc.TotalTokens != 42 {
		t.Fatalf("unexpected token projection: input=%d output=%d total=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider", rc.TokenSource)
	}
}
