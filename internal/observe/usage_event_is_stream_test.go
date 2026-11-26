package observe

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// UsageEvent.IsStream 的存在理由：让下游**判定**而不是**推断**请求是否流式。
//
// 为什么不能推断：`stream_end_reason` 的 rc 级赋值分散在 12 处
// （`executor.go` 重试时主动清空、`responder.go`、`sse_transport.go` 十处），
// "出口必非空"依赖 sse_transport 出口的兜底 + 兜底之前所有早退路径都不带正 output ——
// 这是一个每次改动都要重新审计的推断，且任何不经 sse_transport 的流式通道都在结论之外。
//
// 下面四条分别对应设计稿 §3.8-F8-f 的 G1~G4。

func mustUsageEventJSON(t *testing.T, ev *model.UsageEvent) map[string]any {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal UsageEvent: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return m
}

// G1：流式请求带正 output、且**未设** StreamEndReason ⇒ is_stream 仍为 true。
//
// 这一条正是"靠 stream_end_reason 推断"会判错的场景：该字段为空，
// 但请求确实是流式的。注意必须**显式设置 rc.Stream = true** ——
// 设计稿早期引用的 terminal_emit_test.go 那个用例恰恰没设它，
// 所以那个用例并不能证明本场景。
func TestBuildUsageEvent_StreamWithEmptyEndReason_IsStreamTrue(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-stream-empty-reason"
	rc.Stream = true
	rc.OutputTokens = 35
	rc.TokenSource = "estimated"
	// 刻意不设 rc.StreamEndReason。

	ev := BuildUsageEvent(rc)
	if ev.IsStream == nil {
		t.Fatal("IsStream 不应为 nil：新 producer 必须恒写该字段")
	}
	if !*ev.IsStream {
		t.Fatalf("IsStream got false, want true（stream_end_reason 为空也不改变流式事实）")
	}
	if ev.StreamEndReason != "" {
		t.Fatalf("本用例前提是 StreamEndReason 为空，实际=%q", ev.StreamEndReason)
	}
}

// G2：非流式 ⇒ is_stream 为 false，且**序列化后 JSON 必须含该键**。
//
// 后半句是关键：若 false 被 omitempty 吃掉，下游就分不出"非流式"与"旧事件缺字段"，
// 而这两者的处置完全相反（前者纳入、后者排除）。
func TestBuildUsageEvent_NonStream_SerializesExplicitFalse(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-non-stream"
	rc.Stream = false
	rc.OutputTokens = 12

	ev := BuildUsageEvent(rc)
	if ev.IsStream == nil || *ev.IsStream {
		t.Fatalf("IsStream got %v, want 非 nil 且为 false", ev.IsStream)
	}

	m := mustUsageEventJSON(t, ev)
	v, ok := m["is_stream"]
	if !ok {
		t.Fatal("序列化后必须含 is_stream 键；被 omitempty 吃掉会让下游把「非流式」误当「旧事件」")
	}
	if v != false {
		t.Fatalf("is_stream got %v, want false", v)
	}
}

// G3：缺失与显式 false 在 wire 上可区分 —— 这是下游语义正确的前提。
func TestUsageEvent_AbsentIsDistinguishableFromFalse(t *testing.T) {
	// 历史事件：IsStream 为 nil ⇒ 键不出现。
	legacy := &model.UsageEvent{RequestID: "legacy"}
	if _, ok := mustUsageEventJSON(t, legacy)["is_stream"]; ok {
		t.Fatal("nil 时不应出现 is_stream 键（否则历史事件会被误判为非流式）")
	}

	// 新事件显式 false ⇒ 键出现且为 false。
	f := false
	fresh := &model.UsageEvent{RequestID: "fresh", IsStream: &f}
	got, ok := mustUsageEventJSON(t, fresh)["is_stream"]
	if !ok || got != false {
		t.Fatalf("显式 false 应序列化为 is_stream=false，实际 ok=%v got=%v", ok, got)
	}
}

// G4：必须是**快照**，不能是指向 rc 字段的别名。
//
// 事件是异步 drain 的（BufferedEmitter 先入 channel、之后才序列化），
// 而 RequestContext 来自 pool、下次取出时整体 Reset。若 BuildUsageEvent 写的是
// &rc.Stream，序列化时读到的可能已是被复用后的值 —— 静默写错 wire 数据。
func TestBuildUsageEvent_IsStreamIsSnapshotNotAlias(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-alias-check"
	rc.Stream = true

	ev := BuildUsageEvent(rc)
	if ev.IsStream == nil || !*ev.IsStream {
		t.Fatalf("前提：build 时应为 true，实际 %v", ev.IsStream)
	}

	// 模拟 rc 被后续请求复用（哪怕只是字段被改写）。
	rc.Stream = false

	if !*ev.IsStream {
		t.Fatal("build 之后修改 rc.Stream 不得影响已构造的事件 —— " +
			"说明 IsStream 指向了 rc 字段（别名），必须改为先快照到局部变量再取地址")
	}

	// 序列化时（异步路径的真实时点）也必须仍是 build 时的值。
	if v := mustUsageEventJSON(t, ev)["is_stream"]; v != true {
		t.Fatalf("序列化结果 got %v, want true（异步 drain 时点读到的必须是快照值）", v)
	}
}
