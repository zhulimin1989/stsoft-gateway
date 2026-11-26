package streaming

import "context"

// MetaStore is the abstract Hash store for SessionMeta. Production impl
// is Redis-backed (HSET / HGETALL / EXPIRE), tests / off-path use NoOp.
//
// Contract:
//   - Put creates or overwrites the meta record. Idempotent: replay-safe.
//     Implementations apply TTL on each Put (R: streamSessionTTL).
//   - Get returns (nil, nil) for not-found (NOT an error) so callers can
//     distinguish "expired / never existed" from "real failure".
//   - UpdateState is a fast partial update for the state machine field
//     (saves a full HSET roundtrip on the hot state-transition path).
//   - Delete is used by Clear-on-expire / admin paths.
//
// Owner-gate enforcement happens at the CALLER (resume / retrieve
// handlers), not at the store. The store just persists what it's told.
type MetaStore interface {
	Put(ctx context.Context, meta *SessionMeta) error
	Get(ctx context.Context, requestID string) (*SessionMeta, error)
	UpdateState(ctx context.Context, requestID string, state SessionState) error
	Delete(ctx context.Context, requestID string) error
}

// NoOpMetaStore is the default zero-config store; every method returns
// nil result + nil error. Used when PersistenceLevel == off and in
// tests that don't care about meta persistence.
type NoOpMetaStore struct{}

func (NoOpMetaStore) Put(_ context.Context, _ *SessionMeta) error  { return nil }
func (NoOpMetaStore) Get(_ context.Context, _ string) (*SessionMeta, error) {
	return nil, nil
}
func (NoOpMetaStore) UpdateState(_ context.Context, _ string, _ SessionState) error {
	return nil
}
func (NoOpMetaStore) Delete(_ context.Context, _ string) error { return nil }
