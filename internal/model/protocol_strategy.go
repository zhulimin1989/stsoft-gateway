package model

const (
	ProtocolStrategyReasonNativePassthrough     = "native_passthrough"
	ProtocolStrategyReasonBridgeLowLoss         = "bridge_low_loss"
	ProtocolStrategyReasonBridgeHighLossAllowed = "bridge_high_loss_allowed"
	// ProtocolStrategyReasonPassthroughOnlyNativeEndpointMiss is emitted when
	// a dedicated endpoint pinned the explicit passthrough channel (ADR-0014)
	// but the provider publishes no native same-wire binding. The historical
	// "passthrough_only" wording is kept for event/dashboard continuity.
	ProtocolStrategyReasonPassthroughOnlyNativeEndpointMiss = "passthrough_only_native_endpoint_missing"
	ProtocolStrategyReasonUnsupportedResponsesFeature       = "unsupported_responses_feature"
	ProtocolStrategyReasonResponsesStatefulRequiresNative   = "responses_stateful_requires_native"
	// ProtocolStrategyReasonUnsupportedResponsesItem rejects a bridge/
	// compatible candidate whose request carries a decoder-registered
	// FeatureInventory mark the bridge cannot map (G6 raw-first, design
	// §2.4). Candidate-level: the planner can still swap to a native
	// passthrough candidate; when none survives, dispatch surfaces the
	// deterministic legacy-coded 4xx (unsupported_responses_item_type).
	ProtocolStrategyReasonUnsupportedResponsesItem     = "unsupported_responses_item"
	ProtocolStrategyReasonNoBinding                    = "no_binding"
	ProtocolStrategyReasonBridgeOnNativeFailureBlocked = "bridge_on_native_failure_blocked"

	ProtocolStrategyDegradationNoNative      = "no_native"
	ProtocolStrategyDegradationNativeFailure = "native_failure"
)

type ProtocolStrategyTrace struct {
	EffectiveProtocolStrategy       string
	EffectiveProtocolStrategySource string
	// EffectiveMaxAllowedLoss is vestigial: ADR-0015 S1 retired the
	// max_allowed_loss product/route loss switch and no production code
	// assigns this field anymore — it is always empty at runtime. It is kept
	// (not deleted) because internal/response/headers.go still reads it for
	// the X-Gateway-Protocol-Max-Loss header (guarded by != "", so the header
	// never emits) and internal/response is forwarding-plane territory that
	// this cleanup must not touch. Remove together with that consumer.
	EffectiveMaxAllowedLoss    string
	Bridge                     string
	BridgeLossyTier            string
	Degraded                   bool
	DegradationSource          string
	ReasonCode                 string
	AllowBridgeOnNativeFailure bool
}

func (t ProtocolStrategyTrace) IsZero() bool {
	return t.EffectiveProtocolStrategy == "" &&
		t.EffectiveProtocolStrategySource == "" &&
		t.EffectiveMaxAllowedLoss == "" &&
		t.Bridge == "" &&
		t.BridgeLossyTier == "" &&
		!t.Degraded &&
		t.DegradationSource == "" &&
		t.ReasonCode == "" &&
		!t.AllowBridgeOnNativeFailure
}
