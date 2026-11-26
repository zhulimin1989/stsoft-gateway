package configsync

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type providerAccountRefDecryptor struct {
	plaintext string
}

func (d providerAccountRefDecryptor) Decrypt(context.Context, string) (string, error) {
	return d.plaintext, nil
}

func TestBuildKeyPoolCarriesProviderAccountRefWithoutCredentialFallback(t *testing.T) {
	const providerAccountRef = "provider-account-zhipu-overseas-1"
	var publishedEntry KeyPoolEntry
	if err := json.Unmarshal([]byte(`{
		"schema_version":1,
		"key_id":"credential-1",
		"provider_account_ref":"`+providerAccountRef+`",
		"status":"enabled"
	}`), &publishedEntry); err != nil {
		t.Fatal(err)
	}
	publishedEntry.Plaintext = "secret"
	loader := NewConfigLoader(newMockHashRedis(), nil)
	loaded := EmptyGatewayConfig()
	loaded.KeyPools["anthropic"] = KeyPoolConfig{
		Meta: KeyPoolMeta{ProviderID: "anthropic", Strategy: "fixed_priority"},
		Entries: []KeyPoolEntry{
			publishedEntry,
			{KeyID: "credential-2", Plaintext: "secret", Status: model.PoolKeyStatusEnabled},
		},
	}
	pool := loader.BuildKeyPool(loaded)
	keys := pool.GetKeys("anthropic")
	if len(keys) != 2 || keys[0].ProviderAccountRef != providerAccountRef {
		t.Fatalf("keys=%+v, provider_account_ref was lost", keys)
	}
	for _, key := range pool.GetKeys("anthropic") {
		if key.ID == "credential-2" && key.ProviderAccountRef != "" {
			t.Fatalf("credential id was forged as provider account ref: %+v", key)
		}
	}
}

func TestBuildKeyPoolRejectsUnsafeProviderAccountRefFailClosed(t *testing.T) {
	tests := []struct {
		name       string
		ref        string
		keyID      string
		plaintext  string
		ciphertext string
	}{
		{name: "base URL syntax", ref: "https://provider.example/v1", keyID: "credential-unsafe", plaintext: "secret"},
		{name: "leading whitespace", ref: " provider-account-1", keyID: "credential-unsafe", plaintext: "secret"},
		{name: "too long", ref: "a" + strings.Repeat("b", 128), keyID: "credential-unsafe", plaintext: "secret"},
		{name: "equals key id", ref: "credential-unsafe", keyID: "credential-unsafe", plaintext: "secret"},
		{name: "equals plaintext", ref: "secret", keyID: "credential-unsafe", plaintext: "secret"},
		{name: "equals ciphertext", ref: "kms:ciphertext", keyID: "credential-unsafe", plaintext: "secret", ciphertext: "kms:ciphertext"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loader := NewConfigLoader(newMockHashRedis(), nil)
			loaded := EmptyGatewayConfig()
			loaded.KeyPools["anthropic"] = KeyPoolConfig{
				Meta: KeyPoolMeta{ProviderID: "anthropic", Strategy: "fixed_priority"},
				Entries: []KeyPoolEntry{{
					KeyID:              tt.keyID,
					ProviderAccountRef: tt.ref,
					Plaintext:          tt.plaintext,
					Ciphertext:         tt.ciphertext,
					Status:             model.PoolKeyStatusEnabled,
				}},
			}

			pool := loader.BuildKeyPool(loaded)
			if active := pool.GetKeys("anthropic"); len(active) != 0 {
				t.Fatalf("unsafe provider_account_ref remained routable: %+v", active)
			}
			raw := pool.ProviderKeys()["anthropic"]
			if len(raw) != 1 {
				t.Fatalf("raw key count=%d, want one quarantined key", len(raw))
			}
			if raw[0].Status == model.PoolKeyStatusEnabled || raw[0].StatusReason == "" {
				t.Fatalf("unsafe key did not fail closed: %+v", raw[0])
			}
			if raw[0].ProviderAccountRef != "" {
				t.Fatalf("unsafe provider_account_ref retained in runtime key: %+v", raw[0])
			}
		})
	}
}

func TestBuildKeyPoolRejectsProviderAccountRefEqualToDecryptedPlaintext(t *testing.T) {
	loader := NewConfigLoader(newMockHashRedis(), providerAccountRefDecryptor{plaintext: "provider-secret"})
	loaded := EmptyGatewayConfig()
	loaded.KeyPools["anthropic"] = KeyPoolConfig{
		Meta: KeyPoolMeta{ProviderID: "anthropic", Strategy: "fixed_priority"},
		Entries: []KeyPoolEntry{{
			KeyID:              "credential-encrypted",
			ProviderAccountRef: "provider-secret",
			Ciphertext:         "enc:opaque-ciphertext",
			Status:             model.PoolKeyStatusEnabled,
		}},
	}

	pool := loader.BuildKeyPool(loaded)
	if active := pool.GetKeys("anthropic"); len(active) != 0 {
		t.Fatalf("decrypted plaintext conflict remained routable: %+v", active)
	}
	raw := pool.ProviderKeys()["anthropic"]
	if len(raw) != 1 || raw[0].Status == model.PoolKeyStatusEnabled ||
		raw[0].Plaintext != "" || raw[0].ProviderAccountRef != "" {
		t.Fatalf("decrypted plaintext conflict not quarantined/redacted: %+v", raw)
	}
}

func TestProviderInfoProviderAccountRefValidation(t *testing.T) {
	provider := validProviderWithProtocolBinding()
	provider.ProviderAccountRef = "provider-account-zhipu-overseas-1"
	raw, err := json.Marshal(provider)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeProviderInfoForLoad(string(raw)); err != nil {
		t.Fatalf("valid provider_entitlement account ref rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*ProviderInfo)
	}{
		{name: "invalid syntax", mutate: func(p *ProviderInfo) { p.ProviderAccountRef = "https://provider.example/v1" }},
		{name: "equals provider id", mutate: func(p *ProviderInfo) { p.ProviderAccountRef = p.ID }},
		{name: "equals base URL", mutate: func(p *ProviderInfo) {
			p.BaseURL = "provider-base.internal:8443"
			p.ProviderAccountRef = p.BaseURL
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidate := validProviderWithProtocolBinding()
			tt.mutate(&candidate)
			raw, err := json.Marshal(candidate)
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeProviderInfoForLoad(string(raw))
			if err == nil {
				t.Fatal("unsafe ProviderInfo.provider_account_ref must fail closed")
			}
			if candidate.ProviderAccountRef != "" && strings.Contains(err.Error(), candidate.ProviderAccountRef) {
				t.Fatal("provider_account_ref leaked into validation error")
			}
		})
	}
}
