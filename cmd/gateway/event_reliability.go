package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/outbox"
)

func isLocalDevelopmentEnvironment(env string) bool {
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "dev", "development", "local", "ci":
		return true
	default:
		return false
	}
}

// validateEventReliability freezes the deployment contract before any
// network connection is opened. A real gateway deployment may keep serving
// while Billing is unavailable, but it may not start without at least the
// Kafka and PostgreSQL outbox paths needed to preserve UsageEvent facts.
func validateEventReliability(cfg *infra.Config) error {
	if cfg == nil {
		return fmt.Errorf("event reliability: nil config")
	}
	env := resolveEnv(cfg)
	mode := strings.TrimSpace(cfg.Events.ReliabilityMode)
	if mode == "" {
		if isLocalDevelopmentEnvironment(env) {
			mode = infra.EventReliabilityBestEffort
		} else {
			mode = infra.EventReliabilityBillingRequired
		}
		cfg.Events.ReliabilityMode = mode
	}

	switch mode {
	case infra.EventReliabilityBestEffort:
		if !isLocalDevelopmentEnvironment(env) {
			return fmt.Errorf("event reliability: environment %q cannot use best_effort; only local/dev/CI may opt out of billing_required", env)
		}
		return nil
	case infra.EventReliabilityBillingRequired:
		// Continue below.
	default:
		return fmt.Errorf("event reliability: unsupported mode %q", mode)
	}

	if cfg.Events.Backend != infra.EventBackendKafka {
		return fmt.Errorf("event reliability: billing_required requires events.backend=kafka")
	}
	if strings.TrimSpace(cfg.Kafka.Brokers) == "" {
		return fmt.Errorf("event reliability: billing_required requires kafka.brokers")
	}
	if cfg.Kafka.Async {
		return fmt.Errorf("event reliability: billing_required requires kafka.async=false")
	}
	if strings.TrimSpace(cfg.Postgres.DSN) == "" {
		return fmt.Errorf("event reliability: billing_required requires postgres.dsn for the outbox")
	}
	if strings.TrimSpace(cfg.Kafka.UsageTopic) == "" {
		return fmt.Errorf("event reliability: billing_required requires kafka.usage_topic")
	}
	if !cfg.Kafka.UsageHMACRequired {
		return fmt.Errorf("event reliability: billing_required requires kafka.usage_hmac_required=true")
	}
	if strings.TrimSpace(cfg.Kafka.UsageHMACKeyID) == "" || cfg.Kafka.UsageHMACSecret == "" {
		return fmt.Errorf("event reliability: billing_required requires complete usage HMAC key id and secret")
	}
	return nil
}

func billingReliabilityRequired(cfg *infra.Config) bool {
	return cfg != nil && cfg.Events.ReliabilityMode == infra.EventReliabilityBillingRequired
}

// recoverBillingOutlet conservatively reopens traffic only after the real PG
// outbox INSERT-in-transaction probe succeeds. A Kafka metadata probe is not a
// proof of produce ACL, while a writable outbox alone is already a valid
// durable commitment path for subsequent UsageEvents.
func recoverBillingOutlet(ctx context.Context, pg infra.PostgresClient, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ingress.IsBillingOutletAvailable() {
				continue
			}
			probeCtx, cancel := context.WithTimeout(ctx, interval)
			err := outbox.ProbeWritable(probeCtx, pg)
			cancel()
			if err != nil {
				slog.Warn("billing outlet recovery probe failed", "error", err)
				continue
			}
			ingress.MarkBillingOutletAvailable()
			slog.Info("billing outlet recovered through writable PostgreSQL outbox; accepting business requests")
		}
	}
}
