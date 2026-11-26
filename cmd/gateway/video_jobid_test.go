package main

import (
	"encoding/base64"
	"testing"
)

func TestBuildVideoJobIDCodec_Unset(t *testing.T) {
	t.Setenv("GATEWAY_VIDEO_JOBID_SECRETS", "")
	t.Setenv("GATEWAY_VIDEO_JOBID_ACTIVE_KID", "")
	if codec := buildVideoJobIDCodec(); codec != nil {
		t.Fatal("want nil codec when env unset (fail-closed)")
	}
}

func TestBuildVideoJobIDCodec_Misconfigured(t *testing.T) {
	// Active kid missing from secrets — must degrade to nil, never panic.
	t.Setenv("GATEWAY_VIDEO_JOBID_SECRETS", "k1:"+base64.StdEncoding.EncodeToString([]byte("some-secret")))
	t.Setenv("GATEWAY_VIDEO_JOBID_ACTIVE_KID", "k2")
	if codec := buildVideoJobIDCodec(); codec != nil {
		t.Fatal("want nil codec on misconfiguration (fail-closed)")
	}
	// Garbage base64 — same.
	t.Setenv("GATEWAY_VIDEO_JOBID_SECRETS", "k1:!!!")
	t.Setenv("GATEWAY_VIDEO_JOBID_ACTIVE_KID", "k1")
	if codec := buildVideoJobIDCodec(); codec != nil {
		t.Fatal("want nil codec on bad base64 (fail-closed)")
	}
}

func TestBuildVideoJobIDCodec_Configured(t *testing.T) {
	t.Setenv("GATEWAY_VIDEO_JOBID_SECRETS", "k1:"+base64.StdEncoding.EncodeToString([]byte("a-proper-32-byte-secret-value!!!")))
	t.Setenv("GATEWAY_VIDEO_JOBID_ACTIVE_KID", "k1")
	codec := buildVideoJobIDCodec()
	if codec == nil {
		t.Fatal("want codec when env fully configured")
	}
	if codec.ActiveKID() != "k1" {
		t.Fatalf("ActiveKID = %q, want k1", codec.ActiveKID())
	}
}
