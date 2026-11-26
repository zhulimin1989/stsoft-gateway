package routing

// Scope identifies the provider-model granularity at which latency shadow
// summaries are aggregated. Per design doc §5.2, shared latency state does
// NOT include account_id / key_id — those are tracked by ScopedCB (v1) and
// KeyFailureTracker (v1.5), not by the latency shadow.
//
// (provider_id, base_url, upstream_model) is the routing identity used by
// flusher field names and by selector lookup.
type Scope struct {
	ProviderID    string
	BaseURL       string
	UpstreamModel string
}
