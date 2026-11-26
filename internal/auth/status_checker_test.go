package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Design ref: 测试用例 2.2.1 status=active
func TestStatusChecker_Active(t *testing.T) {
	c := NewStatusChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{Status: model.KeyStatusActive}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil, got: %v", err)
	}
}

// Design ref: 测试用例 2.2.2 status=suspended
func TestStatusChecker_Suspended(t *testing.T) {
	c := NewStatusChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{Status: model.KeyStatusSuspended}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != model.ErrKeySuspended {
		t.Errorf("expected ErrKeySuspended, got: %v", err)
	}
}

// Design ref: 测试用例 2.2.3 status=revoked
func TestStatusChecker_Revoked(t *testing.T) {
	c := NewStatusChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{Status: model.KeyStatusRevoked}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != model.ErrKeyRevoked {
		t.Errorf("expected ErrKeyRevoked, got: %v", err)
	}
}

func TestStatusChecker_NilMeta(t *testing.T) {
	c := NewStatusChecker()
	rc := model.NewRequestContext(60000)

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != model.ErrInternal {
		t.Errorf("expected ErrInternal for nil meta, got: %v", err)
	}
}
