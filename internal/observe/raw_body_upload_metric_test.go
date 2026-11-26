package observe

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// Every upload-path finalize must inc the upload counter with the same
// stable reason that ends up in PayloadURI. Wire alerts read this metric;
// if it drifts from the URI label the SRE dashboard lies.
//
// 2026-05-25: migrated from BufferedEmitter drain path to standalone
// RawBodyEmitter upload worker.
func TestRawBodyUploadMetric_IncrementsByReason(t *testing.T) {
	ensureRawBodyUploadMetric()
	cases := []struct {
		name       string
		setupStore func() RawBodyStore
		storeErr   error
		wantReason string
	}{
		{name: "ok", setupStore: func() RawBodyStore { return &stubRawBodyStore{uri: "s3://b/k.raw"} }, wantReason: "ok"},
		{name: "unwired", setupStore: func() RawBodyStore { return nil }, wantReason: "external_storage_unwired"},
		{name: "access_denied", setupStore: func() RawBodyStore { return &stubRawBodyStore{err: errors.New("AccessDenied")} }, wantReason: "s3_access_denied"},
		{name: "checksum_mismatch", setupStore: func() RawBodyStore { return &stubRawBodyStore{err: errors.New("BadDigest")} }, wantReason: "upload_checksum_mismatch"},
		{name: "generic_failure", setupStore: func() RawBodyStore { return &stubRawBodyStore{err: errors.New("connection refused")} }, wantReason: "s3_put_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := testutil.ToFloat64(rawBodyUploadTotal.WithLabelValues(tc.wantReason))

			inner := &recordingInnerEmitter{}
			rb := newDrainTestEmitter(inner, tc.setupStore())
			defer rb.Close() //nolint:errcheck

			rb.Capture(newExternalPending([]byte("payload")))
			waitForCount(t, inner, 1)

			after := testutil.ToFloat64(rawBodyUploadTotal.WithLabelValues(tc.wantReason))
			if after-before != 1 {
				t.Fatalf("reason=%s counter delta = %v, want 1 (before=%v after=%v)", tc.wantReason, after-before, before, after)
			}
		})
	}
}

func TestRawBodyUploadMetric_TimeoutReason(t *testing.T) {
	ensureRawBodyUploadMetric()
	before := testutil.ToFloat64(rawBodyUploadTotal.WithLabelValues("s3_put_timeout"))

	inner := &recordingInnerEmitter{}
	store := &stubRawBodyStore{uri: "s3://b/k", delay: 200 * time.Millisecond}
	rb := newDrainTestEmitter(inner, store, func(c *RawBodyEmitterConfig) {
		c.PutTimeout = 30 * time.Millisecond
	})
	defer rb.Close() //nolint:errcheck

	rb.Capture(newExternalPending([]byte("payload")))
	waitForCount(t, inner, 1)

	after := testutil.ToFloat64(rawBodyUploadTotal.WithLabelValues("s3_put_timeout"))
	if after-before != 1 {
		t.Fatalf("s3_put_timeout counter delta = %v, want 1", after-before)
	}
	_ = context.Background() // ensure import retained for future ctx-based assertions
}
