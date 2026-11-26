package configsync

import (
	"context"
	"sync"
	"testing"
)

// --------------------------------------------------------------------------
// ConfigLoader ↔ AuthHealth ciphertext-change hook — 2026-05-22 PR-22BA
//
// 当 admin 重新颁发 PoolKey (publisher 推 keypool_* Pub/Sub 消息) 时,
// ConfigLoader.ReloadKeyPool 会拿到新 Ciphertext。如果 keyID 老就有但 Ciphertext
// 变了, gateway 应该立刻清掉旧的 auth_degraded 标记 — 不然新 key 要等
// cooling_sec (默认 15 分钟) 才生效, 运营拉不动。
//
// 设计契约:
//   - ConfigLoader 只调用 KeyHealthClearer.Clear(keyID), 不感知 runtime 内部
//   - 不变 / 新增 (老 KeyID 不存在) / 删除 (新 KeyID 不存在) 都不触发 Clear
//   - 只有 KeyID 相同 + Ciphertext 不同时才 Clear (admin re-issue 指纹)
// --------------------------------------------------------------------------

type fakeKeyHealthClearer struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeKeyHealthClearer) Clear(_ context.Context, poolKeyID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, poolKeyID)
}

func (f *fakeKeyHealthClearer) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]string, len(f.calls))
	copy(cp, f.calls)
	return cp
}

// F3a: 仅当 Ciphertext 变化时触发 Clear (核心 case)
func TestDetectCiphertextChanges_RotatedKey_TriggersClear(t *testing.T) {
	clr := &fakeKeyHealthClearer{}
	old := []KeyPoolEntry{
		{KeyID: "k1", Ciphertext: "enc:A"},
		{KeyID: "k2", Ciphertext: "enc:B"},
	}
	fresh := []KeyPoolEntry{
		{KeyID: "k1", Ciphertext: "enc:A2"}, // rotated
		{KeyID: "k2", Ciphertext: "enc:B"},  // unchanged
	}
	emitCiphertextRotationClears(context.Background(), clr, old, fresh)

	got := clr.snapshot()
	if len(got) != 1 || got[0] != "k1" {
		t.Fatalf("expected exactly [\"k1\"], got %v", got)
	}
}

// F3b: 不变的 ciphertext 不触发 Clear
func TestDetectCiphertextChanges_UnchangedKey_NoClear(t *testing.T) {
	clr := &fakeKeyHealthClearer{}
	old := []KeyPoolEntry{{KeyID: "k1", Ciphertext: "enc:A"}}
	fresh := []KeyPoolEntry{{KeyID: "k1", Ciphertext: "enc:A"}}
	emitCiphertextRotationClears(context.Background(), clr, old, fresh)
	if got := clr.snapshot(); len(got) != 0 {
		t.Errorf("expected no Clear calls, got %v", got)
	}
}

// F3c: 新加 key 不触发 Clear (没有旧 ciphertext 可比较)
func TestDetectCiphertextChanges_NewKey_NoClear(t *testing.T) {
	clr := &fakeKeyHealthClearer{}
	old := []KeyPoolEntry{}
	fresh := []KeyPoolEntry{{KeyID: "k-new", Ciphertext: "enc:X"}}
	emitCiphertextRotationClears(context.Background(), clr, old, fresh)
	if got := clr.snapshot(); len(got) != 0 {
		t.Errorf("expected no Clear for brand-new key, got %v", got)
	}
}

// F3d: 删除 key 不触发 Clear (Clear 是为新 key 让出 cooling, 删除有自己的路径)
func TestDetectCiphertextChanges_DeletedKey_NoClear(t *testing.T) {
	clr := &fakeKeyHealthClearer{}
	old := []KeyPoolEntry{{KeyID: "k-gone", Ciphertext: "enc:X"}}
	fresh := []KeyPoolEntry{}
	emitCiphertextRotationClears(context.Background(), clr, old, fresh)
	if got := clr.snapshot(); len(got) != 0 {
		t.Errorf("expected no Clear for deleted key, got %v", got)
	}
}

// F3e: nil clearer (没 wire AuthHealth 的部署) — 不 panic
func TestDetectCiphertextChanges_NilClearerSafe(t *testing.T) {
	old := []KeyPoolEntry{{KeyID: "k1", Ciphertext: "enc:A"}}
	fresh := []KeyPoolEntry{{KeyID: "k1", Ciphertext: "enc:B"}}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked with nil clearer: %v", r)
		}
	}()
	emitCiphertextRotationClears(context.Background(), nil, old, fresh)
}
