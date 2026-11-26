package admindebug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
)

// failingDecryptor implements infra.KMSDecryptor; always returns an error.
// Used to populate KMSRetry with known-failed keys before the handler runs.
type failingDecryptor struct{}

func (failingDecryptor) Decrypt(_ context.Context, _ string) (string, error) {
	return "", errors.New("kms unavailable")
}

// Bug it prevents: 生产事故 2026-05-20 startup KMS decrypt failure 把
// 整个网关 fatal 拖挂。设计变更后 (incident 2026-05-20):
//   - 解密失败的 key 不再被 skip / 不再让 startup fatal
//   - 它以 Status="decrypt_failed" + StatusReason=<error> 保留在 keypool
//     (planner 通过 Status==enabled 过滤自动跳过)
//   - admindebug 必须能 SHOW 出这些坏 key,让 ops 看到具体哪把坏了 +
//     为什么,而不是默默隐藏
//
// 本测试锁定:admindebug 不再 hide 失败 key — 而是覆盖它们的 status
// 字段为 "decrypt_failed" 并补充 status_reason / attempts。
func TestHandleStateKeyPool_ShowsFailedDecryptKeysWithReason(t *testing.T) {
	redis := newAdminTestRedis()
	redis.putHash("gw:keypool_meta", "other",
		`{"provider_id":"other","strategy":"weight"}`)
	// 3 把 key,enc: 前缀让 DecryptKeyValue 走解密路径
	redis.putHash("gw:keypool:other", "k1",
		`{"key_id":"k1","alias":"Sub2api-claude","ciphertext":"enc:blob1","status":"enabled"}`)
	redis.putHash("gw:keypool:other", "k2",
		`{"key_id":"k2","alias":"Sub2api-codex","ciphertext":"enc:blob2","status":"enabled"}`)
	redis.putHash("gw:keypool:other", "k3",
		`{"key_id":"k3","alias":"kimi","ciphertext":"enc:blob3","status":"enabled"}`)

	loader := configsync.NewConfigLoader(redis, failingDecryptor{})

	// 通过一次 BuildKeyPool 让 KMSRetry 队列里记入这 3 把失败 key —— 真实
	// gateway 启动期会做这一步。admindebug handler 接下来读 Snapshot 时
	// 拿到的就是真实运行时的失败集合。
	cfg, _ := loader.LoadAll(context.Background())
	_ = loader.BuildKeyPool(cfg)
	if got := loader.KMSRetry.Size(); got != 3 {
		t.Fatalf("setup: KMSRetry should contain 3 failed keys, got %d", got)
	}

	m := &module{deps: &Deps{Redis: redis, Loader: loader}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/keypool", nil)
	m.handleStateKeyPool(w, r)

	if w.Code != 200 {
		t.Fatalf("status: %d body: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse json: %v", err)
	}
	if got, _ := resp["decrypt_failed_keys"].(float64); int(got) != 3 {
		t.Errorf("decrypt_failed_keys: want 3, got %v", resp["decrypt_failed_keys"])
	}
	keypools, _ := resp["keypools"].(map[string]any)
	other, _ := keypools["other"].(map[string]any)
	entries, _ := other["entries"].([]any)
	if len(entries) != 3 {
		t.Fatalf("entries: all 3 keys must be visible (with decrypt_failed status), got %d: %v", len(entries), entries)
	}
	for _, ent := range entries {
		em, _ := ent.(map[string]any)
		if em["status"] != "decrypt_failed" {
			t.Errorf("entry %q: status should be decrypt_failed, got %v", em["key_id"], em["status"])
		}
		if reason, _ := em["status_reason"].(string); reason == "" {
			t.Errorf("entry %q: status_reason must be populated", em["key_id"])
		}
	}
}

// Bug it prevents: 部分失败时只有失败那把被 mark abnormal,健康的另外
// 2 把仍以 status=enabled 出现 — 操作员一眼能看出 3 把里哪 1 把坏了。
func TestHandleStateKeyPool_PartialFailure_OnlyFailedMarkedAbnormal(t *testing.T) {
	redis := newAdminTestRedis()
	redis.putHash("gw:keypool_meta", "other",
		`{"provider_id":"other","strategy":"weight"}`)
	redis.putHash("gw:keypool:other", "k1",
		`{"key_id":"k1","alias":"ok-a","ciphertext":"enc:blob1","status":"enabled"}`)
	redis.putHash("gw:keypool:other", "k2",
		`{"key_id":"k2","alias":"fail-b","ciphertext":"enc:bad-blob","status":"enabled"}`)
	redis.putHash("gw:keypool:other", "k3",
		`{"key_id":"k3","alias":"ok-c","ciphertext":"enc:blob3","status":"enabled"}`)

	loader := configsync.NewConfigLoader(redis, &selectivePrefixFailer{badPrefix: "bad-"})
	cfg, _ := loader.LoadAll(context.Background())
	_ = loader.BuildKeyPool(cfg)
	if got := loader.KMSRetry.Size(); got != 1 {
		t.Fatalf("setup: expected exactly 1 KMS-failed key, got %d", got)
	}

	m := &module{deps: &Deps{Redis: redis, Loader: loader}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/keypool", nil)
	m.handleStateKeyPool(w, r)

	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	keypools, _ := resp["keypools"].(map[string]any)
	other, _ := keypools["other"].(map[string]any)
	entries, _ := other["entries"].([]any)
	if len(entries) != 3 {
		t.Fatalf("entries: all 3 keys must be visible, got %d: %v", len(entries), entries)
	}
	statusByKey := make(map[string]string, 3)
	for _, ent := range entries {
		em, _ := ent.(map[string]any)
		statusByKey[em["key_id"].(string)] = em["status"].(string)
	}
	if statusByKey["k1"] != "enabled" || statusByKey["k3"] != "enabled" {
		t.Errorf("healthy keys k1/k3 should stay enabled, got %v", statusByKey)
	}
	if statusByKey["k2"] != "decrypt_failed" {
		t.Errorf("failed key k2 should be marked decrypt_failed, got %q", statusByKey["k2"])
	}
}

// selectivePrefixFailer fails only when the post-strip ciphertext starts
// with badPrefix. infra.DecryptKeyValue strips "enc:" before calling, so
// to fail on `"enc:bad-blob"` set badPrefix="bad-".
type selectivePrefixFailer struct{ badPrefix string }

func (f *selectivePrefixFailer) Decrypt(_ context.Context, ciphertext string) (string, error) {
	if len(ciphertext) >= len(f.badPrefix) && ciphertext[:len(f.badPrefix)] == f.badPrefix {
		return "", errors.New("simulated kms failure")
	}
	return "plain-" + ciphertext, nil
}
