package outbox

import (
	"testing"
	"time"
)

func TestDefaultBackoff_Schedule(t *testing.T) {
	cases := []struct {
		attemptsMade int
		want         time.Duration
	}{
		{0, 1 * time.Second},
		{1, 1 * time.Second},
		{2, 5 * time.Second},
		{3, 30 * time.Second},
		{4, 1 * time.Minute},
		{5, 2 * time.Minute},
		{6, 5 * time.Minute},
		{7, 10 * time.Minute},
		{8, 20 * time.Minute},
		{9, 30 * time.Minute},
		{10, 30 * time.Minute},
		{11, 30 * time.Minute},
		{12, 0},
		{99, 0},
	}
	for _, c := range cases {
		if got := DefaultBackoff(c.attemptsMade); got != c.want {
			t.Errorf("DefaultBackoff(%d) = %v, want %v", c.attemptsMade, got, c.want)
		}
	}
}

func TestIsTerminal(t *testing.T) {
	if IsTerminal(11) {
		t.Error("11 attempts should not be terminal")
	}
	if !IsTerminal(12) {
		t.Error("12 attempts should be terminal")
	}
	if !IsTerminal(99) {
		t.Error("over-limit should be terminal")
	}
}
