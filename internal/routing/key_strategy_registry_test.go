package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// stubKeySelector is a minimal KeySelector for table-driven tests.
type stubKeySelector struct {
	name    string
	aliases []string
}

func (s *stubKeySelector) Name() string      { return s.name }
func (s *stubKeySelector) Aliases() []string { return s.aliases }
func (s *stubKeySelector) Select(_ context.Context, keys []model.PoolKey) *model.PoolKey {
	return &keys[0]
}

func TestKeyStrategyRegistry_ResolveCanonical(t *testing.T) {
	reg := NewKeyStrategyRegistry()
	fallback := &PriorityKeySelector{}

	cases := []struct {
		name     string
		input    string
		wantName string
	}{
		{"empty falls back", "", "priority"},
		{"unknown falls back", "fancy_xyz", "priority"},
		{"priority canonical", "priority", "priority"},
		{"PRIORITY case-insensitive", "PRIORITY", "priority"},
		{"weight canonical", "weight", "weight"},
		{"  weight   trims whitespace", "  weight  ", "weight"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := reg.Resolve(tc.input, fallback)
			if got == nil {
				t.Fatalf("Resolve returned nil; expected non-nil")
			}
			if got.Name() != tc.wantName {
				t.Errorf("Resolve(%q) = %s; want %s", tc.input, got.Name(), tc.wantName)
			}
		})
	}
}

func TestKeyStrategyRegistry_ResolveLeastBusyAfterRegister(t *testing.T) {
	reg := NewKeyStrategyRegistry()
	fallback := &PriorityKeySelector{}

	// Before registering: least_busy is unknown → falls back to priority.
	got := reg.Resolve("least_busy", fallback)
	if got.Name() != "priority" {
		t.Errorf("least_busy without registration should fall back, got %s", got.Name())
	}

	// Register with redis=nil to avoid pulling in test infra; selector still resolves.
	reg.Register(&LeastBusyKeySelector{})
	got = reg.Resolve("least_busy", fallback)
	if got.Name() != "least_busy" {
		t.Errorf("after registration least_busy should resolve, got %s", got.Name())
	}
}

func TestKeyStrategyRegistry_NilSafe(t *testing.T) {
	var reg *KeyStrategyRegistry
	fallback := &PriorityKeySelector{}
	got := reg.Resolve("anything", fallback)
	if got != fallback {
		t.Errorf("nil registry should return fallback unchanged")
	}

	// Register on nil receiver should be a no-op (not panic).
	reg.Register(&WeightKeySelector{})
}

func TestKeyStrategyRegistry_RegisterCustomAliasedSelector(t *testing.T) {
	reg := NewKeyStrategyRegistry()
	fallback := &PriorityKeySelector{}
	custom := &stubKeySelector{name: "round_robin", aliases: []string{"rr", "round-robin"}}
	reg.Register(custom)

	for _, name := range []string{"round_robin", "rr", "round-robin", "ROUND_ROBIN"} {
		got := reg.Resolve(name, fallback)
		if got.Name() != "round_robin" {
			t.Errorf("Resolve(%q) = %s; want round_robin", name, got.Name())
		}
	}
}

func TestKeyStrategyRegistry_FallbackPathDoesNotPanic(t *testing.T) {
	reg := NewKeyStrategyRegistry()
	// fallback nil + unknown name → returns nil (caller is responsible for handling).
	got := reg.Resolve("unknown", nil)
	if got != nil {
		t.Errorf("Resolve(unknown, nil fallback) = %v; want nil", got)
	}
}
