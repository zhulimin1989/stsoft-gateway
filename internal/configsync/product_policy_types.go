package configsync

const (
	ProductRouteEnforcementShadow  = "shadow"
	ProductRouteEnforcementEnforce = "enforce"

	ProductRouteTargetGroup          = "GROUP"
	ProductRouteTargetProductChannel = "PRODUCT_CHANNEL"

	ProductRouteSubjectUser        = "USER"
	ProductRouteSubjectUserSegment = "USER_SEGMENT"

	ProductRouteAssignmentOnly   = "ONLY"
	ProductRouteAssignmentPrefer = "PREFER"

	ProductRouteStrategyPriorityFailover = "priority_failover"
	ProductRouteStrategyWeightedFailover = "weighted_failover"
	ProductRouteStrategyRoundRobin       = "round_robin"
	ProductRouteStrategyCostFirst        = "cost_first"
	ProductRouteStrategyLatencyFirst     = "latency_first"

	ProductRouteMemberRolePrimary  = "primary"
	ProductRouteMemberRoleFallback = "fallback"
	ProductRouteMemberRoleShadow   = "shadow"
)

// ProductProtocolPolicy carries product-level protocol knobs. ProtocolStrategy
// and AllowHighLossBridgeWhenNoNative are retired loss switches (ADR-0015 S1):
// old config may still carry them, the gateway parses and ignores them. Only
// AllowBridgeOnNativeFailure is still consumed (native-failure bridge gate).
type ProductProtocolPolicy struct {
	ProductID                       string
	ProtocolStrategy                string
	AllowHighLossBridgeWhenNoNative bool
	AllowBridgeOnNativeFailure      bool
}

func ProtocolPolicyFromProductRuntimePolicy(policy ProductRuntimePolicy) ProductProtocolPolicy {
	return ProductProtocolPolicy{
		ProductID:                       policy.ProductID,
		ProtocolStrategy:                policy.ProtocolStrategy,
		AllowHighLossBridgeWhenNoNative: policy.AllowHighLossBridgeWhenNoNative,
		AllowBridgeOnNativeFailure:      policy.AllowBridgeOnNativeFailure,
	}
}

// ProductRuntimePolicy is stored in gw:product_policies keyed by product_id.
// It intentionally keeps legacy product-policy fields while adding the
// route_graph contract used by the gateway shadow consumer.
type ProductRuntimePolicy struct {
	SchemaVersion                   int               `json:"schema_version,omitempty"`
	Revision                        int64             `json:"revision,omitempty"`
	ProductID                       string            `json:"product_id"`
	ProductSlug                     string            `json:"product_slug,omitempty"`
	Status                          string            `json:"status"`
	CredentialSource                string            `json:"credential_source,omitempty"`
	AllowedProviderIDs              []string          `json:"allowed_provider_ids,omitempty"`
	AllowedChannelIDs               []string          `json:"allowed_channel_ids,omitempty"`
	AllowedProviderProfiles         []string          `json:"allowed_provider_profiles,omitempty"`
	ModelScopeMode                  string            `json:"model_scope_mode,omitempty"`
	AllowedModels                   []string          `json:"allowed_models,omitempty"`
	FallbackPolicy                  string            `json:"fallback_policy,omitempty"`
	BillingMode                     string            `json:"billing_mode,omitempty"`
	RouteStrategy                   string            `json:"route_strategy,omitempty"`
	ProtocolStrategy                string            `json:"protocol_strategy,omitempty"`
	AllowHighLossBridgeWhenNoNative bool              `json:"allow_high_loss_bridge_when_no_native,omitempty"`
	AllowBridgeOnNativeFailure      bool              `json:"allow_bridge_on_native_failure,omitempty"`
	UpdatedAt                       string            `json:"updated_at,omitempty"`
	RouteGraphRequired              bool              `json:"route_graph_required,omitempty"`
	RouteGraphEnforcement           string            `json:"route_graph_enforcement,omitempty"`
	RouteGraph                      ProductRouteGraph `json:"route_graph,omitempty"`
}

type ProductRouteGraph struct {
	SchemaVersion   int                      `json:"schema_version,omitempty"`
	DefaultTarget   ProductRouteTarget       `json:"default_target,omitempty"`
	Groups          []ProductRouteGroup      `json:"groups,omitempty"`
	ProductChannels []ProductRouteChannel    `json:"product_channels,omitempty"`
	Assignments     []ProductRouteAssignment `json:"assignments,omitempty"`
}

type ProductRouteTarget struct {
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
}

type ProductRouteGroup struct {
	ID       string                    `json:"id"`
	Code     string                    `json:"code,omitempty"`
	Status   string                    `json:"status,omitempty"`
	Strategy string                    `json:"strategy,omitempty"`
	Members  []ProductRouteGroupMember `json:"members,omitempty"`
}

type ProductRouteGroupMember struct {
	ProductChannelID string `json:"product_channel_id"`
	ChannelID        string `json:"channel_id,omitempty"`
	ProviderID       string `json:"provider_id"`
	Priority         int    `json:"priority,omitempty"`
	Weight           int    `json:"weight,omitempty"`
	Role             string `json:"role,omitempty"`
	MaxRPM           int    `json:"max_rpm,omitempty"`
	MaxTPM           int    `json:"max_tpm,omitempty"`
}

type ProductRouteChannel struct {
	ID            string   `json:"id"`
	ChannelID     string   `json:"channel_id,omitempty"`
	ProviderID    string   `json:"provider_id"`
	AllowedModels []string `json:"allowed_models,omitempty"`
	DeniedModels  []string `json:"denied_models,omitempty"`
	Priority      int      `json:"priority,omitempty"`
	Weight        int      `json:"weight,omitempty"`
	MaxRPM        int      `json:"max_rpm,omitempty"`
	MaxTPM        int      `json:"max_tpm,omitempty"`
	Status        string   `json:"status,omitempty"`
}

type ProductRouteAssignment struct {
	ID                  string `json:"id"`
	ProductID           string `json:"product_id,omitempty"`
	SubjectType         string `json:"subject_type"`
	SubjectID           string `json:"subject_id"`
	ModelPattern        string `json:"model_pattern,omitempty"`
	ClientCompatibility string `json:"client_compatibility,omitempty"`
	TargetType          string `json:"target_type"`
	TargetID            string `json:"target_id"`
	Mode                string `json:"mode"`
	Priority            int    `json:"priority,omitempty"`
}
