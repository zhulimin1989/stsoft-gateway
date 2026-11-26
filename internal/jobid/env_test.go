package jobid

import (
	"bytes"
	"encoding/base64"
	"testing"
	"time"
)

func b64std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestParseSecretsSpec_TwoKids(t *testing.T) {
	s1 := []byte("secret-one-32-bytes-long-padding")
	s2 := []byte("secret-two-32-bytes-long-padding")
	spec := "k1:" + b64std(s1) + ",k2:" + b64std(s2)
	got, err := ParseSecretsSpec(spec)
	if err != nil {
		t.Fatalf("ParseSecretsSpec: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if !bytes.Equal(got["k1"], s1) || !bytes.Equal(got["k2"], s2) {
		t.Fatalf("secrets mismatch: %q %q", got["k1"], got["k2"])
	}
}

func TestParseSecretsSpec_WhitespaceTolerant(t *testing.T) {
	s1 := []byte("whitespace-tolerant-secret-bytes")
	got, err := ParseSecretsSpec(" k1 : " + b64std(s1) + " , ")
	if err != nil {
		t.Fatalf("ParseSecretsSpec: %v", err)
	}
	if !bytes.Equal(got["k1"], s1) {
		t.Fatalf("secret mismatch: %q", got["k1"])
	}
}

func TestParseSecretsSpec_RawBase64Accepted(t *testing.T) {
	s1 := []byte("raw-encoding-secret-bytes-here!!")
	raw := base64.RawStdEncoding.EncodeToString(s1)
	got, err := ParseSecretsSpec("k1:" + raw)
	if err != nil {
		t.Fatalf("ParseSecretsSpec raw base64: %v", err)
	}
	if !bytes.Equal(got["k1"], s1) {
		t.Fatalf("secret mismatch: %q", got["k1"])
	}
}

func TestParseSecretsSpec_Errors(t *testing.T) {
	cases := map[string]string{
		"empty":       "",
		"no_colon":    "k1",
		"empty_kid":   ":" + b64std([]byte("x")),
		"empty_value": "k1:",
		"bad_base64":  "k1:!!!not-base64!!!",
		"dup_kid":     "k1:" + b64std([]byte("a")) + ",k1:" + b64std([]byte("b")),
	}
	for name, spec := range cases {
		if _, err := ParseSecretsSpec(spec); err == nil {
			t.Errorf("%s: ParseSecretsSpec(%q) = nil error, want error", name, spec)
		}
	}
}

func TestNewCodecFromSpec_RoundTrip(t *testing.T) {
	spec := "k1:" + b64std([]byte("codec-from-spec-secret-32-bytes!"))
	codec, err := NewCodecFromSpec(spec, "k1")
	if err != nil {
		t.Fatalf("NewCodecFromSpec: %v", err)
	}
	now := time.Now()
	id, err := codec.Encode(Payload{
		Wire: "ark", ProviderID: "prov-1", Model: "seedance-1",
		UpTaskID: "cgt-abc", UpKeyRef: "uk-1", ScopeHash: "sh",
		IAT: now.Unix(), EXP: now.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	p, err := codec.DecodeAndVerify(id, now)
	if err != nil {
		t.Fatalf("DecodeAndVerify: %v", err)
	}
	if p.UpTaskID != "cgt-abc" {
		t.Fatalf("UpTaskID = %q", p.UpTaskID)
	}
}

func TestNewCodecFromSpec_ActiveKIDMissing(t *testing.T) {
	spec := "k1:" + b64std([]byte("active-kid-missing-secret-bytes!"))
	if _, err := NewCodecFromSpec(spec, "nope"); err == nil {
		t.Fatal("want error for active kid not in secrets")
	}
}

func TestCodecAccessors(t *testing.T) {
	secret := []byte("accessor-secret-32-bytes-padding")
	codec, err := NewCodec(map[string][]byte{"k1": secret}, "k1")
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	if got := codec.ActiveKID(); got != "k1" {
		t.Fatalf("ActiveKID = %q, want k1", got)
	}
	got, ok := codec.SecretFor("k1")
	if !ok || !bytes.Equal(got, secret) {
		t.Fatalf("SecretFor(k1) = %q, %v", got, ok)
	}
	// Returned slice must be a copy — mutating it must not affect the codec.
	got[0] ^= 0xff
	again, _ := codec.SecretFor("k1")
	if !bytes.Equal(again, secret) {
		t.Fatal("SecretFor returned the internal slice, not a copy")
	}
	if _, ok := codec.SecretFor("missing"); ok {
		t.Fatal("SecretFor(missing) = ok, want false")
	}
}

func TestKIDFromID(t *testing.T) {
	secret := []byte("kid-from-id-secret-32-bytes-pad!")
	codec, err := NewCodec(map[string][]byte{"kA": secret}, "kA")
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	id, err := codec.Encode(Payload{Wire: "ark", UpTaskID: "cgt-1", EXP: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if kid, ok := KIDFromID(id); !ok || kid != "kA" {
		t.Fatalf("KIDFromID = %q, %v; want kA, true", kid, ok)
	}
	if _, ok := KIDFromID("not-a-job-id"); ok {
		t.Fatal("KIDFromID(garbage) = ok, want false")
	}
	if _, ok := KIDFromID("video_"); ok {
		t.Fatal("KIDFromID(prefix only) = ok, want false")
	}
}
