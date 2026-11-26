-- gw_event_outbox: L2 fallback for the gateway event pipeline.
--
-- Lifecycle: KafkaEmitter.WriteMessages err -> INSERT pending row here.
-- A background worker (internal/outbox.Worker) periodically claims due
-- rows with `FOR UPDATE SKIP LOCKED`, re-emits to Kafka, and on success
-- marks `delivered`. After the configured retry budget is exhausted the
-- row is parked as `dead_letter` and surfaced via Prometheus + alert.
--
-- See docs/2026-05-14-gateway-event-reliability-and-dr-design.md §1.2.
--
-- No FKs, no triggers — keeps the failure domain self-contained.

CREATE TABLE IF NOT EXISTS gw_event_outbox (
    id              BIGSERIAL PRIMARY KEY,
    request_id      VARCHAR(64) NOT NULL,
    event_type      VARCHAR(32) NOT NULL,
    payload         JSONB       NOT NULL,
    status          VARCHAR(16) NOT NULL DEFAULT 'pending',
    attempt_count   INT         NOT NULL DEFAULT 0,
    last_error      TEXT,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at    TIMESTAMPTZ,
    CONSTRAINT gw_event_outbox_status_check
        CHECK (status IN ('pending', 'delivered', 'dead_letter'))
);

-- Worker claim path: SELECT ... WHERE status='pending' AND next_attempt_at <= now()
-- ORDER BY next_attempt_at FOR UPDATE SKIP LOCKED LIMIT N.
CREATE INDEX IF NOT EXISTS idx_gw_event_outbox_due
    ON gw_event_outbox (status, next_attempt_at)
    WHERE status = 'pending';

-- Operator lookup by request_id (dead-letter triage, debug).
CREATE INDEX IF NOT EXISTS idx_gw_event_outbox_request
    ON gw_event_outbox (request_id);

-- Dead-letter triage by recency.
CREATE INDEX IF NOT EXISTS idx_gw_event_outbox_dead_letter
    ON gw_event_outbox (status, created_at)
    WHERE status = 'dead_letter';
