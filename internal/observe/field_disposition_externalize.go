package observe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/model"
)

const fieldDispositionExternalizedReason = "field_dispositions_size_threshold"

// FieldDispositionExternalizer is implemented by emitters that can move large
// field-disposition evidence out of RequestEvent and leave a durable ref.
type FieldDispositionExternalizer interface {
	ExternalizeFieldDispositions(rc *model.RequestContext)
}

func (c *CompositeEmitter) ExternalizeFieldDispositions(rc *model.RequestContext) {
	if c == nil || c.rawBody == nil {
		return
	}
	c.rawBody.ExternalizeFieldDispositions(rc)
}

func (r *RawBodyEmitter) ExternalizeFieldDispositions(rc *model.RequestContext) {
	if r == nil || rc == nil || len(rc.FieldDispositions) == 0 {
		return
	}
	payload, err := json.Marshal(rc.FieldDispositions)
	if err != nil {
		slog.Warn("field disposition externalization marshal failed",
			"request_id", rc.RequestID,
			"error", err,
		)
		return
	}
	if len(payload) <= currentInlineThreshold() {
		return
	}

	eventID := newFieldDispositionEventID()
	sha := sha256.Sum256(payload)
	ref := model.FieldDispositionRef{
		EventID:            eventID,
		PayloadStorage:     model.FieldDispositionStorageExternal,
		PayloadSizeBytes:   int64(len(payload)),
		PayloadSHA256:      hex.EncodeToString(sha[:]),
		ExternalizedReason: fieldDispositionExternalizedReason,
	}

	if r.store == nil {
		ref.PayloadStorage = model.FieldDispositionStorageDropped
		ref.PayloadURI = "failed:external_storage_unwired"
		ref.Truncated = false
		rc.RecordFieldDispositionRef(ref)
		slog.Warn("field disposition externalization store unwired",
			"event_id", eventID,
			"request_id", rc.RequestID,
			"payload_size", len(payload),
		)
		return
	}

	ctx := context.Background()
	var cancel context.CancelFunc
	if r.putCtx != nil {
		ctx, cancel = r.putCtx()
		defer cancel()
	}
	event := &model.RawBodyEvent{
		Version:          model.RawBodyEventVersion,
		EventType:        model.RawBodyEventType,
		EventID:          eventID,
		RequestID:        rc.RequestID,
		ClientRequestID:  rc.ClientRequestID,
		CapturedAt:       time.Now().UnixMicro(),
		CaptureKind:      model.RawBodyCaptureKind("field_dispositions"),
		PayloadStorage:   model.RawBodyStorageExternal,
		PayloadSizeBytes: int64(len(payload)),
		PayloadSHA256:    ref.PayloadSHA256,
		KeyID:            rc.KeyID,
		Labels:           cloneScopeLabels(rc),
	}
	uri, err := r.store.PutRawBody(ctx, event, payload)
	if err != nil {
		reason := classifyS3UploadError(err)
		ref.PayloadStorage = model.FieldDispositionStorageDropped
		ref.PayloadURI = "failed:" + reason
		rc.RecordFieldDispositionRef(ref)
		slog.Warn("field disposition externalization upload failed",
			"event_id", eventID,
			"request_id", rc.RequestID,
			"payload_size", len(payload),
			"reason", reason,
			"error", err,
		)
		return
	}

	ref.PayloadURI = uri
	rc.RecordFieldDispositionRef(ref)
	rc.FieldDispositions = nil
}

func newFieldDispositionEventID() string {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	return id.String()
}
