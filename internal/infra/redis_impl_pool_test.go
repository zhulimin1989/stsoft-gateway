package infra

import (
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// These tests verify connection-pool plumbing without needing a live
// Redis. They use buildRedisClient (the non-Ping helper extracted from
// NewGoRedisClient) and inspect the resulting *redis.Client.Options() /
// *redis.ClusterClient.Options() to confirm the yaml-surface fields
// land on go-redis options structs intact. T90.

func TestNewGoRedisClient_AppliesPoolDefaults(t *testing.T) {
	t.Parallel()
	uc, _, err := buildRedisClient(RedisConfig{Addr: "localhost:6379"})
	if err != nil {
		t.Fatalf("buildRedisClient: %v", err)
	}
	t.Cleanup(func() { _ = uc.Close() })

	cli, ok := uc.(*redis.Client)
	if !ok {
		t.Fatalf("expected *redis.Client, got %T", uc)
	}
	opt := cli.Options()

	if got, want := opt.PoolSize, defaultRedisPoolSize; got != want {
		t.Errorf("PoolSize default = %d, want %d", got, want)
	}
	if got, want := opt.MinIdleConns, defaultRedisMinIdleConns; got != want {
		t.Errorf("MinIdleConns default = %d, want %d", got, want)
	}
	if got, want := opt.PoolTimeout, defaultRedisPoolTimeout; got != want {
		t.Errorf("PoolTimeout default = %v, want %v", got, want)
	}
	if got, want := opt.ConnMaxLifetime, defaultRedisConnMaxLifetime; got != want {
		t.Errorf("ConnMaxLifetime default = %v, want %v", got, want)
	}
}

func TestNewGoRedisClient_RespectsExplicitPoolSize(t *testing.T) {
	t.Parallel()
	uc, _, err := buildRedisClient(RedisConfig{
		Addr:         "localhost:6379",
		PoolSize:     50,
		MinIdleConns: 7,
	})
	if err != nil {
		t.Fatalf("buildRedisClient: %v", err)
	}
	t.Cleanup(func() { _ = uc.Close() })

	cli, ok := uc.(*redis.Client)
	if !ok {
		t.Fatalf("expected *redis.Client, got %T", uc)
	}
	opt := cli.Options()

	if opt.PoolSize != 50 {
		t.Errorf("PoolSize = %d, want 50 (explicit)", opt.PoolSize)
	}
	if opt.MinIdleConns != 7 {
		t.Errorf("MinIdleConns = %d, want 7 (explicit)", opt.MinIdleConns)
	}
	// untouched timeouts still take defaults
	if opt.PoolTimeout != defaultRedisPoolTimeout {
		t.Errorf("PoolTimeout unchanged-default = %v, want %v", opt.PoolTimeout, defaultRedisPoolTimeout)
	}
}

func TestNewGoRedisClient_PoolTimeoutAndLifetime(t *testing.T) {
	t.Parallel()
	uc, _, err := buildRedisClient(RedisConfig{
		Addr:              "localhost:6379",
		PoolTimeoutMs:     750,
		ConnMaxLifetimeMs: 90_000, // 90s
	})
	if err != nil {
		t.Fatalf("buildRedisClient: %v", err)
	}
	t.Cleanup(func() { _ = uc.Close() })

	cli, ok := uc.(*redis.Client)
	if !ok {
		t.Fatalf("expected *redis.Client, got %T", uc)
	}
	opt := cli.Options()

	if want := 750 * time.Millisecond; opt.PoolTimeout != want {
		t.Errorf("PoolTimeout = %v, want %v", opt.PoolTimeout, want)
	}
	if want := 90 * time.Second; opt.ConnMaxLifetime != want {
		t.Errorf("ConnMaxLifetime = %v, want %v", opt.ConnMaxLifetime, want)
	}
	// PoolSize/MinIdleConns still default
	if opt.PoolSize != defaultRedisPoolSize {
		t.Errorf("PoolSize default = %d, want %d", opt.PoolSize, defaultRedisPoolSize)
	}
	if opt.MinIdleConns != defaultRedisMinIdleConns {
		t.Errorf("MinIdleConns default = %d, want %d", opt.MinIdleConns, defaultRedisMinIdleConns)
	}
}

// Cluster path: same fields exist on *redis.ClusterClient.Options().
// Covers the third construction branch in buildRedisClient.
func TestNewGoRedisClient_ClusterAppliesPoolConfig(t *testing.T) {
	t.Parallel()
	uc, _, err := buildRedisClient(RedisConfig{
		Addr:              "localhost:6379",
		Cluster:           true,
		PoolSize:          77,
		MinIdleConns:      9,
		PoolTimeoutMs:     250,
		ConnMaxLifetimeMs: 60_000,
	})
	if err != nil {
		t.Fatalf("buildRedisClient: %v", err)
	}
	t.Cleanup(func() { _ = uc.Close() })

	ccli, ok := uc.(*redis.ClusterClient)
	if !ok {
		t.Fatalf("expected *redis.ClusterClient, got %T", uc)
	}
	opt := ccli.Options()

	if opt.PoolSize != 77 {
		t.Errorf("cluster PoolSize = %d, want 77", opt.PoolSize)
	}
	if opt.MinIdleConns != 9 {
		t.Errorf("cluster MinIdleConns = %d, want 9", opt.MinIdleConns)
	}
	if want := 250 * time.Millisecond; opt.PoolTimeout != want {
		t.Errorf("cluster PoolTimeout = %v, want %v", opt.PoolTimeout, want)
	}
	if want := 60 * time.Second; opt.ConnMaxLifetime != want {
		t.Errorf("cluster ConnMaxLifetime = %v, want %v", opt.ConnMaxLifetime, want)
	}
}
