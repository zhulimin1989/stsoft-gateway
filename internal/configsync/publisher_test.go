package configsync

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

type mockPublisherRedis struct {
	mu        sync.Mutex
	hashes    map[string]map[string]string
	strings   map[string]string
	counters  map[string]int64
	published []publishedMsg
	failOn    map[string]error
}

type publishedMsg struct {
	channel string
	body    string
}

func newMockPublisherRedis() *mockPublisherRedis {
	return &mockPublisherRedis{
		hashes:   map[string]map[string]string{},
		strings:  map[string]string{},
		counters: map[string]int64{},
		failOn:   map[string]error{},
	}
}

func (m *mockPublisherRedis) HSet(_ context.Context, key, field, value string) error {
	if err := m.failOn["HSet"]; err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		m.hashes[key] = map[string]string{}
	}
	m.hashes[key][field] = value
	return nil
}

func (m *mockPublisherRedis) HDel(_ context.Context, key, field string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h := m.hashes[key]; h != nil {
		delete(h, field)
	}
	return nil
}

func (m *mockPublisherRedis) Del(_ context.Context, _ string) error { return nil }

func (m *mockPublisherRedis) Set(_ context.Context, key, value string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.strings[key] = value
	return nil
}

func (m *mockPublisherRedis) Incr(_ context.Context, key string) (int64, error) {
	if err := m.failOn["Incr"]; err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counters[key]++
	return m.counters[key], nil
}

func (m *mockPublisherRedis) Publish(_ context.Context, channel, body string) error {
	if err := m.failOn["Publish"]; err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.published = append(m.published, publishedMsg{channel, body})
	return nil
}

// commitDomainUpdate writes data, increments revision, then publishes — verify ordering.
func TestConfigPublisher_CommitTopologyUpdate_OrdersWriteRevisionPublish(t *testing.T) {
	r := newMockPublisherRedis()
	p := NewConfigPublisher(r)

	rev, err := p.CommitTopologyUpdate(context.Background(),
		UpdateMessage{Type: "model_update", ModelID: "gpt-4o"},
		func(_ context.Context, w MutationWriter) error {
			return w.HSet(context.Background(), KeyModelCatalog, "gpt-4o", `{"id":"gpt-4o"}`)
		})
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if rev != 1 {
		t.Fatalf("expected revision 1, got %d", rev)
	}
	if got := r.hashes[KeyModelCatalog]["gpt-4o"]; got != `{"id":"gpt-4o"}` {
		t.Fatalf("data not written before revision bump, got %q", got)
	}
	if r.counters[KeyTopologyRevision] != 1 {
		t.Fatalf("topology revision not incremented")
	}
	if len(r.published) != 1 {
		t.Fatalf("expected 1 publish, got %d", len(r.published))
	}
	if r.published[0].channel != ChannelConfigUpdate {
		t.Fatalf("wrong channel: %s", r.published[0].channel)
	}
	var msg UpdateMessage
	if err := json.Unmarshal([]byte(r.published[0].body), &msg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if msg.Revision != 1 {
		t.Fatalf("publish payload missing revision, got %+v", msg)
	}
	if msg.Type != "model_update" {
		t.Fatalf("type lost: %+v", msg)
	}
}

func TestConfigPublisher_FourDomainsHitCorrectRevisionKeys(t *testing.T) {
	cases := []struct {
		name        string
		commit      func(*ConfigPublisher, *mockPublisherRedis) error
		revisionKey string
		channel     string
	}{
		{
			name: "topology",
			commit: func(p *ConfigPublisher, _ *mockPublisherRedis) error {
				_, err := p.CommitTopologyUpdate(context.Background(), UpdateMessage{Type: "model_update"}, nil)
				return err
			},
			revisionKey: KeyTopologyRevision,
			channel:     ChannelConfigUpdate,
		},
		{
			name: "credential",
			commit: func(p *ConfigPublisher, _ *mockPublisherRedis) error {
				_, err := p.CommitCredentialUpdate(context.Background(), UpdateMessage{Type: "keypool_update"}, nil)
				return err
			},
			revisionKey: KeyCredentialRevision,
			channel:     ChannelConfigUpdate,
		},
		{
			name: "platform",
			commit: func(p *ConfigPublisher, _ *mockPublisherRedis) error {
				_, err := p.CommitPlatformUpdate(context.Background(), UpdateMessage{Type: "platform_update"}, nil)
				return err
			},
			revisionKey: KeyPlatformRevision,
			channel:     ChannelConfigUpdate,
		},
		{
			name: "security",
			commit: func(p *ConfigPublisher, _ *mockPublisherRedis) error {
				_, err := p.CommitSecurityUpdate(context.Background(), UpdateMessage{Type: "security_update"}, nil)
				return err
			},
			revisionKey: KeySecurityRevision,
			channel:     ChannelSecurityUpdate,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newMockPublisherRedis()
			p := NewConfigPublisher(r)
			if err := tc.commit(p, r); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if r.counters[tc.revisionKey] != 1 {
				t.Fatalf("revision key %s not incremented", tc.revisionKey)
			}
			if len(r.published) != 1 || r.published[0].channel != tc.channel {
				t.Fatalf("wrong publish channel; got %v want %s", r.published, tc.channel)
			}
		})
	}
}

func TestConfigPublisher_MutateError_DoesNotIncrementOrPublish(t *testing.T) {
	r := newMockPublisherRedis()
	p := NewConfigPublisher(r)

	wantErr := errors.New("mutate failed")
	_, err := p.CommitTopologyUpdate(context.Background(),
		UpdateMessage{Type: "model_update"},
		func(_ context.Context, _ MutationWriter) error { return wantErr })
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected mutate error, got %v", err)
	}
	if r.counters[KeyTopologyRevision] != 0 {
		t.Fatalf("revision must not advance on mutate failure")
	}
	if len(r.published) != 0 {
		t.Fatalf("must not publish on mutate failure")
	}
}

func TestConfigPublisher_IncrError_DoesNotPublish(t *testing.T) {
	r := newMockPublisherRedis()
	r.failOn["Incr"] = errors.New("redis down")
	p := NewConfigPublisher(r)

	_, err := p.CommitPlatformUpdate(context.Background(), UpdateMessage{Type: "platform_update"}, nil)
	if err == nil {
		t.Fatal("expected error from Incr")
	}
	if len(r.published) != 0 {
		t.Fatalf("must not publish when revision bump fails")
	}
}

func TestConfigPublisher_FullReload_BumpsAllListedDomains(t *testing.T) {
	r := newMockPublisherRedis()
	p := NewConfigPublisher(r)

	if err := p.PublishFullReload(context.Background(), DomainTopology, DomainCredential, DomainCredential); err != nil {
		t.Fatalf("full reload: %v", err)
	}
	// dedup: credential should still bump only once
	if r.counters[KeyTopologyRevision] != 1 || r.counters[KeyCredentialRevision] != 1 {
		t.Fatalf("expected each domain bumped exactly once, got topo=%d cred=%d",
			r.counters[KeyTopologyRevision], r.counters[KeyCredentialRevision])
	}
	if r.counters[KeyPlatformRevision] != 0 {
		t.Fatalf("untouched domain should not bump")
	}
	if len(r.published) != 1 {
		t.Fatalf("expected 1 full_reload publish")
	}
	var msg UpdateMessage
	if err := json.Unmarshal([]byte(r.published[0].body), &msg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if msg.Type != "full_reload" {
		t.Fatalf("expected full_reload, got %s", msg.Type)
	}
}

func TestConfigPublisher_NilRedis_ReturnsError(t *testing.T) {
	p := &ConfigPublisher{redis: nil}
	if _, err := p.CommitTopologyUpdate(context.Background(), UpdateMessage{}, nil); err == nil {
		t.Fatal("expected error on nil redis")
	}
	if err := p.PublishFullReload(context.Background(), DomainTopology); err == nil {
		t.Fatal("expected error on nil redis")
	}
}
