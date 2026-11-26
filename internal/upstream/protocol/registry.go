package protocol

import (
	"errors"
	"fmt"
	"sync"
)

// Registry is the central resolver for protocol adapters keyed by
// (provider_id, capability). It indirects through a ProviderInfo table
// declaring "for provider X, capability chat is implemented by protocol Y";
// adapters themselves are registered by protocol name, decoupled from any
// specific provider.
//
// This lets us speak Cohere V2 protocol on the "cohere" provider AND on a
// hypothetical "cohere-eu" provider without duplicating adapter code, and
// lets the same provider mix protocols across capabilities (e.g. zhipu uses
// zhipu_v4_chat for chat but zhipu_v4_embed for embed).
//
// Design ref: docs/2026-05-17-adapter-architecture-refactor.md §3-4.
//
// The legacy AdapterRegistry in internal/upstream/adapter.go still serves
// the M1-not-yet-platformed providers — Registry is added alongside, not
// replacing it, until the M1 milestone lands every protocol.
type Registry struct {
	mu        sync.RWMutex
	chat      map[string]ChatAdapter
	embed     map[string]EmbeddingAdapter
	rerank    map[string]RerankAdapter
	providers map[string]*ProviderInfo
}

// ProviderInfo is the per-provider configuration row. Only the capability
// map is required; everything else (display name, base URL) is metadata
// surfaced for observability and admin UIs.
type ProviderInfo struct {
	ID           string
	Name         string
	BaseURL      string
	Capabilities map[Capability]string // capability → protocol name
}

// Errors callers can match against. Resolve* failures generally indicate a
// configuration / registration mismatch and should fail-fast at request
// admission rather than silently fall through to a default.
var (
	ErrProviderNotFound      = errors.New("protocol: provider not found")
	ErrCapabilityNotDeclared = errors.New("protocol: provider does not declare this capability")
	ErrProtocolNotImplemented = errors.New("protocol: declared protocol has no registered adapter")
	ErrStreamUnsupported     = errors.New("protocol: streaming not supported by this adapter")
)

func NewRegistry() *Registry {
	return &Registry{
		chat:      make(map[string]ChatAdapter),
		embed:     make(map[string]EmbeddingAdapter),
		rerank:    make(map[string]RerankAdapter),
		providers: make(map[string]*ProviderInfo),
	}
}

// RegisterChat / RegisterEmbed attach a wire-level adapter under its
// protocol name. Duplicate registration panics — there's only one wire
// implementation per protocol and a duplicate almost certainly indicates
// two init paths racing.
func (r *Registry) RegisterChat(a ChatAdapter) {
	if a == nil || a.Name() == "" {
		panic("protocol.Registry: chat adapter must be non-nil with non-empty Name()")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.chat[a.Name()]; exists {
		panic("protocol.Registry: duplicate chat adapter: " + a.Name())
	}
	r.chat[a.Name()] = a
}

func (r *Registry) RegisterEmbed(a EmbeddingAdapter) {
	if a == nil || a.Name() == "" {
		panic("protocol.Registry: embed adapter must be non-nil with non-empty Name()")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.embed[a.Name()]; exists {
		panic("protocol.Registry: duplicate embed adapter: " + a.Name())
	}
	r.embed[a.Name()] = a
}

func (r *Registry) RegisterRerank(a RerankAdapter) {
	if a == nil || a.Name() == "" {
		panic("protocol.Registry: rerank adapter must be non-nil with non-empty Name()")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.rerank[a.Name()]; exists {
		panic("protocol.Registry: duplicate rerank adapter: " + a.Name())
	}
	r.rerank[a.Name()] = a
}

// RegisterProvider records a provider's capability → protocol mapping.
// Subsequent ResolveChat / ResolveEmbed calls index through this table.
// Re-registering overwrites — used at hot-reload time when control-server
// pushes a new provider config.
func (r *Registry) RegisterProvider(info *ProviderInfo) {
	if info == nil || info.ID == "" {
		panic("protocol.Registry: provider info must be non-nil with non-empty ID")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.providers[info.ID] = info
}

// ResolveChat looks up the ChatAdapter for a provider via its declared
// capability mapping. Returns ErrCapabilityNotDeclared when the provider
// exists but didn't declare a chat protocol, and ErrProtocolNotImplemented
// when the declared protocol name has no registered adapter.
func (r *Registry) ResolveChat(providerID string) (ChatAdapter, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	info, ok := r.providers[providerID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrProviderNotFound, providerID)
	}
	protoName := info.Capabilities[CapabilityChat]
	if protoName == "" {
		return nil, fmt.Errorf("%w: provider=%s capability=chat", ErrCapabilityNotDeclared, providerID)
	}
	a := r.chat[protoName]
	if a == nil {
		return nil, fmt.Errorf("%w: provider=%s protocol=%s", ErrProtocolNotImplemented, providerID, protoName)
	}
	return a, nil
}

func (r *Registry) ResolveRerank(providerID string) (RerankAdapter, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	info, ok := r.providers[providerID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrProviderNotFound, providerID)
	}
	protoName := info.Capabilities[CapabilityRerank]
	if protoName == "" {
		return nil, fmt.Errorf("%w: provider=%s capability=rerank", ErrCapabilityNotDeclared, providerID)
	}
	a := r.rerank[protoName]
	if a == nil {
		return nil, fmt.Errorf("%w: provider=%s protocol=%s", ErrProtocolNotImplemented, providerID, protoName)
	}
	return a, nil
}

func (r *Registry) ResolveEmbed(providerID string) (EmbeddingAdapter, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	info, ok := r.providers[providerID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrProviderNotFound, providerID)
	}
	protoName := info.Capabilities[CapabilityEmbed]
	if protoName == "" {
		return nil, fmt.Errorf("%w: provider=%s capability=embed", ErrCapabilityNotDeclared, providerID)
	}
	a := r.embed[protoName]
	if a == nil {
		return nil, fmt.Errorf("%w: provider=%s protocol=%s", ErrProtocolNotImplemented, providerID, protoName)
	}
	return a, nil
}

// ProviderInfo returns the registered provider config (or nil if absent).
// Used by observability / admin to surface "what wire contract is this
// provider speaking right now".
func (r *Registry) Provider(providerID string) *ProviderInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.providers[providerID]
}

// ChatProtocols / EmbedProtocols return the set of registered protocol
// names for diagnostics. Order undefined.
func (r *Registry) ChatProtocols() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.chat))
	for k := range r.chat {
		out = append(out, k)
	}
	return out
}

func (r *Registry) EmbedProtocols() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.embed))
	for k := range r.embed {
		out = append(out, k)
	}
	return out
}

func (r *Registry) RerankProtocols() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.rerank))
	for k := range r.rerank {
		out = append(out, k)
	}
	return out
}
