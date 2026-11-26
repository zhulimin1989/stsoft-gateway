package chaos

import (
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/routing"
)

func chaosProtocolBindings() []configsync.ProtocolBinding {
	return []configsync.ProtocolBinding{{
		Name:               "openai-chat",
		OutboundProtocol:   "openai",
		PathPrefix:         "/v1",
		AuthScheme:         "bearer",
		TranslatorKey:      "passthrough",
		CapabilityProfiles: []string{"openai.chat_completions.full"},
		Accepts: []configsync.BindingAccept{{
			Protocol:        "openai",
			Capabilities:    []string{"chat"},
			RequestContract: "chat_completions",
		}},
	}}
}

func installChaosProviderSnapshot(planner *routing.DefaultPlanner) {
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"openai": {ID: "openai", ProtocolBindings: chaosProtocolBindings()},
	})
}
