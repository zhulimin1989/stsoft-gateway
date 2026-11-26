package observe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/segmentio/kafka-go"
)

const (
	usageHMACVersion         = "gateway-usage-hmac-v1"
	usageHMACKeyIDHeader     = "x-billing-key-id"
	usageHMACTimestampHeader = "x-billing-timestamp"
	usageHMACSignatureHeader = "x-billing-signature"
	usageHMACSecretMaxBytes  = 4096
)

var usageHMACKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// usageEventSigner authenticates the exact Kafka value bytes consumed by
// billing. Topic and message key are deliberately outside the v1 contract so
// outbox replay can preserve the existing key without rewriting stored rows.
type usageEventSigner struct {
	keyID  string
	secret []byte
	now    func() time.Time
}

func newUsageEventSigner(required bool, keyID, secret string) (*usageEventSigner, error) {
	if keyID == "" && secret == "" && !required {
		return nil, nil
	}
	if required && (keyID == "" || secret == "") {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_REQUIRED=true requires KAFKA_USAGE_HMAC_KEY_ID and KAFKA_USAGE_HMAC_SECRET")
	}
	if keyID == "" || secret == "" {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_KEY_ID and KAFKA_USAGE_HMAC_SECRET must be configured together")
	}
	if !usageHMACKeyIDPattern.MatchString(keyID) {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_KEY_ID must match ^[A-Za-z0-9._-]{1,64}$")
	}
	if secret != strings.TrimSpace(secret) {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_SECRET must not contain leading or trailing whitespace")
	}
	if !utf8.ValidString(secret) {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_SECRET must be valid UTF-8")
	}
	if len([]byte(secret)) < 32 {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_SECRET must be at least 32 bytes")
	}
	if len([]byte(secret)) > usageHMACSecretMaxBytes {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_SECRET must not exceed 4096 bytes")
	}

	return &usageEventSigner{
		keyID:  keyID,
		secret: []byte(secret),
		now:    time.Now,
	}, nil
}

func (s *usageEventSigner) headers(value []byte) []kafka.Header {
	timestamp := strconv.FormatInt(s.now().Unix(), 10)
	return []kafka.Header{
		{Key: usageHMACKeyIDHeader, Value: []byte(s.keyID)},
		{Key: usageHMACTimestampHeader, Value: []byte(timestamp)},
		{Key: usageHMACSignatureHeader, Value: []byte(usageHMACSignature(s.secret, s.keyID, timestamp, value))},
	}
}

// usageHMACSigningInput is the versioned cross-service contract. It contains
// exactly four newline-separated fields and no trailing newline.
func usageHMACSigningInput(keyID, timestamp string, value []byte) string {
	digest := sha256.Sum256(value)
	return usageHMACVersion + "\n" + keyID + "\n" + timestamp + "\n" + hex.EncodeToString(digest[:])
}

func usageHMACSignature(secret []byte, keyID, timestamp string, value []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(usageHMACSigningInput(keyID, timestamp, value)))
	return hex.EncodeToString(mac.Sum(nil))
}
