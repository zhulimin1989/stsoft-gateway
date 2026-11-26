package observe

// processRegion holds the gateway deployment region resolved from
// GATEWAY_REGION at startup. It is set via SetProcessRegion before the
// HTTP server begins accepting requests and is never mutated afterward,
// so reads from the request hot path do not need synchronization (the
// goroutine that starts request handlers happens-after SetProcessRegion).
//
// The value is stamped onto every RequestEvent's decision.region field so
// control-server can slice analytics by region without each pod having to
// thread the constant through RequestContext.
var processRegion string

// SetProcessRegion records the gateway deployment region for inclusion in
// emitted RequestEvents. Call once at startup; subsequent calls overwrite
// (test helpers rely on this).
func SetProcessRegion(r string) {
	processRegion = r
}

func processRegionValue() string {
	return processRegion
}
