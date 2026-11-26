package observe

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// gw_raw_body_s3_upload_total counts every raw-body external-upload attempt
// after the BufferedEmitter drain worker tries to land the object. Labels:
//   reason=ok                          → object landed, PayloadURI set to s3://
//   reason=upload_checksum_mismatch    → S3 rejected ChecksumSHA256 header
//   reason=s3_access_denied            → 403 / AccessDenied / AllAccessDisabled
//   reason=s3_put_timeout              → ctx canceled or deadline exceeded
//   reason=s3_put_failed               → everything else (dial / 5xx / generic)
//   reason=external_storage_unwired    → BufferedEmitter has no rawBodyStore
//
// Lazy-registered via sync.Once so repeated test runs in the same process
// (which re-import the observe package across t.Run subtests) don't panic on
// duplicate registration against the default Prometheus registry.
var (
	rawBodyUploadOnce  sync.Once
	rawBodyUploadTotal *prometheus.CounterVec
)

func ensureRawBodyUploadMetric() {
	rawBodyUploadOnce.Do(func() {
		rawBodyUploadTotal = promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_raw_body_s3_upload_total",
			Help: "Raw-body external upload outcomes by stable reason. " +
				"ok = object landed; everything else = failure class. " +
				"Counts attempts, not bytes.",
		}, []string{"reason"})
	})
}

func incRawBodyUpload(reason string) {
	ensureRawBodyUploadMetric()
	if reason == "" {
		reason = "unknown"
	}
	rawBodyUploadTotal.WithLabelValues(reason).Inc()
}
