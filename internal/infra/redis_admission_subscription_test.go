package infra

import (
	"context"
	"testing"

	"github.com/redis/go-redis/v9"
)

func TestRelayAdmissionPubSubEvents_ForwardsPayloadAndReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := make(chan interface{}, 2)
	dst := make(chan AdmissionSubscriptionEvent, 2)
	go relayAdmissionPubSubEvents(ctx, src, dst, nil)

	src <- &redis.Message{Channel: "gw:admission:update", Payload: `{"type":"key_admission_update"}`}
	src <- &redis.Subscription{Kind: "subscribe", Channel: "gw:admission:update", Count: 1}
	close(src)

	first := <-dst
	second := <-dst
	if first.Payload != `{"type":"key_admission_update"}` || first.Reconnected {
		t.Fatalf("payload event=%+v", first)
	}
	if !second.Reconnected || second.Payload != "" {
		t.Fatalf("reconnect event=%+v", second)
	}
	if _, ok := <-dst; ok {
		t.Fatal("relay output must close when source closes")
	}
}
