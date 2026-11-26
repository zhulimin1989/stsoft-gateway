package model

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
)

const (
	UsageDimensionInputTokens              = "input_tokens"
	UsageDimensionOutputTokens             = "output_tokens"
	UsageDimensionCacheReadInputTokens     = "cache_read_input_tokens"
	UsageDimensionCacheCreationInputTokens = "cache_creation_input_tokens"
)

// ProviderUsageSnapshot is the request-local, independently captured provider
// usage fact. It is deliberately separate from RequestContext's final token
// projection: diagnostic evidence and the provider_usage_hash correlation
// fingerprint must survive a later projection regression that drops or
// rewrites one of the counters.
//
// Reported flags are wire-presence facts. A zero value is authoritative only
// when its corresponding flag is true; Go's zero value must never manufacture
// a dimensions_present claim.
type ProviderUsageSnapshot struct {
	OutboundProtocol string
	Source           string

	ProviderUsageComplete  bool
	ProviderUsageClamped   bool
	InvalidCoreUsageFields uint8
	InvalidReason          string

	InputTokens              int
	OutputTokens             int
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	// PromptTokens and TotalTokens are validated derived values used to apply
	// the provider fact to the gateway projection. They are not read back from
	// UsageEvent when computing the evidence hash.
	PromptTokens int
	TotalTokens  int
	// TotalTokensReported is true only when the provider supplied an explicit
	// total_tokens dimension. Anthropic normally omits it; when present, the
	// decoder checks it against the safe derived total.
	TotalTokensReported bool
	// Priced extras contains every currently known independently-priced
	// Anthropic usage dimension. Including them in the snapshot hash catches a
	// projection regression outside the four core token counters.
	PricedTokenExtras  map[string]int
	PricedStringExtras map[string]string
	// CanonicalUsagePayloadHash covers the full provider usage object for
	// non-streaming responses and single-object streaming terminal usage,
	// including unknown future dimensions. Multi-frame streaming snapshots
	// instead hash the known priced dimensions accumulated above.
	CanonicalUsagePayloadHash    string
	TerminalUsageObserved        bool
	TerminalOutputTokensReported bool

	InputTokensReported              bool
	OutputTokensReported             bool
	CacheReadInputTokensReported     bool
	CacheCreationInputTokensReported bool
}

// SSETerminalUsageSnapshot is retained as a source-compatible alias while the
// request-level snapshot replaces the old terminal-delta-only representation.
type SSETerminalUsageSnapshot = ProviderUsageSnapshot

func (s *ProviderUsageSnapshot) Clone() *ProviderUsageSnapshot {
	if s == nil {
		return nil
	}
	clone := *s
	clone.PricedTokenExtras = cloneIntMap(s.PricedTokenExtras)
	clone.PricedStringExtras = cloneStringMapProviderUsage(s.PricedStringExtras)
	return &clone
}

// IsCompleteAndValid reports whether the provider supplied a safe numeric
// usage fact, including an explicitly reported all-zero (NO_CHARGE) fact.
// Protocol-specific evidence completeness is intentionally checked by the
// UsageEvent projector: a numerically usable provider fact can still be
// partial evidence when a required presence bit is missing.
func (s *ProviderUsageSnapshot) IsCompleteAndValid() bool {
	return s != nil && s.ProviderUsageComplete && !s.ProviderUsageClamped &&
		s.InvalidCoreUsageFields == 0 && s.InvalidReason == ""
}

func (s *ProviderUsageSnapshot) DimensionsPresent() []string {
	dimensions := make([]string, 0, 4)
	if s == nil {
		return dimensions
	}
	if s.InputTokensReported {
		dimensions = append(dimensions, UsageDimensionInputTokens)
	}
	if s.OutputTokensReported {
		dimensions = append(dimensions, UsageDimensionOutputTokens)
	}
	if s.CacheReadInputTokensReported {
		dimensions = append(dimensions, UsageDimensionCacheReadInputTokens)
	}
	if s.CacheCreationInputTokensReported {
		dimensions = append(dimensions, UsageDimensionCacheCreationInputTokens)
	}
	return dimensions
}

// Hash returns Gateway's versioned SHA-256 correlation fingerprint for the
// independently captured provider fields. Presence bits are hashed alongside
// values so omitted and explicitly-zero dimensions can never collide. This is
// not independently verifiable Billing evidence until the canonical snapshot
// schema and cross-language golden contract are published and Billing
// recomputes the digest from that snapshot.
func (s *ProviderUsageSnapshot) Hash() string {
	if s == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("provider-usage-snapshot-v1\n")
	writeSnapshotString(&b, "protocol", s.OutboundProtocol)
	writeSnapshotString(&b, "source", s.Source)
	writeSnapshotInt(&b, UsageDimensionInputTokens, s.InputTokensReported, s.InputTokens)
	writeSnapshotInt(&b, UsageDimensionOutputTokens, s.OutputTokensReported, s.OutputTokens)
	writeSnapshotInt(&b, UsageDimensionCacheReadInputTokens, s.CacheReadInputTokensReported, s.CacheReadInputTokens)
	writeSnapshotInt(&b, UsageDimensionCacheCreationInputTokens, s.CacheCreationInputTokensReported, s.CacheCreationInputTokens)
	writeSnapshotInt(&b, "total_tokens", s.TotalTokensReported, s.TotalTokens)
	writeSnapshotMapInts(&b, s.PricedTokenExtras)
	writeSnapshotMapStrings(&b, s.PricedStringExtras)
	writeSnapshotString(&b, "canonical_usage_payload_hash", s.CanonicalUsagePayloadHash)
	b.WriteString("terminal_usage_observed=")
	b.WriteString(strconv.FormatBool(s.TerminalUsageObserved))
	b.WriteByte('\n')
	b.WriteString("terminal_output_reported=")
	b.WriteString(strconv.FormatBool(s.TerminalOutputTokensReported))
	b.WriteByte('\n')
	writeSnapshotString(&b, "invalid_reason", s.InvalidReason)
	b.WriteString("invalid_fields=")
	b.WriteString(strconv.FormatUint(uint64(s.InvalidCoreUsageFields), 10))
	b.WriteByte('\n')
	b.WriteString("clamped=")
	b.WriteString(strconv.FormatBool(s.ProviderUsageClamped))
	b.WriteByte('\n')
	digest := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(digest[:])
}

func cloneIntMap(src map[string]int) map[string]int {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]int, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func cloneStringMapProviderUsage(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func writeSnapshotMapInts(b *strings.Builder, values map[string]int) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		b.WriteString("priced_token_extra.")
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(strconv.Itoa(values[key]))
		b.WriteByte('\n')
	}
}

func writeSnapshotMapStrings(b *strings.Builder, values map[string]string) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		b.WriteString("priced_string_extra.")
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(strconv.Quote(values[key]))
		b.WriteByte('\n')
	}
}

func writeSnapshotString(b *strings.Builder, key, value string) {
	b.WriteString(key)
	b.WriteByte('=')
	b.WriteString(strconv.Quote(value))
	b.WriteByte('\n')
}

func writeSnapshotInt(b *strings.Builder, key string, present bool, value int) {
	b.WriteString(key)
	b.WriteString(".present=")
	b.WriteString(strconv.FormatBool(present))
	b.WriteByte('\n')
	if present {
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(strconv.Itoa(value))
		b.WriteByte('\n')
	}
}
