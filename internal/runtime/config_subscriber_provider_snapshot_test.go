package runtime

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
)

// ConfigSubscriber.Get implements routing.ProviderSnapshot.
// The planner uses it to read ProtocolBindings during binding resolution.
// Behaviour pins:
//   - missing provider returns (zero, false)
//   - present provider returns ProtocolBindings intact
//   - concurrent reload writers don't race with snapshot readers
//   - nil receiver is safe (test fixtures sometimes hand a nil)

func TestConfigSubscriber_Get_MissingProvider(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	got, ok := sub.Get("nope")
	if ok {
		t.Fatalf("Get on absent provider must return ok=false, got %+v", got)
	}
	if got.ID != "" {
		t.Fatalf("returned ProviderInfo should be zero value, got %+v", got)
	}
}

func runtimeTestBindings() []configsync.ProtocolBinding {
	return []configsync.ProtocolBinding{{
		Name:             "openai-chat",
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

func TestConfigSubscriber_Get_PresentProvider_ReturnsProtocolBindings(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	sub.gwConfig.Providers["zhipu"] = configsync.ProviderInfo{
		ID:               "zhipu",
		Name:             "Zhipu",
		BaseURL:          "https://open.bigmodel.cn",
		Status:           "active",
		ProtocolBindings: runtimeTestBindings(),
	}
	got, ok := sub.Get("zhipu")
	if !ok {
		t.Fatal("present provider must return ok=true")
	}
	if got.ID != "zhipu" || got.BaseURL != "https://open.bigmodel.cn" {
		t.Fatalf("Get returned wrong provider: %+v", got)
	}
	if len(got.ProtocolBindings) != 1 || got.ProtocolBindings[0].Name != "openai-chat" {
		t.Fatalf("ProtocolBindings not preserved through Get: %+v", got.ProtocolBindings)
	}
}

func TestConfigSubscriber_Get_NilReceiver_NoPanic(t *testing.T) {
	var s *ConfigSubscriber
	got, ok := s.Get("anything")
	if ok || got.ID != "" {
		t.Fatalf("nil receiver must yield (zero, false), got %+v / ok=%v", got, ok)
	}
}

// Race: commitTopology rewrites gwConfig.Providers while reader calls Get.
// With providersMu in place, this must not trip -race. The test uses many
// concurrent reads + one writer cycling between two provider sets.
func TestConfigSubscriber_Get_ConcurrentWithCommit(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)

	// Seed Redis with two provider hashes the writer will alternate.
	cfgA := configsync.ProviderInfo{ID: "p1", BaseURL: "https://a", Status: "active", ProtocolBindings: runtimeTestBindings()}
	cfgB := configsync.ProviderInfo{ID: "p1", BaseURL: "https://b", Status: "active", ProtocolBindings: runtimeTestBindings()}
	rawA, _ := json.Marshal(cfgA)
	rawB, _ := json.Marshal(cfgB)
	redis.hset(configsync.KeyProviders, "p1", string(rawA))

	// Initial commit so reader has something to find.
	msg, _ := json.Marshal(UpdateMessage{Type: "provider_update", ProviderID: "p1"})
	sub.handleConfigUpdate(context.Background(), string(msg))

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 4 concurrent readers — would panic / race-detect on map header
	// swap if providersMu was missing.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = sub.Get("p1")
				}
			}
		}()
	}

	// 100 commits alternating A/B.
	for i := 0; i < 100; i++ {
		if i%2 == 0 {
			redis.hset(configsync.KeyProviders, "p1", string(rawB))
		} else {
			redis.hset(configsync.KeyProviders, "p1", string(rawA))
		}
		sub.handleConfigUpdate(context.Background(), string(msg))
	}

	close(stop)
	wg.Wait()

	// Final state must be one of the two seeded configs.
	got, ok := sub.Get("p1")
	if !ok {
		t.Fatal("Get must still find p1 after 100 commits")
	}
	if got.BaseURL != "https://a" && got.BaseURL != "https://b" {
		t.Fatalf("Get returned unexpected BaseURL after race: %q", got.BaseURL)
	}
}
