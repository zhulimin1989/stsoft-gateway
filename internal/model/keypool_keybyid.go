package model

import "strings"

// KeyByID returns the pool key with the given stable id (PoolKey.ID)
// belonging to providerID, scanning both the provider bucket and any
// provider:model buckets. Read-only accessor added for the ADR-0017 video
// job pinned poll channel: the job id payload carries up_key_ref = the
// PoolKey.ID that created the upstream task, and polling MUST reuse that
// exact credential (task visibility is per upstream account).
//
// Deliberately does NOT filter on Status / IsCooling: routing-time health
// gates (cooling, auth_degraded) answer "should new work land on this
// key" — a pinned poll of an already-created upstream task is not new
// work. Callers decide usability from the returned key (e.g. require
// Plaintext to be present).
func (p *KeyPool) KeyByID(providerID, keyID string) (PoolKey, bool) {
	if p == nil || providerID == "" || keyID == "" {
		return PoolKey{}, false
	}
	snap := p.load()
	if k, ok := findPoolKeyByID(snap.byProvider[providerID], keyID); ok {
		return k, true
	}
	prefix := providerID + ":"
	for bucket, keys := range snap.byProvider {
		if !strings.HasPrefix(bucket, prefix) {
			continue
		}
		if k, ok := findPoolKeyByID(keys, keyID); ok {
			return k, true
		}
	}
	return PoolKey{}, false
}

func findPoolKeyByID(keys []PoolKey, keyID string) (PoolKey, bool) {
	for i := range keys {
		if keys[i].ID == keyID {
			return keys[i], true
		}
	}
	return PoolKey{}, false
}
