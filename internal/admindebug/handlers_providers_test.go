package admindebug

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
)

// recordingRedis extends adminTestRedis with a recording HSet + Publish
// + Incr so the provider handler tests can verify the
// HSet → Incr → Publish sequence that CommitTopologyUpdate is supposed
// to produce. Same interface contract as adminTestRedis, plus a
// snapshot accessor.
type recordingRedis struct {
	*adminTestRedis
	mu         sync.Mutex
	hsetCalls  []hsetCall
	published  []publishedMsg
	incrCalls  []string
	incrValues map[string]int64
}

type hsetCall struct {
	Key, Field, Value string
}
type publishedMsg struct {
	Channel string
	Payload string
}

func newRecordingRedis() *recordingRedis {
	return &recordingRedis{
		adminTestRedis: newAdminTestRedis(),
		incrValues:     map[string]int64{},
	}
}

func (r *recordingRedis) HSet(_ context.Context, key, field, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hsetCalls = append(r.hsetCalls, hsetCall{key, field, value})
	// Also persist so a subsequent HGet in the same test sees the new
	// value (so the chain "HGet → mutate → HSet → HGet (verify)" works).
	if r.adminTestRedis.hashes[key] == nil {
		r.adminTestRedis.hashes[key] = map[string]string{}
	}
	r.adminTestRedis.hashes[key][field] = value
	return nil
}

func (r *recordingRedis) Publish(_ context.Context, channel, message string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published = append(r.published, publishedMsg{channel, message})
	return nil
}

func (r *recordingRedis) Incr(_ context.Context, key string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.incrCalls = append(r.incrCalls, key)
	r.incrValues[key]++
	return r.incrValues[key], nil
}

func (r *recordingRedis) HSetSnapshot() []hsetCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]hsetCall, len(r.hsetCalls))
	copy(out, r.hsetCalls)
	return out
}

func (r *recordingRedis) PublishedSnapshot() []publishedMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]publishedMsg, len(r.published))
	copy(out, r.published)
	return out
}

func newProviderTestModule(redis infra.RedisClient) *module {
	loader := configsync.NewConfigLoader(redis)
	pub := configsync.NewConfigPublisher(redis)
	return &module{deps: &Deps{
		Redis:     redis,
		Loader:    loader,
		Publisher: pub,
	}}
}

// helper — invoke the PUT handler with PathValue("id") set, since
// httptest's Request bypasses Go 1.22+ ServeMux pattern parsing.
func putApiTypes(m *module, providerID string, body []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPut,
		"/admindebug/providers/"+providerID+"/api-types",
		bytes.NewReader(body))
	r.SetPathValue("id", providerID)
	m.handleProviderUpdateApiTypes(w, r)
	return w
}

func getProvider(m *module, providerID string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet,
		"/admindebug/providers/"+providerID, nil)
	r.SetPathValue("id", providerID)
	m.handleProviderGet(w, r)
	return w
}

func testProviderBinding() []configsync.ProtocolBinding {
	return []configsync.ProtocolBinding{{
		Name:             "openai-chat",
		Priority:         100,
		OutboundProtocol: "openai",
		PathPrefix:       "/v1",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
		Accepts: []configsync.BindingAccept{{
			Protocol:        "openai",
			Capabilities:    []string{"chat"},
			RequestContract: "chat_completions",
		}},
	}}
}

// =====================================================================
// GET /admindebug/providers/{id}
// =====================================================================

func TestProviderGet_ReturnsStoredProvider(t *testing.T) {
	redis := newRecordingRedis()
	info := configsync.ProviderInfo{
		ID:               "openai",
		BaseURL:          "https://api.openai.com",
		ProtocolBindings: testProviderBinding(),
		Status:           "active",
	}
	raw, _ := json.Marshal(info)
	redis.putHash(configsync.KeyProviders, "openai", string(raw))

	m := newProviderTestModule(redis)
	w := getProvider(m, "openai")
	if w.Code != 200 {
		t.Fatalf("status: %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		ProviderID string                  `json:"provider_id"`
		Provider   configsync.ProviderInfo `json:"provider"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if resp.ProviderID != "openai" {
		t.Errorf("provider_id: %q", resp.ProviderID)
	}
	if len(resp.Provider.ProtocolBindings) != 1 || resp.Provider.ProtocolBindings[0].Name != "openai-chat" {
		t.Errorf("ProtocolBindings: %v", resp.Provider.ProtocolBindings)
	}
}

func TestProviderGet_MissingProvider_Returns404(t *testing.T) {
	redis := newRecordingRedis()
	m := newProviderTestModule(redis)
	w := getProvider(m, "ghost")
	if w.Code != 404 {
		t.Fatalf("status: want 404 got %d", w.Code)
	}
}

// =====================================================================
// PUT /admindebug/providers/{id}/api-types — removed
// =====================================================================

func TestProviderUpdateApiTypes_ReturnsGoneWithoutSideEffects(t *testing.T) {
	redis := newRecordingRedis()
	m := newProviderTestModule(redis)
	w := putApiTypes(m, "zhipu", []byte(`{"api_types":["glm","totally-fake-protocol"]}`))
	if w.Code != http.StatusGone {
		t.Fatalf("status: want 410 got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "protocol_bindings") {
		t.Errorf("body must point operators to protocol_bindings; got %q", w.Body.String())
	}
	if len(redis.HSetSnapshot()) != 0 {
		t.Error("removed endpoint must not HSet")
	}
	if len(redis.PublishedSnapshot()) != 0 {
		t.Error("removed endpoint must not Publish")
	}
}
