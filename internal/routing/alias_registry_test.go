package routing

import (
	"sort"
	"sync"
	"testing"
)

func TestAliasRegistry_NoteAndLookup(t *testing.T) {
	r := NewAliasRegistry()
	s := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}

	if _, ok := r.AliasOf(s); ok {
		t.Fatal("fresh registry must report no alias")
	}
	r.Note(s, "gpt-4o")
	alias, ok := r.AliasOf(s)
	if !ok || alias != "gpt-4o" {
		t.Fatalf("AliasOf = %q,%v; want gpt-4o,true", alias, ok)
	}
}

func TestAliasRegistry_AliasesReturnsDistinctSet(t *testing.T) {
	r := NewAliasRegistry()
	r.Note(Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}, "gpt-4o")
	r.Note(Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o-mini"}, "gpt-4o-mini")
	// Same alias from a different scope must not duplicate.
	r.Note(Scope{ProviderID: "azure", BaseURL: "https://az", UpstreamModel: "gpt-4o"}, "gpt-4o")

	got := r.Aliases()
	sort.Strings(got)
	want := []string{"gpt-4o", "gpt-4o-mini"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d (got=%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("aliases[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestAliasRegistry_LastWriteWins(t *testing.T) {
	r := NewAliasRegistry()
	s := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	r.Note(s, "alias-A")
	r.Note(s, "alias-B")
	alias, _ := r.AliasOf(s)
	if alias != "alias-B" {
		t.Fatalf("Note must be last-write-wins; got %q want alias-B", alias)
	}
}

func TestAliasRegistry_ConcurrentSafe(t *testing.T) {
	r := NewAliasRegistry()
	const goroutines = 16
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				s := Scope{ProviderID: "p", BaseURL: "b", UpstreamModel: "u"}
				r.Note(s, "gpt-4o")
				_, _ = r.AliasOf(s)
				_ = r.Aliases()
			}
		}(g)
	}
	wg.Wait()
}
