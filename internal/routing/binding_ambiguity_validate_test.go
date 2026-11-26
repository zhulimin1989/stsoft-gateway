package routing

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
)

func ambiguityProvider(bindings ...configsync.ProtocolBinding) configsync.ProviderInfo {
	return configsync.ProviderInfo{ID: "p", ProtocolBindings: bindings}
}

func csBinding(name string, priority int, outbound string) configsync.ProtocolBinding {
	return configsync.ProtocolBinding{
		Name:             name,
		Priority:         priority,
		OutboundProtocol: outbound,
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
		Accepts: []configsync.BindingAccept{{
			Protocol:        "openai",
			Capabilities:    []string{"chat"},
			RequestContract: "chat_completions",
		}},
	}
}

func TestValidateProviderBindingsUnambiguous_OK(t *testing.T) {
	// Distinct priorities → resolvable.
	p := ambiguityProvider(
		csBinding("a", 100, "openai"),
		csBinding("b", 200, "glm"),
	)
	if err := ValidateProviderBindingsUnambiguous(p); err != nil {
		t.Fatalf("expected unambiguous, got %v", err)
	}
}

func TestValidateProviderBindingsUnambiguous_DetectsTie(t *testing.T) {
	// Two bindings accept the same (openai, chat, chat_completions) at the
	// same priority and identical specificity → ambiguous at startup.
	p := ambiguityProvider(
		csBinding("a", 100, "openai"),
		csBinding("b", 100, "glm"),
	)
	err := ValidateProviderBindingsUnambiguous(p)
	if err == nil || !strings.Contains(err.Error(), "ambiguous_binding_config") {
		t.Fatalf("expected ambiguous_binding_config, got %v", err)
	}
}

func TestValidateProviderBindingsUnambiguous_ModelSpecificBreaksTie(t *testing.T) {
	// Same priority but one is model-specific → model-specific wins, no
	// ambiguity for that model; the wildcard probe ("") matches only the
	// wildcard binding.
	wildcard := csBinding("wild", 100, "openai")
	specific := csBinding("specific", 100, "glm")
	specific.Accepts[0].Models = []string{"gpt-4o"}
	p := ambiguityProvider(wildcard, specific)
	if err := ValidateProviderBindingsUnambiguous(p); err != nil {
		t.Fatalf("model-specific binding should break the tie, got %v", err)
	}
}

func TestValidateProviderBindingsUnambiguous_EmptyOrInvalidIsNoop(t *testing.T) {
	if err := ValidateProviderBindingsUnambiguous(configsync.ProviderInfo{ID: "p"}); err != nil {
		t.Fatalf("empty bindings must be a no-op, got %v", err)
	}
}
