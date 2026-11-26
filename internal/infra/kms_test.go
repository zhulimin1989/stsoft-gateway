package infra

import (
	"context"
	"testing"
)

func TestPlaintextDecryptor_NoOp(t *testing.T) {
	d := &PlaintextDecryptor{}
	got, err := d.Decrypt(context.Background(), "my-secret")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "my-secret" {
		t.Errorf("expected passthrough, got %q", got)
	}
}

func TestDecryptKeyValue_EncPrefix(t *testing.T) {
	d := &PlaintextDecryptor{}
	// "enc:aGVsbG8=" → PlaintextDecryptor returns "aGVsbG8=" (the base64 string, not decoded)
	got, err := DecryptKeyValue(context.Background(), d, "enc:aGVsbG8=")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "aGVsbG8=" {
		t.Errorf("got %q, want %q", got, "aGVsbG8=")
	}
}

func TestDecryptKeyValue_NilDecryptor(t *testing.T) {
	got, err := DecryptKeyValue(context.Background(), nil, "enc:whatever")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "enc:whatever" {
		t.Errorf("expected raw passthrough, got %q", got)
	}
}

func TestDecryptKeyValue_NoPrefix(t *testing.T) {
	d := &PlaintextDecryptor{}
	got, err := DecryptKeyValue(context.Background(), d, "plaintext-key")
	if err != nil || got != "plaintext-key" {
		t.Errorf("no-prefix key should pass through unchanged, got %q, err=%v", got, err)
	}
}

func TestAWSKMSDecryptor_InvalidBase64(t *testing.T) {
	// Build struct directly to avoid needing AWS credentials in unit tests.
	d := &AWSKMSDecryptor{keyID: "alias/test"}
	_, err := d.Decrypt(context.Background(), "not-valid-base64!!!")
	if err == nil {
		t.Fatal("expected error for invalid base64, got nil")
	}
}
