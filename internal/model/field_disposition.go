package model

const (
	FieldDirectionRequest  = "request"
	FieldDirectionResponse = "response"

	FieldActionPreserved       = "preserved"
	FieldActionTranslated      = "translated"
	FieldActionNormalized      = "normalized"
	FieldActionPatched         = "patched"
	FieldActionDropped         = "dropped"
	FieldActionOmitted         = "omitted"
	FieldActionStripped        = "stripped"
	FieldActionIgnored         = "ignored"
	FieldActionExtracted       = "extracted"
	FieldActionSynthesized     = "synthesized"
	FieldActionRejected        = "rejected"
	FieldActionUnknownUnmapped = "unknown_unmapped"

	FieldDispositionStorageInline   = "inline"
	FieldDispositionStorageExternal = "external"
	FieldDispositionStorageDropped  = "dropped"
)

// FieldDisposition records evidence whenever a request/response field is not
// simply preserved end-to-end. It is intentionally small and stringly typed so
// protocol-specific code can report field handling without import cycles.
type FieldDisposition struct {
	Direction      string `json:"direction"`
	FieldPath      string `json:"field_path"`
	Action         string `json:"action"`
	Reason         string `json:"reason,omitempty"`
	SourceStage    string `json:"source_stage,omitempty"`
	TargetStage    string `json:"target_stage,omitempty"`
	ProtocolFrom   string `json:"protocol_from,omitempty"`
	ProtocolTo     string `json:"protocol_to,omitempty"`
	BindingName    string `json:"binding_name,omitempty"`
	ProviderID     string `json:"provider_id,omitempty"`
	Feature        string `json:"feature,omitempty"`
	Param          string `json:"param,omitempty"`
	PolicySource   string `json:"policy_source,omitempty"`
	PolicyRef      string `json:"policy_ref,omitempty"`
	ClientValue    string `json:"client_value,omitempty"`
	UpstreamValue  string `json:"upstream_value,omitempty"`
	RawBodyKind    string `json:"raw_body_kind,omitempty"`
	RawBodyEventID string `json:"raw_body_event_id,omitempty"`
}

type FieldDispositionRef struct {
	EventID            string `json:"event_id,omitempty"`
	PayloadStorage     string `json:"payload_storage,omitempty"`
	PayloadURI         string `json:"payload_uri,omitempty"`
	PayloadSizeBytes   int64  `json:"payload_size_bytes,omitempty"`
	PayloadSHA256      string `json:"payload_sha256,omitempty"`
	Truncated          bool   `json:"truncated,omitempty"`
	ExternalizedReason string `json:"externalized_reason,omitempty"`
}

func (rc *RequestContext) RecordFieldDisposition(disposition FieldDisposition) {
	if rc == nil || disposition.Direction == "" || disposition.FieldPath == "" || disposition.Action == "" {
		return
	}
	rc.FieldDispositions = append(rc.FieldDispositions, disposition)
}

func (rc *RequestContext) RecordFieldDispositionRef(ref FieldDispositionRef) {
	if rc == nil || ref.EventID == "" {
		return
	}
	rc.FieldDispositionRefs = append(rc.FieldDispositionRefs, ref)
}
