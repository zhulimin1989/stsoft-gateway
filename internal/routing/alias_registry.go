package routing

import "sync"

// AliasRegistry observes which logical model_alias each Scope was last
// routed under. It's the shared substrate between the recorder (which
// learns from real requests, T31) and the flusher / puller (which use
// the alias as the Redis key partition).
//
// Semantics:
//   - Note(scope, alias) is last-write-wins. Multiple aliases per scope
//     are extremely rare in practice (a single (provider, base_url,
//     upstream_model) is typically reached via one logical model name).
//   - AliasOf returns ok=false until the recorder has observed the scope.
//   - Aliases returns the distinct set of aliases the recorder has seen,
//     which drives the puller's list of Redis keys to inspect.
type AliasRegistry struct {
	mu           sync.RWMutex
	scopeToAlias map[Scope]string
	aliasCount   map[string]int
}

// NewAliasRegistry returns an empty registry.
func NewAliasRegistry() *AliasRegistry {
	return &AliasRegistry{
		scopeToAlias: make(map[Scope]string),
		aliasCount:   make(map[string]int),
	}
}

// Note records that scope was routed under alias. If a previous alias was
// recorded for this scope, the old alias's reference count drops; the new
// alias's count rises. Aliases() reports any alias with count > 0.
func (r *AliasRegistry) Note(scope Scope, alias string) {
	if alias == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	prev, ok := r.scopeToAlias[scope]
	if ok {
		if prev == alias {
			return
		}
		r.aliasCount[prev]--
		if r.aliasCount[prev] <= 0 {
			delete(r.aliasCount, prev)
		}
	}
	r.scopeToAlias[scope] = alias
	r.aliasCount[alias]++
}

// AliasOf returns the last alias recorded for scope.
func (r *AliasRegistry) AliasOf(scope Scope) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	alias, ok := r.scopeToAlias[scope]
	return alias, ok
}

// Aliases returns the distinct set of aliases observed so far. The order
// is not stable across calls — callers that need stable ordering should
// sort.
func (r *AliasRegistry) Aliases() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.aliasCount))
	for alias := range r.aliasCount {
		out = append(out, alias)
	}
	return out
}
