package engine

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestLocalConcurrencyLimiter_AcquireUpToLimit(t *testing.T) {
	l := NewLocalConcurrencyLimiter()
	for i := 1; i <= 3; i++ {
		count, err := l.Acquire(context.Background(), "k", 3)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		if int(count) != i {
			t.Errorf("acquire %d: got count %d", i, count)
		}
	}
}

func TestLocalConcurrencyLimiter_RejectsBeyondLimit(t *testing.T) {
	l := NewLocalConcurrencyLimiter()
	_, _ = l.Acquire(context.Background(), "k", 2)
	_, _ = l.Acquire(context.Background(), "k", 2)
	_, err := l.Acquire(context.Background(), "k", 2)
	if !errors.Is(err, ErrConcurrencyExceeded) {
		t.Errorf("expected ErrConcurrencyExceeded, got %v", err)
	}
}

func TestLocalConcurrencyLimiter_ReleaseFreesSlot(t *testing.T) {
	l := NewLocalConcurrencyLimiter()
	_, _ = l.Acquire(context.Background(), "k", 1)
	if _, err := l.Acquire(context.Background(), "k", 1); !errors.Is(err, ErrConcurrencyExceeded) {
		t.Fatal("expected limit reached before release")
	}
	if err := l.Release(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Acquire(context.Background(), "k", 1); err != nil {
		t.Errorf("after release, acquire should succeed: %v", err)
	}
}

func TestLocalConcurrencyLimiter_ReleaseBelowZero_NoOp(t *testing.T) {
	l := NewLocalConcurrencyLimiter()
	// Releasing a key that was never acquired must not panic / go negative.
	if err := l.Release(context.Background(), "missing"); err != nil {
		t.Fatal(err)
	}
	if got := l.Current("missing"); got != 0 {
		t.Errorf("count should stay 0, got %d", got)
	}
}

func TestLocalConcurrencyLimiter_ZeroLimit_AllowsAll(t *testing.T) {
	l := NewLocalConcurrencyLimiter()
	for i := 0; i < 100; i++ {
		if _, err := l.Acquire(context.Background(), "k", 0); err != nil {
			t.Fatalf("limit=0 should be unlimited, got %v at iter %d", err, i)
		}
	}
}

func TestLocalConcurrencyLimiter_PerKeyIsolation(t *testing.T) {
	l := NewLocalConcurrencyLimiter()
	_, _ = l.Acquire(context.Background(), "a", 1)
	if _, err := l.Acquire(context.Background(), "a", 1); !errors.Is(err, ErrConcurrencyExceeded) {
		t.Fatal("key a should be exhausted")
	}
	if _, err := l.Acquire(context.Background(), "b", 1); err != nil {
		t.Errorf("key b should be independent: %v", err)
	}
}

func TestLocalConcurrencyLimiter_Concurrent(t *testing.T) {
	l := NewLocalConcurrencyLimiter()
	const goroutines = 64
	const limit = 10

	acquired := make(chan struct{}, goroutines)
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := l.Acquire(context.Background(), "k", limit); err == nil {
				acquired <- struct{}{}
			}
		}()
	}
	wg.Wait()
	close(acquired)

	count := 0
	for range acquired {
		count++
	}
	if count != limit {
		t.Errorf("under concurrent acquire, exactly %d should succeed; got %d", limit, count)
	}
	if got := l.Current("k"); got != int64(limit) {
		t.Errorf("after concurrent acquires, count should be %d, got %d", limit, got)
	}
}
