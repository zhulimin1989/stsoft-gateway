package ingress

import "testing"

func TestConnectionMetrics_SSEActive(t *testing.T) {
	m := &connMetrics{}
	if m.SSEActiveCount() != 0 {
		t.Fatal("expected 0 initial SSEActive")
	}
	m.SSEActive.Add(1)
	if m.SSEActiveCount() != 1 {
		t.Fatalf("expected 1, got %d", m.SSEActiveCount())
	}
	m.SSEActive.Add(-1)
	if m.SSEActiveCount() != 0 {
		t.Fatalf("expected 0 after dec, got %d", m.SSEActiveCount())
	}
}

// Gate starts CLOSED (zero-value false); MarkReady opens it explicitly
// after config load completes — see metrics.go ReadinessGate doc.
func TestReadinessGate_StartsClosed(t *testing.T) {
	// Reset to known-zero state in case other tests in this package
	// have flipped it (atomic.Bool isn't reset between tests).
	ReadinessGate.Store(false)
	startupComplete.Store(false)
	if IsReady() {
		t.Fatal("ReadinessGate should start CLOSED — pods must not enter LB until config is loaded")
	}
	MarkReady()
	if !IsReady() {
		t.Fatal("MarkReady should open the gate")
	}
	MarkDraining()
	if IsReady() {
		t.Fatal("MarkDraining should close the gate")
	}
}
