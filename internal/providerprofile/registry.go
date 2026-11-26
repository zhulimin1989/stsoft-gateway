package providerprofile

import (
	"maps"
	"sort"
	"sync"
)

type Registry struct {
	mu    sync.RWMutex
	items map[string]Profile
}

var defaultRegistry = NewRegistry()

func NewRegistry() *Registry {
	return &Registry{items: make(map[string]Profile)}
}

func DefaultRegistry() *Registry {
	return defaultRegistry
}

func Register(profile Profile) {
	defaultRegistry.Register(profile)
}

func Get(id string) (Profile, bool) {
	return defaultRegistry.Get(id)
}

func List() []string {
	return defaultRegistry.List()
}

func All() map[string]Profile {
	return defaultRegistry.All()
}

// Reset drops every registered profile + alias from the registry,
// leaving it empty. Used by the data-driven re-registration path on
// every providers reload so stale aliases for removed providers don't
// linger in the lookup map.
func (r *Registry) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = make(map[string]Profile)
}

func (r *Registry) Register(profile Profile) {
	if profile.ID == "" {
		panic("providerprofile: empty ID")
	}
	if profile.UpstreamProtocol == "" {
		panic("providerprofile: empty UpstreamProtocol for " + profile.ID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.items[profile.ID]; exists {
		panic("providerprofile: duplicate profile: " + profile.ID)
	}
	r.items[profile.ID] = profile
}

// RegisterAlias registers an alias provider ID that maps to the same
// profile as sourceID. Idempotent — repeat calls overwrite the alias
// entry, which is fine because (a) the alias ID is non-canonical
// (typically a tenant-specific UUID assigned by tmpconfig) and (b)
// runtime config reload may re-emit the same alias every cycle.
//
// Returns true if the alias was registered (sourceID was found).
// Returns false when sourceID is unknown — caller should log and
// continue (not fatal — a misconfigured provider just won't get its
// adapter resolved, which the gateway already handles via the
// "no adapter registered" 503 path).
//
// This exists because the data plane sends provider_id as the
// canonical UUID from the providers table (e.g.
// "bc66a8ef-b02b-46dd-a4ff-5feb8e12f4b8"), but built-in profiles
// are registered under string codes ("zhipu", "openai", "anthropic").
// Without an alias the UUID lookup misses and the gateway can't pick
// an adapter. Registering an alias per provider on config load
// bridges the gap.
func (r *Registry) RegisterAlias(aliasID, sourceID string) bool {
	if aliasID == "" || sourceID == "" || aliasID == sourceID {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	source, ok := r.items[sourceID]
	if !ok {
		return false
	}
	// Copy with the new ID so future reflection on profile.ID matches
	// the alias key, not the source. The rest of the profile (protocol,
	// auth type, bundle key) is preserved verbatim.
	clone := source
	clone.ID = aliasID
	r.items[aliasID] = clone
	return true
}

func (r *Registry) Get(id string) (Profile, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	profile, ok := r.items[id]
	return profile, ok
}

func (r *Registry) List() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.items))
	for id := range r.items {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (r *Registry) All() map[string]Profile {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]Profile, len(r.items))
	maps.Copy(out, r.items)
	return out
}
