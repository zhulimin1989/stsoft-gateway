package configsync

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// UpdateMessage is the control-plane Pub/Sub payload for config updates.
// It intentionally mirrors runtime.UpdateMessage so the gateway subscriber
// can decode messages from either control-plane or tests without a package cycle.
type UpdateMessage struct {
	Type       string `json:"type"`
	ModelID    string `json:"model_id,omitempty"`
	ProductID  string `json:"product_id,omitempty"`
	ProviderID string `json:"provider_id,omitempty"`
	PoolField  string `json:"pool_field,omitempty"`
	KeyHash    string `json:"key_hash,omitempty"`
	KeyID      string `json:"key_id,omitempty"` // publisher V2 keypool_entry_* messages
	Revision   int64  `json:"revision,omitempty"`
}

type ConfigDomain string

const (
	DomainTopology   ConfigDomain = "topology"
	DomainCredential ConfigDomain = "credential"
	DomainPlatform   ConfigDomain = "platform"
	DomainSecurity   ConfigDomain = "security"
)

type publisherRedis interface {
	HSet(ctx context.Context, key string, field string, value string) error
	HDel(ctx context.Context, key string, field string) error
	Set(ctx context.Context, key string, value string, ttlSeconds int) error
	Incr(ctx context.Context, key string) (int64, error)
	Publish(ctx context.Context, channel string, message string) error
}

type MutationWriter interface {
	HSet(ctx context.Context, key string, field string, value string) error
	HDel(ctx context.Context, key string, field string) error
	Set(ctx context.Context, key string, value string, ttlSeconds int) error
}

type ConfigPublisher struct {
	redis publisherRedis
}

func NewConfigPublisher(redis publisherRedis) *ConfigPublisher {
	return &ConfigPublisher{redis: redis}
}

func NewGoRedisConfigPublisher(client redis.UniversalClient) *ConfigPublisher {
	return NewConfigPublisher(goRedisPublisherAdapter{client: client})
}

func (p *ConfigPublisher) CommitTopologyUpdate(ctx context.Context, msg UpdateMessage, mutate func(context.Context, MutationWriter) error) (int64, error) {
	return p.commitDomainUpdate(ctx, DomainTopology, ChannelConfigUpdate, msg, mutate)
}

func (p *ConfigPublisher) CommitCredentialUpdate(ctx context.Context, msg UpdateMessage, mutate func(context.Context, MutationWriter) error) (int64, error) {
	return p.commitDomainUpdate(ctx, DomainCredential, ChannelConfigUpdate, msg, mutate)
}

func (p *ConfigPublisher) CommitPlatformUpdate(ctx context.Context, msg UpdateMessage, mutate func(context.Context, MutationWriter) error) (int64, error) {
	return p.commitDomainUpdate(ctx, DomainPlatform, ChannelConfigUpdate, msg, mutate)
}

func (p *ConfigPublisher) CommitSecurityUpdate(ctx context.Context, msg UpdateMessage, mutate func(context.Context, MutationWriter) error) (int64, error) {
	return p.commitDomainUpdate(ctx, DomainSecurity, ChannelSecurityUpdate, msg, mutate)
}

func (p *ConfigPublisher) PublishConfigEvent(ctx context.Context, msg UpdateMessage) error {
	return p.publish(ctx, ChannelConfigUpdate, msg)
}

func (p *ConfigPublisher) PublishSecurityEvent(ctx context.Context, msg UpdateMessage) error {
	return p.publish(ctx, ChannelSecurityUpdate, msg)
}

func (p *ConfigPublisher) PublishFullReload(ctx context.Context, domains ...ConfigDomain) error {
	if p == nil || p.redis == nil {
		return fmt.Errorf("config publisher redis is nil")
	}
	seen := map[ConfigDomain]struct{}{}
	for _, domain := range domains {
		if _, ok := seen[domain]; ok {
			continue
		}
		seen[domain] = struct{}{}
		if _, err := p.redis.Incr(ctx, revisionKeyForDomain(domain)); err != nil {
			return err
		}
	}
	return p.publish(ctx, ChannelConfigUpdate, UpdateMessage{Type: "full_reload"})
}

func (p *ConfigPublisher) commitDomainUpdate(
	ctx context.Context,
	domain ConfigDomain,
	channel string,
	msg UpdateMessage,
	mutate func(context.Context, MutationWriter) error,
) (int64, error) {
	if p == nil || p.redis == nil {
		return 0, fmt.Errorf("config publisher redis is nil")
	}
	if mutate != nil {
		if err := mutate(ctx, p.redis); err != nil {
			return 0, err
		}
	}
	revision, err := p.redis.Incr(ctx, revisionKeyForDomain(domain))
	if err != nil {
		return 0, err
	}
	msg.Revision = revision
	if err := p.publish(ctx, channel, msg); err != nil {
		return 0, err
	}
	return revision, nil
}

func (p *ConfigPublisher) publish(ctx context.Context, channel string, msg UpdateMessage) error {
	if p == nil || p.redis == nil {
		return fmt.Errorf("config publisher redis is nil")
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return p.redis.Publish(ctx, channel, string(body))
}

func revisionKeyForDomain(domain ConfigDomain) string {
	switch domain {
	case DomainTopology:
		return KeyTopologyRevision
	case DomainCredential:
		return KeyCredentialRevision
	case DomainPlatform:
		return KeyPlatformRevision
	case DomainSecurity:
		return KeySecurityRevision
	default:
		return ""
	}
}

type goRedisPublisherAdapter struct {
	client redis.UniversalClient
}

func (a goRedisPublisherAdapter) HSet(ctx context.Context, key string, field string, value string) error {
	return a.client.HSet(ctx, key, field, value).Err()
}

func (a goRedisPublisherAdapter) HDel(ctx context.Context, key string, field string) error {
	return a.client.HDel(ctx, key, field).Err()
}

func (a goRedisPublisherAdapter) Set(ctx context.Context, key string, value string, ttlSeconds int) error {
	return a.client.Set(ctx, key, value, publisherSetTTL(ttlSeconds)).Err()
}

// publisherSetTTL converts the MutationWriter.Set ttlSeconds parameter
// to the time.Duration go-redis expects. Semantics deliberately mirror
// internal/infra/redis_impl.go:229-237 GoRedisClient.Set so callers
// don't have to track two adapter conventions:
//
//	ttlSeconds <= 0  →  0  (no expiration)
//	ttlSeconds  > 0  →  ttlSeconds seconds
//
// P0-9 (2026-05-22): the original Set implementation hardcoded the TTL
// to 0 regardless of ttlSeconds, making the parameter a silent no-op.
// Cross-repo audit (publisher subagent 2026-05-22) confirmed both
// gateway and publisher currently have 0 callers passing a non-zero
// ttlSeconds, so this is a preventive fix — without it any future
// caller (e.g. publisher repo's PublishPlatformConfig adding TTL) would
// hit the same silent drop.
func publisherSetTTL(ttlSeconds int) time.Duration {
	if ttlSeconds > 0 {
		return time.Duration(ttlSeconds) * time.Second
	}
	return 0
}

func (a goRedisPublisherAdapter) Incr(ctx context.Context, key string) (int64, error) {
	return a.client.Incr(ctx, key).Result()
}

func (a goRedisPublisherAdapter) Publish(ctx context.Context, channel string, message string) error {
	return a.client.Publish(ctx, channel, message).Err()
}
