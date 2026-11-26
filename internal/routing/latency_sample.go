package routing

// SampleClass enumerates the six latency sample categories from design doc
// §6.2 and §6.7. The store maps each class onto the right counters and bucket
// placements; see LatencyLocalStore.Record.
//
// ok                       - successful call; total + ttfb bucket
// timeout                  - timeout penalty counter only
// provider_fail            - transient upstream failure; ttfb bucket if known
// client_fail              - 4xx attributable to caller; never touches buckets
// stream_start_disconnect  - folds into provider_fail counter (no buckets)
// stream_mid_disconnect    - ttfb bucket only, separate counter
type SampleClass int

const (
	SampleOK SampleClass = iota
	SampleTimeout
	SampleProviderFail
	SampleClientFail
	SampleStreamStartDisconnect
	SampleStreamMidDisconnect
)

// Sample is the unit of measurement passed to the local store. LatencyMs is
// only meaningful for SampleOK; TTFBMs is optional and recorded whenever
// non-zero for ok / provider_fail / stream_mid classes.
type Sample struct {
	Class     SampleClass
	LatencyMs int64
	TTFBMs    int64
}
