package distributed

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
)

// Distributed health and cooling-state coverage.
func TestDistributed_CoolingStateShared(t *testing.T) {
	redis := newSharedRedisMock()
	stateA := runtime.NewKeyPoolState(redis)
	stateB := runtime.NewKeyPoolState(redis)

	stateA.RecordRateLimited("key-1", 2*time.Second)

	if !stateB.IsKeyCooling("key-1") {
		t.Fatal("expected cooling state to be visible to another instance via shared redis")
	}
}

func TestDistributed_CoolingTTLExpiryShared(t *testing.T) {
	redis := newSharedRedisMock()
	stateA := runtime.NewKeyPoolState(redis)
	stateB := runtime.NewKeyPoolState(redis)

	stateA.RecordRateLimited("key-1", 1*time.Second)
	redis.mu.Lock()
	redis.expires["gw:key_cooling:key-1"] = time.Now().Add(-time.Second)
	redis.mu.Unlock()

	if stateB.IsKeyCooling("key-1") {
		t.Fatal("expected expired cooling ttl to stop affecting other instances")
	}
}

// Two ScopedCB instances pointed at the same upstream observe the same
// provider-model open state once it is forced (the production wiring delivers
// open transitions to both instances via Redis Pub/Sub; this test only checks
// that the routing-side filter consumes that state correctly).
func TestDistributed_HealthFailureTriggersSharedAvoidance(t *testing.T) {
	cbA := runtime.NewScopedCB(runtime.ScopedCBConfig{})
	cbB := runtime.NewScopedCB(runtime.ScopedCBConfig{})
	openaiPlan := model.AttemptPlan{ProviderID: "openai", BaseURL: "http://openai", UpstreamModel: "gpt-4o"}
	cbA.SetStateFromRemote("pm", runtime.ProviderModelScope(openaiPlan), runtime.StateOpen)
	cbB.SetStateFromRemote("pm", runtime.ProviderModelScope(openaiPlan), runtime.StateOpen)

	filterA := routing.NewScopedHealthFilter(cbA)
	filterB := routing.NewScopedHealthFilter(cbB)

	routes := []model.ModelRoute{
		{ProviderID: "openai", BaseURL: "http://openai", UpstreamName: "gpt-4o", Priority: 1},
		{ProviderID: "backup", BaseURL: "http://backup", UpstreamName: "gpt-4o", Priority: 2},
	}

	gotA := filterA.Filter(routes)
	gotB := filterB.Filter(routes)

	if len(gotA) != 1 || gotA[0].ProviderID != "backup" {
		t.Fatalf("expected instance A to avoid unhealthy provider, got %+v", gotA)
	}
	if len(gotB) != 1 || gotB[0].ProviderID != "backup" {
		t.Fatalf("expected instance B to observe shared unhealthy provider, got %+v", gotB)
	}
}
