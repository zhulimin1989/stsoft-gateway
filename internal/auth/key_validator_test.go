package auth

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/model"
)

// testHMACSecret is the fixed secret all key_validator tests use. Tests
// build their expected hash via keyhash.Compute with this same value so
// production and test paths share the algorithm by construction.
const testHMACSecret = "test-hmac-secret-fixture"

func computeHash(key string) string {
	return keyhash.Compute(key, testHMACSecret)
}

type memoryStore struct {
	data map[string]*model.KeyMeta
	err  error
}

func (s *memoryStore) GetByHash(hash string) (*model.KeyMeta, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.data[hash], nil
}

func newTestStore(keys map[string]*model.KeyMeta) *memoryStore {
	return &memoryStore{data: keys}
}

// validKeyMeta returns a canonical (raw key hash, KeyMeta) pair used by the
// auth test suite. After T52 KeyMeta no longer carries KeyHash itself —
// the hash is the Redis Hash field, so tests must compute it independently
// to seed mock stores.
func validKeyMeta() (string, *model.KeyMeta) {
	hash := computeHash("tk-valid-key")
	return hash, &model.KeyMeta{
		KeyID: "key-001",
		ScopeAttrs: map[string]string{
			"tenant_id": "tenant-001",
			"app_id":    "app-001",
		},
		Status: model.KeyStatusActive,
	}
}

// Design ref: 测试用例 2.1.1 合法 Key
func TestKeyValidator_ValidKey(t *testing.T) {
	hash, meta := validKeyMeta()
	store := newTestStore(map[string]*model.KeyMeta{hash: meta})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer tk-valid-key")
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != nil {
		t.Fatalf("expected nil, got: %v", err)
	}
	if rc.KeyID != "key-001" {
		t.Errorf("expected KeyID key-001, got %s", rc.KeyID)
	}
	if got := rc.ScopeAttrs["tenant_id"]; got != "tenant-001" {
		t.Errorf("expected scope_attrs[tenant_id]=tenant-001, got %s", got)
	}
	if got := rc.ScopeAttrs["app_id"]; got != "app-001" {
		t.Errorf("expected scope_attrs[app_id]=app-001, got %q", got)
	}
}

// Design ref: 测试用例 2.1.2 �?Authorization �?
func TestKeyValidator_NoAuthHeader(t *testing.T) {
	store := newTestStore(nil)
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != model.ErrMissingAPIKey {
		t.Errorf("expected ErrMissingAPIKey, got: %v", err)
	}
}

// Design ref: 测试用例 2.1.3 错误格式（无 Bearer�?
func TestKeyValidator_NoBearerPrefix(t *testing.T) {
	store := newTestStore(nil)
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "tk-some-key") // no Bearer prefix
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	// No Bearer prefix �?falls through to other headers �?all empty �?MissingAPIKey
	if err != model.ErrMissingAPIKey {
		t.Errorf("expected ErrMissingAPIKey (no valid auth found), got: %v", err)
	}
}

// Design ref: 测试用例 2.1.4 Key 不存�?
func TestKeyValidator_KeyNotFound(t *testing.T) {
	store := newTestStore(map[string]*model.KeyMeta{})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer tk-notexist")
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != model.ErrKeyNotFound {
		t.Errorf("expected ErrKeyNotFound, got: %v", err)
	}
}

// Design ref: 测试用例 2.1.6 Key 为空字符�?
func TestKeyValidator_EmptyToken(t *testing.T) {
	store := newTestStore(nil)
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer ")
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != model.ErrMissingAPIKey {
		t.Errorf("expected ErrMissingAPIKey (empty Bearer falls through), got: %v", err)
	}
}

func TestKeyValidator_BearerSchemeCaseInsensitive(t *testing.T) {
	hash, meta := validKeyMeta()
	store := newTestStore(map[string]*model.KeyMeta{hash: meta})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "bearer tk-valid-key")
	rc := model.NewRequestContext(60000)

	if err := v.Check(req, rc); err != nil {
		t.Fatalf("expected case-insensitive bearer auth to pass, got %v", err)
	}
}

func TestKeyValidator_TrimSpacesAroundToken(t *testing.T) {
	hash, meta := validKeyMeta()
	store := newTestStore(map[string]*model.KeyMeta{hash: meta})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "  Bearer   tk-valid-key   ")
	rc := model.NewRequestContext(60000)

	if err := v.Check(req, rc); err != nil {
		t.Fatalf("expected trimmed bearer token to pass, got %v", err)
	}
}

// Design ref: 测试用例 2.1.8 store 故障
func TestKeyValidator_StoreError(t *testing.T) {
	store := &memoryStore{err: fmt.Errorf("redis down")}
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer tk-some-key")
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != model.ErrInternal {
		t.Errorf("expected ErrInternal, got: %v", err)
	}
}

// === T11: Auth �?4 种格�?===

// Design ref: 网关接口规范.md �?Priority 2: x-api-key (Anthropic SDK)
func TestKeyValidator_XApiKey(t *testing.T) {
	hash, meta := validKeyMeta()
	store := newTestStore(map[string]*model.KeyMeta{hash: meta})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("x-api-key", "tk-valid-key")
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != nil {
		t.Fatalf("expected nil with x-api-key, got: %v", err)
	}
	if rc.KeyID != "key-001" {
		t.Errorf("expected key-001, got %s", rc.KeyID)
	}
}

func TestKeyValidator_XApiKey_TrimSpaces(t *testing.T) {
	hash, meta := validKeyMeta()
	store := newTestStore(map[string]*model.KeyMeta{hash: meta})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("x-api-key", "  tk-valid-key  ")
	rc := model.NewRequestContext(60000)

	if err := v.Check(req, rc); err != nil {
		t.Fatalf("expected trimmed x-api-key to pass, got %v", err)
	}
}

// Design ref: 网关接口规范.md �?Priority 3: x-goog-api-key (Gemini SDK)
func TestKeyValidator_XGoogApiKey(t *testing.T) {
	hash, meta := validKeyMeta()
	store := newTestStore(map[string]*model.KeyMeta{hash: meta})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/v1beta/models/gemini-2.0-flash:generateContent", nil)
	req.Header.Set("x-goog-api-key", "tk-valid-key")
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != nil {
		t.Fatalf("expected nil with x-goog-api-key, got: %v", err)
	}
}

// Design ref: 网关接口规范.md �?Priority 4: URL query ?key=
func TestKeyValidator_QueryParam(t *testing.T) {
	hash, meta := validKeyMeta()
	store := newTestStore(map[string]*model.KeyMeta{hash: meta})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/v1beta/models/gemini-2.0-flash:generateContent?key=tk-valid-key", nil)
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != nil {
		t.Fatalf("expected nil with ?key= param, got: %v", err)
	}
}

// Bearer has higher priority than x-api-key
func TestKeyValidator_BearerPriorityOverXApiKey(t *testing.T) {
	hash, meta := validKeyMeta()
	store := newTestStore(map[string]*model.KeyMeta{hash: meta})
	v := NewKeyValidator(testHMACSecret, store)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer tk-valid-key")
	req.Header.Set("x-api-key", "tk-different-key") // should be ignored
	rc := model.NewRequestContext(60000)

	err := v.Check(req, rc)
	if err != nil {
		t.Fatalf("expected nil (Bearer wins), got: %v", err)
	}
	if rc.KeyID != "key-001" {
		t.Error("should use Bearer key, not x-api-key")
	}
}

func TestMergeScopeAttrs_NilMeta(t *testing.T) {
	if got := mergeScopeAttrs(nil); got != nil {
		t.Fatalf("expected nil for nil meta, got %v", got)
	}
}

func TestMergeScopeAttrs_AllEmpty(t *testing.T) {
	if got := mergeScopeAttrs(&model.KeyMeta{}); got != nil {
		t.Fatalf("expected nil when all attrs empty, got %v", got)
	}
}

func TestMergeScopeAttrs_PassesThroughScopeAttrs(t *testing.T) {
	// Single source of truth: business identity lives only in ScopeAttrs
	// (publisher V2 spec §23.2). mergeScopeAttrs is now a defensive copy
	// that drops empty values; no hard-field backfill.
	meta := &model.KeyMeta{
		ScopeAttrs: map[string]string{
			"tenant_id":    "acme",
			"workspace_id": "engineering",
			"app_id":       "billing",
		},
	}
	got := mergeScopeAttrs(meta)
	if got["tenant_id"] != "acme" ||
		got["workspace_id"] != "engineering" ||
		got["app_id"] != "billing" {
		t.Fatalf("scope attrs should pass through verbatim: %v", got)
	}
}

func TestMergeScopeAttrs_CustomKeysCarriedThrough(t *testing.T) {
	meta := &model.KeyMeta{
		ScopeAttrs: map[string]string{
			"tenant_id": "acme",
			"project":   "p-9001",
			"usr.env":   "prod",
		},
	}
	got := mergeScopeAttrs(meta)
	if got["project"] != "p-9001" {
		t.Fatalf("expected custom 'project' key carried through, got %q", got["project"])
	}
	if got["usr.env"] != "prod" {
		t.Fatalf("expected 'usr.env' key carried through, got %q", got["usr.env"])
	}
}

func TestMergeScopeAttrs_EmptyValuesNotWritten(t *testing.T) {
	meta := &model.KeyMeta{
		ScopeAttrs: map[string]string{
			"tenant_id":    "acme",
			"workspace_id": "",
			"app_id":       "",
			"team":         "",
		},
	}
	got := mergeScopeAttrs(meta)
	if _, ok := got["workspace_id"]; ok {
		t.Fatalf("empty workspace_id should be dropped, got %v", got)
	}
	if _, ok := got["app_id"]; ok {
		t.Fatalf("empty app_id should be dropped, got %v", got)
	}
	if _, ok := got["team"]; ok {
		t.Fatalf("empty 'team' should be dropped, got %v", got)
	}
	if got["tenant_id"] != "acme" {
		t.Fatalf("non-empty tenant_id should be present, got %v", got)
	}
}

func TestKeyValidator_PopulatesScopeAttrs(t *testing.T) {
	hash := computeHash("scope-attrs-key")
	store := newTestStore(map[string]*model.KeyMeta{
		hash: {
			KeyID: "k_scope",
			ScopeAttrs: map[string]string{
				"tenant_id":    "acme",
				"workspace_id": "engineering",
			},
			Status: model.KeyStatusActive,
		},
	})
	v := NewKeyValidator(testHMACSecret, store)
	req := httptest.NewRequest("POST", "/v1/chat", nil)
	req.Header.Set("Authorization", "Bearer scope-attrs-key")
	rc := model.NewRequestContext(60000)
	if err := v.Check(req, rc); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if rc.ScopeAttrs["tenant_id"] != "acme" {
		t.Fatalf("expected rc.ScopeAttrs[tenant_id]=acme, got %q", rc.ScopeAttrs["tenant_id"])
	}
	if rc.ScopeAttrs["workspace_id"] != "engineering" {
		t.Fatalf("expected rc.ScopeAttrs[workspace_id]=engineering, got %q", rc.ScopeAttrs["workspace_id"])
	}
	if rc.ScopeAttrs["tenant_id"] != "acme" {
		t.Fatalf("expected rc.ScopeAttrs[tenant_id]=acme, got %q", rc.ScopeAttrs["tenant_id"])
	}
}

func TestKeyValidator_PopulatesProductRouteScopeFromKeyMeta(t *testing.T) {
	hash := computeHash("route-scope-key")
	store := newTestStore(map[string]*model.KeyMeta{
		hash: {
			KeyID: "k_route",
			ScopeAttrs: map[string]string{
				"product_id":    "prod_coding",
				"user_id":       "trusted_user",
				"segment_ids":   "seg_vip,seg_test",
				"client_compat": "responses",
			},
			Status: model.KeyStatusActive,
		},
	})
	v := NewKeyValidator(testHMACSecret, store)
	req := httptest.NewRequest("POST", "/v1/chat", nil)
	req.Header.Set("Authorization", "Bearer route-scope-key")
	rc := model.NewRequestContext(60000)
	rc.EndUser = "body_user_must_not_be_trusted"

	if err := v.Check(req, rc); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if rc.ProductID != "prod_coding" {
		t.Fatalf("ProductID=%q, want prod_coding", rc.ProductID)
	}
	if rc.UserID != "trusted_user" {
		t.Fatalf("UserID=%q, want trusted_user from KeyMeta.ScopeAttrs", rc.UserID)
	}
	if rc.UserID == rc.EndUser {
		t.Fatal("route_graph user_id must not be sourced from request body EndUser")
	}
	if got, want := rc.SegmentIDs, []string{"seg_vip", "seg_test"}; !stringSlicesEqual(got, want) {
		t.Fatalf("SegmentIDs=%v, want %v", got, want)
	}
	if rc.ClientCompat != "responses" {
		t.Fatalf("ClientCompat=%q, want responses", rc.ClientCompat)
	}
}

func TestKeyValidator_RejectsInvalidProductRouteSegmentIDs(t *testing.T) {
	hash := computeHash("bad-route-scope-key")
	store := newTestStore(map[string]*model.KeyMeta{
		hash: {
			KeyID: "k_bad_route",
			ScopeAttrs: map[string]string{
				"product_id":  "prod_coding",
				"segment_ids": "seg_ok,seg/bad",
			},
			Status: model.KeyStatusActive,
		},
	})
	v := NewKeyValidator(testHMACSecret, store)
	req := httptest.NewRequest("POST", "/v1/chat", nil)
	req.Header.Set("Authorization", "Bearer bad-route-scope-key")
	rc := model.NewRequestContext(60000)

	if err := v.Check(req, rc); err != model.ErrInvalidKeyPolicy {
		t.Fatalf("Check error=%v, want ErrInvalidKeyPolicy", err)
	}
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
