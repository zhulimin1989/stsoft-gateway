package infra

import (
	"context"
	"encoding/base64"
	"testing"

	alikms "github.com/alibabacloud-go/kms-20160120/v3/client"
)

type fakeAliCloudKMSClient struct {
	gotCiphertext string
	plaintext     string
}

func (c *fakeAliCloudKMSClient) Decrypt(request *alikms.DecryptRequest) (*alikms.DecryptResponse, error) {
	if request != nil && request.CiphertextBlob != nil {
		c.gotCiphertext = *request.CiphertextBlob
	}
	encodedPlaintext := base64.StdEncoding.EncodeToString([]byte(c.plaintext))
	return &alikms.DecryptResponse{
		Body: &alikms.DecryptResponseBody{
			Plaintext: &encodedPlaintext,
		},
	}, nil
}

func TestAliCloudKMSDecryptor_PassesCiphertextStringAndDecodesPlaintext(t *testing.T) {
	client := &fakeAliCloudKMSClient{plaintext: "dedicated-secret"}
	decryptor := NewAliCloudKMSDecryptorForTest(client)

	got, err := decryptor.Decrypt(context.Background(), "alicloud-ciphertext-blob")
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if got != "dedicated-secret" {
		t.Fatalf("plaintext = %q, want dedicated-secret", got)
	}
	if client.gotCiphertext != "alicloud-ciphertext-blob" {
		t.Fatalf("CiphertextBlob = %q, want raw alicloud ciphertext string", client.gotCiphertext)
	}
}
