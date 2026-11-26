package observe

import (
	"context"
	"fmt"

	"github.com/segmentio/kafka-go"
	"github.com/tokenplatform/gateway/internal/outbox"
)

// KafkaReplayer adapts KafkaEmitter to outbox.Replayer: given a raw
// payload + event kind, route it back to the matching topic's
// kafka.Writer. Used by the outbox worker when draining pending rows.
//
// The emitter already owns one writer per topic with the right
// durability config (acks=all, idempotent, etc.). Re-using those
// writers means replay traffic follows the exact same delivery
// guarantees as the live path — no parallel kafka.Writer pool to keep
// in sync.
type KafkaReplayer struct {
	emitter *KafkaEmitter
}

// NewKafkaReplayer wraps an existing KafkaEmitter. Returns nil when
// the emitter is nil so callers can short-circuit wiring on dev
// builds where Kafka isn't configured.
func NewKafkaReplayer(e *KafkaEmitter) *KafkaReplayer {
	if e == nil {
		return nil
	}
	return &KafkaReplayer{emitter: e}
}

// Replay implements outbox.Replayer. partitionKey is treated as the Kafka
// message key exactly as supplied by the outbox worker. Existing rows do not
// persist the original live-path tenant key, so replay must not try to
// reconstruct or silently re-key them.
func (r *KafkaReplayer) Replay(ctx context.Context, kind outbox.EventKind, partitionKey string, payload []byte) error {
	if r == nil || r.emitter == nil {
		return fmt.Errorf("kafka replayer not configured")
	}
	writer, topic := r.writerFor(kind)
	if writer == nil {
		return fmt.Errorf("no kafka writer for kind=%q", kind)
	}
	message := kafka.Message{
		Key:   []byte(partitionKey),
		Value: payload,
	}
	if kind == outbox.KindUsage {
		message = r.emitter.usageMessage([]byte(partitionKey), payload, false)
	}
	err := writer.WriteMessages(ctx, message)
	if err != nil {
		outbox.RecordKafkaSend(topic, "fail")
		return fmt.Errorf("kafka replay %s: %w", kind, err)
	}
	outbox.RecordKafkaSend(topic, "ok")
	return nil
}

func (r *KafkaReplayer) writerFor(kind outbox.EventKind) (messageWriter, string) {
	e := r.emitter
	// Audit Phase 7B (2026-05-24): KindError / KindProcess removed from
	// the replay matrix — those event types are retired. Lingering outbox
	// rows of those kinds (pre-upgrade leftovers) fall through the default
	// branch and are reported as "no kafka writer" by the worker, which
	// then dead-letters them.
	switch kind {
	case outbox.KindUsage:
		return e.usageWriter, e.usageTopic
	case outbox.KindRequest:
		w := e.requestWriter
		t := e.requestTopic
		if w == nil {
			w = e.usageWriter
			t = e.usageTopic
		}
		return w, t
	case outbox.KindOps:
		w := e.opsWriter
		t := e.opsTopic
		if w == nil {
			w = e.usageWriter
			t = e.usageTopic
		}
		return w, t
	case outbox.KindRawBody:
		w := e.rawBodyWriter
		t := e.rawBodyTopic
		if w == nil {
			w = e.usageWriter
			t = e.usageTopic
		}
		return w, t
	default:
		return nil, ""
	}
}

// Compile-time guard: KafkaReplayer must satisfy outbox.Replayer.
var _ outbox.Replayer = (*KafkaReplayer)(nil)
