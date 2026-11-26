package main

import (
	"fmt"
	"strings"
)

// kmsResolution carries the resolved vendor-apikey decryption configuration:
// which mode is active, which underlying secret/ARN to use, and a
// human-readable Source string for startup-log diagnostics.
//
// Production bug context (2026-05-22): deployment yaml conventions use
// distinct env names `KMS_KEY_ID` (legacy short-form / project-specific
// meaning) and `KMS_ARN` (the full AWS KMS Key ARN) — they are NOT
// alternatives for the same value. The old gateway only read `KMS_KEY_ID`
// and silently picked the wrong env value, producing AWS
// IncorrectKeyException on every vendor key decrypt.
//
// The new design makes the mode explicit:
//   - KMS_MODE=kms       → AWS KMS path, requires KMS_ARN
//   - KMS_MODE=local     → HMAC-SHA256 HKDF path, requires KMS_HMAC_SECRET
//   - KMS_MODE=plaintext → DEV-only no-op path
//   - KMS_MODE empty     → legacy auto-detection (back compat)
type kmsResolution struct {
	// Mode is one of "kms" / "local" / "plaintext". Empty if Resolve
	// returned an error (caller should treat as fatal startup state).
	Mode string

	// AWSKeyID holds the KMS Key ARN (or any AWS-acceptable Key
	// identifier) used when Mode == "kms". Empty otherwise.
	AWSKeyID string

	// AWSRegion is the AWS region for the KMS API client. Defaults to
	// "us-east-1" when Mode == "kms" and no explicit region is given.
	AWSRegion string

	// LocalSecret is the HMAC-SHA256 shared secret used when
	// Mode == "local". Empty otherwise.
	LocalSecret string

	// SourceLog summarises which env / yaml field supplied the chosen
	// value, e.g. "explicit:KMS_MODE=kms KMS_ARN" or
	// "legacy:KMS_KEY_ID". Used by the slog startup line so ops can
	// see the resolution at a glance.
	SourceLog string
}

// resolveKMSConfig is the pure-function env resolver used by
// wire_infra.go to decide which decryptor to wire. yamlKeyID /
// yamlRegion / yamlHMAC are the values already parsed from the yaml
// config (caller passes them in so this function stays test-pure;
// getenv is the env-lookup function, normally os.Getenv).
func resolveKMSConfig(
	yamlKeyID, yamlRegion, yamlHMAC string,
	getenv func(string) string,
) (kmsResolution, error) {
	mode := strings.ToLower(strings.TrimSpace(getenv("KMS_MODE")))

	if mode != "" {
		return resolveExplicitKMSMode(mode, yamlRegion, getenv)
	}
	return resolveLegacyKMSConfig(yamlKeyID, yamlRegion, yamlHMAC, getenv)
}

// resolveExplicitKMSMode handles the case where KMS_MODE is set to a
// real value. Each mode strictly requires its own envs — no silent
// fallback to other modes. Misconfigured deployments fail loud at
// startup rather than silently misbehaving (e.g. picking the wrong
// env's value as we did pre-fix).
func resolveExplicitKMSMode(
	mode, yamlRegion string,
	getenv func(string) string,
) (kmsResolution, error) {
	switch mode {
	case "kms":
		arn := strings.TrimSpace(getenv("KMS_ARN"))
		if arn == "" {
			return kmsResolution{}, fmt.Errorf("KMS_MODE=kms requires KMS_ARN to be set (the full AWS KMS Key ARN); legacy KMS_KEY_ID is ignored when KMS_MODE is explicit")
		}
		region := strings.TrimSpace(yamlRegion)
		if region == "" {
			region = strings.TrimSpace(getenv("KMS_REGION"))
		}
		if region == "" {
			region = "us-east-1"
		}
		return kmsResolution{
			Mode:      "kms",
			AWSKeyID:  arn,
			AWSRegion: region,
			SourceLog: "explicit:KMS_MODE=kms KMS_ARN",
		}, nil

	case "local":
		secret := strings.TrimSpace(getenv("KMS_HMAC_SECRET"))
		if secret == "" {
			return kmsResolution{}, fmt.Errorf("KMS_MODE=local requires KMS_HMAC_SECRET to be set (the HMAC-SHA256 shared secret for HKDF derivation)")
		}
		return kmsResolution{
			Mode:        "local",
			LocalSecret: secret,
			SourceLog:   "explicit:KMS_MODE=local KMS_HMAC_SECRET",
		}, nil

	case "plaintext":
		return kmsResolution{
			Mode:      "plaintext",
			SourceLog: "explicit:KMS_MODE=plaintext",
		}, nil

	default:
		return kmsResolution{}, fmt.Errorf(
			"unknown KMS_MODE value %q; valid values: kms / local / plaintext",
			mode,
		)
	}
}

// resolveLegacyKMSConfig handles deployments that haven't migrated to
// the explicit KMS_MODE env yet. Priority order (highest first):
//
//  1. yaml `kms.key_id` non-empty                    → kms mode (yaml is most authoritative)
//  2. env  `KMS_KEY_ID` non-empty                    → kms mode (legacy env name)
//  3. yaml `kms.hmac_secret` / env KMS_HMAC_SECRET   → local mode
//  4. else                                            → plaintext mode (caller decides if allowed)
//
// `KMS_ARN` is intentionally **not** read in legacy mode — deployments
// using the new env naming convention are expected to also set KMS_MODE
// explicitly. This avoids accidentally selecting kms mode for
// deployments that have a stale KMS_ARN env lingering.
func resolveLegacyKMSConfig(
	yamlKeyID, yamlRegion, yamlHMAC string,
	getenv func(string) string,
) (kmsResolution, error) {
	if v := strings.TrimSpace(yamlKeyID); v != "" {
		return kmsResolution{
			Mode:      "kms",
			AWSKeyID:  v,
			AWSRegion: resolveAWSRegion(yamlRegion, getenv),
			SourceLog: "legacy:yaml kms.key_id",
		}, nil
	}
	if v := strings.TrimSpace(getenv("KMS_KEY_ID")); v != "" {
		return kmsResolution{
			Mode:      "kms",
			AWSKeyID:  v,
			AWSRegion: resolveAWSRegion(yamlRegion, getenv),
			SourceLog: "legacy:KMS_KEY_ID",
		}, nil
	}
	if v := strings.TrimSpace(yamlHMAC); v != "" {
		return kmsResolution{
			Mode:        "local",
			LocalSecret: v,
			SourceLog:   "legacy:yaml kms.hmac_secret",
		}, nil
	}
	if v := strings.TrimSpace(getenv("KMS_HMAC_SECRET")); v != "" {
		return kmsResolution{
			Mode:        "local",
			LocalSecret: v,
			SourceLog:   "legacy:KMS_HMAC_SECRET",
		}, nil
	}
	return kmsResolution{
		Mode:      "plaintext",
		SourceLog: "legacy:no_config",
	}, nil
}

func resolveAWSRegion(yamlRegion string, getenv func(string) string) string {
	if v := strings.TrimSpace(yamlRegion); v != "" {
		return v
	}
	if v := strings.TrimSpace(getenv("KMS_REGION")); v != "" {
		return v
	}
	return "us-east-1"
}
