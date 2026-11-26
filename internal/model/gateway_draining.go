package model

import "sync/atomic"

// gatewayDraining is set for the rest of the process once graceful
// shutdown begins (ingress.MarkDraining). Stream classification uses it
// to tell SIGTERM / http.Server.Shutdown cancels from a real client hangup.
var gatewayDraining atomic.Bool

// MarkGatewayDraining records that this process is leaving the serving
// set. Idempotent.
func MarkGatewayDraining() {
	gatewayDraining.Store(true)
}

// MarkGatewayReady clears the draining mark after a successful ready
// transition (startup or test reset).
func MarkGatewayReady() {
	gatewayDraining.Store(false)
}

// GatewayDraining reports whether graceful shutdown has started.
func GatewayDraining() bool {
	return gatewayDraining.Load()
}
