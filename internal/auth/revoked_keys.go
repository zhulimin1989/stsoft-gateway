package auth

import (
	"net/http"
	"strings"
	"sync"

	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/model"
)

// RevokedKeysChecker rejects requests whose API key hash is in the
// publisher-managed gw:revoked_keys Set. Mirrors IPBlocklistChecker:
// runs as one of the first chain steps so known-bad keys never reach
// the per-key rate-limit counters or the KeyMeta LRU.
//
// Two write paths feed the set:
//
//   - User namespace POST /user/api/v1/revoked-keys (and bulk variants)
//   - SRE namespace POST /sre/api/v1/keys/{key_hash}/disable
//
// Both paths SADD to gw:revoked_keys + PUBLISH a security_update.
// ConfigSubscriber's security handler calls Loader.ReloadSecurity which
// pulls the full Set via SMEMBERS, then this checker is refreshed via
// UpdateRevokedSet.
//
// The hash function MUST match KeyValidator.hashKey (HMAC-SHA256 keyed by
// the gateway's hmac_secret — see internal/auth/keyhash). Re-computing
// here saves one chain ordering constraint: RevokedKeysChecker can run
// before KeyValidator and reject without touching Redis. The double-hash
// cost is ~hundreds of nanoseconds per request, negligible vs the LRU +
// Redis lookup KeyValidator would do.
//
// 2026-05-18 (PR-22H): switched from plain SHA-256 to HMAC-SHA256 to fix
// a silent security bug — publisher writes HMAC hashes into gw:revoked_keys
// (caller computes them with the same secret), but this checker was
// hashing with plain SHA-256, making every revocation a no-op (set hit
// permanently false). The bug was on every gateway build since the
// keyhash package was restored on 2026-05-16.
type RevokedKeysChecker struct {
	mu      sync.RWMutex
	revoked map[string]struct{} // key_hash hex → present
	secret  string              // HMAC secret; must match KeyValidator.hmacSecret
}

func NewRevokedKeysChecker(hmacSecret string) *RevokedKeysChecker {
	return &RevokedKeysChecker{
		revoked: make(map[string]struct{}),
		secret:  hmacSecret,
	}
}

func (c *RevokedKeysChecker) Name() string { return "revoked_keys" }

// UpdateRevokedSet swaps in a fresh hash set from gw:revoked_keys
// SMEMBERS. Called by ConfigSubscriber.commitSecurity on every security
// reload.
func (c *RevokedKeysChecker) UpdateRevokedSet(hashes []string) {
	next := make(map[string]struct{}, len(hashes))
	for _, h := range hashes {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			next[h] = struct{}{}
		}
	}
	c.mu.Lock()
	c.revoked = next
	c.mu.Unlock()
}

func (c *RevokedKeysChecker) Check(r *http.Request, _ *model.RequestContext) error {
	c.mu.RLock()
	size := len(c.revoked)
	c.mu.RUnlock()
	if size == 0 {
		return nil
	}
	// Audit #48 fix: shared lenient extractor — must match KeyValidator
	// to avoid bypass via Bearer case/whitespace drift.
	token := ExtractAPIKey(r)
	if token == "" {
		return nil // KeyValidator will return MissingAPIKey shortly
	}
	if c.secret == "" {
		// Mis-wired (constructor not given hmac secret). Fail-open here
		// so a misconfigured dev env doesn't hard-reject every request;
		// KeyValidator runs immediately after and will still hit the
		// "empty secret" panic that surfaces the bug.
		return nil
	}
	hash := keyhash.Compute(token, c.secret)
	c.mu.RLock()
	_, hit := c.revoked[hash]
	c.mu.RUnlock()
	if !hit {
		return nil
	}
	// Type uses OpenAI canonical 5-class taxonomy. Code carries the
	// specific reason. (Pre-2026-05-20 emitted Type="auth_error" which
	// was missed in the OpenAI-canonical cleanup pass — fixed here.)
	return &model.APIError{
		HTTPStatus: http.StatusUnauthorized,
		Type:       "authentication_error",
		Code:       "key_revoked",
		Message:    "API key has been revoked",
	}
}

// extractAPIKey (legacy local copy) removed 2026-05-20 — audit #48.
// Bug: strict "Bearer " HasPrefix on Authorization header allowed
// requests with "bearer tk-xxx" (lowercase) or " Bearer tk-xxx"
// (leading whitespace) to BYPASS this checker:
//   - KeyValidator's extractKey is lenient: TrimSpace + ToLower("bearer ")
//     → extracts the token, authenticates the user
//   - This checker's extractAPIKey was strict: "Bearer " HasPrefix
//     → got "" → no hash → revoked set never matched
//   → revoked keys still authenticated as long as client used the
//     lowercase / leading-space variant
//
// Fixed by routing to the shared ExtractAPIKey in extract_apikey.go,
// which is the canonical lenient implementation. The two checkers
// now provably extract identical tokens for identical headers.
