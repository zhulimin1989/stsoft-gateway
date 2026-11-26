package configsync

// Wave A (2026-05-22) — per-domain SchemaVersion constants.
//
// Every gateway-read config domain carries a SchemaVersion field on the
// wire so reader code can route to the correct decoder during rolling
// upgrades (cf. event-system-master-design.md §13.3 forward-compat
// rules, currently event-side only). These constants are the
// publisher-side "what version do I currently emit" pin; bumping them
// is a deliberate signal that the wire shape changed in a way readers
// must explicitly handle.
//
// Bump rules (mirror event-side §13.3.1):
//
//	MINOR-equivalent (no bump): adding an omitempty field, adding a
//	  new optional map key, adding a new enum value. Old readers can
//	  ignore the unknown field; new readers tolerate missing field.
//	MAJOR bump: rename / type change / delete / semantic change. Old
//	  readers cannot interpret correctly; must dual-emit during
//	  migration window and readers must version-route.
//
// All seven domains start at 1 here because this is the introduction —
// historical wire data has no schema_version key at all, decoded as 0
// (the "v0 historical" lane). Anything emitted after this PR carries
// 1 explicitly. Future schema-incompatible changes per domain bump the
// matching constant + add a reader-side branch.
//
// KeyMeta intentionally NOT listed here — it uses model.PolicySchemaVersion
// (currently 2) for the EffectivePolicy sub-schema, which predates this
// audit and stays where it is.
const (
	ModelCatalogEntrySchemaVersion    = 1
	RouteConfigSchemaVersion          = 1
	ProviderInfoSchemaVersion         = 1
	KeyPoolMetaSchemaVersion          = 1
	KeyPoolEntrySchemaVersion         = 1
	PlatformConfigSchemaVersion       = 1
	ProductRuntimePolicySchemaVersion = 1
	ProductRouteGraphSchemaVersion    = 1
	SecurityPolicySchemaVersion       = 1
)
