package configsync

// disclosure.go owns the "how much do we tell the customer about the
// upstream" decision. The platform stores a coarse Mode in
// PlatformConfig.DisclosurePolicy; at request time the responder works
// only with the flat ResolvedDisclosure struct that Resolve() produces.

// ResolvedDisclosure is the flat boolean view used at request time.
// Constructed once per platform config reload and cached on the Responder
// (no per-request mode interpretation — keep the hot path branch-free).
//
// Field semantics:
//   - ExposeProviderName: include `metadata.provider_name` on errors and
//     `_gateway.provider` / X-Provider header on successes.
//   - ExposeUpstreamStatus: include `metadata.upstream_status` on errors.
//   - ExposeUpstreamRawBody: include `metadata.upstream_raw` (first ~512B
//     of upstream response body) on errors.
//   - ExposeActualModel: emit X-Gateway-Actual-Model response header.
//   - PassThroughSystemFingerprint: leave upstream's `system_fingerprint`
//     field intact in successful JSON responses (vs. stripping it).
//   - ModelFieldStrategy: how to set the `model` field on successful
//     responses. "echo_upstream" = pass through whatever upstream said
//     (e.g. "gpt-4-0613"); "echo_logical" = customer-requested logical
//     name; "redact" = empty string.
type ResolvedDisclosure struct {
	ExposeProviderName           bool
	ExposeUpstreamStatus         bool
	ExposeUpstreamRawBody        bool
	ExposeActualModel            bool
	PassThroughSystemFingerprint bool
	ModelFieldStrategy           string
}

// disclosurePresets is the single source of truth for the three preset
// modes. Adding a new preset is a one-liner here.
var disclosurePresets = map[string]ResolvedDisclosure{
	"anonymized": {
		ExposeProviderName:           false,
		ExposeUpstreamStatus:         false,
		ExposeUpstreamRawBody:        false,
		ExposeActualModel:            false,
		PassThroughSystemFingerprint: false,
		ModelFieldStrategy:           "echo_logical",
	},
	"debug": {
		ExposeProviderName:           true,
		ExposeUpstreamStatus:         true,
		ExposeUpstreamRawBody:        true,
		ExposeActualModel:            true,
		PassThroughSystemFingerprint: true,
		ModelFieldStrategy:           "echo_upstream",
	},
	// transparent kept distinct from debug so that future divergence
	// (e.g. adding billing transparency fields) does not require touching
	// debug-mode SRE tooling. Today behaviorally identical to debug.
	"transparent": {
		ExposeProviderName:           true,
		ExposeUpstreamStatus:         true,
		ExposeUpstreamRawBody:        true,
		ExposeActualModel:            true,
		PassThroughSystemFingerprint: true,
		ModelFieldStrategy:           "echo_upstream",
	},
}

// AnonymizedDisclosure is the safe-default resolved view. Used when no
// preset matches and as the bootstrap value before the first config
// reload finishes.
var AnonymizedDisclosure = disclosurePresets["anonymized"]

// Resolve flattens the policy into the request-path view. Lookup order:
//  1. p.Mode in disclosurePresets → use that preset.
//  2. p.Mode == "" → return AnonymizedDisclosure (resale-safe default).
//  3. Unknown mode → return AnonymizedDisclosure (fail-closed).
//
// Mode "custom" is reserved; today it falls through to anonymized
// because Overrides wiring is not yet implemented. This keeps the
// surface area of the present change small while leaving the JSON
// shape ready for later.
func (p DisclosurePolicy) Resolve() ResolvedDisclosure {
	if r, ok := disclosurePresets[p.Mode]; ok {
		return r
	}
	return AnonymizedDisclosure
}
