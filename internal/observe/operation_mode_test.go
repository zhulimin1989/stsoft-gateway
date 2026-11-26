package observe

import (
	"testing"
)

func TestOperationMode_String(t *testing.T) {
	cases := map[OperationMode]string{
		OperationModeNormal:   "normal",
		OperationModeDegraded: "degraded",
		OperationModeDisaster: "disaster",
		OperationModeDown:     "down",
		OperationMode(99):     "unknown",
	}
	for m, want := range cases {
		if got := m.String(); got != want {
			t.Errorf("mode %d: got %q, want %q", m, got, want)
		}
	}
}

func TestOperationMode_GetSet(t *testing.T) {
	// Reset to known state — atomic.Int32 persists across tests.
	SetOperationMode(OperationModeNormal)
	if got := GetOperationMode(); got != OperationModeNormal {
		t.Fatalf("expected normal after reset, got %s", got)
	}

	SetOperationMode(OperationModeDegraded)
	if got := GetOperationMode(); got != OperationModeDegraded {
		t.Fatalf("expected degraded, got %s", got)
	}

	SetOperationMode(OperationModeDisaster)
	if got := GetOperationMode(); got != OperationModeDisaster {
		t.Fatalf("expected disaster, got %s", got)
	}

	// Recovery
	SetOperationMode(OperationModeNormal)
	if got := GetOperationMode(); got != OperationModeNormal {
		t.Fatalf("expected normal after recovery, got %s", got)
	}
}

func TestOperationMode_IdempotentSet(t *testing.T) {
	// Same-mode writes should not emit metric churn.
	SetOperationMode(OperationModeNormal)
	SetOperationMode(OperationModeNormal)
	SetOperationMode(OperationModeNormal)
	if got := GetOperationMode(); got != OperationModeNormal {
		t.Fatalf("repeated SetOperationMode(normal) should keep state stable")
	}
}
