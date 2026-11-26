package infra

import (
	"context"
	"strings"
	"testing"
)

func TestLocalKMS_RoundTrip(t *testing.T) {
	secret := "shared-secret-prod-some-long-string-32+"
	plaintext := "sk-openai-prod-abc123XYZ"

	ct, err := LocalKMSEncrypt(secret, plaintext)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if !strings.HasPrefix(ct, localKMSPrefix) {
		t.Fatalf("expected local: prefix, got %q", ct)
	}

	d, err := NewLocalKMSDecryptor(secret)
	if err != nil {
		t.Fatalf("new decryptor: %v", err)
	}
	got, err := d.Decrypt(context.Background(), ct)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if got != plaintext {
		t.Errorf("plaintext mismatch: got %q want %q", got, plaintext)
	}
}

func TestLocalKMS_TamperDetection(t *testing.T) {
	secret := "shared-secret-test"
	ct, err := LocalKMSEncrypt(secret, "vendor-key-xxx")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	// Flip a byte in the body (after the "local:" prefix).
	bad := []byte(ct)
	bad[len(localKMSPrefix)+5] ^= 0xff
	d, _ := NewLocalKMSDecryptor(secret)
	if _, err := d.Decrypt(context.Background(), string(bad)); err == nil {
		t.Fatal("expected tamper detection, got nil error")
	}
}

func TestLocalKMS_WrongSecret(t *testing.T) {
	ct, _ := LocalKMSEncrypt("right-secret", "vendor-key-xxx")
	d, _ := NewLocalKMSDecryptor("wrong-secret")
	if _, err := d.Decrypt(context.Background(), ct); err == nil {
		t.Fatal("expected decrypt failure with wrong secret, got nil")
	}
}

func TestLocalKMS_RejectsAWSKMSCiphertext(t *testing.T) {
	// AWS KMS ciphertext does NOT carry the local: sub-prefix. Make sure
	// LocalKMSDecryptor rejects it rather than silently returning garbage.
	d, _ := NewLocalKMSDecryptor("any-secret")
	if _, err := d.Decrypt(context.Background(), "AQICAHj...some-aws-kms-blob"); err == nil {
		t.Fatal("expected rejection of non-local ciphertext, got nil")
	}
}

func TestLocalKMS_EmptySecret(t *testing.T) {
	if _, err := NewLocalKMSDecryptor(""); err == nil {
		t.Fatal("expected error on empty secret")
	}
}

func TestLocalKMS_RoundTripWithDecryptKeyValue(t *testing.T) {
	// DecryptKeyValue strips the outer "enc:" prefix and hands the inner
	// payload to the decryptor. Verify the full pipeline.
	secret := "shared-secret-test"
	plaintext := "sk-anthropic-prod-789"

	ct, err := LocalKMSEncrypt(secret, plaintext)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	d, _ := NewLocalKMSDecryptor(secret)

	got, err := DecryptKeyValue(context.Background(), d, "enc:"+ct)
	if err != nil {
		t.Fatalf("DecryptKeyValue: %v", err)
	}
	if got != plaintext {
		t.Errorf("plaintext mismatch: got %q want %q", got, plaintext)
	}
}
