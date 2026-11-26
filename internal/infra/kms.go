package infra

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	awskms "github.com/aws/aws-sdk-go-v2/service/kms"
)

// KMSDecryptor decrypts ciphertext using a key management service.
// Production: AWS KMS. Development: PlaintextDecryptor (no-op).
type KMSDecryptor interface {
	// Decrypt decrypts a ciphertext string and returns the plaintext.
	Decrypt(ctx context.Context, ciphertext string) (string, error)
}

// PlaintextDecryptor is a no-op decryptor for local development.
// Returns the input as-is (assumes keys are stored in plaintext).
type PlaintextDecryptor struct{}

func (d *PlaintextDecryptor) Decrypt(_ context.Context, ciphertext string) (string, error) {
	return ciphertext, nil
}

// AWSKMSDecryptor decrypts using AWS KMS.
// Requires AWS credentials configured via environment or IAM role.
type AWSKMSDecryptor struct {
	keyID  string
	client *awskms.Client
}

func NewAWSKMSDecryptor(keyID, region string) (*AWSKMSDecryptor, error) {
	cfg, err := config.LoadDefaultConfig(context.Background(), config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("kms: failed to load AWS config: %w", err)
	}
	return &AWSKMSDecryptor{keyID: keyID, client: awskms.NewFromConfig(cfg)}, nil
}

func (d *AWSKMSDecryptor) Decrypt(ctx context.Context, ciphertext string) (string, error) {
	ciphertextBytes, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("kms: invalid base64 ciphertext: %w", err)
	}
	output, err := d.client.Decrypt(ctx, &awskms.DecryptInput{
		CiphertextBlob: ciphertextBytes,
		KeyId:          aws.String(d.keyID),
	})
	if err != nil {
		return "", fmt.Errorf("kms: decrypt failed (key=%s): %w", d.keyID, err)
	}
	return string(output.Plaintext), nil
}

// DecryptKeyValue decrypts a key value from Redis.
// Convention: "enc:{base64_ciphertext}" = encrypted, otherwise plaintext.
// This allows gradual migration — existing plaintext keys keep working.
func DecryptKeyValue(ctx context.Context, decryptor KMSDecryptor, value string) (string, error) {
	if decryptor == nil {
		return value, nil
	}

	// Check for encrypted prefix
	if strings.HasPrefix(value, "enc:") {
		ciphertext := strings.TrimPrefix(value, "enc:")
		return decryptor.Decrypt(ctx, ciphertext)
	}

	// No prefix = plaintext (backward compatible)
	return value, nil
}
