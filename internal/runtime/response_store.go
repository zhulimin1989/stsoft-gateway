package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/tokenplatform/gateway/internal/infra"
)

// ResponseAffinity carries the upstream coordinates that served a given
// OpenAI Responses turn. Stored in Redis under gw:responses:owner:{response_id}
// so that subsequent turns sending previous_response_id can be routed back to
// the same (provider, key) — essential to avoid the upstream
// invalid_encrypted_content error and matches LiteLLM's
// encrypted_content_affinity behaviour. task #103.
type ResponseAffinity struct {
	ProviderID string `json:"provider_id"`
	KeyID      string `json:"key_id"`
	// Model is informational — used to verify the affinity is for the right
	// upstream model when fallback is involved. Not used for routing.
	UpstreamModel string `json:"upstream_model,omitempty"`
}

// ResponseStore is the gateway-side affinity index for OpenAI Responses
// stateful sessions.
//
// Get: cheap lookup at routing time. Returns nil + nil if no record exists
// (TTL expired, never stored, fresh session) so the planner can fall back to
// normal load balancing. Returns an error only on Redis unavailability — the
// caller may choose fail-open (continue with normal routing, log) or
// fail-closed (return 503).
//
// Put: write after successful response generation. TTL is configured per
// store instance, not per call, so all sessions share the same retention.
type ResponseStore interface {
	Get(ctx context.Context, responseID string) (*ResponseAffinity, error)
	Put(ctx context.Context, responseID string, aff ResponseAffinity) error
}

// RedisResponseStore persists affinity records in Redis. The default TTL is
// 30 days — matches OpenAI's documented retention for stored responses.
type RedisResponseStore struct {
	client     infra.RedisClient
	ttlSeconds int
}

// NewRedisResponseStore wires a Redis-backed store. ttlSeconds <= 0 falls
// back to 30 days.
func NewRedisResponseStore(client infra.RedisClient, ttlSeconds int) *RedisResponseStore {
	if ttlSeconds <= 0 {
		ttlSeconds = 30 * 24 * 60 * 60
	}
	return &RedisResponseStore{client: client, ttlSeconds: ttlSeconds}
}

func responseStoreKey(responseID string) string {
	return "gw:responses:owner:" + responseID
}

func (s *RedisResponseStore) Get(ctx context.Context, responseID string) (*ResponseAffinity, error) {
	if s == nil || s.client == nil || responseID == "" {
		return nil, nil
	}
	raw, err := s.client.Get(ctx, responseStoreKey(responseID))
	if err != nil {
		// Redis-level error — treat as "not found" but log for ops; the
		// caller decides whether to fail open or closed via its own policy.
		slog.Warn("response_store: redis get error",
			"response_id", responseID,
			"error", err,
		)
		return nil, err
	}
	if raw == "" {
		return nil, nil
	}
	var aff ResponseAffinity
	if err := json.Unmarshal([]byte(raw), &aff); err != nil {
		// Corrupt record — treat as miss to avoid wedging routing on bad data.
		slog.Warn("response_store: corrupt record",
			"response_id", responseID,
			"error", err,
		)
		return nil, nil
	}
	return &aff, nil
}

func (s *RedisResponseStore) Put(ctx context.Context, responseID string, aff ResponseAffinity) error {
	if s == nil || s.client == nil || responseID == "" {
		return nil
	}
	if aff.ProviderID == "" || aff.KeyID == "" {
		return fmt.Errorf("response_store: incomplete affinity (provider=%q key=%q)", aff.ProviderID, aff.KeyID)
	}
	payload, err := json.Marshal(aff)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, responseStoreKey(responseID), string(payload), s.ttlSeconds)
}

// NoopResponseStore is the safe default when stateful routing is disabled or
// Redis is not configured. Get always returns (nil, nil); Put is a no-op.
type NoopResponseStore struct{}

func (NoopResponseStore) Get(_ context.Context, _ string) (*ResponseAffinity, error) {
	return nil, nil
}

func (NoopResponseStore) Put(_ context.Context, _ string, _ ResponseAffinity) error {
	return nil
}
