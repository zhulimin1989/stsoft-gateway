package runtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

// ChannelAdmissionUpdate is the Publisher -> Gateway cache-invalidation
// channel. Redis remains the decision source of truth; messages on this
// channel never directly grant or revoke access.
const ChannelAdmissionUpdate = "gw:admission:update"

const (
	admissionUpdateTypeKey      = "key_admission_update"
	admissionUpdateTypeSnapshot = "admission_snapshot_replaced"
)

// AdmissionCacheInvalidator is intentionally tiny so the admission hot path
// does not become another branch of the already broad ConfigSubscriber.
type AdmissionCacheInvalidator interface {
	Invalidate(keyID string)
	InvalidateAll()
}

// AdmissionUpdateMessage is the additive notification contract shared with
// Publisher. Allowed is retained for diagnostics only: the subscriber always
// invalidates and BalanceGate re-reads Publisher's atomic Redis projection.
type AdmissionUpdateMessage struct {
	Type            string `json:"type"`
	KeyID           string `json:"key_id,omitempty"`
	DecisionVersion int64  `json:"decision_version"`
	Allowed         *bool  `json:"allowed,omitempty"`
}

// AdmissionSubscriber owns only balance-decision cache freshness. Financial
// state, versions, and allow/deny decisions remain owned by Billing/Publisher.
type AdmissionSubscriber struct {
	redis       infra.RedisClient
	invalidator AdmissionCacheInvalidator
	wg          sync.WaitGroup
	startOnce   sync.Once
}

func NewAdmissionSubscriber(redis infra.RedisClient, invalidator AdmissionCacheInvalidator) *AdmissionSubscriber {
	return &AdmissionSubscriber{redis: redis, invalidator: invalidator}
}

func (s *AdmissionSubscriber) Start(ctx context.Context) {
	if s == nil || s.redis == nil || s.invalidator == nil {
		return
	}
	s.startOnce.Do(func() {
		s.wg.Add(1)
		go s.run(ctx)
	})
}

func (s *AdmissionSubscriber) Wait() {
	if s == nil {
		return
	}
	s.wg.Wait()
}

func (s *AdmissionSubscriber) run(ctx context.Context) {
	defer s.wg.Done()
	const maxBackoff = 60 * time.Second
	backoff := time.Second

	for ctx.Err() == nil {
		updates, err := s.subscribe(ctx)
		if err != nil {
			slog.Error("failed to subscribe admission updates; retrying",
				"channel", ChannelAdmissionUpdate, "backoff", backoff, "error", err)
			if !waitAdmissionBackoff(ctx, backoff) {
				return
			}
			if backoff < maxBackoff {
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
			continue
		}

		backoff = time.Second
		// Pub/Sub is lossy while disconnected. Purging on every successful
		// (re)subscribe forces the next request to recover from Redis truth.
		s.invalidator.InvalidateAll()
		slog.Info("subscribed to admission updates", "channel", ChannelAdmissionUpdate)

		disconnected := false
		for !disconnected {
			select {
			case <-ctx.Done():
				return
			case update, ok := <-updates:
				if !ok {
					slog.Warn("admission update channel closed; reconnecting", "channel", ChannelAdmissionUpdate)
					disconnected = true
					continue
				}
				if update.Reconnected {
					// go-redis transparently re-subscribed after a connection gap.
					// Pub/Sub offers no replay, so discard every cached decision.
					s.invalidator.InvalidateAll()
					slog.Warn("admission subscription reconnected; purged cache",
						"channel", ChannelAdmissionUpdate)
					continue
				}
				s.handle(update.Payload)
			}
		}
	}
}

func (s *AdmissionSubscriber) subscribe(ctx context.Context) (<-chan infra.AdmissionSubscriptionEvent, error) {
	if source, ok := s.redis.(infra.AdmissionSubscriptionSource); ok {
		return source.SubscribeAdmission(ctx, ChannelAdmissionUpdate)
	}
	legacy, err := s.redis.Subscribe(ctx, ChannelAdmissionUpdate)
	if err != nil {
		return nil, err
	}
	updates := make(chan infra.AdmissionSubscriptionEvent, 100)
	go func() {
		defer close(updates)
		for {
			select {
			case <-ctx.Done():
				return
			case payload, ok := <-legacy:
				if !ok {
					return
				}
				select {
				case updates <- infra.AdmissionSubscriptionEvent{Payload: payload}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return updates, nil
}

func (s *AdmissionSubscriber) handle(payload string) {
	if s == nil || s.invalidator == nil {
		return
	}
	var msg AdmissionUpdateMessage
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		slog.Warn("invalid admission update message", "error", err)
		return
	}
	if msg.DecisionVersion <= 0 {
		// Publisher versions that predate the revision field decode as zero.
		// This message never supplies the decision itself, so invalidating is
		// safe: BalanceGate will still re-read the authoritative Redis hash.
		slog.Warn("legacy admission update missing positive decision version; invalidating from Redis truth",
			"type", msg.Type, "key_id", msg.KeyID)
	}

	switch msg.Type {
	case admissionUpdateTypeKey:
		keyID := strings.TrimSpace(msg.KeyID)
		if keyID == "" {
			slog.Warn("key admission update missing key_id", "decision_version", msg.DecisionVersion)
			return
		}
		// Do not trust msg.Allowed here. Publisher first commits the versioned
		// Redis decision atomically and only then publishes this hint.
		s.invalidator.Invalidate(keyID)
	case admissionUpdateTypeSnapshot:
		s.invalidator.InvalidateAll()
	default:
		slog.Warn("unknown admission update type", "type", msg.Type, "decision_version", msg.DecisionVersion)
	}
}

func waitAdmissionBackoff(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
