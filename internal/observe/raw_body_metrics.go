package observe

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/tokenplatform/gateway/internal/model"
)

var (
	rawBodyMetricsOnce sync.Once
	rawBodyEnqueued    *prometheus.CounterVec
	rawBodyDropped     *prometheus.CounterVec
	rawBodySkipped     *prometheus.CounterVec
	rawBodyPayload     *prometheus.CounterVec
	rawBodyExternal    *prometheus.CounterVec
	rawBodyQueueDepth  atomic.Int64
	rawBodyUploadDepth atomic.Int64
)

func ensureRawBodyMetrics() {
	rawBodyMetricsOnce.Do(func() {
		rawBodyEnqueued = promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_raw_body_capture_enqueued_total",
			Help: "Raw-body capture decisions that were enqueued for processing, by capture kind.",
		}, []string{"kind"})
		rawBodyDropped = promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_raw_body_capture_dropped_total",
			Help: "Raw-body captures dropped because the queue was full or closed, by kind and reason.",
		}, []string{"kind", "reason"})
		rawBodySkipped = promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_raw_body_capture_skipped_total",
			Help: "Raw-body captures skipped by policy or gate, by kind and reason.",
		}, []string{"kind", "reason"})
		rawBodyPayload = promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_raw_body_payload_bytes_total",
			Help: "Raw-body payload bytes processed by capture kind and storage class.",
		}, []string{"kind", "storage"})
		rawBodyExternal = promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_raw_body_external_upload_total",
			Help: "Raw-body external upload outcomes by backend and status.",
		}, []string{"backend", "status"})
		promauto.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "gw_raw_body_queue_depth",
			Help: "Current raw-body ingest queue depth across emitters.",
		}, func() float64 {
			return float64(rawBodyQueueDepth.Load())
		})
		promauto.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "gw_raw_body_upload_queue_depth",
			Help: "Current raw-body upload queue depth across emitters.",
		}, func() float64 {
			return float64(rawBodyUploadDepth.Load())
		})
	})
}

func recordRawBodyEnqueued(kind model.RawBodyCaptureKind) {
	ensureRawBodyMetrics()
	rawBodyEnqueued.WithLabelValues(string(kind)).Inc()
	rawBodyQueueDepth.Add(1)
}

func recordRawBodyDropped(kind model.RawBodyCaptureKind, reason string) {
	ensureRawBodyMetrics()
	rawBodyDropped.WithLabelValues(string(kind), normalizeRawBodyMetricReason(reason)).Inc()
}

func recordRawBodySkipped(kind model.RawBodyCaptureKind, reason string) {
	ensureRawBodyMetrics()
	rawBodySkipped.WithLabelValues(string(kind), normalizeRawBodyMetricReason(reason)).Inc()
}

func recordRawBodyPayload(kind model.RawBodyCaptureKind, storage model.RawBodyStorage, bytes int) {
	ensureRawBodyMetrics()
	rawBodyPayload.WithLabelValues(string(kind), string(storage)).Add(float64(bytes))
}

func recordRawBodyExternalUpload(backend, status string) {
	ensureRawBodyMetrics()
	rawBodyExternal.WithLabelValues(normalizeRawBodyMetricLabel(backend), normalizeRawBodyMetricLabel(status)).Inc()
	incRawBodyUpload(status)
}

func normalizeRawBodyMetricReason(v string) string {
	return normalizeRawBodyMetricLabel(v)
}

func normalizeRawBodyMetricLabel(v string) string {
	v = strings.TrimSpace(strings.ToLower(v))
	if v == "" {
		return "unknown"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r
		case r >= '0' && r <= '9':
			return r
		case r == '_':
			return r
		default:
			return '_'
		}
	}, v)
}

func incRawBodyQueueDepth() {
	rawBodyQueueDepth.Add(1)
}

func decRawBodyQueueDepth() {
	for {
		cur := rawBodyQueueDepth.Load()
		if cur <= 0 {
			return
		}
		if rawBodyQueueDepth.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

func incRawBodyUploadDepth() {
	rawBodyUploadDepth.Add(1)
}

func decRawBodyUploadDepth() {
	for {
		cur := rawBodyUploadDepth.Load()
		if cur <= 0 {
			return
		}
		if rawBodyUploadDepth.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

func backendLabelForStore(store RawBodyStore) string {
	switch store.(type) {
	case *FileRawBodyStore:
		return "file"
	case *S3RawBodyStore:
		return "s3"
	case nil:
		return "unwired"
	default:
		return fmt.Sprintf("%T", store)
	}
}
