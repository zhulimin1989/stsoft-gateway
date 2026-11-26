package infra

import (
	"context"
	"errors"
	"testing"
)

func TestPostgresConfig_ApplyDefaults(t *testing.T) {
	var c PostgresConfig
	c.ApplyDefaults()
	if c.MaxConns != DefaultPostgresMaxConns {
		t.Fatalf("MaxConns: got %d, want %d", c.MaxConns, DefaultPostgresMaxConns)
	}
	if c.MinConns != DefaultPostgresMinConns {
		t.Fatalf("MinConns: got %d, want %d", c.MinConns, DefaultPostgresMinConns)
	}
	if c.ConnectTimeoutMs != DefaultPostgresConnectTimeoutMs {
		t.Fatalf("ConnectTimeoutMs: got %d", c.ConnectTimeoutMs)
	}
	if c.MaxConnIdleSec != DefaultPostgresMaxConnIdleSec {
		t.Fatalf("MaxConnIdleSec: got %d", c.MaxConnIdleSec)
	}
	if c.MaxConnLifetimeSec != DefaultPostgresMaxConnLifetimeSec {
		t.Fatalf("MaxConnLifetimeSec: got %d", c.MaxConnLifetimeSec)
	}
	if c.HealthCheckIntervalMs != DefaultPostgresHealthCheckIntervalMs {
		t.Fatalf("HealthCheckIntervalMs: got %d", c.HealthCheckIntervalMs)
	}
}

func TestPostgresConfig_ApplyDefaults_PreservesExplicit(t *testing.T) {
	c := PostgresConfig{MaxConns: 32, ConnectTimeoutMs: 7000}
	c.ApplyDefaults()
	if c.MaxConns != 32 {
		t.Fatalf("MaxConns mutated: got %d", c.MaxConns)
	}
	if c.ConnectTimeoutMs != 7000 {
		t.Fatalf("ConnectTimeoutMs mutated: got %d", c.ConnectTimeoutMs)
	}
	// Other unset fields still get defaults.
	if c.MinConns != DefaultPostgresMinConns {
		t.Fatalf("MinConns: got %d", c.MinConns)
	}
}

func TestNewPostgresClient_EmptyDSN(t *testing.T) {
	_, err := NewPostgresClient(context.Background(), PostgresConfig{})
	if !errors.Is(err, ErrPostgresDisabled) {
		t.Fatalf("expected ErrPostgresDisabled, got %v", err)
	}
}
