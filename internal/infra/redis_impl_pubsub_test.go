package infra

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestRelayPubSubMessages_CancelWhileOutputBlocked(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	src := make(chan *redis.Message, 1)
	dst := make(chan string)
	src <- &redis.Message{Payload: "blocked"}
	var closed atomic.Bool
	done := make(chan struct{})

	go func() {
		defer close(done)
		relayPubSubMessages(ctx, src, dst, func() error {
			closed.Store(true)
			return nil
		})
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay did not exit after context cancellation while output send was blocked")
	}
	if !closed.Load() {
		t.Fatal("relay did not close pubsub on exit")
	}
}
