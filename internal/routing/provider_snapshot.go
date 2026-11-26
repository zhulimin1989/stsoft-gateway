package routing

import "github.com/tokenplatform/gateway/internal/configsync"

// ProviderSnapshot exposes a read-only view of the current provider
// registry — `ProviderID → ProviderInfo`. The planner consults it post
// route selection to resolve which api_type (and hence which adapter
// bundle + outbound path prefix) a given inbound request targets.
//
// PR-22AN.2: introduced so planner can read ProviderInfo.ApiTypes
// without taking a hard dependency on configsync internals or running
// in-request HGETALL on Redis. The data plane provides one
// implementation (ConfigSubscriber.Providers); tests provide their own.
//
// Why an interface rather than a raw map: lets test fixtures stub
// without seeding a full ConfigSubscriber, and lets future
// implementations (e.g. lazy-loading from Redis, atomic snapshots
// covering catalog + keypool + providers together) drop in without a
// Plan() signature change.
type ProviderSnapshot interface {
	// Get returns the ProviderInfo for providerID. The second return is
	// false when no such provider exists in the current snapshot. The
	// returned value is a copy; callers may mutate freely without
	// affecting the underlying registry.
	Get(providerID string) (configsync.ProviderInfo, bool)
}

// MapProviderSnapshot is the trivial in-memory implementation backed by
// a map. Used by tests and the planner runtime's default no-op snapshot
// when configsync has not yet wired its own provider source.
type MapProviderSnapshot map[string]configsync.ProviderInfo

func (m MapProviderSnapshot) Get(providerID string) (configsync.ProviderInfo, bool) {
	p, ok := m[providerID]
	return p, ok
}

// emptyProviderSnapshot is the safe zero value — every Get returns
// (zero, false). Used as the default when Plan() is invoked without a
// snapshot wired (legacy call sites until PR-22AN.4 lands the planner
// signature change at every callsite).
type emptyProviderSnapshot struct{}

func (emptyProviderSnapshot) Get(string) (configsync.ProviderInfo, bool) {
	return configsync.ProviderInfo{}, false
}

// EmptyProviderSnapshot returns a snapshot that knows about zero
// providers. Useful as a default in tests and as a fallback for plan
// paths that don't yet have a real snapshot wired.
func EmptyProviderSnapshot() ProviderSnapshot { return emptyProviderSnapshot{} }
