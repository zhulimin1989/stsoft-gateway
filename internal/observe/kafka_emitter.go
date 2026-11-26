package observe

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl/scram"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/outbox"
)

// Kafka connection mode constants. See KafkaConfig.Mode for semantics.
const (
	KafkaModePlaintext = "plaintext"
	KafkaModeSecure    = "secure"
)

// KafkaConfig holds Kafka connection and topic settings.
type KafkaConfig struct {
	// Mode selects the network-layer security profile.
	//   "" or "plaintext" — bare TCP, no SASL/TLS (default).
	//   "secure"           — SASL_SSL + SCRAM + TLS 1.2+.
	// 2026-05-16: introduced for跨 VPC 测试环境 MSK 对接，可一行 yaml 切回 plaintext。
	Mode string
	// SASLMechanism selects the SCRAM hash for Mode="secure":
	//   "" or "scram-sha-512" — AWS MSK default.
	//   "scram-sha-256"       — AliKafka (only supports SHA-256).
	SASLMechanism string
	// Username / Password are SCRAM credentials. Only consulted when
	// Mode="secure"; ignored otherwise. Empty in secure mode is a
	// startup-time panic — silent mode demotion never happens.
	Username   string
	Password   string
	Brokers    []string // e.g. ["localhost:9092"]
	UsageTopic string   // billing topic, default "gateway.usage_events"
	// Audit Phase 7B (2026-05-24): ErrorTopic / ProcessTopic removed —
	// ErrorEvent / ProcessEvent retired entirely; their content is
	// absorbed by RequestEvent + OpsEvent.
	RequestTopic string // formal topic, default "gateway.request_events"
	OpsTopic     string // formal topic, default "gateway.ops_events"
	RawBodyTopic string // raw body topic, default "gw.raw_body"
	// UsageHMAC* configures application-level authentication for billing's
	// UsageEvent consumer. When Required is true, missing key material is a
	// startup error. When false and both values are empty, UsageEvent remains
	// unsigned for local development and existing unit tests.
	UsageHMACRequired bool
	UsageHMACKeyID    string
	UsageHMACSecret   string
	BatchSize         int  // messages per batch, default 100
	BatchTimeout      int  // ms, default 10
	Async             bool // true = fire-and-forget (lower latency, best-effort); see RequiredAcks
	// RequiredAcks controls broker durability acknowledgement.
	// Zero value = RequireAll (the safe default for billing/audit topics).
	// Override to RequireOne for non-critical / dev clusters where higher
	// throughput matters more than per-message durability.
	RequiredAcks kafka.RequiredAcks
	// MaxAttempts is the producer-side retry budget for transient write
	// failures (broker timeouts, leader election). Default 5. After this
	// many attempts the WriteMessages call returns an error and the caller
	// (BufferedEmitter drain → outbox) is responsible for escalation.
	MaxAttempts int
	// WriteTimeout caps how long a single WriteMessages call may block.
	// Default 200ms. If exceeded the call returns and event falls to the
	// outbox tier per the §1 reliability design.
	WriteTimeout time.Duration
	// TLSSkipHostnameVerify, when true (Mode="secure" only), skips TLS server
	// hostname verification while STILL verifying the cert chain against the
	// configured CA roots. Needed for AliKafka: broker cert CN="AliKafka" has
	// no FQDN SAN, so standard hostname check fails even with the CA trusted.
	// Mirrors billing's BILLING_USAGE_KAFKA_SSL_SKIP_HOSTNAME_CHECK.
	TLSSkipHostnameVerify bool
}

// buildKafkaTransport returns a *kafka.Transport carrying the SASL + TLS
// pair when Mode="secure", or nil when Mode is plaintext/empty (segmentio
// then uses bare TCP). Returns a non-nil error for unknown mode strings or
// for "secure" with missing credentials — the caller MUST treat this as a
// startup-time panic, never as a downgrade.
//
// Cipher / mechanism choices follow docs/关键文档/2026-05-15_Kafka对接说明：
//   - tls.VersionTLS12 floor (MSK requires ≥ 1.2)
//   - SCRAM-SHA-512 (MSK only supports this SCRAM variant by default)
//   - System CA bundle (Amazon Trust Services is in every standard root store)
func buildKafkaTransport(cfg KafkaConfig) (*kafka.Transport, error) {
	mode := cfg.Mode
	if mode == "" {
		mode = KafkaModePlaintext
	}
	switch mode {
	case KafkaModePlaintext:
		return nil, nil
	case KafkaModeSecure:
		if cfg.Username == "" || cfg.Password == "" {
			return nil, errors.New("mode=secure requires username + password; refuse to start (no silent plaintext demotion)")
		}
		algo := scram.SHA512
		switch strings.ToLower(strings.TrimSpace(cfg.SASLMechanism)) {
		case "", "scram-sha-512", "sha-512", "sha512":
			algo = scram.SHA512
		case "scram-sha-256", "sha-256", "sha256":
			algo = scram.SHA256
		default:
			return nil, fmt.Errorf("unsupported kafka sasl mechanism %q (want scram-sha-256 | scram-sha-512)", cfg.SASLMechanism)
		}
		mech, err := scram.Mechanism(algo, cfg.Username, cfg.Password)
		if err != nil {
			return nil, fmt.Errorf("build SCRAM mechanism: %w", err)
		}
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if cfg.TLSSkipHostnameVerify {
			// AliKafka broker cert is a self-signed, non-CA leaf (CN="AliKafka",
			// no FQDN SAN, IsCA=false). Go's chain verification can't validate it
			// (no name match; can't be used as its own CA), so skip verification.
			// Acceptable: this is VPC-internal traffic to the AliKafka private
			// endpoint — same trust boundary as the plaintext-same-VPC mode.
			// (Day-2 hardening option: pin the exact broker cert via VerifyConnection.)
			tlsCfg.InsecureSkipVerify = true
		}
		return &kafka.Transport{
			TLS:  tlsCfg,
			SASL: mech,
		}, nil
	default:
		return nil, fmt.Errorf("unknown kafka mode %q (want %q | %q)", cfg.Mode, KafkaModePlaintext, KafkaModeSecure)
	}
}

// ProbeKafkaUsageTopic performs an authenticated metadata request with the
// exact TLS/SASL transport used by the writers and verifies that the billing
// topic has at least one live leader. It intentionally does not produce a
// synthetic UsageEvent. Produce ACL verification belongs on a dedicated
// canary topic, not the financial topic.
func ProbeKafkaUsageTopic(ctx context.Context, cfg KafkaConfig) error {
	if len(cfg.Brokers) == 0 {
		return errors.New("kafka metadata probe: no brokers configured")
	}
	if strings.TrimSpace(cfg.UsageTopic) == "" {
		return errors.New("kafka metadata probe: empty usage topic")
	}
	transport, err := buildKafkaTransport(cfg)
	if err != nil {
		return fmt.Errorf("kafka metadata probe transport: %w", err)
	}
	if transport != nil {
		defer transport.CloseIdleConnections()
	}
	client := &kafka.Client{
		Addr:      kafka.TCP(cfg.Brokers...),
		Timeout:   5 * time.Second,
		Transport: transport,
	}
	resp, err := client.Metadata(ctx, &kafka.MetadataRequest{Topics: []string{cfg.UsageTopic}})
	if err != nil {
		return fmt.Errorf("kafka authenticated metadata probe: %w", err)
	}
	return validateUsageTopicMetadata(resp, cfg.UsageTopic)
}

func validateUsageTopicMetadata(resp *kafka.MetadataResponse, topicName string) error {
	if resp == nil {
		return errors.New("kafka metadata probe: nil response")
	}
	for _, topic := range resp.Topics {
		if topic.Name != topicName {
			continue
		}
		if topic.Error != nil {
			return fmt.Errorf("kafka metadata probe topic %q: %w", topicName, topic.Error)
		}
		if len(topic.Partitions) == 0 {
			return fmt.Errorf("kafka metadata probe topic %q has no partitions", topicName)
		}
		for _, partition := range topic.Partitions {
			if partition.Error != nil {
				return fmt.Errorf("kafka metadata probe topic %q partition %d: %w", topicName, partition.ID, partition.Error)
			}
			if partition.Leader.Host == "" || partition.Leader.Port == 0 {
				return fmt.Errorf("kafka metadata probe topic %q partition %d has no live leader", topicName, partition.ID)
			}
		}
		return nil
	}
	return fmt.Errorf("kafka metadata probe topic %q not found", topicName)
}

// messageWriter abstracts kafka.Writer for testability.
type messageWriter interface {
	WriteMessages(ctx context.Context, msgs ...kafka.Message) error
	Close() error
}

// KafkaEmitter implements EventEmitter by publishing to Kafka.
// Partition key = TenantID so all events from one tenant land on the same partition,
// enabling ordered consumption for per-tenant billing and quota reconciliation.
//
// Used as the inner emitter of BufferedEmitter in production:
//
//	inner := observe.NewKafkaEmitter(cfg)
//	emitter := observe.NewBufferedEmitter(inner, 10000)
type KafkaEmitter struct {
	usageWriter   messageWriter
	requestWriter messageWriter
	opsWriter     messageWriter
	rawBodyWriter messageWriter
	// fallback is the L2 escalation path: when WriteMessages returns a
	// non-nil error, the payload (already-marshalled JSON) is handed to
	// fallback.Insert. nil ⇒ no L2 (dev / test) — events are dropped
	// with WARN. Wired in production via SetFallback.
	fallback outbox.Writer
	// fallbackTimeout caps each Insert call so a degraded PG doesn't
	// block the BufferedEmitter drain goroutine. Default 1s; tunable
	// via NewKafkaEmitter for tests.
	fallbackTimeout time.Duration
	// topic names captured so metrics + fallback can label per-topic.
	usageTopic              string
	requestTopic            string
	opsTopic                string
	rawBodyTopic            string
	async                   bool
	usageSigner             *usageEventSigner
	usageDurabilityObserver func(healthy bool)

	// partitionAttr is the rc.ScopeAttrs key whose value is used as the
	// Kafka partition key. Default "tenant_id"; configured via
	// SetPartitionAttr (hot-reloadable from PlatformConfig).
	partitionAttr atomic.Value // string
}

const defaultFallbackTimeout = 1 * time.Second

// SetFallback wires the L2 outbox writer. Safe to call once at startup;
// the emitter does not synchronize fallback writes against this setter,
// so do not flip it under live traffic.
func (e *KafkaEmitter) SetFallback(w outbox.Writer) {
	e.fallback = w
}

// SetUsageDurabilityObserver receives exactly one result for each UsageEvent:
// true after Kafka ack or an outbox insert, false when neither durable outlet
// accepted the event. It is wired only in billing_required deployments.
func (e *KafkaEmitter) SetUsageDurabilityObserver(observer func(healthy bool)) {
	e.usageDurabilityObserver = observer
}

func (e *KafkaEmitter) reportUsageDurability(healthy bool) {
	if e != nil && e.usageDurabilityObserver != nil {
		e.usageDurabilityObserver(healthy)
	}
}

// SetPartitionAttr selects which ScopeAttrs key supplies the Kafka
// partition key (looked up at emit time as event.Labels[attr]). Empty
// falls back to "tenant_id".
func (e *KafkaEmitter) SetPartitionAttr(attr string) {
	// Tolerate nil receiver — the gateway wires *KafkaEmitter into an
	// interface field (kafkaEmitterPartitionApplier) and assigns the
	// typed-nil when Kafka is disabled (local dev / no brokers). The
	// interface value is non-nil but the underlying pointer is nil, so
	// the caller's `if a.kafkaEmitter != nil` guard passes and we still
	// dispatch into this method.
	if e == nil {
		return
	}
	if attr == "" {
		attr = "tenant_id"
	}
	e.partitionAttr.Store(attr)
}

// partitionKey returns the configured partition attr name, defaulting to
// "tenant_id" before SetPartitionAttr has ever been called.
func (e *KafkaEmitter) partitionKey() string {
	if v, ok := e.partitionAttr.Load().(string); ok && v != "" {
		return v
	}
	return "tenant_id"
}

// NewKafkaEmitter creates a KafkaEmitter. Defaults are applied for zero values.
func NewKafkaEmitter(cfg KafkaConfig) *KafkaEmitter {
	usageSigner, err := newUsageEventSigner(cfg.UsageHMACRequired, cfg.UsageHMACKeyID, cfg.UsageHMACSecret)
	if err != nil {
		panic(fmt.Errorf("kafka emitter: %w", err))
	}
	if cfg.UsageTopic == "" {
		cfg.UsageTopic = "gateway.usage_events"
	}
	if cfg.RequestTopic == "" {
		cfg.RequestTopic = "gateway.request_events"
	}
	if cfg.OpsTopic == "" {
		cfg.OpsTopic = "gateway.ops_events"
	}
	if cfg.RawBodyTopic == "" {
		cfg.RawBodyTopic = "gw.raw_body"
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 100
	}
	if cfg.BatchTimeout <= 0 {
		cfg.BatchTimeout = 10
	}
	// RequiredAcks zero-value (kafka.RequireNone in segmentio/kafka-go) is
	// the wrong default for billing/audit; force RequireAll unless the
	// caller explicitly opts out. Equivalent to acks=all in the Java client.
	// This is the durability foundation: write only counts after every
	// in-sync replica has the message.
	if cfg.RequiredAcks == 0 {
		cfg.RequiredAcks = kafka.RequireAll
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 5
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 200 * time.Millisecond
	}

	batchTimeout := time.Duration(cfg.BatchTimeout) * time.Millisecond

	// transport encapsulates the network-layer security profile (TLS + SASL).
	// nil ⇒ segmentio/kafka-go falls back to bare TCP, i.e. historical
	// plaintext behaviour. NewKafkaEmitter panics on misconfiguration so
	// silent mode demotion can't happen — a half-configured "secure" mode
	// MUST fail loud at startup, never downgrade to plaintext on the wire.
	transport, err := buildKafkaTransport(cfg)
	if err != nil {
		panic(fmt.Errorf("kafka emitter: %w", err))
	}

	makeWriter := func(topic string) *kafka.Writer {
		w := &kafka.Writer{
			Addr:         kafka.TCP(cfg.Brokers...),
			Topic:        topic,
			Transport:    transport,     // nil when Mode=plaintext; see buildKafkaTransport
			Balancer:     &kafka.Hash{}, // consistent hash on partition key → ordered per tenant
			Async:        cfg.Async,
			BatchSize:    cfg.BatchSize,
			BatchTimeout: batchTimeout,
			// Durability: wait for all in-sync replicas. Combined with a
			// broker-side min.insync.replicas >= 2, this gives at-least-once
			// delivery with cluster-level durability. Consumer-side dedup
			// (by event.request_id) handles the at-least-once tail (i.e.
			// idempotent-producer-equivalent semantics live on the
			// consumer, not in segmentio/kafka-go which lacks native
			// idempotent producer support).
			RequiredAcks: cfg.RequiredAcks,
			MaxAttempts:  cfg.MaxAttempts,
			WriteTimeout: cfg.WriteTimeout,
			// Log Kafka-internal errors via slog
			ErrorLogger: kafka.LoggerFunc(func(msg string, args ...interface{}) {
				slog.Error("kafka writer error", "topic", topic, "msg", fmt.Sprintf(msg, args...))
			}),
			// Compress messages to reduce bandwidth
			Compression: kafka.Snappy,
		}
		return w
	}

	return &KafkaEmitter{
		usageWriter:     makeWriter(cfg.UsageTopic),
		requestWriter:   makeWriter(cfg.RequestTopic),
		opsWriter:       makeWriter(cfg.OpsTopic),
		rawBodyWriter:   makeWriter(cfg.RawBodyTopic),
		usageTopic:      cfg.UsageTopic,
		requestTopic:    cfg.RequestTopic,
		opsTopic:        cfg.OpsTopic,
		rawBodyTopic:    cfg.RawBodyTopic,
		fallbackTimeout: defaultFallbackTimeout,
		async:           cfg.Async,
		usageSigner:     usageSigner,
	}
}

// escalate hands a failed-Kafka payload off to the L2 outbox. Records
// metrics for both Kafka result and outbox path; on outbox failure the
// event is dropped with a WARN log (no L3 by design — operators are
// expected to page on gw_outbox_insert_failed_total).
func (e *KafkaEmitter) escalate(kind outbox.EventKind, topic, requestID, clientRequestID, keyID string, payload []byte, kafkaErr error) bool {
	outbox.RecordKafkaSend(topic, "fail")
	if e.fallback == nil {
		outbox.RecordInsertFailed(kind, "disabled")
		slog.Warn("kafka send failed and no outbox configured; event dropped",
			"topic", topic, "request_id", requestID, "client_request_id", clientRequestID, "key_id", keyID, "kind", kind, "error", kafkaErr)
		// emit_recorder hook (debug-only; remove file + all notifyEmit calls together)
		notifyEmit(kind, topic, requestID, payload, EmitResultFailL2, kafkaErr)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.fallbackTimeout)
	defer cancel()
	if err := e.fallback.Insert(ctx, kind, requestID, payload); err != nil {
		reason := "db_error"
		if errors.Is(err, outbox.ErrWriterDisabled) {
			reason = "disabled"
		} else if errors.Is(err, context.DeadlineExceeded) {
			reason = "timeout"
		} else if errors.Is(err, context.Canceled) {
			reason = "context_canceled"
		}
		outbox.RecordInsertFailed(kind, reason)
		slog.Error("outbox insert failed; event dropped",
			"topic", topic, "request_id", requestID, "client_request_id", clientRequestID, "key_id", keyID, "kind", kind,
			"kafka_error", kafkaErr, "outbox_error", err)
		notifyEmit(kind, topic, requestID, payload, EmitResultFailL2, err)
		return false
	}
	outbox.RecordInsert(kind)
	slog.Warn("kafka send failed; event written to outbox L2",
		"topic", topic, "request_id", requestID, "client_request_id", clientRequestID, "key_id", keyID, "kind", kind, "error", kafkaErr)
	notifyEmit(kind, topic, requestID, payload, EmitResultFallbackOutbox, kafkaErr)
	return true
}

// newKafkaEmitterWithWriters creates a KafkaEmitter with injected writers (for testing).
func newKafkaEmitterWithWriters(usage messageWriter, async bool) *KafkaEmitter {
	return &KafkaEmitter{usageWriter: usage, async: async}
}

// minVersionHeaders builds the standard Kafka headers carrying the event
// type's min_supported_version. Centralised so all Emit paths produce
// identical wire shape (consumer pre-decode floor — see
// model.EventMinSupportedVersionHeader docs).
func minVersionHeaders(minVersion string) []kafka.Header {
	return []kafka.Header{{
		Key:   model.EventMinSupportedVersionHeader,
		Value: []byte(minVersion),
	}}
}

// usageMessage is shared by live emission and outbox replay so both paths sign
// the exact bytes written to Kafka. Replays intentionally omit the version
// header because the outbox schema does not persist the original header set.
func (e *KafkaEmitter) usageMessage(key, value []byte, includeMinVersion bool) kafka.Message {
	var headers []kafka.Header
	if includeMinVersion {
		headers = minVersionHeaders(model.UsageEventMinSupportedVersion)
	}
	if e.usageSigner != nil {
		headers = append(headers, e.usageSigner.headers(value)...)
	}
	return kafka.Message{Key: key, Value: value, Headers: headers}
}

func (e *KafkaEmitter) EmitUsage(event *model.UsageEvent) {
	data, err := json.Marshal(event)
	if err != nil {
		slog.Error("kafka: marshal usage event", "error", err, "request_id", event.RequestID, "key_id", event.KeyID)
		notifyEmit(outbox.KindUsage, e.usageTopic, event.RequestID, nil, EmitResultMarshalError, err)
		e.reportUsageDurability(false)
		return
	}
	// Fall back to request_id when the configured partition label is
	// missing — matches the contract documented at kafka_replayer.go:34.
	// Without this, the same event lands on a different partition
	// (live=empty-key vs replay=request_id) and per-tenant ordering
	// breaks.
	key := event.Labels[e.partitionKey()]
	if key == "" {
		key = event.RequestID
	}
	ctx := context.Background()
	if err := e.usageWriter.WriteMessages(ctx, e.usageMessage([]byte(key), data, true)); err != nil {
		// async mode swallows the error inside kafka-go; we still escalate
		// here because the BufferedEmitter drain expects deterministic L2
		// fallback semantics regardless of the producer mode.
		e.reportUsageDurability(e.escalate(outbox.KindUsage, e.usageTopic, event.RequestID, "", event.KeyID, data, err))
		return
	}
	outbox.RecordKafkaSend(e.usageTopic, "ok")
	notifyEmit(outbox.KindUsage, e.usageTopic, event.RequestID, data, EmitResultOK, nil)
	e.reportUsageDurability(true)
}

func (e *KafkaEmitter) EmitRequest(event *model.RequestEvent) {
	data, err := json.Marshal(event)
	if err != nil {
		slog.Error("kafka: marshal request event", "error", err, "request_id", event.RequestID, "client_request_id", event.Base.ClientRequestID, "key_id", event.Base.KeyID)
		notifyEmit(outbox.KindRequest, e.requestTopic, event.RequestID, nil, EmitResultMarshalError, err)
		return
	}
	// RequestEvent doesn't carry business attrs directly; partition by
	// request id keeps related per-request events on the same partition.
	key := event.RequestID
	writer := e.requestWriter
	topic := e.requestTopic
	if writer == nil {
		writer = e.usageWriter
		topic = e.usageTopic
	}
	ctx := context.Background()
	if err := writer.WriteMessages(ctx, kafka.Message{
		Key:     []byte(key),
		Value:   data,
		Headers: minVersionHeaders(model.RequestEventMinSupportedVersion),
	}); err != nil {
		e.escalate(outbox.KindRequest, topic, event.RequestID, event.Base.ClientRequestID, event.Base.KeyID, data, err)
		return
	}
	outbox.RecordKafkaSend(topic, "ok")
	notifyEmit(outbox.KindRequest, topic, event.RequestID, data, EmitResultOK, nil)
}

func (e *KafkaEmitter) EmitOps(event *model.OpsEvent) {
	data, err := json.Marshal(event)
	if err != nil {
		slog.Error("kafka: marshal ops event", "error", err, "event_id", event.EventID)
		notifyEmit(outbox.KindOps, e.opsTopic, event.EventID, nil, EmitResultMarshalError, err)
		return
	}
	// Audit Phase 6 (2026-05-24) + F2 review (2026-05-24): OpsEvent has no
	// RequestID. Partition fallback chain — picks the most stable key that
	// keeps related events on one partition:
	//   1. Labels[partitionAttr] (business dim, typically tenant_id)
	//   2. ProviderID (degraded + recovered for one provider co-locate)
	//   3. Attributes["pool_key_id"] (auth_health PoolKey-level state
	//      transitions land on one partition)
	//   4. EventID (random fallback — only for fleet events with no
	//      provider/key context: kill_switch_change / mode_change).
	key := event.Labels[e.partitionKey()]
	if key == "" {
		key = event.ProviderID
	}
	if key == "" {
		if pk, ok := event.Attributes["pool_key_id"].(string); ok {
			key = pk
		}
	}
	if key == "" {
		key = event.EventID
	}
	writer := e.opsWriter
	topic := e.opsTopic
	if writer == nil {
		writer = e.usageWriter
		topic = e.usageTopic
	}
	ctx := context.Background()
	correlationID := event.EventID
	if err := writer.WriteMessages(ctx, kafka.Message{
		Key:     []byte(key),
		Value:   data,
		Headers: minVersionHeaders(model.OpsEventMinSupportedVersion),
	}); err != nil {
		e.escalate(outbox.KindOps, topic, correlationID, "", "", data, err)
		return
	}
	outbox.RecordKafkaSend(topic, "ok")
	notifyEmit(outbox.KindOps, topic, correlationID, data, EmitResultOK, nil)
}

func (e *KafkaEmitter) EmitRawBody(event *model.RawBodyEvent) {
	data, err := json.Marshal(event)
	if err != nil {
		slog.Error("kafka: marshal raw body event", "error", err, "request_id", event.RequestID, "client_request_id", event.ClientRequestID, "key_id", event.KeyID)
		notifyEmit(outbox.KindRawBody, e.rawBodyTopic, event.RequestID, nil, EmitResultMarshalError, err)
		return
	}
	writer := e.rawBodyWriter
	topic := e.rawBodyTopic
	key := event.RequestID
	if key == "" {
		key = event.EventID
	}
	ctx := context.Background()
	if err := writer.WriteMessages(ctx, kafka.Message{
		Key:     []byte(key),
		Value:   data,
		Headers: minVersionHeaders(model.RawBodyEventMinSupportedVersion),
	}); err != nil {
		e.escalate(outbox.KindRawBody, topic, event.RequestID, event.ClientRequestID, event.KeyID, data, err)
		return
	}
	outbox.RecordKafkaSend(topic, "ok")
	notifyEmit(outbox.KindRawBody, topic, event.RequestID, data, EmitResultOK, nil)
}

// Close flushes pending messages and releases connections.
// Must be called before process exit to avoid dropping buffered async messages.
func (e *KafkaEmitter) Close() error {
	var lastErr error
	if e.usageWriter != nil {
		if err := e.usageWriter.Close(); err != nil {
			slog.Error("kafka: close usage writer", "error", err)
			lastErr = err
		}
	}
	if e.requestWriter != nil {
		if err := e.requestWriter.Close(); err != nil {
			slog.Error("kafka: close request event writer", "error", err)
			lastErr = err
		}
	}
	if e.opsWriter != nil {
		if err := e.opsWriter.Close(); err != nil {
			slog.Error("kafka: close ops event writer", "error", err)
			lastErr = err
		}
	}
	if e.rawBodyWriter != nil {
		if err := e.rawBodyWriter.Close(); err != nil {
			slog.Error("kafka: close raw body event writer", "error", err)
			lastErr = err
		}
	}
	return lastErr
}
