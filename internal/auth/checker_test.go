package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// mockChecker is a test checker that either passes or fails.
type mockChecker struct {
	name    string
	err     error
	called  bool
}

func (m *mockChecker) Check(r *http.Request, rc *model.RequestContext) error {
	m.called = true
	return m.err
}

func (m *mockChecker) Name() string { return m.name }

func TestChain_AllPass(t *testing.T) {
	// Design ref: 测试用例 2.7.1 所有检查通过
	chain := NewChain()
	c1 := &mockChecker{name: "c1"}
	c2 := &mockChecker{name: "c2"}
	c3 := &mockChecker{name: "c3"}
	chain.Register(c1)
	chain.Register(c2)
	chain.Register(c3)

	rc := model.NewRequestContext(60000)
	req := httptest.NewRequest("POST", "/", nil)

	err := chain.Check(req, rc)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if !c1.called || !c2.called || !c3.called {
		t.Error("expected all checkers to be called")
	}
}

func TestChain_FirstFailShortCircuit(t *testing.T) {
	// Design ref: 测试用例 2.7.2 首个失败短路
	chain := NewChain()
	c1 := &mockChecker{name: "c1", err: model.ErrMissingAPIKey}
	c2 := &mockChecker{name: "c2"}
	chain.Register(c1)
	chain.Register(c2)

	rc := model.NewRequestContext(60000)
	req := httptest.NewRequest("POST", "/", nil)

	err := chain.Check(req, rc)
	if err != model.ErrMissingAPIKey {
		t.Fatalf("expected ErrMissingAPIKey, got: %v", err)
	}
	if !c1.called {
		t.Error("expected c1 to be called")
	}
	if c2.called {
		t.Error("expected c2 NOT to be called (short circuit)")
	}
}

func TestChain_MiddleFailShortCircuit(t *testing.T) {
	// Design ref: 测试用例 2.7.3 中间失败短路
	chain := NewChain()
	c1 := &mockChecker{name: "c1"}
	c2 := &mockChecker{name: "c2", err: model.ErrIPNotAllowed}
	c3 := &mockChecker{name: "c3"}
	chain.Register(c1)
	chain.Register(c2)
	chain.Register(c3)

	rc := model.NewRequestContext(60000)
	req := httptest.NewRequest("POST", "/", nil)

	err := chain.Check(req, rc)
	if err != model.ErrIPNotAllowed {
		t.Fatalf("expected ErrIPNotAllowed, got: %v", err)
	}
	if !c1.called || !c2.called {
		t.Error("expected c1 and c2 to be called")
	}
	if c3.called {
		t.Error("expected c3 NOT to be called")
	}
}

func TestChain_EmptyChainPasses(t *testing.T) {
	chain := NewChain()
	rc := model.NewRequestContext(60000)
	req := httptest.NewRequest("POST", "/", nil)

	err := chain.Check(req, rc)
	if err != nil {
		t.Fatalf("expected nil for empty chain, got: %v", err)
	}
}

func TestChain_Len(t *testing.T) {
	chain := NewChain()
	if chain.Len() != 0 {
		t.Errorf("expected 0, got %d", chain.Len())
	}
	chain.Register(&mockChecker{name: "c1"})
	if chain.Len() != 1 {
		t.Errorf("expected 1, got %d", chain.Len())
	}
}
