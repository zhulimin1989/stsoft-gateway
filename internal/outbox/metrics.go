package outbox

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// gw_outbox_inserts_total tracks L2 fallback frequency. Should be
	// near-zero in steady state; rising counter = Kafka degraded or slow.
	insertsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gw_outbox_inserts_total",
		Help: "Outbox INSERTs by event kind. Indicates L1 (Kafka) failures.",
	}, []string{"kind"})

	// gw_outbox_insert_failed_total tracks the "both L1 and L2 down"
	// frontier. The dropped event is logged with WARN but cannot be
	// retried — alert immediately on any non-zero delta.
	insertFailedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gw_outbox_insert_failed_total",
		Help: "Outbox INSERTs that themselves failed (both L1+L2 unhealthy). PAGE on delta > 0.",
	}, []string{"kind", "reason"})

	// gw_kafka_send_total tracks L1 send results so we can compute the
	// success ratio and correlate dips with outbox inserts.
	kafkaSendTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gw_kafka_send_total",
		Help: "Kafka WriteMessages results by topic and result label (ok/fail).",
	}, []string{"topic", "result"})

	// gw_outbox_replayed_total tracks worker re-delivery outcomes. The
	// fail bucket indicates rows that still can't reach Kafka — when
	// it climbs in lockstep with gw_outbox_inserts_total the worker
	// isn't making progress (broker is the culprit, not the worker).
	replayedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gw_outbox_replayed_total",
		Help: "Outbox rows the retry worker re-delivered, labelled by kind and result (ok/fail).",
	}, []string{"kind", "result"})

	// gw_outbox_dead_letter_total counts rows promoted to dead_letter
	// because their attempt budget ran out. Any non-zero delta is a
	// page-worthy event (the design doc spec).
	deadLetterTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gw_outbox_dead_letter_total",
		Help: "Outbox rows promoted to dead_letter (attempt budget exhausted). PAGE on delta > 0.",
	}, []string{"kind"})

	// gw_outbox_pending_total gauges the current pending backlog.
	pendingGauge = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gw_outbox_pending_total",
		Help: "Current count of pending gw_event_outbox rows (status='pending').",
	})

	// gw_outbox_dead_letter_pending exposes the dead-letter table
	// depth so dashboards show it alongside delivered/pending.
	deadLetterPendingGauge = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gw_outbox_dead_letter_pending",
		Help: "Current count of dead_letter gw_event_outbox rows awaiting operator replay.",
	})

	// gw_outbox_oldest_pending_age_seconds surfaces the worst-case
	// staleness. Combined with the pending gauge, alerting on this
	// crossing a threshold (e.g. 600s) catches "worker stalled" before
	// the row hits the dead-letter window.
	oldestPendingAgeGauge = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gw_outbox_oldest_pending_age_seconds",
		Help: "Age in seconds of the oldest pending row's scheduled retry. 0 when none pending.",
	})
)

// RecordInsert is the writer-side hook called after each L1 escalation.
// Exported so the future Worker (W3) can recycle the same counter when
// it requeues a row that succeeds on replay.
func RecordInsert(kind EventKind) {
	insertsTotal.WithLabelValues(string(kind)).Inc()
}

// RecordInsertFailed escalates a "L2 also dead" event. Reason is a
// short bucket (db_error / disabled / context_canceled) for alert
// drill-down.
func RecordInsertFailed(kind EventKind, reason string) {
	insertFailedTotal.WithLabelValues(string(kind), reason).Inc()
}

// RecordKafkaSend tags each WriteMessages call result. Called from
// observe.KafkaEmitter so the success ratio metric stays close to the
// outbox metric for SLO dashboards.
func RecordKafkaSend(topic, result string) {
	kafkaSendTotal.WithLabelValues(topic, result).Inc()
}

// RecordReplayed marks a worker re-delivery outcome.
func RecordReplayed(kind EventKind, result string) {
	replayedTotal.WithLabelValues(string(kind), result).Inc()
}

// RecordDeadLetter is fired when a row's attempt budget runs out.
func RecordDeadLetter(kind EventKind) {
	deadLetterTotal.WithLabelValues(string(kind)).Inc()
}

// SetPending updates the gauge of pending rows from the periodic
// metrics scan.
func SetPending(n int64) {
	pendingGauge.Set(float64(n))
}

// SetDeadLetterGauge updates the gauge of dead_letter rows from the
// periodic metrics scan.
func SetDeadLetterGauge(n int64) {
	deadLetterPendingGauge.Set(float64(n))
}

// SetOldestPendingAge updates the worst-case staleness gauge. Pass 0
// when the pending set is empty.
func SetOldestPendingAge(seconds float64) {
	if seconds < 0 {
		seconds = 0
	}
	oldestPendingAgeGauge.Set(seconds)
}
