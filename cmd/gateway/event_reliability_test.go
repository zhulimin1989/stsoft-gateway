package main

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
)

func validBillingRequiredConfig() *infra.Config {
	return &infra.Config{
		Environment: "production",
		Events: infra.EventsConfig{
			Backend:         infra.EventBackendKafka,
			ReliabilityMode: infra.EventReliabilityBillingRequired,
		},
		Postgres: infra.PostgresConfig{DSN: "postgres://gateway@example.invalid/tokenplatform"},
		Kafka: infra.KafkaConfig{
			Brokers:           "broker-1:9092",
			UsageTopic:        "gateway.usage_events",
			UsageHMACRequired: true,
			UsageHMACKeyID:    "usage-key-a",
			UsageHMACSecret:   strings.Repeat("s", 32),
			Async:             false,
		},
	}
}

func TestValidateEventReliability_BillingRequiredAcceptsDurableContract(t *testing.T) {
	cfg := validBillingRequiredConfig()
	if err := validateEventReliability(cfg); err != nil {
		t.Fatalf("validateEventReliability: %v", err)
	}
	if cfg.Events.ReliabilityMode != infra.EventReliabilityBillingRequired {
		t.Fatalf("resolved mode = %q", cfg.Events.ReliabilityMode)
	}
}

func TestValidateEventReliability_BillingRequiredRejectsUnsafeConfigurations(t *testing.T) {
	cases := []struct {
		name string
		edit func(*infra.Config)
		want string
	}{
		{"redis streams", func(c *infra.Config) { c.Events.Backend = infra.EventBackendRedisStreams }, "events.backend=kafka"},
		{"missing brokers", func(c *infra.Config) { c.Kafka.Brokers = "" }, "kafka.brokers"},
		{"async writer", func(c *infra.Config) { c.Kafka.Async = true }, "kafka.async=false"},
		{"missing postgres", func(c *infra.Config) { c.Postgres.DSN = "" }, "postgres.dsn"},
		{"missing usage topic", func(c *infra.Config) { c.Kafka.UsageTopic = "" }, "kafka.usage_topic"},
		{"unsigned usage", func(c *infra.Config) { c.Kafka.UsageHMACRequired = false }, "usage_hmac_required=true"},
		{"missing hmac id", func(c *infra.Config) { c.Kafka.UsageHMACKeyID = "" }, "usage HMAC"},
		{"missing hmac secret", func(c *infra.Config) { c.Kafka.UsageHMACSecret = "" }, "usage HMAC"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validBillingRequiredConfig()
			tc.edit(cfg)
			err := validateEventReliability(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestValidateEventReliability_DefaultsByDeploymentClass(t *testing.T) {
	prod := validBillingRequiredConfig()
	prod.Events.ReliabilityMode = ""
	if err := validateEventReliability(prod); err != nil {
		t.Fatalf("production default: %v", err)
	}
	if prod.Events.ReliabilityMode != infra.EventReliabilityBillingRequired {
		t.Fatalf("production default = %q", prod.Events.ReliabilityMode)
	}

	dev := &infra.Config{Environment: "dev", Events: infra.EventsConfig{Backend: infra.EventBackendRedisStreams}}
	if err := validateEventReliability(dev); err != nil {
		t.Fatalf("dev default: %v", err)
	}
	if dev.Events.ReliabilityMode != infra.EventReliabilityBestEffort {
		t.Fatalf("dev default = %q", dev.Events.ReliabilityMode)
	}
}

func TestValidateEventReliability_RealDeploymentCannotOptIntoBestEffort(t *testing.T) {
	for _, env := range []string{"production", "staging", "uat", "test"} {
		t.Run(env, func(t *testing.T) {
			cfg := &infra.Config{Environment: env, Events: infra.EventsConfig{
				Backend:         infra.EventBackendKafka,
				ReliabilityMode: infra.EventReliabilityBestEffort,
			}}
			if err := validateEventReliability(cfg); err == nil {
				t.Fatal("expected real deployment best_effort to be rejected")
			}
		})
	}
}
