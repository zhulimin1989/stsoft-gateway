package observe

import (
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

type sleepingEmitter struct {
	delay   time.Duration
	started chan struct{}
	once    sync.Once
}

func newSleepingEmitter(delay time.Duration) *sleepingEmitter {
	return &sleepingEmitter{
		delay:   delay,
		started: make(chan struct{}),
	}
}

func (e *sleepingEmitter) EmitUsage(_ *model.UsageEvent) {
	e.once.Do(func() { close(e.started) })
	time.Sleep(e.delay)
}

func (e *sleepingEmitter) EmitOps(_ *model.OpsEvent) {}

// BenchmarkBufferedEmitter_UsageOverflowBlocking measures the current handler-
// path cost when the primary ring is full and the overflow falls back to a
// synchronous inner.EmitUsage call. After the async-overflow optimization this
// same benchmark should collapse from ~delay/op to near-zero.
func BenchmarkBufferedEmitter_UsageOverflowBlocking(b *testing.B) {
	restore := muteBenchSlog()
	defer restore()
	for _, delay := range []time.Duration{time.Millisecond, 5 * time.Millisecond} {
		b.Run(delay.String(), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				inner := newSleepingEmitter(delay)
				emitter := NewBufferedEmitter(inner, 1)

				// Prime the drain goroutine so it blocks inside inner.EmitUsage,
				// then refill the one-slot channel. The next emit must take the
				// overflow fast path, which is synchronous in current main.
				emitter.EmitUsage(&model.UsageEvent{RequestID: "prime-1"})
				<-inner.started
				emitter.EmitUsage(&model.UsageEvent{RequestID: "prime-2"})

				b.StartTimer()
				emitter.EmitUsage(&model.UsageEvent{RequestID: fmt.Sprintf("overflow-%d", i)})
				b.StopTimer()

				emitter.Close()
			}
		})
	}
}

func muteBenchSlog() func() {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	return func() { slog.SetDefault(prev) }
}
