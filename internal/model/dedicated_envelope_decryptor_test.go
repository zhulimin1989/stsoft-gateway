package model

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
)

type strictDedicatedDecryptor struct {
	want      string
	got       string
	plaintext string
	err       error
}

func (d *strictDedicatedDecryptor) Decrypt(_ context.Context, ciphertext string) (string, error) {
	d.got = ciphertext
	if d.err != nil {
		return "", d.err
	}
	if d.want != "" && ciphertext != d.want {
		return "", errors.New("unexpected ciphertext")
	}
	if _, err := base64.StdEncoding.DecodeString(ciphertext); err != nil {
		return "", err
	}
	if d.plaintext != "" {
		return d.plaintext, nil
	}
	return "aws-plaintext", nil
}

func TestDedicatedEnvelopeDecryptorStripsAWSKMSPrefix(t *testing.T) {
	const payload = "a21zLWNpcGhlcnRleHQ="
	aws := &strictDedicatedDecryptor{want: payload}
	decryptor := NewDedicatedEnvelopeDecryptor(DedicatedEnvelopeDecryptorOptions{
		AWS:      aws,
		AllowAWS: true,
	})

	plaintext, err := decryptor.Decrypt(context.Background(), "kms:"+payload)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if plaintext != "aws-plaintext" {
		t.Fatalf("plaintext = %q, want aws-plaintext", plaintext)
	}
	if aws.got != payload {
		t.Fatalf("aws decryptor got %q, want bare base64 payload", aws.got)
	}
}

func TestDedicatedEnvelopeDecryptorRoutesAliCloudPrefixToAliCloudDecryptor(t *testing.T) {
	const payload = "YWxpY2xvdWQtY2lwaGVydGV4dA=="
	aws := &strictDedicatedDecryptor{err: errors.New("aws path must not be used")}
	alicloud := &strictDedicatedDecryptor{want: payload, plaintext: "alicloud-plaintext"}
	decryptor := NewDedicatedEnvelopeDecryptor(DedicatedEnvelopeDecryptorOptions{
		AWS:           aws,
		AliCloud:      alicloud,
		AllowAWS:      true,
		AllowAliCloud: true,
	})

	plaintext, err := decryptor.Decrypt(context.Background(), "kms:alicloud:"+payload)
	if err != nil {
		t.Fatalf("decrypt alicloud envelope: %v", err)
	}
	if plaintext != "alicloud-plaintext" {
		t.Fatalf("plaintext = %q, want alicloud-plaintext", plaintext)
	}
	if alicloud.got != payload {
		t.Fatalf("alicloud decryptor got %q, want bare alicloud ciphertext", alicloud.got)
	}
	if aws.got != "" {
		t.Fatalf("aws decryptor must not receive alicloud envelope, got %q", aws.got)
	}
}

func TestDedicatedEnvelopeDecryptorRoutesLocalPrefixToLocalDecryptor(t *testing.T) {
	const secret = "shared-secret-for-dedicated-local-kms"
	localPayload, err := infra.LocalKMSEncrypt(secret, "dedicated-secret")
	if err != nil {
		t.Fatalf("local encrypt: %v", err)
	}
	localDecryptor, err := infra.NewLocalKMSDecryptor(secret)
	if err != nil {
		t.Fatalf("local decryptor: %v", err)
	}
	aws := &strictDedicatedDecryptor{err: errors.New("aws path must not be used")}
	decryptor := NewDedicatedEnvelopeDecryptor(DedicatedEnvelopeDecryptorOptions{
		AWS:        aws,
		Local:      localDecryptor,
		AllowAWS:   true,
		AllowLocal: true,
	})

	plaintext, err := decryptor.Decrypt(context.Background(), "kms:"+localPayload)
	if err != nil {
		t.Fatalf("decrypt local envelope: %v", err)
	}
	if plaintext != "dedicated-secret" {
		t.Fatalf("plaintext = %q, want dedicated-secret", plaintext)
	}
	if aws.got != "" {
		t.Fatalf("aws decryptor must not receive local envelope, got %q", aws.got)
	}
}

func TestDedicatedEnvelopeDecryptorRejectsLocalPrefixWhenNotAllowed(t *testing.T) {
	decryptor := NewDedicatedEnvelopeDecryptor(DedicatedEnvelopeDecryptorOptions{
		AWS:   &strictDedicatedDecryptor{err: errors.New("aws path must not be used")},
		Local: &strictDedicatedDecryptor{err: errors.New("local path must not be used")},
	})

	_, err := decryptor.Decrypt(context.Background(), "kms:local:a21zLWNpcGhlcnRleHQ=")
	if err == nil {
		t.Fatal("prod dedicated decryptor must reject kms:local envelope")
	}
	if !strings.Contains(err.Error(), "local") || !strings.Contains(err.Error(), "production") {
		t.Fatalf("error = %v, want local production guard", err)
	}
}

func TestDedicatedEnvelopeDecryptorRegionGuards(t *testing.T) {
	payload := "a21zLWNpcGhlcnRleHQ="
	tests := []struct {
		name       string
		decryptor  *DedicatedEnvelopeDecryptor
		ciphertext string
		want       string
	}{
		{
			name: "china prod rejects aws envelope",
			decryptor: NewDedicatedEnvelopeDecryptor(DedicatedEnvelopeDecryptorOptions{
				AliCloud:      &strictDedicatedDecryptor{want: payload, plaintext: "ok"},
				AllowAliCloud: true,
			}),
			ciphertext: "kms:" + payload,
			want:       "aws",
		},
		{
			name: "overseas prod rejects alicloud envelope",
			decryptor: NewDedicatedEnvelopeDecryptor(DedicatedEnvelopeDecryptorOptions{
				AWS:      &strictDedicatedDecryptor{want: payload, plaintext: "ok"},
				AllowAWS: true,
			}),
			ciphertext: "kms:alicloud:" + payload,
			want:       "alicloud",
		},
		{
			name: "prod rejects local envelope",
			decryptor: NewDedicatedEnvelopeDecryptor(DedicatedEnvelopeDecryptorOptions{
				AWS:      &strictDedicatedDecryptor{want: payload, plaintext: "ok"},
				AllowAWS: true,
			}),
			ciphertext: "kms:local:" + payload,
			want:       "local",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.decryptor.Decrypt(context.Background(), tt.ciphertext)
			if err == nil {
				t.Fatal("expected region guard failure")
			}
			if !strings.Contains(strings.ToLower(err.Error()), tt.want) {
				t.Fatalf("error = %v, want mention %q", err, tt.want)
			}
		})
	}
}

func TestDedicatedEnvelopeDecryptorRejectsMissingKMSPrefix(t *testing.T) {
	decryptor := NewDedicatedEnvelopeDecryptor(DedicatedEnvelopeDecryptorOptions{
		AWS:      &strictDedicatedDecryptor{},
		AllowAWS: true,
	})

	_, err := decryptor.Decrypt(context.Background(), "a21zLWNpcGhlcnRleHQ=")
	if err == nil {
		t.Fatal("missing kms: prefix must fail closed")
	}
	if !strings.Contains(err.Error(), "kms:") {
		t.Fatalf("error = %v, want kms prefix failure", err)
	}
}
