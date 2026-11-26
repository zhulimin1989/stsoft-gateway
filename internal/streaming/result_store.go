package streaming

import "context"

// ResultStore persists the canonical end-of-generation state — the
// payload behind /v1/gateway/sessions/{id}/result (PR-5 endpoint).
//
// Contract:
//   - Put writes (or overwrites) the terminal state. Implementations
//     apply resultTTL (default 24h — outlives the frames Stream so
//     "I lost connection but my generation already finished hours ago"
//     can still retrieve a final answer).
//   - Get returns (nil, nil) for not-found, matching MetaStore.Get
//     semantics.
//
// Why result is its OWN store and not a field on SessionMeta:
//   - Meta is mutable up to finalize; result is write-once after
//     finalize. Different mutation pattern → different store.
//   - Meta TTL is shorter (frames TTL = 1h default) than result TTL
//     (24h). Two separate Redis keys with two separate EXPIRE values.
//   - Retrieve endpoint may need ResultStore even after MetaStore has
//     expired — see §4.6 "frames trimmed but result still readable".
type ResultStore interface {
	Put(ctx context.Context, requestID string, terminal TerminalState) error
	Get(ctx context.Context, requestID string) (*TerminalState, error)
}

// NoOpResultStore is the default zero-config store; Put returns nil and
// Get returns (nil, nil). Used when PersistenceLevel == off (no result
// persisted) and in tests.
type NoOpResultStore struct{}

func (NoOpResultStore) Put(_ context.Context, _ string, _ TerminalState) error { return nil }
func (NoOpResultStore) Get(_ context.Context, _ string) (*TerminalState, error) {
	return nil, nil
}
