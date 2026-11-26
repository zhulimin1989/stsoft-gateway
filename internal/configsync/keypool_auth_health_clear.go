package configsync

import "context"

// KeyHealthClearer is the minimum surface ConfigLoader uses to ask the
// runtime auth_health tracker (internal/runtime/auth_health) to drop a
// degraded marker for a specific PoolKey. Production binding:
// *runtime.AuthHealth (its Clear method matches this signature).
//
// Decoupling rationale: configsync sits BELOW runtime (runtime imports
// configsync types). Defining the interface here keeps configsync free
// of any runtime import while letting cmd/gateway wire the dependency
// at startup with SetKeyHealthClearer.
//
// PR-22BA 2026-05-22 — added so admin re-issue (new ciphertext for an
// existing key_id) clears the auth_degraded TTL immediately instead of
// having the new key wait out the 15-min cooling window.
type KeyHealthClearer interface {
	Clear(ctx context.Context, poolKeyID string)
}

// SetKeyHealthClearer wires the runtime auth-health tracker into the
// config loader. When ReloadKeyPool detects a Ciphertext rotation for
// an existing PoolKey.ID, it calls clearer.Clear(keyID) — giving the
// freshly-issued credential a clean slate. nil-safe.
func (l *ConfigLoader) SetKeyHealthClearer(c KeyHealthClearer) {
	l.keyHealthClearer = c
}

// emitCiphertextRotationClears compares an old PoolKey snapshot against
// the freshly-loaded one and calls clearer.Clear(keyID) for every
// PoolKey whose Ciphertext changed (same KeyID, different Ciphertext).
//
// Triggers Clear ONLY on rotation:
//   - new KeyID (didn't exist before)   → no Clear
//   - deleted KeyID (gone from new set) → no Clear
//   - unchanged Ciphertext              → no Clear
//   - same KeyID, new Ciphertext        → Clear(keyID) ← admin re-issue
//
// Best-effort: the runtime tracker tolerates missing markers gracefully,
// so calling Clear for a never-degraded key is a no-op.
func emitCiphertextRotationClears(ctx context.Context, clearer KeyHealthClearer, old, fresh []KeyPoolEntry) {
	if clearer == nil || len(old) == 0 || len(fresh) == 0 {
		return
	}
	oldCipher := make(map[string]string, len(old))
	for _, e := range old {
		oldCipher[e.KeyID] = e.Ciphertext
	}
	for _, e := range fresh {
		if prev, ok := oldCipher[e.KeyID]; ok && prev != e.Ciphertext {
			clearer.Clear(ctx, e.KeyID)
		}
	}
}
