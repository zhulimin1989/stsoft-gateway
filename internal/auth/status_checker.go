package auth

import (
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// StatusChecker validates the key status (active/suspended/revoked).
// Design ref: 网关功能.md 二-2 userKey 状态检查
type StatusChecker struct{}

func NewStatusChecker() *StatusChecker { return &StatusChecker{} }

func (c *StatusChecker) Name() string { return "status_checker" }

func (c *StatusChecker) Check(r *http.Request, rc *model.RequestContext) error {
	if rc.Meta == nil {
		return model.ErrInternal
	}

	switch rc.Meta.Status {
	case model.KeyStatusActive:
		return nil
	case model.KeyStatusSuspended:
		return model.ErrKeySuspended
	case model.KeyStatusRevoked:
		return model.ErrKeyRevoked
	default:
		return model.ErrInternal
	}
}
