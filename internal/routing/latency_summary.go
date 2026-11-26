package routing

// LatencySummaryVersion identifies the wire format. Bumping this requires a
// coordinated rollout because puller / live view discriminate by it.
const LatencySummaryVersion = 1

// LatencySummary is the per-(pod, scope) serializable summary written to
// Redis and consumed by puller / live view. The layout mirrors design doc
// §5.3 — keep field names stable, they cross repos.
type LatencySummary struct {
	Version                  int    `json:"version"`
	BoundsVersion            int    `json:"bounds_version"`
	Region                   string `json:"region"`
	ProviderID               string `json:"provider_id"`
	BaseURL                  string `json:"base_url"`
	UpstreamModel            string `json:"upstream_model"`
	WindowSize               int    `json:"window_size"`
	BucketBoundsMs           []int  `json:"bucket_bounds_ms"`
	TotalBucketCounts        []int64 `json:"total_bucket_counts"`
	TTFBBucketCounts         []int64 `json:"ttfb_bucket_counts"`
	OKCount                  int64  `json:"ok_count"`
	TimeoutCount             int64  `json:"timeout_count"`
	ProviderFailCount        int64  `json:"provider_fail_count"`
	ClientFailCount          int64  `json:"client_fail_count"`
	StreamMidDisconnectCount int64  `json:"stream_mid_disconnect_count"`
	OKLatencySumUs           int64  `json:"ok_latency_sum_us"`
	LastSeenUnixMs           int64  `json:"last_seen_unix_ms"`
}
