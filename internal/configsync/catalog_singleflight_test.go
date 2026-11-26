package configsync

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stallingHashRedis holds the first HGet until release is closed so
// concurrent LoadSingleModel callers pile up on singleflight.
type stallingHashRedis struct {
	*mockHashRedis
	started   chan struct{}
	release   chan struct{}
	hgets     atomic.Int32
	gets      atomic.Int32
	startOnce sync.Once
}

func (s *stallingHashRedis) HGet(ctx context.Context, key, field string) (string, error) {
	n := s.hgets.Add(1)
	if n == 1 {
		s.startOnce.Do(func() { close(s.started) })
		select {
		case <-s.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return s.mockHashRedis.HGet(ctx, key, field)
}

func (s *stallingHashRedis) Get(ctx context.Context, key string) (string, error) {
	n := s.gets.Add(1)
	if n == 1 {
		s.startOnce.Do(func() { close(s.started) })
		select {
		case <-s.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return s.mockHashRedis.Get(ctx, key)
}

func TestLoadSingleModel_SingleflightCoalescesConcurrentMiss(t *testing.T) {
	base := newMockHashRedis()
	seedAll(base)
	stalled := &stallingHashRedis{
		mockHashRedis: base,
		started:       make(chan struct{}),
		release:       make(chan struct{}),
	}
	loader := NewConfigLoader(stalled)

	const n = 16
	var wg sync.WaitGroup
	wg.Add(n)
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			routes, err := loader.LoadSingleModel(context.Background(), "gpt-4o")
			if err != nil {
				errCh <- err
				return
			}
			if len(routes) != 1 {
				errCh <- fmt.Errorf("unexpected route count %d", len(routes))
			}
		}()
	}

	select {
	case <-stalled.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first HGet never started")
	}
	close(stalled.release)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	// One coalesced load: catalog + routes + one provider = 3 HGets.
	if got := stalled.hgets.Load(); got != 3 {
		t.Fatalf("HGet count=%d want 3 (singleflight coalesced %d waiters)", got, n)
	}
}

func TestLoadSingleModel_CancelledLeaderDoesNotFailFollowers(t *testing.T) {
	base := newMockHashRedis()
	seedAll(base)
	stalled := &stallingHashRedis{
		mockHashRedis: base,
		started:       make(chan struct{}),
		release:       make(chan struct{}),
	}
	loader := NewConfigLoader(stalled)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	errCh := make(chan error, 2)
	go func() {
		_, err := loader.LoadSingleModel(leaderCtx, "gpt-4o")
		errCh <- err
	}()
	select {
	case <-stalled.started:
	case <-time.After(2 * time.Second):
		t.Fatal("leader HGet never started")
	}
	cancelLeader()
	go func() {
		routes, err := loader.LoadSingleModel(context.Background(), "gpt-4o")
		if err != nil {
			errCh <- err
			return
		}
		if len(routes) != 1 {
			errCh <- fmt.Errorf("unexpected route count %d", len(routes))
			return
		}
		errCh <- nil
	}()
	time.Sleep(20 * time.Millisecond)
	close(stalled.release)

	for i := 0; i < 2; i++ {
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("cancelled leader poisoned the flight: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("singleflight waiter timed out")
		}
	}
}

func TestReloadPlatform_SingleflightCoalescesConcurrentReload(t *testing.T) {
	base := newMockHashRedis()
	seedAll(base)
	stalled := &stallingHashRedis{
		mockHashRedis: base,
		started:       make(chan struct{}),
		release:       make(chan struct{}),
	}
	loader := NewConfigLoader(stalled)
	cfg := EmptyGatewayConfig()

	const n = 12
	var wg sync.WaitGroup
	wg.Add(n)
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			if err := loader.ReloadPlatform(context.Background(), cfg); err != nil {
				errCh <- err
			}
		}()
	}

	select {
	case <-stalled.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first platform GET never started")
	}
	close(stalled.release)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := stalled.gets.Load(); got != 1 {
		t.Fatalf("platform GET count=%d want 1", got)
	}
	if cfg.Platform == nil || cfg.Platform.PlatformRPM != 50000 {
		t.Fatalf("platform not applied: %+v", cfg.Platform)
	}
}
