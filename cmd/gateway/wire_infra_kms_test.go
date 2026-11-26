package main

import "testing"

// Production bug (2026-05-22): admin team's deployment yaml uses
// `KMS_KEY_ID` and `KMS_ARN` as two SEPARATE env vars holding different
// kinds of values (one's a short UUID, other's the full ARN). Gateway
// historically only read `KMS_KEY_ID` and conflated everything through it.
//
// New explicit design: `KMS_MODE` env is the **single source of truth**
// for "which encryption mode is active":
//   - KMS_MODE=kms       → AWS KMS, read `KMS_ARN` (required) + `KMS_REGION`
//   - KMS_MODE=local     → HMAC-SHA256 HKDF, read `KMS_HMAC_SECRET` (required)
//   - KMS_MODE=plaintext → DEV-only, no decryption, requires
//     `GATEWAY_ALLOW_PLAINTEXT_KEYS=true`
//   - KMS_MODE empty     → legacy auto-detection (back compat for older
//     deployments that don't set KMS_MODE)
//
// Legacy auto-detection (only when KMS_MODE is empty):
//   1. yaml `kms.key_id` non-empty                → AWS KMS
//   2. env  `KMS_KEY_ID` non-empty                → AWS KMS
//   3. yaml `kms.hmac_secret` / env KMS_HMAC_SECRET → local
//   4. else                                        → plaintext
//
// KMS_KEY_ID is treated as deprecated under the explicit mode design and
// ignored when KMS_MODE is set.

func TestResolveKMSConfig_ExplicitKMSMode_ReadsKMSArn(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE":   "kms",
		"KMS_ARN":    "arn:aws:kms:us-east-1:111:key/correct-uuid",
		"KMS_REGION": "us-east-1",
	})
	r, err := resolveKMSConfig("", "", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Mode != "kms" {
		t.Errorf("Mode=%q, want kms", r.Mode)
	}
	if r.AWSKeyID != "arn:aws:kms:us-east-1:111:key/correct-uuid" {
		t.Errorf("AWSKeyID=%q, want the ARN from KMS_ARN", r.AWSKeyID)
	}
	if r.AWSRegion != "us-east-1" {
		t.Errorf("AWSRegion=%q, want us-east-1", r.AWSRegion)
	}
}

func TestResolveKMSConfig_ExplicitKMSMode_RegionDefault(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE": "kms",
		"KMS_ARN":  "arn:aws:kms:us-east-1:111:key/x",
	})
	r, _ := resolveKMSConfig("", "", "", getenv)
	if r.AWSRegion != "us-east-1" {
		t.Errorf("AWSRegion=%q, want us-east-1 (default)", r.AWSRegion)
	}
}

// Critical reproduction of production bug: KMS_MODE=kms + KMS_ARN holds
// real ARN + KMS_KEY_ID holds garbage. Gateway must use KMS_ARN, ignore
// KMS_KEY_ID (the legacy field).
func TestResolveKMSConfig_ExplicitKMSMode_IgnoresKMSKeyID(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE":   "kms",
		"KMS_ARN":    "arn:aws:kms:us-east-1:111:key/correct-uuid",
		"KMS_KEY_ID": "e044c1b8c711483046cada79015b3ed3fc9a5e67537f91cac975fee75ebd9873",
	})
	r, err := resolveKMSConfig("", "", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.AWSKeyID != "arn:aws:kms:us-east-1:111:key/correct-uuid" {
		t.Errorf("AWSKeyID=%q, want the ARN — KMS_KEY_ID is legacy/deprecated and must be ignored under KMS_MODE=kms", r.AWSKeyID)
	}
}

func TestResolveKMSConfig_ExplicitKMSMode_MissingArn_Errors(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE": "kms",
		// KMS_ARN missing — should error
	})
	_, err := resolveKMSConfig("", "", "", getenv)
	if err == nil {
		t.Fatal("expected error when KMS_MODE=kms but KMS_ARN missing")
	}
}

func TestResolveKMSConfig_ExplicitLocalMode_ReadsHMACSecret(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE":        "local",
		"KMS_HMAC_SECRET": "my-shared-secret-64-hex-or-whatever",
	})
	r, err := resolveKMSConfig("", "", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Mode != "local" {
		t.Errorf("Mode=%q, want local", r.Mode)
	}
	if r.LocalSecret != "my-shared-secret-64-hex-or-whatever" {
		t.Errorf("LocalSecret=%q, want secret", r.LocalSecret)
	}
}

func TestResolveKMSConfig_ExplicitLocalMode_MissingSecret_Errors(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE": "local",
		// KMS_HMAC_SECRET missing
	})
	_, err := resolveKMSConfig("", "", "", getenv)
	if err == nil {
		t.Fatal("expected error when KMS_MODE=local but KMS_HMAC_SECRET missing")
	}
}

func TestResolveKMSConfig_ExplicitPlaintextMode(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE": "plaintext",
	})
	r, err := resolveKMSConfig("", "", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Mode != "plaintext" {
		t.Errorf("Mode=%q, want plaintext", r.Mode)
	}
}

func TestResolveKMSConfig_UnknownMode_Errors(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE": "magic",
	})
	_, err := resolveKMSConfig("", "", "", getenv)
	if err == nil {
		t.Fatal("expected error for unknown KMS_MODE value")
	}
}

// ── Legacy back-compat: KMS_MODE empty ──

// yaml kms.key_id non-empty → AWS KMS (yaml takes priority)
func TestResolveKMSConfig_Legacy_YAMLKeyID(t *testing.T) {
	getenv := mapGetenv(map[string]string{})
	r, err := resolveKMSConfig("arn:aws:kms:us-east-1:111:key/from-yaml", "us-west-2", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Mode != "kms" {
		t.Errorf("Mode=%q, want kms (legacy yaml key_id implies kms)", r.Mode)
	}
	if r.AWSKeyID != "arn:aws:kms:us-east-1:111:key/from-yaml" {
		t.Errorf("AWSKeyID=%q", r.AWSKeyID)
	}
	if r.AWSRegion != "us-west-2" {
		t.Errorf("AWSRegion=%q, want us-west-2 from yaml", r.AWSRegion)
	}
}

func TestResolveKMSConfig_Legacy_KMSKeyIDEnv(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_KEY_ID": "arn:aws:kms:us-east-1:111:key/legacy",
	})
	r, err := resolveKMSConfig("", "", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Mode != "kms" {
		t.Errorf("Mode=%q, want kms (KMS_KEY_ID env triggers legacy kms detection)", r.Mode)
	}
	if r.AWSKeyID != "arn:aws:kms:us-east-1:111:key/legacy" {
		t.Errorf("AWSKeyID=%q", r.AWSKeyID)
	}
}

func TestResolveKMSConfig_Legacy_HMACSecretEnv(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_HMAC_SECRET": "legacy-secret",
	})
	r, err := resolveKMSConfig("", "", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Mode != "local" {
		t.Errorf("Mode=%q, want local (KMS_HMAC_SECRET env triggers legacy local detection)", r.Mode)
	}
	if r.LocalSecret != "legacy-secret" {
		t.Errorf("LocalSecret=%q", r.LocalSecret)
	}
}

func TestResolveKMSConfig_Legacy_AllEmpty_PlaintextMode(t *testing.T) {
	getenv := mapGetenv(map[string]string{})
	r, err := resolveKMSConfig("", "", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Mode != "plaintext" {
		t.Errorf("Mode=%q, want plaintext (no config = plaintext fallback)", r.Mode)
	}
}

// Whitespace-only KMS_MODE treated as unset.
func TestResolveKMSConfig_WhitespaceMode_TriggersLegacy(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE":   "  ",
		"KMS_KEY_ID": "arn:aws:kms:us-east-1:111:key/x",
	})
	r, err := resolveKMSConfig("", "", "", getenv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.Mode != "kms" {
		t.Errorf("Mode=%q, want kms (whitespace KMS_MODE falls through to legacy)", r.Mode)
	}
}

// Source string is for slog logging; must clearly identify which env
// route was taken so ops can diagnose mis-config.
func TestResolveKMSConfig_Source_Explicit(t *testing.T) {
	getenv := mapGetenv(map[string]string{
		"KMS_MODE": "kms",
		"KMS_ARN":  "arn:aws:kms:us-east-1:111:key/x",
	})
	r, _ := resolveKMSConfig("", "", "", getenv)
	if r.SourceLog == "" {
		t.Error("SourceLog must be non-empty for ops diagnostics")
	}
}

func mapGetenv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}
