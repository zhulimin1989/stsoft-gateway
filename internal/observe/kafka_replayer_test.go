package observe

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/outbox"
)

func TestKafkaReplayer_UsagePreservesKeyAndSignsExactPayload(t *testing.T) {
	writer := &mockWriter{}
	signer, err := newUsageEventSigner(true, usageHMACTestKeyID, usageHMACTestSecret)
	if err != nil {
		t.Fatalf("newUsageEventSigner: %v", err)
	}
	signer.now = func() time.Time { return time.Unix(usageHMACTestUnix, 0) }
	replayer := NewKafkaReplayer(&KafkaEmitter{
		usageWriter: writer,
		usageTopic:  "gateway.usage_events",
		usageSigner: signer,
	})

	if err := replayer.Replay(context.Background(), outbox.KindUsage, "existing-outbox-key", usageHMACTestBody); err != nil {
		t.Fatalf("Replay: %v", err)
	}
	message := writer.last()
	if got := string(message.Key); got != "existing-outbox-key" {
		t.Fatalf("replay key = %q, want existing-outbox-key", got)
	}
	if !bytes.Equal(message.Value, usageHMACTestBody) {
		t.Fatalf("replay changed payload bytes: got %q, want %q", message.Value, usageHMACTestBody)
	}
	assertHeader(t, message.Headers, usageHMACKeyIDHeader, usageHMACTestKeyID)
	assertHeader(t, message.Headers, usageHMACTimestampHeader, "1786752000")
	assertHeader(t, message.Headers, usageHMACSignatureHeader,
		"5722ba1a1cc13bb3d5935316dcf73aaff09ab953e8d689befc7ebcfb98c9a851")
	assertNoHeader(t, message.Headers, model.EventMinSupportedVersionHeader)
}

func TestKafkaReplayer_NonUsageKindsRemainUnsignedAndHeaderless(t *testing.T) {
	requestWriter := &mockWriter{}
	opsWriter := &mockWriter{}
	rawBodyWriter := &mockWriter{}
	signer, err := newUsageEventSigner(true, usageHMACTestKeyID, usageHMACTestSecret)
	if err != nil {
		t.Fatalf("newUsageEventSigner: %v", err)
	}
	replayer := NewKafkaReplayer(&KafkaEmitter{
		requestWriter: requestWriter,
		opsWriter:     opsWriter,
		rawBodyWriter: rawBodyWriter,
		usageSigner:   signer,
	})
	payload := []byte(`{"unchanged":true}`)

	tests := []struct {
		name   string
		kind   outbox.EventKind
		writer *mockWriter
	}{
		{name: "request", kind: outbox.KindRequest, writer: requestWriter},
		{name: "ops", kind: outbox.KindOps, writer: opsWriter},
		{name: "raw_body", kind: outbox.KindRawBody, writer: rawBodyWriter},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := replayer.Replay(context.Background(), tt.kind, "existing-key", payload); err != nil {
				t.Fatalf("Replay: %v", err)
			}
			message := tt.writer.last()
			if got := string(message.Key); got != "existing-key" {
				t.Fatalf("key = %q, want existing-key", got)
			}
			if !bytes.Equal(message.Value, payload) {
				t.Fatalf("payload changed: got %q, want %q", message.Value, payload)
			}
			if len(message.Headers) != 0 {
				t.Fatalf("non-usage replay headers changed: %+v", message.Headers)
			}
		})
	}
}
