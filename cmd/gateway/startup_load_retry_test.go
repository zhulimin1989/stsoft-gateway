package main

import (
	"errors"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
)

// A transient cold-start failure must be retried and recover within budget.
func TestRetryStartupLoad_SucceedsAfterTransientFailures(t *testing.T) {
	calls := 0
	load := func() (*configsync.GatewayConfig, error) {
		calls++
		if calls < 3 {
			return nil, errors.New("redis: nil")
		}
		return configsync.EmptyGatewayConfig(), nil
	}
	base := time.Unix(0, 0)
	cfg, err := retryStartupLoad(load, 60*time.Second, time.Millisecond,
		func() time.Time { return base }, func(time.Duration) {})
	if err != nil {
		t.Fatalf("expected success after retries, got %v", err)
	}
	if cfg == nil {
		t.Fatal("expected non-nil config after recovery")
	}
	if calls != 3 {
		t.Errorf("expected 3 attempts (2 fail + 1 success), got %d", calls)
	}
}

// Persistent failure must give up once the budget elapses and surface the
// last error (caller then fatals). Uses a fake clock advanced by sleep.
func TestRetryStartupLoad_GivesUpAfterBudget(t *testing.T) {
	calls := 0
	load := func() (*configsync.GatewayConfig, error) {
		calls++
		return nil, errors.New("redis: nil")
	}
	cur := time.Unix(0, 0)
	now := func() time.Time { return cur }
	sleep := func(d time.Duration) { cur = cur.Add(d) }

	_, err := retryStartupLoad(load, 10*time.Second, 3*time.Second, now, sleep)
	if err == nil {
		t.Fatal("expected error after budget exhausted")
	}
	if calls < 2 {
		t.Errorf("expected multiple attempts within a 10s/3s budget, got %d", calls)
	}
}

// budget=0 (retry disabled) must do exactly one attempt and never sleep.
func TestRetryStartupLoad_BudgetZeroSingleAttempt(t *testing.T) {
	calls := 0
	load := func() (*configsync.GatewayConfig, error) {
		calls++
		return nil, errors.New("redis: nil")
	}
	base := time.Unix(0, 0)
	_, err := retryStartupLoad(load, 0, 3*time.Second,
		func() time.Time { return base },
		func(time.Duration) { t.Fatal("must not sleep when budget is 0") })
	if err == nil {
		t.Fatal("expected error on single failed attempt")
	}
	if calls != 1 {
		t.Errorf("budget=0 must do exactly one attempt, got %d", calls)
	}
}
