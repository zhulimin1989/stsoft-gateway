package auth

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// Design ref: 测试用例 2.3.1 未过期
func TestExpiryChecker_NotExpired(t *testing.T) {
	c := NewExpiryChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{ExpiresAt: time.Now().Unix() + 3600}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil, got: %v", err)
	}
}

// Design ref: 测试用例 2.3.2 永不过期
func TestExpiryChecker_NeverExpires(t *testing.T) {
	c := NewExpiryChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{ExpiresAt: 0}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil, got: %v", err)
	}
}

// Design ref: 测试用例 2.3.3 已过期
func TestExpiryChecker_Expired(t *testing.T) {
	c := NewExpiryChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{ExpiresAt: time.Now().Unix() - 3600}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != model.ErrKeyExpired {
		t.Errorf("expected ErrKeyExpired, got: %v", err)
	}
}

// Design ref: 测试用例 2.3.4 恰好过期（当前秒）
func TestExpiryChecker_ExactlyNow(t *testing.T) {
	now := time.Now()
	c := &ExpiryChecker{now: func() time.Time { return now }}
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{ExpiresAt: now.Unix()}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != model.ErrKeyExpired {
		t.Errorf("expected ErrKeyExpired at exact expiry, got: %v", err)
	}
}

// Design ref: 测试用例 2.3.5 1 秒后过期
func TestExpiryChecker_OneSecondBeforeExpiry(t *testing.T) {
	now := time.Now()
	c := &ExpiryChecker{now: func() time.Time { return now }}
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{ExpiresAt: now.Unix() + 1}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil (not yet expired), got: %v", err)
	}
}
