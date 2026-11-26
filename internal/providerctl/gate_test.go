package providerctl

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type mockGate struct {
	name   string
	err    error
	called bool
}

func (g *mockGate) Check(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) error {
	g.called = true
	return g.err
}
func (g *mockGate) Name() string { return g.name }

func TestGateChain_AllPass(t *testing.T) {
	chain := NewGateChain()
	g1 := &mockGate{name: "g1"}
	g2 := &mockGate{name: "g2"}
	chain.Register(g1)
	chain.Register(g2)

	err := chain.Check(context.Background(), model.AttemptPlan{}, nil)
	if err != nil {
		t.Fatalf("expected nil, got: %v", err)
	}
	if !g1.called || !g2.called {
		t.Error("expected both gates called")
	}
}

func TestGateChain_ShortCircuit(t *testing.T) {
	chain := NewGateChain()
	g1 := &mockGate{name: "g1", err: errors.New("blocked")}
	g2 := &mockGate{name: "g2"}
	chain.Register(g1)
	chain.Register(g2)

	err := chain.Check(context.Background(), model.AttemptPlan{}, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	if g2.called {
		t.Error("expected g2 NOT called (short-circuit)")
	}
}

func TestGateChain_Empty(t *testing.T) {
	chain := NewGateChain()
	err := chain.Check(context.Background(), model.AttemptPlan{}, nil)
	if err != nil {
		t.Fatalf("expected nil for empty chain, got: %v", err)
	}
}
