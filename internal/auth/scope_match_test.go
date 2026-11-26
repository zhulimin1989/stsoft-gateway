package auth

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestMatchScope_NilContext(t *testing.T) {
	if MatchScope(nil, "tenant", "t1") {
		t.Fatalf("expected false for nil rc")
	}
}

func TestMatchScope_KeyScope(t *testing.T) {
	rc := &model.RequestContext{KeyID: "k_001"}
	if !MatchScope(rc, "key", "k_001") {
		t.Fatalf("expected key match")
	}
	if MatchScope(rc, "key", "k_002") {
		t.Fatalf("expected key mismatch")
	}
}

func TestMatchScope_FromScopeAttrs(t *testing.T) {
	rc := &model.RequestContext{
		KeyID: "k_001",
		ScopeAttrs: map[string]string{
			"tenant":    "acme",
			"workspace": "engineering",
		},
	}
	if !MatchScope(rc, "tenant", "acme") {
		t.Fatalf("expected tenant match")
	}
	if MatchScope(rc, "tenant", "other") {
		t.Fatalf("expected tenant mismatch")
	}
	if !MatchScope(rc, "workspace", "engineering") {
		t.Fatalf("expected workspace match")
	}
}

func TestMatchScope_EmptyValueMatches(t *testing.T) {
	// V1 backward-compat: undeclared scopes match by default.
	rc := &model.RequestContext{KeyID: "k_001"}
	if !MatchScope(rc, "tenant", "anything") {
		t.Fatalf("undeclared scope should match by default in V1")
	}
	rc.ScopeAttrs = map[string]string{"workspace": "w1"}
	if !MatchScope(rc, "tenant", "anything") {
		t.Fatalf("scope not in attrs should match by default in V1")
	}
}

func TestMatchScope_KeyScopeIgnoresAttrs(t *testing.T) {
	// "key" always reads rc.KeyID, never rc.ScopeAttrs["key"].
	rc := &model.RequestContext{
		KeyID:      "k_001",
		ScopeAttrs: map[string]string{"key": "k_002"},
	}
	if !MatchScope(rc, "key", "k_001") {
		t.Fatalf("expected key match against rc.KeyID")
	}
	if MatchScope(rc, "key", "k_002") {
		t.Fatalf("expected key mismatch — must not read ScopeAttrs['key']")
	}
}
