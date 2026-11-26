package configsync

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// ErrFutureSchemaVersion is the sentinel returned when a wire payload
// carries a schema_version higher than the const value this gateway
// build was compiled with. Callers (typically the parse callback inside
// loadHash / loadString) propagate this error so loadHash treats the
// entry like any other parse failure — skips it + logs a warn — instead
// of trying to interpret an unknown wire shape as the current one.
//
// errors.Is(err, ErrFutureSchemaVersion) is the public predicate;
// callers that want different log/metric for this specific failure mode
// can branch on it.
var ErrFutureSchemaVersion = errors.New("future schema_version (gateway build too old)")

var futureSchemaAcceptedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_configsync_future_schema_accepted_total",
	Help: "Future config schema payloads accepted by additive forward-compatible decoders.",
}, []string{"domain"})

// GuardSchemaVersion returns nil if payloadVer <= currentVer (the gateway's
// compiled-in const for that domain), wrapped sentinel otherwise.
//
// Lockstep policy (decided 2026-05-22):
//
//   - publisher-first writes (v0 historical / current) are accepted —
//     covers the deployment-ordering window where publisher hasn't been
//     upgraded yet
//   - Future versions (payloadVer > currentVer) remain REJECTED for strict
//     domains. The drop is visible via loadHash's "skip invalid entry" warn
//     (wrapping this sentinel), and the gateway keeps running on entries it
//     does understand.
//
// ProviderInfo is intentionally not routed through this strict guard: ADR-0007
// allows additive optional provider fields to be decoded by current readers
// after json.Unmarshal has already proven the known fields are compatible.
func GuardSchemaVersion(payloadVer, currentVer int) error {
	if payloadVer <= currentVer {
		return nil
	}
	return fmt.Errorf("payload schema_version=%d > supported=%d: %w",
		payloadVer, currentVer, ErrFutureSchemaVersion)
}

func GuardProviderInfoSchemaVersion(payloadVer, currentVer int) error {
	if payloadVer <= currentVer {
		return nil
	}
	futureSchemaAcceptedTotal.WithLabelValues("provider_info").Inc()
	slog.Warn("accepting provider_info payload with future schema_version after additive-compatible decode",
		"schema_version", payloadVer,
		"supported_schema_version", currentVer,
	)
	return nil
}
