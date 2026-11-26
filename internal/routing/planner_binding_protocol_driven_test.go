package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// S1 (spec ADR-0012): client-compatibility is a DERIVED result of the binding
// configuration, not a compile input. The gateway's binding identity/selection
// must be decided ONLY by the inbound Wire protocol
// (ProtocolBinding.Accepts[].Protocol) — it must NOT depend on the per-key
// "client_compat" tag (rc.ClientCompat, sourced from scope_attrs["client_compat"]).
//
// These regression tests are the gateway-first guardrail BEFORE the S2 publisher
// change: once publisher stops emitting the client-App manifest and compiles
// bindings from explicit binding declarations, the gateway's binding selection
// must behave identically. We lock that in here.
//
// Architecture note (two SEPARATE layers, verified by these tests + code):
//   - Binding selection (协议层): resolveProtocolBinding -> idx.ResolveShadow,
//     keyed off BindingResolveInput{InboundProtocol, Capability, RequestContract,
//     LogicalModel, DefaultBinding}. No ClientCompat field exists on that input.
//   - Route assignment (产品路由层): product_route_resolver.go filters route
//     candidates via productRouteClientCompatMatches(_, rc.ClientCompat). That is
//     the key-tag product-routing segment (ADR-0011 lineage) and is deliberately
//     untouched here.

// dualBindingProvider declares two explicit bindings on one provider:
//   - openai-pt: native passthrough, Accepts=[openai]/chat_completions
//   - responses-to-chat: explicit bridge, Accepts=[responses]
// Inbound protocol alone must decide which one is selected.
func dualBindingProvider() []configsync.ProtocolBinding {
	return []configsync.ProtocolBinding{
		{
			Name:               "openai-pt",
			Priority:           100,
			OutboundProtocol:   bindingspec.OutboundOpenAI,
			PathPrefix:         "/v1",
			AuthScheme:         "bearer",
			TranslatorKey:      bindingspec.TranslatorPassthrough,
			CapabilityProfiles: []string{"openai.chat_completions.full"},
			Accepts: []configsync.BindingAccept{{
				Protocol:        bindingspec.InboundOpenAI,
				Capabilities:    []string{bindingspec.CapabilityChat},
				RequestContract: bindingspec.ContractChatCompletions,
			}},
		},
		{
			Name:               "responses-to-chat",
			Priority:           100,
			OutboundProtocol:   bindingspec.OutboundOpenAI,
			PathPrefix:         "/v1",
			AuthScheme:         "bearer",
			TranslatorKey:      bindingspec.TranslatorResponsesToChat,
			Bridge:             bindingspec.BridgeResponsesToChat,
			CapabilityProfiles: []string{"openai.chat_completions.full"},
			Accepts: []configsync.BindingAccept{{
				Protocol:        bindingspec.InboundResponses,
				Capabilities:    []string{bindingspec.CapabilityChat},
				RequestContract: bindingspec.ContractResponses,
			}},
		},
	}
}

// openaiInboundRC mirrors responsesRC() (from the G3a test file) but for an
// openai-inbound (chat_completions) request on the same model/provider.
func openaiInboundRC() *model.RequestContext {
	return &model.RequestContext{
		KeyID:            "api-key-1",
		Model:            "gpt-4o",
		InboundProtocol:  bindingspec.InboundOpenAI,
		ResponseContract: model.ResponseContractChatCompletions,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractChatCompletions,
		APIPath:          "/v1/chat/completions",
		Meta:             &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive},
	}
}

// (a) Selection follows ONLY the inbound protocol: with both an explicit
// responses_to_chat bridge and a native openai-pt binding present on the same
// provider, inbound=responses -> the responses_to_chat bridge, inbound=openai ->
// openai-pt passthrough.
func TestPlanner_BindingSelection_FollowsInboundProtocolOnly(t *testing.T) {
	// inbound=responses must select the explicit bridge.
	planner, catalog, pool := explicitBridgePlanner(t, dualBindingProvider())
	plans, err := planner.Plan(context.Background(), responsesRC(), catalog, pool)
	if err != nil {
		t.Fatalf("Plan(responses inbound): %v", err)
	}
	if len(plans) != 1 || plans[0].OutboundSpec == nil {
		t.Fatalf("plans=%+v, want one plan with outbound spec", plans)
	}
	spec := plans[0].OutboundSpec
	if spec.BindingName != "responses-to-chat" {
		t.Fatalf("responses inbound: binding_name=%q, want responses-to-chat", spec.BindingName)
	}
	if spec.Bridge != bindingspec.BridgeResponsesToChat {
		t.Fatalf("responses inbound: bridge=%q, want %q", spec.Bridge, bindingspec.BridgeResponsesToChat)
	}

	// inbound=openai must select the native passthrough binding — same provider,
	// same model, same key. Only the inbound protocol differs.
	planner2, catalog2, pool2 := explicitBridgePlanner(t, dualBindingProvider())
	plans2, err := planner2.Plan(context.Background(), openaiInboundRC(), catalog2, pool2)
	if err != nil {
		t.Fatalf("Plan(openai inbound): %v", err)
	}
	if len(plans2) != 1 || plans2[0].OutboundSpec == nil {
		t.Fatalf("plans=%+v, want one plan with outbound spec", plans2)
	}
	spec2 := plans2[0].OutboundSpec
	if spec2.BindingName != "openai-pt" {
		t.Fatalf("openai inbound: binding_name=%q, want openai-pt", spec2.BindingName)
	}
	if spec2.Bridge != "" {
		t.Fatalf("openai inbound: bridge=%q, want empty (native passthrough)", spec2.Bridge)
	}
	if spec2.TranslatorKey != bindingspec.TranslatorPassthrough {
		t.Fatalf("openai inbound: translator=%q, want %q", spec2.TranslatorKey, bindingspec.TranslatorPassthrough)
	}
}

// (b) The binding chosen for a given request is INVARIANT to the per-key
// client_compat tag. Iterating client_compat over "all"/"claude_code"/"codex"/""
// (and the post-extract default) must NOT change which binding is selected.
// This is the core S1 guardrail: binding selection is decoupled from the
// client_compat key tag.
func TestPlanner_BindingSelection_InvariantToClientCompat(t *testing.T) {
	clientCompatVariants := []string{"all", "claude_code", "codex", ""}

	for _, cc := range clientCompatVariants {
		cc := cc
		t.Run("responses_inbound/client_compat="+labelFor(cc), func(t *testing.T) {
			planner, catalog, pool := explicitBridgePlanner(t, dualBindingProvider())
			rc := responsesRC()
			rc.ClientCompat = cc
			// Also seed scope_attrs the way ExtractProductRouteScope would, so we
			// exercise the real provenance of the tag, not just the cached field.
			rc.ScopeAttrs = map[string]string{"client_compat": cc}

			plans, err := planner.Plan(context.Background(), rc, catalog, pool)
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if len(plans) != 1 || plans[0].OutboundSpec == nil {
				t.Fatalf("plans=%+v, want one plan", plans)
			}
			spec := plans[0].OutboundSpec
			if spec.BindingName != "responses-to-chat" {
				t.Fatalf("client_compat=%q changed binding selection: binding_name=%q, want responses-to-chat", cc, spec.BindingName)
			}
			if spec.Bridge != bindingspec.BridgeResponsesToChat {
				t.Fatalf("client_compat=%q changed bridge: bridge=%q, want %q", cc, spec.Bridge, bindingspec.BridgeResponsesToChat)
			}
		})

		t.Run("openai_inbound/client_compat="+labelFor(cc), func(t *testing.T) {
			planner, catalog, pool := explicitBridgePlanner(t, dualBindingProvider())
			rc := openaiInboundRC()
			rc.ClientCompat = cc
			rc.ScopeAttrs = map[string]string{"client_compat": cc}

			plans, err := planner.Plan(context.Background(), rc, catalog, pool)
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if len(plans) != 1 || plans[0].OutboundSpec == nil {
				t.Fatalf("plans=%+v, want one plan", plans)
			}
			spec := plans[0].OutboundSpec
			if spec.BindingName != "openai-pt" {
				t.Fatalf("client_compat=%q changed binding selection: binding_name=%q, want openai-pt", cc, spec.BindingName)
			}
			if spec.Bridge != "" {
				t.Fatalf("client_compat=%q changed bridge: bridge=%q, want empty", cc, spec.Bridge)
			}
		})
	}
}

func labelFor(cc string) string {
	if cc == "" {
		return "empty"
	}
	return cc
}
