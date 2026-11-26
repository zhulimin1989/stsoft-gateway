package dispatch

import (
	"github.com/tokenplatform/gateway/internal/model"
)

// ClassifyError is a thin re-export so dispatch callers keep their
// import path. The actual classification logic now lives in
// internal/model.ClassifyError so runtime/scoped_cb.go can consume the
// same source-of-truth without creating a runtime → dispatch import
// cycle (dispatch already depends on runtime via ScopedCB).
//
// Design ref: docs/2026-05-15-fallback-strategy-matrix-design.md §3.2.
func ClassifyError(res *model.UpstreamResult, rc *model.RequestContext) model.ErrorClass {
	return model.ClassifyError(res, rc)
}
