package observe

import (
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestRawBodyEmitter_ExternalizeFieldDispositions(t *testing.T) {
	prev := currentInlineThreshold()
	SetRawBodyInlineThreshold(128)
	t.Cleanup(func() { SetRawBodyInlineThreshold(prev) })

	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-fd-external"
	rc.ClientRequestID = "client-1"
	rc.KeyID = "key-1"
	rc.StartTime = time.Now()
	for i := 0; i < 8; i++ {
		rc.RecordFieldDisposition(model.FieldDisposition{
			Direction:   model.FieldDirectionResponse,
			FieldPath:   "$.choices[].delta.content",
			Action:      model.FieldActionTranslated,
			Reason:      strings.Repeat("x", 32),
			RawBodyKind: "upstream_response",
		})
	}

	rb := &RawBodyEmitter{store: &stubRawBodyStore{uri: "s3://bucket/fd.json"}}
	rb.ExternalizeFieldDispositions(rc)

	if len(rc.FieldDispositions) != 0 {
		t.Fatalf("large field dispositions should be externalized, got inline len=%d", len(rc.FieldDispositions))
	}
	if len(rc.FieldDispositionRefs) != 1 {
		t.Fatalf("expected one field disposition ref, got %+v", rc.FieldDispositionRefs)
	}
	ref := rc.FieldDispositionRefs[0]
	if ref.PayloadStorage != model.FieldDispositionStorageExternal || ref.PayloadURI != "s3://bucket/fd.json" {
		t.Fatalf("unexpected ref storage/uri: %+v", ref)
	}
	if ref.PayloadSizeBytes == 0 || ref.PayloadSHA256 == "" || ref.ExternalizedReason != fieldDispositionExternalizedReason {
		t.Fatalf("ref lost payload evidence: %+v", ref)
	}
}

func TestRawBodyEmitter_ExternalizeFieldDispositionsStoreFailureKeepsInline(t *testing.T) {
	prev := currentInlineThreshold()
	SetRawBodyInlineThreshold(128)
	t.Cleanup(func() { SetRawBodyInlineThreshold(prev) })

	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-fd-external-fail"
	for i := 0; i < 8; i++ {
		rc.RecordFieldDisposition(model.FieldDisposition{
			Direction: model.FieldDirectionRequest,
			FieldPath: "metadata",
			Action:    model.FieldActionStripped,
			Reason:    strings.Repeat("y", 32),
		})
	}

	rb := &RawBodyEmitter{}
	rb.ExternalizeFieldDispositions(rc)

	if len(rc.FieldDispositions) == 0 {
		t.Fatal("failed externalization must keep inline evidence to avoid data loss")
	}
	if len(rc.FieldDispositionRefs) != 1 || rc.FieldDispositionRefs[0].PayloadURI != "failed:external_storage_unwired" {
		t.Fatalf("expected failed externalization ref, got %+v", rc.FieldDispositionRefs)
	}
}
