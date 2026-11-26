package observe

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/tokenplatform/gateway/internal/model"
)

// s3PutObjectAPI is the narrow surface S3RawBodyStore needs from the SDK.
// Declared as an interface so unit tests can stub PutObject without standing
// up minio/localstack. Production wiring uses *s3.Client which satisfies it
// implicitly.
type s3PutObjectAPI interface {
	PutObject(ctx context.Context, params *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

// S3SSEMode selects server-side encryption applied to the uploaded object.
type S3SSEMode string

const (
	// S3SSEDisabled leaves SSE unset. Bucket-level default encryption (if any)
	// still applies.
	S3SSEDisabled S3SSEMode = ""
	// S3SSEAES256 sets x-amz-server-side-encryption=AES256 (SSE-S3).
	S3SSEAES256 S3SSEMode = "AES256"
	// S3SSEKMS sets x-amz-server-side-encryption=aws:kms. KMSKeyID empty ⇒
	// bucket default KMS key.
	S3SSEKMS S3SSEMode = "aws:kms"
)

// S3RawBodyStore is a synchronous PutObject wrapper used by the BufferedEmitter
// drain worker pool. PutRawBody MUST NOT be called from the request-handler
// goroutine — the drain workers in emitter.go are responsible for invoking
// it. The request-handler hot path stays decoupled from the network because
// raw_body_capture.go attaches the payload to event.PendingPayload and lets
// the drain worker call PutRawBody only when the event has already crossed
// the BufferedEmitter channel.
//
// Object key layout mirrors FileRawBodyStore so consumers can swap backends
// without rewriting path parsers:
//
//	{prefix}/{YYYY}/{MM}/{DD}/{request_id}/{capture_kind}-{attempt}-{sha8}.raw
//
// Payloads reach PutRawBody already scrubbed by raw_body_capture.go — this
// layer performs NO additional redaction.
type S3RawBodyStore struct {
	client   s3PutObjectAPI
	bucket   string
	prefix   string
	sseMode  S3SSEMode
	kmsKeyID string
}

// S3RawBodyStoreConfig is the construction-time config for S3RawBodyStore.
// Bucket is required; everything else has safe defaults.
type S3RawBodyStoreConfig struct {
	Bucket string
	// Region is forwarded to LoadDefaultConfig. Empty falls back to AWS_REGION
	// env / IMDS resolution.
	Region string
	// Prefix is prepended to every key. Empty = bucket root. Leading/trailing
	// slashes are normalized away.
	Prefix string
	// SSEMode selects server-side encryption applied at upload. Default
	// disabled — bucket default encryption still applies.
	SSEMode S3SSEMode
	// KMSKeyID is used only when SSEMode=S3SSEKMS. Empty = bucket default key.
	KMSKeyID string
}

// NewS3RawBodyStore loads default AWS config (env / IMDS / shared config) and
// constructs the store. Returns error if Bucket is empty or AWS config load
// fails.
func NewS3RawBodyStore(ctx context.Context, cfg S3RawBodyStoreConfig) (*S3RawBodyStore, error) {
	if cfg.Bucket == "" {
		return nil, fmt.Errorf("s3 raw body store: bucket required")
	}
	loadOpts := []func(*awsconfig.LoadOptions) error{}
	if cfg.Region != "" {
		loadOpts = append(loadOpts, awsconfig.WithRegion(cfg.Region))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("s3 raw body store: load aws config: %w", err)
	}
	return newS3RawBodyStoreWithClient(s3.NewFromConfig(awsCfg), cfg), nil
}

func newS3RawBodyStoreWithClient(client s3PutObjectAPI, cfg S3RawBodyStoreConfig) *S3RawBodyStore {
	return &S3RawBodyStore{
		client:   client,
		bucket:   cfg.Bucket,
		prefix:   strings.Trim(cfg.Prefix, "/"),
		sseMode:  cfg.SSEMode,
		kmsKeyID: cfg.KMSKeyID,
	}
}

// PutRawBody uploads payload to the bucket and returns s3://{bucket}/{key} on
// success. The caller is expected to be a drain-side goroutine: a 50-500ms
// network round-trip here is acceptable because it does not block the
// request-handler hot path. Honor ctx cancellation/deadline.
func (s *S3RawBodyStore) PutRawBody(ctx context.Context, event *model.RawBodyEvent, payload []byte) (string, error) {
	if s == nil || s.client == nil {
		return "", fmt.Errorf("s3 raw body store not configured")
	}
	if event == nil {
		return "", fmt.Errorf("raw body event is nil")
	}
	key := s.objectKey(event)
	input := &s3.PutObjectInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(payload),
		ContentType: aws.String("application/octet-stream"),
	}
	// Server-side integrity: when the event carries a valid hex sha256, ship it
	// as a base64-encoded raw-bytes checksum so S3 rejects tampered uploads
	// before the object lands. Empty / malformed sha falls through silently —
	// payload still uploads, only the server-side gate is skipped.
	if raw, ok := decodeSHA256Hex(event.PayloadSHA256); ok {
		input.ChecksumAlgorithm = types.ChecksumAlgorithmSha256
		input.ChecksumSHA256 = aws.String(base64.StdEncoding.EncodeToString(raw))
	}
	switch s.sseMode {
	case S3SSEAES256:
		input.ServerSideEncryption = types.ServerSideEncryptionAes256
	case S3SSEKMS:
		input.ServerSideEncryption = types.ServerSideEncryptionAwsKms
		if s.kmsKeyID != "" {
			input.SSEKMSKeyId = aws.String(s.kmsKeyID)
		}
	}
	if _, err := s.client.PutObject(ctx, input); err != nil {
		return "", fmt.Errorf("s3 put object %s/%s: %w", s.bucket, key, err)
	}
	return "s3://" + s.bucket + "/" + key, nil
}

// decodeSHA256Hex returns the 32-byte raw digest if s is a valid 64-char hex
// sha256. Anything else (empty, wrong length, non-hex) returns ok=false so
// the caller skips the checksum header instead of sending garbage.
func decodeSHA256Hex(s string) ([]byte, bool) {
	if len(s) != 64 {
		return nil, false
	}
	raw, err := hex.DecodeString(s)
	if err != nil {
		return nil, false
	}
	return raw, true
}

func (s *S3RawBodyStore) objectKey(event *model.RawBodyEvent) string {
	capturedAt := time.UnixMicro(event.CapturedAt).UTC()
	if event.CapturedAt == 0 {
		capturedAt = time.Now().UTC()
	}
	shaPrefix := "empty"
	if decoded, err := hex.DecodeString(event.PayloadSHA256); err == nil && len(decoded) > 0 {
		end := 8
		if len(event.PayloadSHA256) < end {
			end = len(event.PayloadSHA256)
		}
		shaPrefix = event.PayloadSHA256[:end]
	}
	name := fmt.Sprintf("%s-%d-%s.raw", safePathSegment(string(event.CaptureKind)), event.AttemptIndex, shaPrefix)
	segments := []string{
		capturedAt.Format("2006"),
		capturedAt.Format("01"),
		capturedAt.Format("02"),
		safePathSegment(event.RequestID),
		name,
	}
	if s.prefix != "" {
		segments = append([]string{s.prefix}, segments...)
	}
	return path.Join(segments...)
}
