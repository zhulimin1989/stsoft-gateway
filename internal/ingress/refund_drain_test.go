package ingress

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/model"
)

type refundDrainIdentityChecker struct{}

func (refundDrainIdentityChecker) Name() string { return "refund_drain_identity" }

func (refundDrainIdentityChecker) Check(_ *http.Request, rc *model.RequestContext) error {
	rc.KeyID = "key-1"
	rc.KeyHash = strings.Repeat("a", 64)
	return nil
}

type refundDrainGateStub struct {
	blocked  bool
	beginErr error
	endErr   error
	begins   []string
	ends     []string
}

func (g *refundDrainGateStub) Begin(_ context.Context, keyHash string) (bool, error) {
	g.begins = append(g.begins, keyHash)
	return g.blocked, g.beginErr
}

func (g *refundDrainGateStub) End(_ context.Context, keyHash string) error {
	g.ends = append(g.ends, keyHash)
	return g.endErr
}

func refundDrainTestServer(gate RefundDrainGate) (*Server, *mockDispatcher) {
	chain := auth.NewChain()
	chain.Register(refundDrainIdentityChecker{})
	dispatcher := &mockDispatcher{}
	return NewServer(testConfig(), dispatcher, chain, ServerOptions{RefundDrainGate: gate}), dispatcher
}

func TestRefundDrainTracksAcceptedRequestThroughHandlerCompletion(t *testing.T) {
	gate := &refundDrainGateStub{}
	server, dispatcher := refundDrainTestServer(gate)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
	)
	request.Header.Set("Content-Type", "application/json")

	server.Handler().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK || !dispatcher.called {
		t.Fatalf("status = %d, dispatched = %v, body = %s", recorder.Code, dispatcher.called, recorder.Body.String())
	}
	wantHash := strings.Repeat("a", 64)
	if len(gate.begins) != 1 || gate.begins[0] != wantHash {
		t.Fatalf("Begin calls = %v", gate.begins)
	}
	if len(gate.ends) != 1 || gate.ends[0] != wantHash {
		t.Fatalf("End calls = %v", gate.ends)
	}
}

func TestRefundDrainRejectsClaimedKeysWithProtocolSpecificEnvelope(t *testing.T) {
	for _, test := range []struct {
		name      string
		path      string
		body      string
		anthropic bool
	}{
		{
			name: "openai",
			path: "/v1/chat/completions",
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:      "anthropic",
			path:      "/v1/messages",
			body:      `{"model":"claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
			anthropic: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			gate := &refundDrainGateStub{blocked: true}
			server, dispatcher := refundDrainTestServer(gate)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")

			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusForbidden {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			if dispatcher.called {
				t.Fatal("dispatcher ran for a claimed key")
			}
			if len(gate.ends) != 0 {
				t.Fatalf("End calls = %v, want none", gate.ends)
			}
			var payload map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if test.anthropic && payload["type"] != "error" {
				t.Fatalf("anthropic envelope = %v", payload)
			}
			if !strings.Contains(recorder.Body.String(), "key_refund_draining") {
				t.Fatalf("body = %s", recorder.Body.String())
			}
		})
	}
}

func TestRefundDrainFailsClosedWhenRedisIsUnavailable(t *testing.T) {
	gate := &refundDrainGateStub{beginErr: errors.New("redis unavailable")}
	server, dispatcher := refundDrainTestServer(gate)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
	)
	request.Header.Set("Content-Type", "application/json")

	server.Handler().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if dispatcher.called {
		t.Fatal("dispatcher ran while refund drain admission was unavailable")
	}
	if !strings.Contains(recorder.Body.String(), "refund_drain_unavailable") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}

func TestRefundDrainCoversModelsAndVideoRoutes(t *testing.T) {
	for _, path := range []string{
		"/v1/models",
		"/api/v3/contents/generations/tasks/job-1",
	} {
		t.Run(path, func(t *testing.T) {
			gate := &refundDrainGateStub{blocked: true}
			server, _ := refundDrainTestServer(gate)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, path, nil)

			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "key_refund_draining") {
				t.Fatalf("path = %s, status = %d, body = %s", path, recorder.Code, recorder.Body.String())
			}
		})
	}
}
