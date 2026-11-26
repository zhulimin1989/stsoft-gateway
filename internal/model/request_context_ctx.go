package model

import "context"

// requestContextKey is the unexported context key for RequestContext. It's a
// package-local type so external packages cannot accidentally collide with
// the same value.
type requestContextKey struct{}

// WithRequestContext binds rc to ctx so downstream components called with
// the returned context (e.g. routing selectors invoked by the dispatcher)
// can pull rc out via RequestContextFromContext. Used to thread per-request
// audit / decision data into process-level singletons like the selector
// without changing every interface signature to take *RequestContext.
//
// Passing nil rc is allowed but produces a context that returns (nil, false)
// from RequestContextFromContext — equivalent to never having bound one.
func WithRequestContext(ctx context.Context, rc *RequestContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if rc == nil {
		return ctx
	}
	return context.WithValue(ctx, requestContextKey{}, rc)
}

// RequestContextFromContext returns the *RequestContext previously bound
// via WithRequestContext. ok=false indicates no rc is bound — callers
// should treat that as "skip the per-request side effect" (e.g. audit
// emitters become no-ops).
func RequestContextFromContext(ctx context.Context) (*RequestContext, bool) {
	if ctx == nil {
		return nil, false
	}
	rc, ok := ctx.Value(requestContextKey{}).(*RequestContext)
	if !ok || rc == nil {
		return nil, false
	}
	return rc, true
}
