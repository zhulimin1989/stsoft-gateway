package configsync

import "testing"

// B4 safety net: retry budget defaults applied only when caller had
// nothing set. Single-axis configurations should be preserved as the
// caller intended.

func TestRetryBudget_ApplyDefaults_AllZeroGetsDefaults(t *testing.T) {
	c := RetryBudgetConfig{}
	applied := c.ApplyDefaults()
	if !applied {
		t.Fatal("expected applied=true when all axes are zero")
	}
	if c.MaxKeysPerProvider != DefaultRetryBudgetMaxKeysPerProvider {
		t.Errorf("MaxKeysPerProvider = %d, want %d",
			c.MaxKeysPerProvider, DefaultRetryBudgetMaxKeysPerProvider)
	}
	if c.MaxProviders != DefaultRetryBudgetMaxProviders {
		t.Errorf("MaxProviders = %d, want %d",
			c.MaxProviders, DefaultRetryBudgetMaxProviders)
	}
	if c.TotalWallTimeMs != DefaultRetryBudgetTotalWallTimeMs {
		t.Errorf("TotalWallTimeMs = %d, want %d",
			c.TotalWallTimeMs, DefaultRetryBudgetTotalWallTimeMs)
	}
}

func TestRetryBudget_ApplyDefaults_PreservesExplicitConfig(t *testing.T) {
	// User configured only one axis — others must stay zero (= unlimited
	// for that axis per the executor's documented semantics).
	c := RetryBudgetConfig{TotalWallTimeMs: 3000}
	applied := c.ApplyDefaults()
	if applied {
		t.Fatal("expected applied=false when caller has explicit config")
	}
	if c.MaxKeysPerProvider != 0 {
		t.Errorf("MaxKeysPerProvider should stay 0 (unlimited), got %d", c.MaxKeysPerProvider)
	}
	if c.MaxProviders != 0 {
		t.Errorf("MaxProviders should stay 0 (unlimited), got %d", c.MaxProviders)
	}
	if c.TotalWallTimeMs != 3000 {
		t.Errorf("TotalWallTimeMs should stay 3000, got %d", c.TotalWallTimeMs)
	}
}

func TestRetryBudget_ApplyDefaults_NilSafe(t *testing.T) {
	var c *RetryBudgetConfig
	if c.ApplyDefaults() {
		t.Error("nil pointer should return false, not panic")
	}
}
