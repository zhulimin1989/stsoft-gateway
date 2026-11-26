package auth

import (
	"errors"
	"net/http"

	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/model"
)

// KeyMetaStore abstracts KeyMeta lookup (LRU, Redis, PG, etc.).
type KeyMetaStore interface {
	GetByHash(hash string) (*model.KeyMeta, error)
}

// KeyValidator extracts the API key from request (4 formats), hashes it, and looks up KeyMeta.
// Design ref: 网关接口规范.md — Auth Header 4 种格式
// Priority: Authorization Bearer > x-api-key > x-goog-api-key > ?key=
//
// hashKey uses keyhash.Compute (HMAC-SHA256 keyed by hmacSecret) — must
// match control-server's internal/keyhash side or every issued key fails
// here. The shared secret is sourced from yaml `auth.hmac_secret` with
// `${HMAC_SECRET}` env interpolation at deploy time.
type KeyValidator struct {
	store      KeyMetaStore
	hmacSecret string
}

// NewKeyValidator panics if hmacSecret is empty so misconfiguration surfaces
// loudly at startup — a silent fallback to an unkeyed digest would still
// produce hashes that match nothing.
func NewKeyValidator(hmacSecret string, store KeyMetaStore) *KeyValidator {
	if hmacSecret == "" {
		panic("auth: NewKeyValidator called with empty HMAC secret; configure auth.hmac_secret in gateway.yaml or set HMAC_SECRET env var")
	}
	return &KeyValidator{store: store, hmacSecret: hmacSecret}
}

func (v *KeyValidator) Name() string { return "key_validator" }

func (v *KeyValidator) Check(r *http.Request, rc *model.RequestContext) error {
	token := v.extractKey(r)
	if token == "" {
		return model.ErrMissingAPIKey
	}

	hash := v.hashKey(token)

	meta, err := v.store.GetByHash(hash)
	if err != nil {
		// Distinguish publisher-side contract violations (bad policy
		// schema on this key) from real internal infra errors (Redis
		// down, parse failure on encrypted blob, etc.). The former is
		// a 422 — the request is well-formed, the platform config for
		// this key is not; client retry won't help. The latter stays
		// 500. See model.ErrInvalidKeyPolicy doc for rationale.
		if errors.Is(err, model.ErrInvalidKeyPolicy) {
			return model.ErrInvalidKeyPolicy
		}
		return model.ErrInternal
	}
	if meta == nil {
		return model.ErrKeyNotFound
	}

	// T52: subtle.ConstantTimeCompare against meta.KeyHash removed; the
	// HGET-by-hash path doesn't leak per-byte timing (Redis returns the
	// whole value or nil — same time either way), and meta.KeyHash field
	// itself was removed.

	rc.KeyID = meta.KeyID
	rc.KeyHash = hash
	rc.Meta = meta
	rc.ScopeAttrs = mergeScopeAttrs(meta)
	if err := rc.ExtractProductRouteScope(); err != nil {
		return model.ErrInvalidKeyPolicy
	}

	return nil
}

// mergeScopeAttrs returns a defensive copy of meta.ScopeAttrs with empty
// values dropped. Downstream MatchScope-style consumers see "scope undeclared"
// (key absent) rather than "scope=empty". Single source of truth — no
// hard-field backfill (those fields were removed in publisher V2 spec §23.2).
func mergeScopeAttrs(meta *model.KeyMeta) map[string]string {
	if meta == nil || len(meta.ScopeAttrs) == 0 {
		return nil
	}
	out := make(map[string]string, len(meta.ScopeAttrs))
	for k, v := range meta.ScopeAttrs {
		if v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (v *KeyValidator) extractKey(r *http.Request) string {
	return ExtractAPIKey(r)
}

func (v *KeyValidator) hashKey(key string) string {
	return keyhash.Compute(key, v.hmacSecret)
}
