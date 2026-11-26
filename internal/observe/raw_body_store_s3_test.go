package observe

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/tokenplatform/gateway/internal/model"
)

type stubS3 struct {
	last *s3.PutObjectInput
	body []byte
	err  error
}

func (s *stubS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	s.last = in
	if in.Body != nil {
		body, err := io.ReadAll(in.Body)
		if err != nil {
			return nil, err
		}
		s.body = body
	}
	if s.err != nil {
		return nil, s.err
	}
	return &s3.PutObjectOutput{}, nil
}

func mkS3TestEvent() *model.RawBodyEvent {
	return &model.RawBodyEvent{
		EventID:       "ev-1",
		RequestID:     "req-1",
		CaptureKind:   model.RawBodyCaptureClientRequest,
		AttemptIndex:  1,
		PayloadSHA256: "abcdef0123456789",
		CapturedAt:    time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC).UnixMicro(),
	}
}

func TestS3RawBodyStore_PutReturnsS3URIAndUploadsBody(t *testing.T) {
	stub := &stubS3{}
	store := newS3RawBodyStoreWithClient(stub, S3RawBodyStoreConfig{
		Bucket: "gw-raw",
		Prefix: "fleet-a",
	})
	payload := []byte(`{"hello":"world"}`)

	uri, err := store.PutRawBody(context.Background(), mkS3TestEvent(), payload)
	if err != nil {
		t.Fatalf("PutRawBody: %v", err)
	}
	want := "s3://gw-raw/fleet-a/2026/05/24/req-1/client_request-1-abcdef01.raw"
	if uri != want {
		t.Fatalf("uri = %q, want %q", uri, want)
	}
	if stub.last == nil || stub.last.Bucket == nil || *stub.last.Bucket != "gw-raw" {
		t.Fatalf("bucket not set on PutObjectInput: %+v", stub.last)
	}
	if string(stub.body) != string(payload) {
		t.Fatalf("body mismatch: got %q want %q", stub.body, payload)
	}
	if stub.last.ServerSideEncryption != "" {
		t.Fatalf("SSE should be unset when SSEMode=disabled, got %q", stub.last.ServerSideEncryption)
	}
}

func TestS3RawBodyStore_SSEModes(t *testing.T) {
	cases := []struct {
		name      string
		mode      S3SSEMode
		kmsKeyID  string
		wantSSE   types.ServerSideEncryption
		wantKMSID string
	}{
		{name: "AES256", mode: S3SSEAES256, wantSSE: types.ServerSideEncryptionAes256},
		{name: "KMS_with_key", mode: S3SSEKMS, kmsKeyID: "alias/raw-body", wantSSE: types.ServerSideEncryptionAwsKms, wantKMSID: "alias/raw-body"},
		{name: "KMS_default_key", mode: S3SSEKMS, wantSSE: types.ServerSideEncryptionAwsKms},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubS3{}
			store := newS3RawBodyStoreWithClient(stub, S3RawBodyStoreConfig{
				Bucket:   "b",
				SSEMode:  tc.mode,
				KMSKeyID: tc.kmsKeyID,
			})
			if _, err := store.PutRawBody(context.Background(), mkS3TestEvent(), []byte("p")); err != nil {
				t.Fatalf("PutRawBody: %v", err)
			}
			if stub.last.ServerSideEncryption != tc.wantSSE {
				t.Fatalf("SSE = %q, want %q", stub.last.ServerSideEncryption, tc.wantSSE)
			}
			gotKMSID := ""
			if stub.last.SSEKMSKeyId != nil {
				gotKMSID = *stub.last.SSEKMSKeyId
			}
			if gotKMSID != tc.wantKMSID {
				t.Fatalf("SSEKMSKeyId = %q, want %q", gotKMSID, tc.wantKMSID)
			}
		})
	}
}

func TestS3RawBodyStore_PutPropagatesError(t *testing.T) {
	stub := &stubS3{err: errors.New("access denied")}
	store := newS3RawBodyStoreWithClient(stub, S3RawBodyStoreConfig{Bucket: "b"})

	uri, err := store.PutRawBody(context.Background(), mkS3TestEvent(), []byte("payload"))
	if err == nil {
		t.Fatalf("expected error, got uri=%q", uri)
	}
	if !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("error should wrap underlying: %v", err)
	}
	if uri != "" {
		t.Fatalf("uri should be empty on error, got %q", uri)
	}
}

func TestS3RawBodyStore_PrefixNormalization(t *testing.T) {
	stub := &stubS3{}
	store := newS3RawBodyStoreWithClient(stub, S3RawBodyStoreConfig{
		Bucket: "b",
		Prefix: "/leading/and/trailing/",
	})
	event := mkS3TestEvent()
	event.CapturedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).UnixMicro()

	uri, err := store.PutRawBody(context.Background(), event, []byte("x"))
	if err != nil {
		t.Fatalf("PutRawBody: %v", err)
	}
	if strings.Contains(strings.TrimPrefix(uri, "s3://"), "//") {
		t.Fatalf("uri must not contain double slash: %q", uri)
	}
	if !strings.HasPrefix(uri, "s3://b/leading/and/trailing/2026/01/02/req-1/") {
		t.Fatalf("uri prefix not normalized: %q", uri)
	}
}

func TestS3RawBodyStore_HonorsContextCancellation(t *testing.T) {
	stub := &stubS3{}
	store := newS3RawBodyStoreWithClient(stub, S3RawBodyStoreConfig{Bucket: "b"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// SDK call receives a cancelled context; stub doesn't enforce it, but the
	// store must pass the same ctx through. Verify by call inspection.
	if _, err := store.PutRawBody(ctx, mkS3TestEvent(), []byte("x")); err != nil {
		// Our stub doesn't check ctx, so the call succeeds. The contract here
		// is plumbing: real *s3.Client would return ctx.Err() — we only assert
		// the call didn't panic and the stub got invoked.
		t.Fatalf("PutRawBody with cancelled ctx: %v", err)
	}
	if stub.last == nil {
		t.Fatalf("expected PutObject to be invoked even with cancelled ctx (real SDK would surface ctx.Err())")
	}
}

func TestNewS3RawBodyStore_RequiresBucket(t *testing.T) {
	_, err := NewS3RawBodyStore(context.Background(), S3RawBodyStoreConfig{})
	if err == nil {
		t.Fatalf("expected error for empty bucket")
	}
}

// PR-22 fetcher-retire / PR-1.1: when PayloadSHA256 is a valid hex sha256,
// PutRawBody sends ChecksumAlgorithm=SHA256 + ChecksumSHA256=base64(raw bytes)
// so S3 server-side verifies the upload. This is the new integrity gate that
// replaces the consumer-side fetch-and-rehash.
func TestS3RawBodyStore_SendsChecksumSHA256(t *testing.T) {
	stub := &stubS3{}
	store := newS3RawBodyStoreWithClient(stub, S3RawBodyStoreConfig{Bucket: "b"})
	event := mkS3TestEvent()
	// real sha256("hello") hex (64 chars).
	event.PayloadSHA256 = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"

	if _, err := store.PutRawBody(context.Background(), event, []byte("hello")); err != nil {
		t.Fatalf("PutRawBody: %v", err)
	}
	if stub.last.ChecksumAlgorithm != types.ChecksumAlgorithmSha256 {
		t.Fatalf("ChecksumAlgorithm = %q, want SHA256", stub.last.ChecksumAlgorithm)
	}
	if stub.last.ChecksumSHA256 == nil {
		t.Fatalf("ChecksumSHA256 should be set")
	}
	// 32 raw bytes base64 = 44 char with single '=' padding.
	want := "LPJNul+wow4m6DsqxbninhsWHlwfp0JecwQzYpOLmCQ="
	if got := *stub.last.ChecksumSHA256; got != want {
		t.Fatalf("ChecksumSHA256 = %q, want %q", got, want)
	}
}

func TestS3RawBodyStore_EmptySHASkipsChecksum(t *testing.T) {
	stub := &stubS3{}
	store := newS3RawBodyStoreWithClient(stub, S3RawBodyStoreConfig{Bucket: "b"})
	event := mkS3TestEvent()
	event.PayloadSHA256 = ""

	if _, err := store.PutRawBody(context.Background(), event, []byte("p")); err != nil {
		t.Fatalf("PutRawBody: %v", err)
	}
	if stub.last.ChecksumAlgorithm != "" {
		t.Fatalf("ChecksumAlgorithm must be unset when sha empty, got %q", stub.last.ChecksumAlgorithm)
	}
	if stub.last.ChecksumSHA256 != nil {
		t.Fatalf("ChecksumSHA256 must be nil when sha empty, got %q", *stub.last.ChecksumSHA256)
	}
}

func TestS3RawBodyStore_InvalidHexSHASkipsChecksum(t *testing.T) {
	stub := &stubS3{}
	store := newS3RawBodyStoreWithClient(stub, S3RawBodyStoreConfig{Bucket: "b"})
	event := mkS3TestEvent()
	event.PayloadSHA256 = "not-a-valid-hex-string-zz"

	if _, err := store.PutRawBody(context.Background(), event, []byte("p")); err != nil {
		t.Fatalf("PutRawBody: %v", err)
	}
	if stub.last.ChecksumSHA256 != nil {
		t.Fatalf("ChecksumSHA256 must be nil when sha not valid hex, got %q", *stub.last.ChecksumSHA256)
	}
}
