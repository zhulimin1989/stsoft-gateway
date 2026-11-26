package response

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-25 — Claude Code CLI 崩溃 `ERROR undefined is not an object (evaluating 'H.slice')`
// 现场复现。Wire 证据：sniff-logs/20260525T165459.787_7233339616f2.log
// （session 03b893ce-871f 第 4 轮 "你帮我看下wsl下的codex配置在哪"）。
//
// 上游 OpenAI-compat 在 tool_call 续帧不重复 ID 字段，只发 arguments：
//
//	chunk 1 → ToolCallDeltas: [{Index:0, ID:"fc_toolu_...", Name:"Bash"}]
//	chunk 2 → ToolCallDeltas: [{Index:0, Function.Arguments:"{\"command\":..."}]
//
// sse_converter.go:347-352 用 "tool:" + tc.ID 做 dedup key：
//
//	chunk 1 → key="tool:fc_toolu_..." → 新建 block index=N，发 content_block_start(id+name)
//	chunk 2 → tc.ID="" → key 退化为 "tool_index:0" → **不同 key** → 再新建 block index=N+1，
//	          再发一次 content_block_start（无 id 无 name）；所有 input_json_delta 挂在 N+1
//
// Claude CLI wrap 收到 index=N+1 的 tool_use 块时 block.id == undefined，
// `block.id.slice(0,24)` 直接崩。同时把 assistant 消息整条丢失（不落 jsonl），
// 下一次启动加载历史时由其它代码路径（缺 uuid）再炸一次。
//
// 修复方向：tool_call 续帧统一按 tc.Index dedup，不要看 tc.ID。
func TestSSEConverter_AnthropicExpansion_ToolUseContinuationChunkSameBlock(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		// chunk 1：tool_call 首帧，带 id 和 name，无 arguments
		{
			OutputIndex: 0,
			Role:        "assistant",
			ToolCallDeltas: []model.ToolCallDelta{
				{
					Index: 0,
					ID:    "fc_toolu_013Htrk6UMMsvKZ8D9eqqhRa",
					Type:  "function",
					Function: model.FunctionCallDelta{
						Name: "Bash",
					},
				},
			},
		},
		// chunk 2：tool_call 续帧，同 Index，无 ID（OpenAI / DeepSeek /
		// Kimi / Doubao 上游都是这个 wire shape），只有 arguments 增量
		{
			OutputIndex: 0,
			ToolCallDeltas: []model.ToolCallDelta{
				{
					Index: 0,
					Function: model.FunctionCallDelta{
						Arguments: `{"command":"ls -la ~/.codex"}`,
					},
				},
			},
		},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	var all []*model.StandardStreamEvent
	for i := range 2 {
		events, err := converter.Convert([]byte("ignored"), &state)
		if err != nil {
			t.Fatalf("chunk %d convert err: %v", i, err)
		}
		all = append(all, events...)
	}

	var starts []*model.StandardStreamEvent
	var deltas []*model.StandardStreamEvent
	for _, e := range all {
		switch {
		case e.NativeEventType == "content_block_start" && e.ContentBlockType == "tool_use":
			starts = append(starts, e)
		case e.NativeEventType == "content_block_delta" && e.ContentBlockType == "tool_use":
			deltas = append(deltas, e)
		}
	}

	if len(starts) != 1 {
		t.Fatalf("CLAUDE-CRASH-REPRO: expected exactly 1 content_block_start for one tool_use, got %d. "+
			"Dup start drops id+name on the second block and breaks claude CLI wrap.", len(starts))
	}

	if len(starts[0].ToolCallDeltas) == 0 ||
		starts[0].ToolCallDeltas[0].ID != "fc_toolu_013Htrk6UMMsvKZ8D9eqqhRa" {
		t.Errorf("CLAUDE-CRASH-REPRO: content_block_start must carry tool id; got %+v",
			starts[0].ToolCallDeltas)
	}
	if len(starts[0].ToolCallDeltas) > 0 && starts[0].ToolCallDeltas[0].Function.Name != "Bash" {
		t.Errorf("CLAUDE-CRASH-REPRO: content_block_start must carry tool name=Bash; got name=%q",
			starts[0].ToolCallDeltas[0].Function.Name)
	}

	if len(deltas) == 0 {
		t.Fatalf("expected at least one input_json_delta for tool arguments, got 0")
	}
	startIdx := starts[0].OutputIndex
	for i, d := range deltas {
		if d.OutputIndex != startIdx {
			t.Errorf("CLAUDE-CRASH-REPRO: delta[%d] OutputIndex=%d differs from start OutputIndex=%d "+
				"— this is exactly the wire shape that crashed claude CLI H.slice",
				i, d.OutputIndex, startIdx)
		}
	}
}
