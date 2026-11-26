package auth

import (
	"net/http"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// ExpiryChecker validates that the key has not expired.
// Design ref: 网关功能.md 二-3 userKey 过期检查
type ExpiryChecker struct {
	now func() time.Time // injectable for testing
}

func NewExpiryChecker() *ExpiryChecker {
	return &ExpiryChecker{now: time.Now}
}

func (c *ExpiryChecker) Name() string { return "expiry_checker" }

func (c *ExpiryChecker) Check(r *http.Request, rc *model.RequestContext) error {
	if rc.Meta == nil {
		return model.ErrInternal
	}

	// expires_at = 0 means never expires
	if rc.Meta.ExpiresAt == 0 {
		return nil
	}

	if c.now().Unix() >= rc.Meta.ExpiresAt {
		return model.ErrKeyExpired
	}

	return nil
}
