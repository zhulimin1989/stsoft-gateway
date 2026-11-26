package main

import (
	"bytes"
	"testing"

	"github.com/tokenplatform/gateway/internal/buildinfo"
)

func TestWriteProducerBuildSHA(t *testing.T) {
	original := buildinfo.CommitSHA
	t.Cleanup(func() { buildinfo.CommitSHA = original })

	t.Run("unrelated command", func(t *testing.T) {
		var output bytes.Buffer
		handled, err := writeProducerBuildSHA([]string{"--other"}, &output)
		if handled || err != nil || output.Len() != 0 {
			t.Fatalf("handled=%v err=%v output=%q", handled, err, output.String())
		}
	})

	t.Run("authoritative build", func(t *testing.T) {
		buildinfo.CommitSHA = "0123456789abcdef0123456789abcdef01234567"
		var output bytes.Buffer
		handled, err := writeProducerBuildSHA([]string{"--build-sha"}, &output)
		if !handled || err != nil {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
		if got, want := output.String(), buildinfo.CommitSHA+"\n"; got != want {
			t.Fatalf("output=%q want %q", got, want)
		}
	})

	t.Run("placeholder build", func(t *testing.T) {
		buildinfo.CommitSHA = "development"
		var output bytes.Buffer
		handled, err := writeProducerBuildSHA([]string{"--build-sha"}, &output)
		if !handled || err == nil || output.Len() != 0 {
			t.Fatalf("handled=%v err=%v output=%q", handled, err, output.String())
		}
	})
}

func TestValidateProducerBuildRequiresExplicitLocalBypass(t *testing.T) {
	original := buildinfo.CommitSHA
	t.Cleanup(func() { buildinfo.CommitSHA = original })
	buildinfo.CommitSHA = "development"

	t.Setenv("GATEWAY_ENV", "test")
	t.Setenv("GATEWAY_ALLOW_UNVERIFIED_BUILD", "")
	if err := validateProducerBuild(nil); err == nil {
		t.Fatal("local test environment started an unverified build without the explicit bypass")
	}

	t.Setenv("GATEWAY_ALLOW_UNVERIFIED_BUILD", "true")
	if err := validateProducerBuild(nil); err != nil {
		t.Fatalf("explicit local test bypass rejected: %v", err)
	}

	t.Setenv("GATEWAY_ENV", "test-aws-cn")
	if err := validateProducerBuild(nil); err == nil {
		t.Fatal("deployed test-* environment accepted the local-only bypass")
	}
}
