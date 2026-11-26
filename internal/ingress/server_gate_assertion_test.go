package ingress

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/model"
)

// gateAssertionCapture records the rc.GateAssertion each auth-chain run
// observed, keyed nothing — the point is proving ingress stamps the gate
// assertion BEFORE the chain executes (G7 §2.2: stamp point is
// handleViaDecoder / handleModels, match key is the decoder's static
// registration pattern).
type gateAssertionCapture struct {
	mu   sync.Mutex
	seen []*model.GateAssertion
}

func (c *gateAssertionCapture) Name() string { return "gate_assertion_capture" }

func (c *gateAssertionCapture) Check(_ *http.Request, rc *model.RequestContext) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rc.GateAssertion == nil {
		c.seen = append(c.seen, nil)
	} else {
		// rc is pooled — snapshot the value, not the pointer.
		cp := *rc.GateAssertion
		c.seen = append(c.seen, &cp)
	}
	return nil
}

func (c *gateAssertionCapture) last(t *testing.T) *model.GateAssertion {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) == 0 {
		t.Fatal("auth chain never ran — no gate assertion captured")
	}
	return c.seen[len(c.seen)-1]
}

func newGateAssertionServer(t *testing.T, assertions map[string]model.GateAssertion) (*Server, *gateAssertionCapture) {
	t.Helper()
	capture := &gateAssertionCapture{}
	chain := auth.NewChain()
	chain.RegisterAll(capture)
	srv := NewServer(testConfig(), nil, chain, ServerOptions{
		IngressAssertions: assertions,
	})
	return srv, capture
}

func postChatRequest() *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestGateAssertion_StampedFromDecoderPattern(t *testing.T) {
	srv, capture := newGateAssertionServer(t, map[string]model.GateAssertion{
		"POST /v1/chat/completions": {
			Products: []string{"pc_payg", "pc_glm_coding"},
			Mode:     model.GateAssertionModeWarn,
		},
	})

	srv.mux.ServeHTTP(httptest.NewRecorder(), postChatRequest())

	got := capture.last(t)
	if got == nil {
		t.Fatal("expected stamped GateAssertion, got nil")
	}
	// Pattern comes from the index lookup key (the decoder's static
	// registration pattern), even though the injected entry left it empty —
	// rc always records the gate that was actually hit.
	if got.Pattern != "POST /v1/chat/completions" {
		t.Errorf("Pattern=%q", got.Pattern)
	}
	if len(got.Products) != 2 || got.Products[0] != "pc_payg" {
		t.Errorf("Products=%v", got.Products)
	}
	if got.Mode != model.GateAssertionModeWarn {
		t.Errorf("Mode=%q", got.Mode)
	}
}

func TestGateAssertion_UnassertedPatternStampsNothing(t *testing.T) {
	srv, capture := newGateAssertionServer(t, map[string]model.GateAssertion{
		"POST /v1/messages": {Products: []string{"pc_payg"}, Mode: model.GateAssertionModeWarn},
	})

	srv.mux.ServeHTTP(httptest.NewRecorder(), postChatRequest())

	if got := capture.last(t); got != nil {
		t.Fatalf("unasserted gate must leave rc.GateAssertion nil, got %+v", got)
	}
}

func TestGateAssertion_EmptyIndexStampsNothing(t *testing.T) {
	srv, capture := newGateAssertionServer(t, nil)

	srv.mux.ServeHTTP(httptest.NewRecorder(), postChatRequest())

	if got := capture.last(t); got != nil {
		t.Fatalf("empty index must leave rc.GateAssertion nil, got %+v", got)
	}
}

// handleModels decodes no body but runs the same auth chain — the models
// gates must be stampable too (design §2.2: "GET /v1/models" et al).
func TestGateAssertion_StampedOnModelsHandler(t *testing.T) {
	srv, capture := newGateAssertionServer(t, map[string]model.GateAssertion{
		"GET /v1/models": {Products: []string{"pc_payg"}, Mode: model.GateAssertionModeEnforce},
	})

	srv.mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/models", nil))

	got := capture.last(t)
	if got == nil {
		t.Fatal("expected stamped GateAssertion on GET /v1/models")
	}
	if got.Pattern != "GET /v1/models" {
		t.Errorf("Pattern=%q", got.Pattern)
	}
}

// SetIngressAssertions is an atomic snapshot swap: requests after the swap
// see the new index; swapping back to nil clears every stamp. This is the
// hot-update entry the Phase B platform_update lane will call.
func TestGateAssertion_SetIngressAssertionsSwapsSnapshot(t *testing.T) {
	srv, capture := newGateAssertionServer(t, nil)

	srv.mux.ServeHTTP(httptest.NewRecorder(), postChatRequest())
	if got := capture.last(t); got != nil {
		t.Fatalf("before swap: expected nil, got %+v", got)
	}

	srv.SetIngressAssertions(map[string]model.GateAssertion{
		"POST /v1/chat/completions": {Products: []string{"pc_payg"}, Mode: model.GateAssertionModeWarn},
	})
	srv.mux.ServeHTTP(httptest.NewRecorder(), postChatRequest())
	if got := capture.last(t); got == nil || got.Pattern != "POST /v1/chat/completions" {
		t.Fatalf("after swap: expected stamped assertion, got %+v", got)
	}

	srv.SetIngressAssertions(nil)
	srv.mux.ServeHTTP(httptest.NewRecorder(), postChatRequest())
	if got := capture.last(t); got != nil {
		t.Fatalf("after clearing swap: expected nil, got %+v", got)
	}
}

// The stored snapshot must be independent of the caller's map — mutating
// the input after Set must not affect lookups (immutable snapshot rule).
func TestGateAssertion_SnapshotIsDefensiveCopy(t *testing.T) {
	input := map[string]model.GateAssertion{
		"POST /v1/chat/completions": {Products: []string{"pc_payg"}, Mode: model.GateAssertionModeWarn},
	}
	srv, capture := newGateAssertionServer(t, input)

	// Caller mutates its map after handing it over.
	delete(input, "POST /v1/chat/completions")

	srv.mux.ServeHTTP(httptest.NewRecorder(), postChatRequest())
	if got := capture.last(t); got == nil {
		t.Fatal("snapshot must survive caller-side map mutation")
	}
}
