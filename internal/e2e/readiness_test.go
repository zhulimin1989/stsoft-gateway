package e2e

import "github.com/tokenplatform/gateway/internal/ingress"

// init opens the readiness gate by default for E2E tests. Production
// main.go explicitly calls ingress.MarkReady() after config load; tests
// don't go through the wire functions so they need this short-circuit.
//
// Spec: docs/2026-05-14-gateway-event-reliability-and-dr-design.md §4
func init() {
	ingress.MarkReady()
}
