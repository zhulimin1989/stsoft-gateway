package ingress

// init opens the readiness gate by default for unit tests in this
// package. Production main.go MUST call MarkReady() explicitly after
// config loads — the zero-value (closed) is the production-correct
// initial state. Tests that exercise readiness behavior (the closed-
// gate / drain paths) call ReadinessGate.Store(false) or MarkDraining
// themselves to flip it back; the rest of the test suite assumes a
// ready server.
func init() {
	MarkReady()
}
