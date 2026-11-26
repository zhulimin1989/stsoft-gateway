package model

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	CredentialSourceKeyPool             = "keypool"
	CredentialSourceDedicatedUpstream   = "dedicated_upstream"
	CredentialSourceProviderEntitlement = "provider_entitlement"

	DedicatedUpstreamStatusActive   = "active"
	DedicatedUpstreamStatusInactive = "inactive"
	DedicatedUpstreamStatusExpired  = "expired"

	// Dedicated endpoint protocol strategies are the ADR-0014 explicit
	// channels. Legacy migration values ("auto", "passthrough_only") were
	// retired after production keymeta was verified to carry only explicit
	// channels (2026-06-30 gw:keymeta scan); Validate fails closed on
	// anything else, including empty.
	DedicatedProtocolStrategyPassthrough     = "passthrough"
	DedicatedProtocolStrategyResponsesToChat = "responses_to_chat"
	DedicatedProtocolStrategyAnthropicToChat = "anthropic_to_chat"
)

var (
	TestDedicatedCacheTTL         = 10 * time.Minute
	TestDedicatedNegativeCacheTTL = 10 * time.Second
)

type DedicatedUpstreamCredential struct {
	UpstreamKeyID          string                      `json:"upstream_key_id"`
	ProviderAccountRef     string                      `json:"provider_account_ref,omitempty"`
	Ciphertext             string                      `json:"ciphertext"`
	CiphertextVersion      int64                       `json:"ciphertext_version"`
	CiphertextSHA256       string                      `json:"ciphertext_sha256"`
	KMSKeyID               string                      `json:"kms_key_id"`
	Status                 string                      `json:"status"`
	ExpiresAt              int64                       `json:"expires_at"`
	UpdatedAt              string                      `json:"updated_at"`
	FallbackAllowed        bool                        `json:"fallback_allowed"`
	FallbackAllowedPresent bool                        `json:"-"`
	Endpoints              []DedicatedUpstreamEndpoint `json:"endpoints"`
}

type DedicatedUpstreamEndpoint struct {
	ClientProtocol   string `json:"client_protocol"`
	ProviderID       string `json:"provider_id"`
	ProtocolStrategy string `json:"protocol_strategy,omitempty"`
}

func (c *DedicatedUpstreamCredential) UnmarshalJSON(data []byte) error {
	type alias DedicatedUpstreamCredential
	var aux alias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	aux.FallbackAllowedPresent = raw["fallback_allowed"] != nil
	*c = DedicatedUpstreamCredential(aux)
	return nil
}

func (c *DedicatedUpstreamCredential) Clone() *DedicatedUpstreamCredential {
	if c == nil {
		return nil
	}
	cp := *c
	if c.Endpoints != nil {
		cp.Endpoints = append([]DedicatedUpstreamEndpoint(nil), c.Endpoints...)
	}
	return &cp
}

func (c *DedicatedUpstreamCredential) Validate(now time.Time) error {
	if c == nil {
		return errors.New("dedicated upstream credential missing")
	}
	if strings.TrimSpace(c.UpstreamKeyID) == "" {
		return errors.New("dedicated upstream upstream_key_id missing")
	}
	if !IsValidProviderAccountRef(c.ProviderAccountRef) {
		return errors.New("dedicated upstream provider_account_ref has invalid opaque identifier syntax")
	}
	if c.ProviderAccountRef != "" &&
		(c.ProviderAccountRef == c.UpstreamKeyID || c.ProviderAccountRef == c.Ciphertext) {
		return errors.New("dedicated upstream provider_account_ref conflicts with credential identity")
	}
	if strings.TrimSpace(c.Ciphertext) == "" {
		return errors.New("dedicated upstream ciphertext missing")
	}
	if !strings.HasPrefix(strings.TrimSpace(c.Ciphertext), "kms:") {
		return errors.New("dedicated upstream ciphertext must use kms: prefix")
	}
	if c.CiphertextVersion <= 0 {
		return errors.New("dedicated upstream ciphertext_version missing")
	}
	if strings.TrimSpace(c.CiphertextSHA256) == "" {
		return errors.New("dedicated upstream ciphertext_sha256 missing")
	}
	if strings.TrimSpace(c.KMSKeyID) == "" {
		return errors.New("dedicated upstream kms_key_id missing")
	}
	status := strings.TrimSpace(c.Status)
	if status == "" {
		return errors.New("dedicated upstream status missing")
	}
	if status != DedicatedUpstreamStatusActive {
		return fmt.Errorf("dedicated upstream status %s", status)
	}
	if c.ExpiresAt <= 0 {
		return errors.New("dedicated upstream expires_at missing")
	}
	if !now.IsZero() && now.Unix() >= c.ExpiresAt {
		return errors.New("dedicated upstream credential expired")
	}
	if strings.TrimSpace(c.UpdatedAt) == "" {
		return errors.New("dedicated upstream updated_at missing")
	}
	if _, err := time.Parse(time.RFC3339, c.UpdatedAt); err != nil {
		return fmt.Errorf("dedicated upstream updated_at invalid: %w", err)
	}
	if !c.FallbackAllowedPresent {
		return errors.New("dedicated upstream fallback_allowed missing")
	}
	if len(c.Endpoints) == 0 {
		return errors.New("dedicated upstream endpoints missing")
	}
	seenProtocols := make(map[string]struct{}, len(c.Endpoints))
	for i, endpoint := range c.Endpoints {
		clientProtocol := strings.TrimSpace(endpoint.ClientProtocol)
		if clientProtocol == "" {
			return fmt.Errorf("dedicated upstream endpoints[%d].client_protocol missing", i)
		}
		if !isDedicatedClientProtocol(clientProtocol) {
			return fmt.Errorf("dedicated upstream endpoints[%d].client_protocol unsupported: %s", i, clientProtocol)
		}
		if _, dup := seenProtocols[clientProtocol]; dup {
			return fmt.Errorf("dedicated upstream endpoints[%d].client_protocol duplicate: %s", i, clientProtocol)
		}
		seenProtocols[clientProtocol] = struct{}{}
		if strings.TrimSpace(endpoint.ProviderID) == "" {
			return fmt.Errorf("dedicated upstream endpoints[%d].provider_id missing", i)
		}
		strategy := strings.TrimSpace(endpoint.ProtocolStrategy)
		if strategy == "" {
			return fmt.Errorf("dedicated upstream endpoints[%d].protocol_strategy missing", i)
		}
		if !isDedicatedProtocolStrategy(strategy) {
			return fmt.Errorf("dedicated upstream endpoints[%d].protocol_strategy unsupported: %s", i, strategy)
		}
	}
	return nil
}

func (c *DedicatedUpstreamCredential) CacheKey(apiKeyID string) string {
	if c == nil {
		return ""
	}
	version := strconv.FormatInt(c.CiphertextVersion, 10)
	return strings.Join([]string{
		strings.TrimSpace(apiKeyID),
		strings.TrimSpace(c.UpstreamKeyID),
		strings.TrimSpace(c.CiphertextSHA256),
		version,
	}, "\x00")
}

func (c *DedicatedUpstreamCredential) EndpointForClientProtocol(clientProtocol string) (DedicatedUpstreamEndpoint, bool) {
	if c == nil {
		return DedicatedUpstreamEndpoint{}, false
	}
	clientProtocol = strings.TrimSpace(clientProtocol)
	for _, endpoint := range c.Endpoints {
		if strings.TrimSpace(endpoint.ClientProtocol) == clientProtocol {
			return endpoint, true
		}
	}
	return DedicatedUpstreamEndpoint{}, false
}

func isDedicatedClientProtocol(protocol string) bool {
	switch protocol {
	case "anthropic", "openai", "responses":
		return true
	default:
		return false
	}
}

func isDedicatedProtocolStrategy(strategy string) bool {
	switch strategy {
	case DedicatedProtocolStrategyPassthrough,
		DedicatedProtocolStrategyResponsesToChat,
		DedicatedProtocolStrategyAnthropicToChat:
		return true
	default:
		return false
	}
}

type DedicatedCredentialDecryptor interface {
	Decrypt(ctx context.Context, ciphertext string) (string, error)
}

type DedicatedEnvelopeDecryptorOptions struct {
	AWS      DedicatedCredentialDecryptor
	AliCloud DedicatedCredentialDecryptor
	Local    DedicatedCredentialDecryptor

	AllowAWS      bool
	AllowAliCloud bool
	AllowLocal    bool
}

type DedicatedEnvelopeDecryptor struct {
	aws           DedicatedCredentialDecryptor
	alicloud      DedicatedCredentialDecryptor
	local         DedicatedCredentialDecryptor
	allowAWS      bool
	allowAliCloud bool
	allowLocal    bool
}

func NewDedicatedEnvelopeDecryptor(opts DedicatedEnvelopeDecryptorOptions) *DedicatedEnvelopeDecryptor {
	return &DedicatedEnvelopeDecryptor{
		aws:           opts.AWS,
		alicloud:      opts.AliCloud,
		local:         opts.Local,
		allowAWS:      opts.AllowAWS,
		allowAliCloud: opts.AllowAliCloud,
		allowLocal:    opts.AllowLocal,
	}
}

func (d *DedicatedEnvelopeDecryptor) Decrypt(ctx context.Context, ciphertext string) (string, error) {
	if d == nil {
		return "", errors.New("dedicated credential envelope decryptor unavailable")
	}
	payload := strings.TrimSpace(ciphertext)
	if !strings.HasPrefix(payload, "kms:") {
		return "", errors.New("dedicated credential ciphertext must use kms: envelope prefix")
	}
	payload = strings.TrimPrefix(payload, "kms:")
	if payload == "" {
		return "", errors.New("dedicated credential kms payload missing")
	}
	if strings.HasPrefix(payload, "local:") {
		if !d.allowLocal {
			return "", errors.New("dedicated credential kms:local envelope rejected in production")
		}
		if d.local == nil {
			return "", errors.New("dedicated credential local decryptor unavailable")
		}
		return d.local.Decrypt(ctx, payload)
	}
	if strings.HasPrefix(payload, "alicloud:") {
		if !d.allowAliCloud {
			return "", errors.New("dedicated credential kms:alicloud envelope rejected by dedicated KMS policy")
		}
		if d.alicloud == nil {
			return "", errors.New("dedicated credential alicloud kms decryptor unavailable")
		}
		return d.alicloud.Decrypt(ctx, strings.TrimPrefix(payload, "alicloud:"))
	}
	if !d.allowAWS {
		return "", errors.New("dedicated credential aws kms envelope rejected by dedicated KMS policy")
	}
	if d.aws == nil {
		return "", errors.New("dedicated credential aws kms decryptor unavailable")
	}
	return d.aws.Decrypt(ctx, payload)
}

type DedicatedCredentialCacheOptions struct {
	TTL         time.Duration
	NegativeTTL time.Duration
	MaxEntries  int
	Now         func() time.Time
}

type DedicatedCredentialCacheStats struct {
	Hits         int64
	Misses       int64
	Errors       int64
	Evictions    int64
	DecryptCalls int64
	NegativeHits int64
}

type DedicatedCredentialCache struct {
	decryptor DedicatedCredentialDecryptor
	ttl       time.Duration
	negTTL    time.Duration
	max       int
	now       func() time.Time

	mu      sync.Mutex
	ll      *list.List
	entries map[string]*list.Element
	group   singleflight.Group
	stats   DedicatedCredentialCacheStats
}

type dedicatedCredentialCacheEntry struct {
	key       string
	plaintext string
	err       error
	expiresAt time.Time
	negative  bool
}

func NewDedicatedCredentialCache(decryptor DedicatedCredentialDecryptor, opts DedicatedCredentialCacheOptions) *DedicatedCredentialCache {
	if opts.TTL <= 0 {
		opts.TTL = 10 * time.Minute
	}
	if opts.NegativeTTL <= 0 {
		opts.NegativeTTL = 10 * time.Second
	}
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = 20000
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &DedicatedCredentialCache{
		decryptor: decryptor,
		ttl:       opts.TTL,
		negTTL:    opts.NegativeTTL,
		max:       opts.MaxEntries,
		now:       now,
		ll:        list.New(),
		entries:   make(map[string]*list.Element),
	}
}

func (c *DedicatedCredentialCache) Decrypt(ctx context.Context, apiKeyID string, cred *DedicatedUpstreamCredential) (string, bool, error) {
	if c == nil || c.decryptor == nil {
		return "", false, errors.New("dedicated credential decryptor unavailable")
	}
	if err := cred.Validate(c.now()); err != nil {
		return "", false, err
	}
	key := cred.CacheKey(apiKeyID)
	if key == "" {
		return "", false, errors.New("dedicated credential cache key missing")
	}
	if plaintext, err, ok := c.get(key); ok {
		if err != nil {
			c.mu.Lock()
			c.stats.NegativeHits++
			c.mu.Unlock()
			return "", true, err
		}
		return plaintext, true, nil
	}

	c.mu.Lock()
	c.stats.Misses++
	c.mu.Unlock()
	v, err, _ := c.group.Do(key, func() (any, error) {
		if plaintext, err, ok := c.get(key); ok {
			if err != nil {
				return nil, err
			}
			return plaintext, nil
		}
		c.mu.Lock()
		c.stats.DecryptCalls++
		c.mu.Unlock()
		plaintext, derr := c.decryptor.Decrypt(ctx, cred.Ciphertext)
		if derr != nil {
			c.put(key, "", derr, c.negTTL, true)
			return nil, derr
		}
		if plaintext == "" {
			derr = errors.New("dedicated credential decrypt returned empty plaintext")
			c.put(key, "", derr, c.negTTL, true)
			return nil, derr
		}
		c.put(key, plaintext, nil, c.ttl, false)
		return plaintext, nil
	})
	if err != nil {
		c.mu.Lock()
		c.stats.Errors++
		c.mu.Unlock()
		return "", false, err
	}
	plaintext, _ := v.(string)
	return plaintext, false, nil
}

func (c *DedicatedCredentialCache) Invalidate(apiKeyID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := strings.TrimSpace(apiKeyID) + "\x00"
	for key, elem := range c.entries {
		if strings.HasPrefix(key, prefix) {
			c.ll.Remove(elem)
			delete(c.entries, key)
		}
	}
}

func (c *DedicatedCredentialCache) Stats() DedicatedCredentialCacheStats {
	if c == nil {
		return DedicatedCredentialCacheStats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

func (c *DedicatedCredentialCache) get(key string) (string, error, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[key]
	if !ok {
		return "", nil, false
	}
	entry, ok := elem.Value.(*dedicatedCredentialCacheEntry)
	if !ok {
		c.ll.Remove(elem)
		delete(c.entries, key)
		return "", nil, false
	}
	if !entry.expiresAt.IsZero() && !now.Before(entry.expiresAt) {
		c.ll.Remove(elem)
		delete(c.entries, key)
		return "", nil, false
	}
	c.ll.MoveToFront(elem)
	if entry.negative {
		return "", entry.err, true
	}
	c.stats.Hits++
	return entry.plaintext, nil, true
}

func (c *DedicatedCredentialCache) put(key, plaintext string, err error, ttl time.Duration, negative bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		entry, ok := elem.Value.(*dedicatedCredentialCacheEntry)
		if !ok {
			c.ll.Remove(elem)
			delete(c.entries, key)
		} else {
			entry.plaintext = plaintext
			entry.err = err
			entry.negative = negative
			entry.expiresAt = c.now().Add(ttl)
			c.ll.MoveToFront(elem)
			return
		}
	}
	entry := &dedicatedCredentialCacheEntry{
		key:       key,
		plaintext: plaintext,
		err:       err,
		negative:  negative,
		expiresAt: c.now().Add(ttl),
	}
	c.entries[key] = c.ll.PushFront(entry)
	for len(c.entries) > c.max {
		c.evictOldestLocked()
	}
}

func (c *DedicatedCredentialCache) evictOldestLocked() {
	elem := c.ll.Back()
	if elem == nil {
		return
	}
	entry, ok := elem.Value.(*dedicatedCredentialCacheEntry)
	if !ok {
		c.ll.Remove(elem)
		c.stats.Evictions++
		return
	}
	delete(c.entries, entry.key)
	c.ll.Remove(elem)
	c.stats.Evictions++
}
