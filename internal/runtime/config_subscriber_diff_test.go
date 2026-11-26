package runtime

import (
	"reflect"
	"strings"
	"testing"
)

func TestDiffMapKeys(t *testing.T) {
	cases := []struct {
		name        string
		prev        map[string]int
		next        map[string]int
		wantAdded   []string
		wantRemoved []string
	}{
		{
			name:        "both_empty",
			prev:        map[string]int{},
			next:        map[string]int{},
			wantAdded:   nil,
			wantRemoved: nil,
		},
		{
			name:        "only_additions",
			prev:        map[string]int{"a": 1},
			next:        map[string]int{"a": 1, "b": 2, "c": 3},
			wantAdded:   []string{"b", "c"},
			wantRemoved: nil,
		},
		{
			name:        "only_removals",
			prev:        map[string]int{"a": 1, "b": 2, "c": 3},
			next:        map[string]int{"a": 1},
			wantAdded:   nil,
			wantRemoved: []string{"b", "c"},
		},
		{
			name:        "both",
			prev:        map[string]int{"a": 1, "b": 2},
			next:        map[string]int{"b": 2, "c": 3},
			wantAdded:   []string{"c"},
			wantRemoved: []string{"a"},
		},
		{
			name:        "no_change",
			prev:        map[string]int{"a": 1, "b": 2},
			next:        map[string]int{"a": 9, "b": 8},
			wantAdded:   nil,
			wantRemoved: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			added, removed := diffMapKeys(tc.prev, tc.next)
			if !reflect.DeepEqual(added, tc.wantAdded) {
				t.Errorf("added: got %v, want %v", added, tc.wantAdded)
			}
			if !reflect.DeepEqual(removed, tc.wantRemoved) {
				t.Errorf("removed: got %v, want %v", removed, tc.wantRemoved)
			}
		})
	}
}

func TestDiffMapKeys_ElidesPastCap(t *testing.T) {
	prev := map[string]int{}
	next := map[string]int{}
	for i := 0; i < 40; i++ {
		key := "p-" + itoa(i)
		next[key] = i
	}
	added, removed := diffMapKeys(prev, next)
	if len(removed) != 0 {
		t.Fatalf("removed should be empty, got %v", removed)
	}
	// Cap = 32 names + 1 "+N more" sentinel.
	if len(added) != 33 {
		t.Fatalf("expected 33 entries (32 names + +N more), got %d: %v", len(added), added)
	}
	last := added[len(added)-1]
	if !strings.HasPrefix(last, "+") || !strings.HasSuffix(last, " more") {
		t.Errorf("last entry should be elision sentinel, got %q", last)
	}
}
