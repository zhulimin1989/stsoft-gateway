// Package streaming carries the gateway's generation/delivery split
// data types and abstract interfaces. Implementations live alongside
// (NoOpSink / MemorySink today; RedisSink + ResultStore + retrieve in
// later PRs).
//
// Why a fresh package and not internal/observe/streampersist (R9):
// observability is about *facts* (UsageEvent / ErrorEvent), past tense.
// Streaming is about *in-flight state* — a SessionMeta is mutable up
// until finalize. Different concerns, different ownership, different
// retention. Conflating them caused mental-model muddle during v2
// review; v3 lifts streaming into its own top-level package.
//
// Design source: docs/2026-05-23-design-generation-delivery-split.md
// (v3, R1-R14 incorporated).
package streaming

import "time"

// PersistenceLevel determines how much state the gateway keeps for a
// streaming session.
//
//   - PersistenceOff: no Redis persistence at all; legacy sse_transport
//     behaviour; client disconnect still kills generation. This is the
//     default for non-streaming requests and for streams where the
//     persistence policy decision (§1.6) lands on "off".
//   - PersistenceResultOnly: HSET meta + SET result at finalize, but
//     NO frames Redis Stream. Cheaper than `full`. Client can resume
//     final result via /v1/gateway/sessions/{id}/result but cannot
//     replay intermediate frames.
//   - PersistenceFull: meta + frames Stream + result. Full resume +
//     retrieve capability. Reserved for agent SDK / Codex-class clients.
//
// Ordering invariant (used by the decision tree §1.6): off < result_only
// < full. The decision tree takes max() across the 4 sources.
type PersistenceLevel string

const (
	PersistenceOff        PersistenceLevel = "off"
	PersistenceResultOnly PersistenceLevel = "result_only"
	PersistenceFull       PersistenceLevel = "full"
)

// FrameKind classifies entries in the frames Redis Stream.
//
// Carried as a structured field on each XADD entry so consumers can
// route without re-parsing the body. delivery loop dispatches on it to
// decide whether to flush bytes verbatim (data / done) or to wrap
// (partial_error escalation).
type FrameKind string

const (
	FrameKindData                FrameKind = "data"
	FrameKindPartialError        FrameKind = "partial_error"
	FrameKindDone                FrameKind = "done"
	FrameKindReplayBoundaryError FrameKind = "replay_boundary_error"
	FrameKindUsage               FrameKind = "usage"
)

// GenerationEndReason captures WHY the generation goroutine terminated.
// Strong-typed (R11) so dispatch on it is compiler-checked, not
// string-compared. Distinct from DeliveryEndReason — generation can
// finish normally while delivery ends with client_disconnect, etc.
//
// Eight values, mapped to the §3.2 finalized state's exit transitions.
type GenerationEndReason string

const (
	GenEndNormal             GenerationEndReason = "normal_end"
	GenEndProviderDisconnect GenerationEndReason = "provider_disconnect"
	GenEndProviderError      GenerationEndReason = "provider_error"
	GenEndGatewayTimeout     GenerationEndReason = "gateway_timeout"
	GenEndQuotaExceeded      GenerationEndReason = "quota_exceeded"
	GenEndSinkFailed         GenerationEndReason = "sink_failed"
	GenEndGatewayShutdown    GenerationEndReason = "gateway_shutdown"
	GenEndForceFinalized     GenerationEndReason = "force_finalized"
	// GenEndPanic (PR-2): finalizer or generation goroutine panicked.
	// Distinct from gateway_shutdown (clean SIGTERM) and force_finalized
	// (janitor took over) so SRE sees panic-driven termination as its
	// own bucket — alert threshold = 0, anything > 0 is a bug.
	GenEndPanic GenerationEndReason = "panic"
)

// DeliveryEndReason captures WHY the delivery loop terminated. Independent
// of GenerationEndReason — see §6.5 motivation: ScopedCB needs to tell
// "provider broke" from "client's wifi blinked".
type DeliveryEndReason string

const (
	DelEndClientComplete    DeliveryEndReason = "client_complete"
	DelEndClientDisconnect  DeliveryEndReason = "client_disconnect"
	DelEndClientSlowTimeout DeliveryEndReason = "client_slow_timeout"
	DelEndResumeExpired     DeliveryEndReason = "resume_expired"
)

// SessionState is the 8-state machine of §3.2. Most callers only check
// against SessionStateFinalized to decide whether to read frames vs
// result; the intermediate states are mostly for janitor / observability.
//
// `failed_pre_session` is not a real state — it's the label for any of
// {planning, upstream_connected, pending_first_frame} failing before
// reaching first_frame_received. Such requests do not get a session and
// fall back to the B-07 504 path; see §3.2.
type SessionState string

const (
	SessionStatePlanning           SessionState = "planning"
	SessionStateUpstreamConnected  SessionState = "upstream_connected"
	SessionStatePendingFirstFrame  SessionState = "pending_first_frame"
	SessionStateFirstFrameReceived SessionState = "first_frame_received"
	SessionStateSessionStarted     SessionState = "session_started"
	SessionStateGenerating         SessionState = "generating"
	SessionStateFinalized          SessionState = "finalized"
	SessionStateExpired            SessionState = "expired"
)

// SessionMeta is the persistent identity + ownership + counters record
// for one streaming session. Stored as the gw2:stream:{id}:meta Hash.
//
// Owner fields (I1, 7 invariants from §4.2): every resume / retrieve
// must verify the caller's API key hash + tenant match what this meta
// recorded at session_started. Without these, anyone who can guess
// a request_id could read another user's stream.
type SessionMeta struct {
	// Identity.
	RequestID       string `json:"request_id"`
	ClientRequestID string `json:"client_request_id,omitempty"`

	// Ownership (I1) — every field is required at session_started;
	// resume/retrieve gates the caller's matching values.
	OwnerKeyID      string `json:"owner_key_id"`      // PoolKey.ID for upstream side
	OwnerKeyHash    string `json:"owner_key_hash"`    // SHA-256 of the client's tk-* key
	TenantID        string `json:"tenant_id"`
	WorkspaceID     string `json:"workspace_id,omitempty"`
	InboundProtocol string `json:"inbound_protocol"` // "openai" / "openai_responses" / "anthropic" / "gemini"
	APIPath         string `json:"api_path"`
	RequestedModel  string `json:"requested_model"`
	ResolvedModel   string `json:"resolved_model"`
	Provider        string `json:"provider"`
	EndUser         string `json:"end_user,omitempty"` // optional X-End-User propagation

	// State machine.
	State            SessionState        `json:"state"`
	PersistenceLevel PersistenceLevel    `json:"persistence_level"`
	StartedAtNs      int64               `json:"started_at_ns"`
	FinalizedAtNs    int64               `json:"finalized_at_ns,omitempty"`
	GenEndReason     GenerationEndReason `json:"gen_end_reason,omitempty"`
	DelEndReason     DeliveryEndReason   `json:"del_end_reason,omitempty"`

	// Counters (advisory — only authoritative source for "how many frames
	// the client has seen" is delivery's per-connection cursor, not this).
	ChunksCount    int64 `json:"chunks_count"`
	BytesSent      int64 `json:"bytes_sent"`
	LastActivityNs int64 `json:"last_activity_ns"`
}

// TerminalState is the canonical end-of-generation snapshot used for
// the retrieve endpoint and (eventually) the result Redis key. Kept
// protocol-neutral here; each inbound formatter re-serialises it into
// its own wire shape on retrieve.
type TerminalState struct {
	FinishReason string `json:"finish_reason"`
	FinalText    string `json:"final_text,omitempty"`
	// Usage is kept as opaque bytes so we don't drag model.StandardUsage
	// (and its layered import) into this base package. Higher layers
	// marshal/unmarshal as needed.
	UsageJSON []byte `json:"usage_json,omitempty"`
	// Ts is when finalize ran, UnixNano.
	Ts int64 `json:"ts"`
}

// FrameEntry is one Redis Stream entry. Carried by AppendFrame and
// (later) consumed by delivery loop XREAD. Body is binary-safe (NOT
// base64 — R4: 33% size penalty + needless CPU).
type FrameEntry struct {
	Seq       int64     `json:"seq"`
	Kind      FrameKind `json:"kind"`
	Body      []byte    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}
