package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// mockRedisAbuse is an in-memory stub implementing infra.RedisClient for AbuseDetector tests.
type mockRedisAbuse struct {
	mu   sync.Mutex
	data map[string]string
	err  error
	gets int
}

func newMockRedisAbuse() *mockRedisAbuse {
	return &mockRedisAbuse{data: make(map[string]string)}
}

func (m *mockRedisAbuse) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	if m.err != nil {
		return nil, m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	countKey := keys[0]
	banKey := keys[1]
	var threshold int64 = 20
	if len(args) >= 3 {
		if v, ok := args[1].(int64); ok {
			threshold = v
		}
	}

	var cur int64
	fmt.Sscanf(m.data[countKey], "%d", &cur)
	cur++
	m.data[countKey] = fmt.Sprintf("%d", cur)
	if cur >= threshold {
		m.data[banKey] = "1"
	}
	return cur, nil
}

func (m *mockRedisAbuse) Get(_ context.Context, key string) (string, error) {
	if m.err != nil {
		return "", m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets++
	v, ok := m.data[key]
	if !ok {
		return "", infra.ErrRedisNil
	}
	return v, nil
}
func (m *mockRedisAbuse) Set(_ context.Context, k, v string, _ int) error {
	if m.err != nil {
		return m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[k] = v
	return nil
}
func (m *mockRedisAbuse) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *mockRedisAbuse) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (m *mockRedisAbuse) Decr(_ context.Context, _ string) (int64, error)     { return 0, nil }
func (m *mockRedisAbuse) Ping(_ context.Context) error                        { return nil }
func (m *mockRedisAbuse) Publish(_ context.Context, _ string, _ string) error { return nil }
func (m *mockRedisAbuse) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *mockRedisAbuse) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockRedisAbuse) HSet(_ context.Context, _, _, _ string) error        { return nil }
func (m *mockRedisAbuse) HDel(_ context.Context, _, _ string) error           { return nil }
func (m *mockRedisAbuse) Del(_ context.Context, _ string) error                { return nil }
func (m *mockRedisAbuse) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *mockRedisAbuse) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *mockRedisAbuse) Close() error                                    { return nil }

func TestAbuseDetector_Check_NotBanned(t *testing.T) {
	r := newMockRedisAbuse()
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"
	if err := d.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("expected nil for non-banned IP, got %v", err)
	}
}

func TestAbuseDetector_Check_Banned(t *testing.T) {
	r := newMockRedisAbuse()
	r.data["gw:block:ip:{1.2.3.4}"] = "1"
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"
	err := d.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Error("expected error for banned IP")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok || apiErr.HTTPStatus != 403 {
		t.Errorf("expected 403 APIError, got %v", err)
	}
}

func TestAbuseDetector_RecordAuthFailure_AutoBan(t *testing.T) {
	r := newMockRedisAbuse()
	d := NewAbuseDetector(r, 3, 300, 3600) // threshold=3 for fast test
	for i := 0; i < 3; i++ {
		d.RecordAuthFailure(context.Background(), "5.5.5.5")
	}
	r.mu.Lock()
	_, banned := r.data["gw:block:ip:{5.5.5.5}"]
	r.mu.Unlock()
	if !banned {
		t.Error("expected IP to be auto-banned after threshold failures")
	}
}

func TestAbuseDetector_RecordAuthFailure_BelowThreshold_NoBan(t *testing.T) {
	r := newMockRedisAbuse()
	d := NewAbuseDetector(r, 5, 300, 3600)
	d.RecordAuthFailure(context.Background(), "6.6.6.6")
	d.RecordAuthFailure(context.Background(), "6.6.6.6")
	r.mu.Lock()
	_, banned := r.data["gw:block:ip:{6.6.6.6}"]
	r.mu.Unlock()
	if banned {
		t.Error("should not ban before threshold")
	}
}

func TestAbuseDetector_Check_RedisError_FailOpen(t *testing.T) {
	r := &mockRedisAbuse{err: errors.New("redis down"), data: make(map[string]string)}
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "7.7.7.7"
	if err := d.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("expected fail-open on Redis error, got %v", err)
	}
}

func TestAbuseDetector_EmptyIP_Skip(t *testing.T) {
	r := newMockRedisAbuse()
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = ""
	if err := d.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("expected nil for empty IP, got %v", err)
	}
}

func TestAbuseDetector_NilRedis_FailOpen(t *testing.T) {
	d := NewAbuseDetector(nil, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "8.8.8.8"
	if err := d.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("expected nil for nil redis, got %v", err)
	}
	// RecordAuthFailure should not panic
	d.RecordAuthFailure(context.Background(), "8.8.8.8")
}

func TestAbuseDetector_Name(t *testing.T) {
	d := NewAbuseDetector(nil, 20, 300, 3600)
	if d.Name() != "abuse_detector" {
		t.Errorf("expected abuse_detector, got %s", d.Name())
	}
}

func TestAbuseDetector_Check_CachesAllowDecision(t *testing.T) {
	r := newMockRedisAbuse()
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "9.9.9.9"
	req := httptest.NewRequest("POST", "/", nil)

	if err := d.Check(req, rc); err != nil {
		t.Fatalf("expected first check to pass, got %v", err)
	}
	if err := d.Check(req, rc); err != nil {
		t.Fatalf("expected cached allow check to pass, got %v", err)
	}
	if r.gets != 1 {
		t.Fatalf("expected one Redis Get due to local allow cache, got %d", r.gets)
	}
}

func TestAbuseDetector_RecordAuthFailure_SetsLocalBanImmediately(t *testing.T) {
	r := newMockRedisAbuse()
	d := NewAbuseDetector(r, 1, 300, 3600)

	d.RecordAuthFailure(context.Background(), "10.10.10.10")

	rc := model.NewRequestContext(60000)
	rc.ClientIP = "10.10.10.10"
	err := d.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Fatal("expected locally cached ban to reject request")
	}
	if r.gets != 0 {
		t.Fatalf("expected no Redis Get after local ban cache, got %d", r.gets)
	}
}

func (m *mockRedisAbuse) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) { return "", nil }

func (m *mockRedisAbuse) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockRedisAbuse) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }

// TestAbuseDetector_LuaKeys_ShareHashtag pins the Redis-Cluster CROSSSLOT
// fix: the two KEYS passed to luaRecordAuthFail must both contain a
// `{<ip>}` hashtag so they hash to the same slot. Without this, EVAL
// against a Cluster fails with CROSSSLOT and abuse tracking silently
// breaks.
func TestAbuseDetector_LuaKeys_ShareHashtag(t *testing.T) {
	r := newMockRedisAbuse()
	d := NewAbuseDetector(r, 1, 300, 3600) // threshold=1 → ban on first failure
	const ip = "203.0.113.7"

	d.RecordAuthFailure(context.Background(), ip)

	r.mu.Lock()
	defer r.mu.Unlock()

	wantTag := "{" + ip + "}"

	var countKey, banKey string
	for k := range r.data {
		switch {
		case strings.HasPrefix(k, "gw:abuse:auth_fail:"):
			countKey = k
		case strings.HasPrefix(k, "gw:block:ip:"):
			banKey = k
		}
	}
	if countKey == "" {
		t.Fatalf("expected gw:abuse:auth_fail key to be written; got data=%v", r.data)
	}
	if banKey == "" {
		t.Fatalf("expected gw:block:ip key to be written; got data=%v", r.data)
	}
	if !strings.Contains(countKey, wantTag) {
		t.Errorf("count key %q missing hashtag %q", countKey, wantTag)
	}
	if !strings.Contains(banKey, wantTag) {
		t.Errorf("ban key %q missing hashtag %q", banKey, wantTag)
	}

	// Spell out the full canonical forms so a refactor that drops the
	// hashtag from only one of them is caught.
	if !strings.HasPrefix(banKey, "gw:block:ip:{"+ip+"}") {
		t.Errorf("ban key %q must start with gw:block:ip:{<ip>}", banKey)
	}
	if !strings.HasPrefix(countKey, "gw:abuse:auth_fail:{"+ip+"}:") {
		t.Errorf("count key %q must start with gw:abuse:auth_fail:{<ip>}:", countKey)
	}
}

// TestAbuseDetector_CheckBanKey_HasHashtag pins that the GET path uses the
// same hashtag-wrapped key as the Lua writer — otherwise the writer bans
// `gw:block:ip:{ip}` but Check looks up `gw:block:ip:ip` and never sees
// the ban.
func TestAbuseDetector_CheckBanKey_HasHashtag(t *testing.T) {
	r := newMockRedisAbuse()
	d := NewAbuseDetector(r, 20, 300, 3600)
	const ip = "198.51.100.42"

	// Seed only the hashtag-form key. Check must hit it.
	r.data["gw:block:ip:{"+ip+"}"] = "1"

	rc := model.NewRequestContext(60000)
	rc.ClientIP = ip
	err := d.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Fatal("expected Check to surface ban when ban key uses {ip} hashtag")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok || apiErr.HTTPStatus != 403 {
		t.Errorf("expected 403 APIError for banned ip, got %v", err)
	}
}
