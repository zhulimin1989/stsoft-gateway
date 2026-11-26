package protocol

import (
	"errors"
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// fakeChat is a minimal ChatAdapter stub for resolver-path testing.
// Resolver behavior is independent of the wire contract so a no-op
// implementation is enough.
type fakeChat struct{ name string }

func (f *fakeChat) Name() string { return f.name }
func (f *fakeChat) BuildRequest(model.AttemptPlan, *model.StandardRequest) (*http.Request, error) {
	return nil, nil
}
func (f *fakeChat) ParseResponse([]byte) (*model.StandardResponse, error)    { return nil, nil }
func (f *fakeChat) ParseSSEEvent([]byte) (*model.StandardStreamEvent, error) { return nil, nil }
func (f *fakeChat) IsTerminalFrame([]byte) bool                              { return false }

type fakeEmbed struct{ name string }

func (f *fakeEmbed) Name() string { return f.name }
func (f *fakeEmbed) BuildEmbeddingRequest(model.AttemptPlan, []byte) (*http.Request, error) {
	return nil, nil
}

func TestRegistry_ResolveChat_HappyPath(t *testing.T) {
	r := NewRegistry()
	r.RegisterChat(&fakeChat{name: "openai_chat"})
	r.RegisterProvider(&ProviderInfo{
		ID:           "openai",
		Capabilities: map[Capability]string{CapabilityChat: "openai_chat"},
	})
	got, err := r.ResolveChat("openai")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Name() != "openai_chat" {
		t.Fatalf("resolved adapter name = %q, want openai_chat", got.Name())
	}
}

func TestRegistry_ResolveChat_ProviderUnknown(t *testing.T) {
	r := NewRegistry()
	_, err := r.ResolveChat("ghost")
	if !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("error = %v, want ErrProviderNotFound", err)
	}
}

func TestRegistry_ResolveChat_CapabilityNotDeclared(t *testing.T) {
	r := NewRegistry()
	r.RegisterProvider(&ProviderInfo{
		ID:           "embed-only",
		Capabilities: map[Capability]string{CapabilityEmbed: "openai_embed"},
	})
	_, err := r.ResolveChat("embed-only")
	if !errors.Is(err, ErrCapabilityNotDeclared) {
		t.Fatalf("error = %v, want ErrCapabilityNotDeclared", err)
	}
}

func TestRegistry_ResolveChat_ProtocolNotImplemented(t *testing.T) {
	r := NewRegistry()
	r.RegisterProvider(&ProviderInfo{
		ID:           "future",
		Capabilities: map[Capability]string{CapabilityChat: "not_yet_built"},
	})
	_, err := r.ResolveChat("future")
	if !errors.Is(err, ErrProtocolNotImplemented) {
		t.Fatalf("error = %v, want ErrProtocolNotImplemented", err)
	}
}

func TestRegistry_RegisterChat_DuplicatePanics(t *testing.T) {
	r := NewRegistry()
	r.RegisterChat(&fakeChat{name: "x"})
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on duplicate chat adapter registration")
		}
	}()
	r.RegisterChat(&fakeChat{name: "x"})
}

func TestRegistry_RegisterChat_NilNamePanics(t *testing.T) {
	r := NewRegistry()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on empty Name()")
		}
	}()
	r.RegisterChat(&fakeChat{name: ""})
}

func TestRegistry_ResolveEmbed_HappyPath(t *testing.T) {
	r := NewRegistry()
	r.RegisterEmbed(&fakeEmbed{name: "openai_embed"})
	r.RegisterProvider(&ProviderInfo{
		ID:           "openai",
		Capabilities: map[Capability]string{CapabilityEmbed: "openai_embed"},
	})
	got, err := r.ResolveEmbed("openai")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Name() != "openai_embed" {
		t.Fatalf("resolved adapter name = %q, want openai_embed", got.Name())
	}
}

// Mixed capabilities: same provider speaking chat AND embed protocols.
// Verifies the per-capability dispatch isolation that's the whole point of
// the 2-D matrix vs. a single bundle.
func TestRegistry_MixedCapabilities(t *testing.T) {
	r := NewRegistry()
	r.RegisterChat(&fakeChat{name: "zhipu_v4_chat"})
	r.RegisterEmbed(&fakeEmbed{name: "zhipu_v4_embed"})
	r.RegisterProvider(&ProviderInfo{
		ID: "zhipu",
		Capabilities: map[Capability]string{
			CapabilityChat:  "zhipu_v4_chat",
			CapabilityEmbed: "zhipu_v4_embed",
		},
	})
	if a, err := r.ResolveChat("zhipu"); err != nil || a.Name() != "zhipu_v4_chat" {
		t.Fatalf("ResolveChat: a=%v err=%v", a, err)
	}
	if a, err := r.ResolveEmbed("zhipu"); err != nil || a.Name() != "zhipu_v4_embed" {
		t.Fatalf("ResolveEmbed: a=%v err=%v", a, err)
	}
}
