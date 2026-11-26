package configsync

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// KMS 解密失败可观测性补强（incident 2026-05-20）
//
// 现状：non-strict 软路径 slog.Warn + KMSRetry.Submit 仅首次失败发一条
// ErrorEvent；KMSRetry=nil 时连事件都没；attrs 里没有 alias / ciphertext
// 取证字段；同 provider 全部 key 失败时没有聚合信号。结果：生产网关一把
// key 失败时 ops dashboard 几乎看不到，多把同时失败时看不出"整个 provider
// 挂了"和"个别 key 挂了"的差异。
//
// 这些测试锁定的契约（每个测试前缀注释指明它防的具体 bug）：
//   1. slog 级别从 Warn 升到 Error
//   2. log 含 key_id / provider_id / alias / ciphertext_prefix / ciphertext_len
//   3. ErrorEvent.Attributes 同步含这四个字段 + attempts
//   4. KMSRetry=nil 时仍走 EmitDecryptFailure 发事件（不能因为 retry 关闭就静默）
//   5. 同 provider 所有 key 全失败 → 额外 provider_keypool_degraded 聚合事件
// --------------------------------------------------------------------------

// captureSlogHandler 记录 slog.Default 收到的每条 Record。tests 用
// t.Cleanup 在退出前还原默认 logger，不污染其他用例。
type captureSlogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *captureSlogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h *captureSlogHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r)
	return nil
}
func (h *captureSlogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *captureSlogHandler) WithGroup(_ string) slog.Handler      { return h }

func (h *captureSlogHandler) findByMsg(substr string) (slog.Record, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.records {
		if strings.Contains(r.Message, substr) {
			return r, true
		}
	}
	return slog.Record{}, false
}

func recordAttrMap(r slog.Record) map[string]any {
	out := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		out[a.Key] = a.Value.Any()
		return true
	})
	return out
}

func installCaptureLogger(t *testing.T) *captureSlogHandler {
	t.Helper()
	h := &captureSlogHandler{}
	old := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(old) })
	return h
}

// Bug it prevents: KMS 单 key 失败时只发了 slog.Warn，operator 配的
// "error 以上才告警"的过滤规则会漏掉 → 生产网关一把 key 不工作半天没人发现。
func TestBuildKeyPool_DecryptFails_LogsAtErrorLevel(t *testing.T) {
	cap := installCaptureLogger(t)

	dec := &stubDecryptor{}
	dec.shouldFail.Store(true)
	loader := NewConfigLoader(newMockHashRedis(), dec)

	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"other": {
				Entries: []KeyPoolEntry{
					{KeyID: "k1", Alias: "Sub2api-claude", Ciphertext: "enc:abc", Status: "enabled"},
				},
			},
		},
	}
	_ = loader.BuildKeyPool(cfg)

	rec, ok := cap.findByMsg("KMS decrypt failed")
	if !ok {
		t.Fatal("expected slog record containing 'KMS decrypt failed'")
	}
	if rec.Level != slog.LevelError {
		t.Errorf("Level: want LevelError, got %v", rec.Level)
	}
}

// Bug it prevents: log 只打了 key_id + provider，缺 alias / ciphertext 取证
// 字段。生产排查时 ops 拿到的 key_id 是 UUID 不直观，又看不到密文长度/前缀
// 是否异常（截断 / 错配 prefix），多排查几把就堵了。
func TestBuildKeyPool_DecryptFails_LogHasEnrichedFields(t *testing.T) {
	cap := installCaptureLogger(t)

	dec := &stubDecryptor{}
	dec.shouldFail.Store(true)
	loader := NewConfigLoader(newMockHashRedis(), dec)

	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"other": {
				Entries: []KeyPoolEntry{{
					KeyID:      "73bc31f4-a3e8-4aff-9555-a7a6859bcbf6",
					Alias:      "Sub2api-claude",
					Ciphertext: "enc:abcdefghijklmnopqrstuvwxyz",
					Status:     "enabled",
				}},
			},
		},
	}
	_ = loader.BuildKeyPool(cfg)

	rec, ok := cap.findByMsg("KMS decrypt failed")
	if !ok {
		t.Fatal("expected slog record")
	}
	attrs := recordAttrMap(rec)
	if got := attrs["key_id"]; got != "73bc31f4-a3e8-4aff-9555-a7a6859bcbf6" {
		t.Errorf("key_id: got %v", got)
	}
	if got := attrs["provider_id"]; got != "other" {
		t.Errorf("provider_id: got %v (want canonicalized to provider_id, not legacy 'provider')", got)
	}
	if got := attrs["alias"]; got != "Sub2api-claude" {
		t.Errorf("alias: got %v", got)
	}
	// slog 内部把 int attr 存成 int64；用 int64 比较避免类型不匹配。
	wantLen := int64(len("enc:abcdefghijklmnopqrstuvwxyz"))
	if got, _ := attrs["ciphertext_len"].(int64); got != wantLen {
		t.Errorf("ciphertext_len: got %v want %d", attrs["ciphertext_len"], wantLen)
	}
	prefix, _ := attrs["ciphertext_prefix"].(string)
	if !strings.HasPrefix("enc:abcdefghijklmnopqrstuvwxyz", prefix) || len(prefix) != 12 {
		t.Errorf("ciphertext_prefix: got %q (want first 12 chars of ciphertext)", prefix)
	}
}

// Bug it prevents: 当前 catalog_loader 只通过 KMSRetry.Submit 发事件，
// 而 Submit 在 KMSRetry=nil 时直接 return，连 ErrorEvent 都没。dev 实例
// 或 KMS 被显式关闭的部署里，解密失败完全静默。
func TestBuildKeyPool_DecryptFails_NoKMSRetry_StillEmitsErrorEvent(t *testing.T) {
	installCaptureLogger(t)

	dec := &stubDecryptor{}
	dec.shouldFail.Store(true)
	loader := NewConfigLoader(newMockHashRedis(), dec)
	// 关闭 retry tracker：模拟"未启用 retry"或测试 fixture
	loader.KMSRetry = nil

	emitter := &recordingEmitter{}
	loader.SetErrorEmitter(emitter)

	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"other": {
				Entries: []KeyPoolEntry{
					{KeyID: "k1", Alias: "Sub2api-claude", Ciphertext: "enc:abc", Status: "enabled"},
				},
			},
		},
	}
	_ = loader.BuildKeyPool(cfg)

	events := emitter.snapshot()
	var perKey *model.OpsEvent
	for _, e := range events {
		if e.Operation == model.OpsOperationKMSDecryptFailed {
			perKey = e
			break
		}
	}
	if perKey == nil {
		t.Fatal("expected exactly one kms_decrypt_failed ErrorEvent even with KMSRetry=nil")
	}
	if perKey.Attributes["key_id"] != "k1" || perKey.ProviderID != "other" {
		t.Errorf("event missing identity fields: %+v", perKey)
	}
}

// Bug it prevents: per-key event 的 attrs 只有 provider_id。dashboard 想
// 按 alias 分组 / 按 ciphertext prefix 区分轮换前后的密文都做不到。
func TestBuildKeyPool_DecryptFails_EventHasEnrichedAttrs(t *testing.T) {
	installCaptureLogger(t)

	dec := &stubDecryptor{}
	dec.shouldFail.Store(true)
	loader := NewConfigLoader(newMockHashRedis(), dec)
	emitter := &recordingEmitter{}
	loader.SetErrorEmitter(emitter)

	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"other": {
				Entries: []KeyPoolEntry{{
					KeyID:      "73bc31f4-a3e8-4aff-9555-a7a6859bcbf6",
					Alias:      "Sub2api-claude",
					Ciphertext: "enc:abcdefghijklmnopqrstuvwxyz",
					Status:     "enabled",
				}},
			},
		},
	}
	_ = loader.BuildKeyPool(cfg)

	events := emitter.snapshot()
	if len(events) == 0 {
		t.Fatal("expected at least one event")
	}
	var e *model.OpsEvent
	for _, ev := range events {
		if ev.Operation == model.OpsOperationKMSDecryptFailed {
			e = ev
			break
		}
	}
	if e == nil {
		t.Fatal("kms_decrypt_failed event not found")
	}
	if e.Attributes["alias"] != "Sub2api-claude" {
		t.Errorf("Attributes[alias]: got %v", e.Attributes["alias"])
	}
	if e.Attributes["ciphertext_len"] != len("enc:abcdefghijklmnopqrstuvwxyz") {
		t.Errorf("Attributes[ciphertext_len]: got %v", e.Attributes["ciphertext_len"])
	}
	prefix, _ := e.Attributes["ciphertext_prefix"].(string)
	if len(prefix) != 12 || !strings.HasPrefix("enc:abcdefghijklmnopqrstuvwxyz", prefix) {
		t.Errorf("Attributes[ciphertext_prefix]: got %q", prefix)
	}
}

// Bug it prevents: 同一 provider 下 3 把 key 全部 KMS 失败时，operator
// 只看到 3 条独立的 kms_decrypt_failed 事件，没有"整个 provider 不能服务"
// 这种聚合强信号。alerting 阈值很难合理设置（按 key 太敏感、按 provider
// 又没字段可分组）。这里要求新增一条 provider_keypool_degraded 事件。
func TestBuildKeyPool_AllProviderKeysFailed_EmitsAggregateEvent(t *testing.T) {
	installCaptureLogger(t)

	dec := &stubDecryptor{}
	dec.shouldFail.Store(true)
	loader := NewConfigLoader(newMockHashRedis(), dec)
	emitter := &recordingEmitter{}
	loader.SetErrorEmitter(emitter)

	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"other": {
				Entries: []KeyPoolEntry{
					{KeyID: "k1", Alias: "Sub2api-claude", Ciphertext: "enc:c1", Status: "enabled"},
					{KeyID: "k2", Alias: "Sub2api-codex", Ciphertext: "enc:c2", Status: "enabled"},
					{KeyID: "k3", Alias: "kimi", Ciphertext: "enc:c3", Status: "enabled"},
				},
			},
		},
	}
	_ = loader.BuildKeyPool(cfg)

	events := emitter.snapshot()
	var perKey, aggregated []*model.OpsEvent
	for _, e := range events {
		switch e.Operation {
		case model.OpsOperationKMSDecryptFailed:
			perKey = append(perKey, e)
		case model.OpsOperationProviderKeypoolDegraded:
			aggregated = append(aggregated, e)
		}
	}
	if len(perKey) != 3 {
		t.Errorf("per-key events: want 3, got %d", len(perKey))
	}
	if len(aggregated) != 1 {
		t.Fatalf("aggregated provider_keypool_degraded events: want 1, got %d", len(aggregated))
	}
	agg := aggregated[0]
	if agg.ProviderID != "other" {
		t.Errorf("agg ProviderID: %v", agg.ProviderID)
	}
	// Q4 review: "all keys for this provider failed" is critical-level —
	// no key is usable for this provider on this node. Pin the wire value
	// so the alert that pages on-call doesn't silently drop.
	if agg.Severity != model.OpsSeverityCritical {
		t.Errorf("agg Severity: got %q want %q", agg.Severity, model.OpsSeverityCritical)
	}
	if agg.Attributes["failed_count"] != 3 {
		t.Errorf("agg failed_count: got %v want 3", agg.Attributes["failed_count"])
	}
	if agg.Attributes["total_count"] != 3 {
		t.Errorf("agg total_count: got %v want 3", agg.Attributes["total_count"])
	}
	failedIDs, _ := agg.Attributes["failed_key_ids"].([]string)
	if len(failedIDs) != 3 {
		t.Errorf("failed_key_ids: got %v", failedIDs)
	}
	aliases, _ := agg.Attributes["failed_aliases"].([]string)
	if len(aliases) != 3 {
		t.Errorf("failed_aliases: got %v", aliases)
	}
}

// Bug it prevents: 部分失败时也发聚合事件 → 噪声爆炸。聚合事件只在"该
// provider 100% key 都挂了"时才发；任何一把还活着，per-key 信号就够了。
func TestBuildKeyPool_PartialFailure_NoAggregateEvent(t *testing.T) {
	installCaptureLogger(t)

	// infra.DecryptKeyValue strips "enc:" 前缀后再调 decryptor，
	// 所以这里看到的密文是 "bad-1"/"ok-2"/"bad-3"。
	dec := &selectiveFailDecryptor{failOnPrefix: "bad"}
	loader := NewConfigLoader(newMockHashRedis(), dec)
	emitter := &recordingEmitter{}
	loader.SetErrorEmitter(emitter)

	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"other": {
				Entries: []KeyPoolEntry{
					{KeyID: "k1", Ciphertext: "enc:bad-1", Status: "enabled"},
					{KeyID: "k2", Ciphertext: "enc:ok-2", Status: "enabled"},
					{KeyID: "k3", Ciphertext: "enc:bad-3", Status: "enabled"},
				},
			},
		},
	}
	_ = loader.BuildKeyPool(cfg)

	events := emitter.snapshot()
	var aggregated int
	for _, e := range events {
		if e.Operation == model.OpsOperationProviderKeypoolDegraded {
			aggregated++
		}
	}
	if aggregated != 0 {
		t.Errorf("partial failure must NOT emit aggregate; got %d", aggregated)
	}
}

// selectiveFailDecryptor 只对指定密文前缀失败。
type selectiveFailDecryptor struct {
	failOnPrefix string
}

func (d *selectiveFailDecryptor) Decrypt(_ context.Context, ciphertext string) (string, error) {
	if strings.HasPrefix(ciphertext, d.failOnPrefix) {
		return "", errors.New("kms unavailable")
	}
	return "plain-" + ciphertext, nil
}
