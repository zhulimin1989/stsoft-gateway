package main

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
)

func TestResolveDedicatedKMSConfig_AWS(t *testing.T) {
	r, err := resolveDedicatedKMSConfig(nil, "production", mapGetenv(map[string]string{
		"KMS_PROVIDER":         "aws",
		"DEDICATED_KMS_KEY_ID": "arn:aws:kms:us-east-1:111:key/dedicated",
		"DEDICATED_KMS_REGION": "us-east-1",
	}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if r.Provider != "aws" || r.AWSKeyID != "arn:aws:kms:us-east-1:111:key/dedicated" || r.AWSRegion != "us-east-1" {
		t.Fatalf("bad aws resolution: %+v", r)
	}
}

func TestResolveDedicatedKMSConfig_AliCloud(t *testing.T) {
	r, err := resolveDedicatedKMSConfig(nil, "production", mapGetenv(map[string]string{
		"KMS_PROVIDER":               "alicloud",
		"ALICLOUD_KMS_KEY_ID":        "alias/dedicated",
		"ALICLOUD_KMS_REGION":        "cn-hangzhou",
		"ALICLOUD_ACCESS_KEY_ID":     "ak",
		"ALICLOUD_ACCESS_KEY_SECRET": "sk",
		"ALICLOUD_KMS_ENDPOINT":      "kms.cn-hangzhou.aliyuncs.com",
		"ALICLOUD_SECURITY_TOKEN":    "token",
	}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if r.Provider != "alicloud" ||
		r.AliCloudKeyID != "alias/dedicated" ||
		r.AliCloudRegion != "cn-hangzhou" ||
		r.AliCloudAccessKeyID != "ak" ||
		r.AliCloudAccessKeySecret != "sk" ||
		r.AliCloudEndpoint != "kms.cn-hangzhou.aliyuncs.com" ||
		r.AliCloudSecurityToken != "token" {
		t.Fatalf("bad alicloud resolution: %+v", r)
	}
}

func TestResolveDedicatedKMSConfig_LocalRejectedInProduction(t *testing.T) {
	_, err := resolveDedicatedKMSConfig(nil, "production", mapGetenv(map[string]string{
		"KMS_PROVIDER":    "local",
		"KMS_HMAC_SECRET": "local-secret",
	}))
	if err == nil {
		t.Fatal("expected production local KMS rejection")
	}
	if !strings.Contains(err.Error(), "production") {
		t.Fatalf("error = %v, want production guard", err)
	}
}

func TestResolveDedicatedKMSConfig_LocalNonProdUsesDedicatedSecret(t *testing.T) {
	r, err := resolveDedicatedKMSConfig(nil, "staging", mapGetenv(map[string]string{
		"KMS_PROVIDER":              "local",
		"DEDICATED_KMS_HMAC_SECRET": "dedicated-local-secret",
		"KMS_HMAC_SECRET":           "ordinary-keypool-secret",
	}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if r.Provider != "local" || r.LocalSecret != "dedicated-local-secret" {
		t.Fatalf("bad local resolution: %+v", r)
	}
}

func TestResolveDedicatedKMSConfig_YAMLProvider(t *testing.T) {
	cfg := &infra.Config{DedicatedKMS: infra.DedicatedKMSConfig{
		Provider:        "alicloud",
		KeyID:           "alias/from-yaml",
		Region:          "cn-shanghai",
		AccessKeyID:     "yaml-ak",
		AccessKeySecret: "yaml-sk",
	}}
	r, err := resolveDedicatedKMSConfig(cfg, "production", mapGetenv(map[string]string{}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if r.Provider != "alicloud" || r.AliCloudKeyID != "alias/from-yaml" || r.AliCloudRegion != "cn-shanghai" {
		t.Fatalf("bad yaml resolution: %+v", r)
	}
}
