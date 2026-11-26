package observe

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/tokenplatform/gateway/internal/model"
)

const (
	usageHMACTestSecret = "0123456789abcdef0123456789abcdef"
	usageHMACTestKeyID  = "usage-test-a"
	usageHMACTestUnix   = int64(1786752000)
)

var usageHMACTestBody = []byte(`{"event_type":"usage","request_id":"req-hmac-vector-1","version":"v2"}`)

func TestUsageHMAC_FixedVector(t *testing.T) {
	const wantSigningInput = "gateway-usage-hmac-v1\nusage-test-a\n1786752000\ndf8a02852521ba2e5009aae6deb8e90bbecd4cfae5f6498860d1c3b13d90c913"
	const wantSignature = "5722ba1a1cc13bb3d5935316dcf73aaff09ab953e8d689befc7ebcfb98c9a851"

	gotInput := usageHMACSigningInput(usageHMACTestKeyID, "1786752000", usageHMACTestBody)
	if gotInput != wantSigningInput {
		t.Fatalf("signing input mismatch\n got: %q\nwant: %q", gotInput, wantSigningInput)
	}
	if strings.HasSuffix(gotInput, "\n") {
		t.Fatal("signing input must not have a trailing newline")
	}

	gotSignature := usageHMACSignature([]byte(usageHMACTestSecret), usageHMACTestKeyID, "1786752000", usageHMACTestBody)
	if gotSignature != wantSignature {
		t.Fatalf("signature = %q, want %q", gotSignature, wantSignature)
	}
}

func TestNewUsageEventSigner_ConfigMatrix(t *testing.T) {
	tests := []struct {
		name     string
		required bool
		keyID    string
		secret   string
		wantNil  bool
		wantErr  bool
	}{
		{name: "optional empty is unsigned", wantNil: true},
		{name: "optional complete signs", keyID: "kid", secret: usageHMACTestSecret},
		{name: "required complete signs", required: true, keyID: "kid", secret: usageHMACTestSecret},
		{name: "required empty fails", required: true, wantErr: true},
		{name: "required missing key id fails", required: true, secret: usageHMACTestSecret, wantErr: true},
		{name: "required missing secret fails", required: true, keyID: "kid", wantErr: true},
		{name: "optional partial fails", keyID: "kid", wantErr: true},
		{name: "invalid key id character fails", keyID: "bad key", secret: usageHMACTestSecret, wantErr: true},
		{name: "key id longer than 64 fails", keyID: strings.Repeat("a", 65), secret: usageHMACTestSecret, wantErr: true},
		{name: "short secret fails", keyID: "kid", secret: "short-secret", wantErr: true},
		{name: "4096-byte secret signs", keyID: "kid", secret: strings.Repeat("s", 4096)},
		{name: "secret longer than 4096 bytes fails", keyID: "kid", secret: strings.Repeat("s", 4097), wantErr: true},
		{name: "secret leading whitespace fails", keyID: "kid", secret: " " + usageHMACTestSecret, wantErr: true},
		{name: "secret trailing whitespace fails", keyID: "kid", secret: usageHMACTestSecret + "\n", wantErr: true},
		{name: "non-UTF-8 secret fails", keyID: "kid", secret: string([]byte{0xff, 0xfe}) + usageHMACTestSecret, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			signer, err := newUsageEventSigner(tt.required, tt.keyID, tt.secret)
			if (err != nil) != tt.wantErr {
				t.Fatalf("newUsageEventSigner() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && (signer == nil) != tt.wantNil {
				t.Fatalf("newUsageEventSigner() signer nil = %v, want %v", signer == nil, tt.wantNil)
			}
		})
	}
}

func TestNewKafkaEmitter_UsageHMACRequiredFailsFast(t *testing.T) {
	defer func() {
		panicValue := recover()
		if panicValue == nil {
			t.Fatal("NewKafkaEmitter must panic before startup with missing required Usage HMAC config")
		}
		if !strings.Contains(fmt.Sprint(panicValue), "KAFKA_USAGE_HMAC_KEY_ID") {
			t.Fatalf("panic must identify missing Usage HMAC config, got %v", panicValue)
		}
	}()

	NewKafkaEmitter(KafkaConfig{UsageHMACRequired: true})
}

func TestKafkaEmitter_UsageHMACOnlyAuthenticatesUsage(t *testing.T) {
	usageWriter := &mockWriter{}
	rawBodyWriter := &mockWriter{}
	signer, err := newUsageEventSigner(true, usageHMACTestKeyID, usageHMACTestSecret)
	if err != nil {
		t.Fatalf("newUsageEventSigner: %v", err)
	}
	signer.now = func() time.Time { return time.Unix(usageHMACTestUnix, 0) }
	e := &KafkaEmitter{
		usageWriter:   usageWriter,
		rawBodyWriter: rawBodyWriter,
		usageSigner:   signer,
	}

	e.EmitUsage(&model.UsageEvent{RequestID: "req-live-hmac"})
	usageMessage := usageWriter.last()
	assertHeader(t, usageMessage.Headers, model.EventMinSupportedVersionHeader, model.UsageEventMinSupportedVersion)
	assertHeader(t, usageMessage.Headers, usageHMACKeyIDHeader, usageHMACTestKeyID)
	assertHeader(t, usageMessage.Headers, usageHMACTimestampHeader, "1786752000")
	assertHeader(t, usageMessage.Headers, usageHMACSignatureHeader,
		usageHMACSignature([]byte(usageHMACTestSecret), usageHMACTestKeyID, "1786752000", usageMessage.Value))

	// Request and Ops deliberately fall back to usageWriter when their
	// dedicated writers are nil. Authentication is event-kind scoped, so even
	// sharing the physical writer must not add Usage HMAC headers.
	e.EmitRequest(&model.RequestEvent{RequestID: "req-request"})
	requestMessage := usageWriter.last()
	e.EmitOps(&model.OpsEvent{EventID: "ops-1"})
	opsMessage := usageWriter.last()
	e.EmitRawBody(&model.RawBodyEvent{EventID: "raw-1", RequestID: "req-raw"})
	for name, message := range map[string]kafka.Message{
		"request":  requestMessage,
		"ops":      opsMessage,
		"raw_body": rawBodyWriter.last(),
	} {
		t.Run(name, func(t *testing.T) {
			for _, header := range message.Headers {
				switch header.Key {
				case usageHMACKeyIDHeader, usageHMACTimestampHeader, usageHMACSignatureHeader:
					t.Fatalf("non-usage event received Usage HMAC header %q", header.Key)
				}
			}
		})
	}
}

func assertHeader(t *testing.T, headers []kafka.Header, key, want string) {
	t.Helper()
	for _, header := range headers {
		if header.Key == key {
			if got := string(header.Value); got != want {
				t.Fatalf("header %q = %q, want %q", key, got, want)
			}
			return
		}
	}
	t.Fatalf("missing header %q in %+v", key, headers)
}

func assertNoHeader(t *testing.T, headers []kafka.Header, key string) {
	t.Helper()
	for _, header := range headers {
		if header.Key == key {
			t.Fatalf("unexpected header %q in %+v", key, headers)
		}
	}
}
