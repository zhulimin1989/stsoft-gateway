package configsync

import "testing"

func validProviderWithProtocolBinding() ProviderInfo {
	return ProviderInfo{
		ID: "zhipu-prod",
		ProtocolBindings: []ProtocolBinding{{
			Name:             "openai-chat-to-glm",
			OutboundProtocol: "glm",
			AuthScheme:       "bearer",
			Accepts: []BindingAccept{{
				Protocol:        "openai",
				Capabilities:    []string{"chat"},
				RequestContract: "chat_completions",
			}},
		}},
		DefaultProtocolBinding: "openai-chat-to-glm",
	}
}

func TestValidateProviderProtocolBindingsShape_Valid(t *testing.T) {
	if err := ValidateProviderProtocolBindingsShape(validProviderWithProtocolBinding()); err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsShape: %v", err)
	}
}

func TestValidateProviderProtocolBindingsShape_NoBindingsAllowedForLegacy(t *testing.T) {
	if err := ValidateProviderProtocolBindingsShape(ProviderInfo{ID: "missing"}); err == nil {
		t.Fatalf("missing protocol_bindings must fail shape validation")
	}
}

func TestValidateProviderProtocolBindingsShape_RejectsInvalidShape(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ProviderInfo)
	}{
		{"empty binding name", func(p *ProviderInfo) { p.ProtocolBindings[0].Name = "" }},
		{"duplicate binding name", func(p *ProviderInfo) { p.ProtocolBindings = append(p.ProtocolBindings, p.ProtocolBindings[0]) }},
		{"empty accepts", func(p *ProviderInfo) { p.ProtocolBindings[0].Accepts = nil }},
		{"empty protocol", func(p *ProviderInfo) { p.ProtocolBindings[0].Accepts[0].Protocol = "" }},
		{"empty capabilities", func(p *ProviderInfo) { p.ProtocolBindings[0].Accepts[0].Capabilities = nil }},
		{"empty request contract", func(p *ProviderInfo) { p.ProtocolBindings[0].Accepts[0].RequestContract = "" }},
		{"empty outbound protocol", func(p *ProviderInfo) { p.ProtocolBindings[0].OutboundProtocol = "" }},
		{"unknown default binding", func(p *ProviderInfo) { p.DefaultProtocolBinding = "missing" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := validProviderWithProtocolBinding()
			tc.mutate(&p)
			if err := ValidateProviderProtocolBindingsShape(p); err == nil {
				t.Fatalf("expected validation error")
			}
		})
	}
}

// TestValidateProviderProtocolBindingsRegistry_AcceptsImageGenerationBinding
// is the configsync acceptance for the image_generation contract lockstep: a
// provider carrying an {openai, image_generation, image_generations} binding
// must load without being rejected by the binding registry whitelist.
func TestValidateProviderProtocolBindingsRegistry_AcceptsImageGenerationBinding(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ID = "openai-images"
	p.ProtocolBindings[0].Name = "openai-image-generations"
	p.ProtocolBindings[0].OutboundProtocol = "openai"
	p.ProtocolBindings[0].TranslatorKey = "passthrough"
	p.ProtocolBindings[0].Accepts[0].Protocol = "openai"
	p.ProtocolBindings[0].Accepts[0].Capabilities = []string{"image_generation"}
	p.ProtocolBindings[0].Accepts[0].RequestContract = "image_generations"
	p.DefaultProtocolBinding = "openai-image-generations"

	if err := ValidateProviderProtocolBindingsRegistry(p); err != nil {
		t.Fatalf("image_generation binding must pass registry validation: %v", err)
	}
}

// TestValidateProviderProtocolBindingsRegistry_AcceptsArkVideoGenerationBinding
// is the configsync acceptance for the ADR-0017 video contract lockstep: a
// provider carrying an {ark, video_generation, ark_video_task_create} binding
// must load without being rejected by the binding registry whitelist.
func TestValidateProviderProtocolBindingsRegistry_AcceptsArkVideoGenerationBinding(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ID = "ark-video"
	p.ProtocolBindings[0].Name = "ark-video-task-create"
	p.ProtocolBindings[0].OutboundProtocol = "ark"
	p.ProtocolBindings[0].TranslatorKey = "passthrough"
	p.ProtocolBindings[0].Accepts[0].Protocol = "ark"
	p.ProtocolBindings[0].Accepts[0].Capabilities = []string{"video_generation"}
	p.ProtocolBindings[0].Accepts[0].RequestContract = "ark_video_task_create"
	p.DefaultProtocolBinding = "ark-video-task-create"

	if err := ValidateProviderProtocolBindingsRegistry(p); err != nil {
		t.Fatalf("ark video_generation binding must pass registry validation: %v", err)
	}
}
