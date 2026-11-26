package infra

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	openapiutil "github.com/alibabacloud-go/darabonba-openapi/v2/utils"
	alikms "github.com/alibabacloud-go/kms-20160120/v3/client"
)

type AliCloudKMSConfig struct {
	KeyID           string
	Region          string
	Endpoint        string
	AccessKeyID     string
	AccessKeySecret string
	SecurityToken   string
}

type AliCloudKMSClient interface {
	Decrypt(request *alikms.DecryptRequest) (*alikms.DecryptResponse, error)
}

type AliCloudKMSDecryptor struct {
	keyID  string
	client AliCloudKMSClient
}

func NewAliCloudKMSDecryptor(cfg AliCloudKMSConfig) (*AliCloudKMSDecryptor, error) {
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		return nil, errors.New("alicloud kms: region is required")
	}
	accessKeyID := strings.TrimSpace(cfg.AccessKeyID)
	accessKeySecret := strings.TrimSpace(cfg.AccessKeySecret)
	if accessKeyID == "" || accessKeySecret == "" {
		return nil, errors.New("alicloud kms: access key id and secret are required")
	}
	openapiCfg := &openapiutil.Config{
		AccessKeyId:     stringPtr(accessKeyID),
		AccessKeySecret: stringPtr(accessKeySecret),
		RegionId:        stringPtr(region),
	}
	if token := strings.TrimSpace(cfg.SecurityToken); token != "" {
		openapiCfg.SecurityToken = stringPtr(token)
	}
	if endpoint := strings.TrimSpace(cfg.Endpoint); endpoint != "" {
		openapiCfg.Endpoint = stringPtr(endpoint)
	}
	client, err := alikms.NewClient(openapiCfg)
	if err != nil {
		return nil, fmt.Errorf("alicloud kms: new client: %w", err)
	}
	return NewAliCloudKMSDecryptorWithClient(strings.TrimSpace(cfg.KeyID), client), nil
}

func NewAliCloudKMSDecryptorWithClient(keyID string, client AliCloudKMSClient) *AliCloudKMSDecryptor {
	return &AliCloudKMSDecryptor{keyID: strings.TrimSpace(keyID), client: client}
}

func NewAliCloudKMSDecryptorForTest(client AliCloudKMSClient) *AliCloudKMSDecryptor {
	return NewAliCloudKMSDecryptorWithClient("test-key", client)
}

func (d *AliCloudKMSDecryptor) Decrypt(ctx context.Context, ciphertext string) (string, error) {
	if d == nil || d.client == nil {
		return "", errors.New("alicloud kms: decryptor unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	payload := strings.TrimSpace(ciphertext)
	if payload == "" {
		return "", errors.New("alicloud kms: ciphertext missing")
	}
	resp, err := d.client.Decrypt(&alikms.DecryptRequest{
		CiphertextBlob: stringPtr(payload),
	})
	if err != nil {
		return "", fmt.Errorf("alicloud kms: decrypt failed (key=%s): %w", d.keyID, err)
	}
	if resp == nil || resp.Body == nil || resp.Body.Plaintext == nil {
		return "", errors.New("alicloud kms: decrypt returned empty plaintext")
	}
	plainBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(*resp.Body.Plaintext))
	if err != nil {
		return "", fmt.Errorf("alicloud kms: invalid base64 plaintext: %w", err)
	}
	return string(plainBytes), nil
}

func stringPtr(v string) *string {
	return &v
}
