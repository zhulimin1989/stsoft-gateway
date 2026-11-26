# Fix Metering & Quota Gaps Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 修复反思分析中发现的 7 个计量/配额缺口，确保 SSE 计量准确、quota 预占在所有失败路径下能正确回滚、BudgetBucket 有结算、幂等键有竞态保护。

**Architecture:** 5 个独立任务，按依赖顺序排列。Task 1 修 SSE 计量提取（P0），Task 2 改 postProcess 统一 rollback 逻辑（P0+P1），Task 3 改输入 token 估算（P1），Task 4 加 BudgetBucket 结算（P1），Task 5 修幂等键竞态（P2）。Tasks 1→2 有依赖（Task 1 让 TotalTokens 更可靠，Task 2 才有意义）；其余任务相互独立。

**Tech Stack:** Go 1.25, go-redis/v9, standard library only. No new dependencies.

---

## 文件修改一览

| 文件 | 操作 | 说明 |
|------|------|------|
| `internal/upstream/sse_transport.go` | 修改 | 多格式 usage 提取 + 字符数 fallback |
| `internal/upstream/sse_transport_test.go` | 新建 | usage 提取 + char fallback 测试 |
| `internal/model/request_context.go` | 修改 | 新增 `SSEOutputChars int` 字段 |
| `internal/dispatch/dispatch.go` | 修改 | postProcess 统一 rollback；加 budgetSettler 字段 |
| `internal/dispatch/dispatch_test.go` | 修改 | 新增 rollback/settle 行为测试 |
| `internal/auth/quota_admission.go` | 修改 | 用 Std.Messages 估算输入 token |
| `internal/auth/quota_admission_test.go` | 修改 | 新增 Std 路径测试 |
| `internal/providerctl/budget_checker.go` | 修改 | 新增 `BudgetSettler` 类型 |
| `internal/providerctl/budget_checker_test.go` | 修改 | 新增 BudgetSettler 测试 |
| `internal/auth/idempotency_checker.go` | 修改 | 空字符串当作"允许重试" |
| `cmd/gateway/main.go` | 修改 | 注入 BudgetSettler |

---

## Task 1: Fix SSE multi-format usage extraction + output char fallback

**P0 问题：** `extractStreamUsage` 只解析 OpenAI 格式，Anthropic/Gemini 的 token 计数为 0，导致 quota 不结算、UsageEvent 计费为 0。

**Files:**
- Modify: `internal/upstream/sse_transport.go`
- Modify: `internal/model/request_context.go`
- Create: `internal/upstream/sse_transport_test.go`

---

- [ ] **Step 1: 在 RequestContext 里加 SSEOutputChars 字段**

打开 `internal/model/request_context.go`，在 `TotalTokens int` 下方添加一行：

```go
	TotalTokens  int
	SSEOutputChars int // accumulated output text chars for fallback estimation (streaming only)
```

完整的 Response 字段块变为：
```go
	// Response (set after upstream returns)
	ResponseBody   []byte // cached for idempotency write-back
	StatusCode     int
	InputTokens    int
	OutputTokens   int
	TotalTokens    int
	SSEOutputChars int // accumulated output text chars for fallback estimation (streaming only)
```

- [ ] **Step 2: 写 sse_transport_test.go（先写测试，均应 FAIL）**

新建 `internal/upstream/sse_transport_test.go`：

```go
package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// --- extractStreamUsage tests ---

func TestExtractStreamUsage_OpenAI(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	extractStreamUsage(data, rc)
	if rc.InputTokens != 10 || rc.OutputTokens != 20 || rc.TotalTokens != 30 {
		t.Errorf("OpenAI: got input=%d output=%d total=%d, want 10/20/30", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestExtractStreamUsage_OpenAI_ZeroTotal_NoEffect(t *testing.T) {
	rc := &model.RequestContext{}
	// usage block present but all zeros — don't overwrite
	data := []byte(`{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)
	extractStreamUsage(data, rc)
	if rc.TotalTokens != 0 {
		t.Errorf("expected no write for zero-total OpenAI usage")
	}
}

func TestExtractStreamUsage_Anthropic_MessageStart_SetsInput(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":25,"output_tokens":1}}}`)
	extractStreamUsage(data, rc)
	if rc.InputTokens != 25 {
		t.Errorf("Anthropic message_start: got InputTokens=%d, want 25", rc.InputTokens)
	}
	// TotalTokens should NOT be set yet (output not final)
	if rc.TotalTokens != 0 {
		t.Errorf("Anthropic message_start: TotalTokens should stay 0, got %d", rc.TotalTokens)
	}
}

func TestExtractStreamUsage_Anthropic_MessageDelta_SetsFinalTokens(t *testing.T) {
	// Simulate: message_start already ran, set InputTokens
	rc := &model.RequestContext{InputTokens: 25}
	data := []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":40}}`)
	extractStreamUsage(data, rc)
	if rc.OutputTokens != 40 {
		t.Errorf("Anthropic message_delta: got OutputTokens=%d, want 40", rc.OutputTokens)
	}
	if rc.TotalTokens != 65 { // 25+40
		t.Errorf("Anthropic message_delta: got TotalTokens=%d, want 65", rc.TotalTokens)
	}
}

func TestExtractStreamUsage_Gemini(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"candidates":[{"content":{"parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":12,"totalTokenCount":20}}`)
	extractStreamUsage(data, rc)
	if rc.InputTokens != 8 || rc.OutputTokens != 12 || rc.TotalTokens != 20 {
		t.Errorf("Gemini: got input=%d output=%d total=%d, want 8/12/20", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestExtractStreamUsage_Gemini_ZeroTotal_NoEffect(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0,"totalTokenCount":0}}`)
	extractStreamUsage(data, rc)
	if rc.TotalTokens != 0 {
		t.Errorf("expected no write for zero Gemini usageMetadata")
	}
}

func TestExtractStreamUsage_NoUsage_NoEffect(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[{"delta":{"content":"hello"}}]}`)
	extractStreamUsage(data, rc)
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Errorf("expected no change for chunk without usage")
	}
}

// --- deltaTextLen tests ---

func TestDeltaTextLen_OpenAI(t *testing.T) {
	data := []byte(`{"choices":[{"delta":{"content":"hello"}}]}`)
	n := deltaTextLen(data)
	if n != 5 {
		t.Errorf("expected 5 chars for 'hello', got %d", n)
	}
}

func TestDeltaTextLen_OpenAI_Empty(t *testing.T) {
	data := []byte(`{"choices":[{"delta":{"content":""}}]}`)
	if deltaTextLen(data) != 0 {
		t.Error("expected 0 for empty content")
	}
}

func TestDeltaTextLen_Anthropic(t *testing.T) {
	data := []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`)
	n := deltaTextLen(data)
	if n != 5 {
		t.Errorf("expected 5 chars for 'world', got %d", n)
	}
}

func TestDeltaTextLen_Gemini(t *testing.T) {
	data := []byte(`{"candidates":[{"content":{"parts":[{"text":"hi there"}],"role":"model"}}]}`)
	n := deltaTextLen(data)
	if n != 8 {
		t.Errorf("expected 8 chars for 'hi there', got %d", n)
	}
}

func TestDeltaTextLen_Chinese(t *testing.T) {
	data := []byte(`{"choices":[{"delta":{"content":"你好世界"}}]}`)
	n := deltaTextLen(data)
	if n != 4 { // 4 runes, not bytes
		t.Errorf("expected 4 Chinese chars (runes), got %d", n)
	}
}

func TestDeltaTextLen_NoContent(t *testing.T) {
	data := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":25}}}`)
	if deltaTextLen(data) != 0 {
		t.Error("expected 0 for event without text content")
	}
}
```

- [ ] **Step 3: 运行测试确认 FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/upstream/ -run "TestExtractStreamUsage|TestDeltaTextLen" -v
```

期望：`FAIL — extractStreamUsage/deltaTextLen not defined or wrong behavior`

- [ ] **Step 4: 重写 sse_transport.go 的 extractStreamUsage + 新增 deltaTextLen + 修改扫描循环**

打开 `internal/upstream/sse_transport.go`，做以下 3 处改动：

**改动 A：修改 SSE 行检测条件**（当前 line 99）

将：
```go
		// Extract usage from SSE data lines (typically in the last chunk before [DONE])
		if bytes.HasPrefix(line, []byte("data: ")) && bytes.Contains(line, []byte("usage")) {
			extractStreamUsage(line[6:], rc)
		}
```

替换为：
```go
		// Extract usage from SSE data lines (all three protocols)
		if bytes.HasPrefix(line, []byte("data: ")) {
			data := line[6:]
			if !bytes.Equal(data, []byte("[DONE]")) {
				if bytes.Contains(data, []byte(`"usage"`)) || bytes.Contains(data, []byte(`"usageMetadata"`)) {
					extractStreamUsage(data, rc)
				}
				rc.SSEOutputChars += deltaTextLen(data)
			}
		}
```

**改动 B：在 success return 前加 char-count fallback**（当前 line 122 前）

在 `return &model.UpstreamResult{Success: true, ...}` 之前，加：

```go
	// Char-count fallback: if provider didn't return usage in SSE, estimate from accumulated chars
	if rc.TotalTokens == 0 && rc.SSEOutputChars > 0 {
		rc.OutputTokens = rc.SSEOutputChars / 4
		if rc.OutputTokens < 1 {
			rc.OutputTokens = 1
		}
		if rc.InputTokens == 0 && rc.BodySize > 0 {
			rc.InputTokens = rc.BodySize / 4
			if rc.InputTokens < 1 {
				rc.InputTokens = 1
			}
		}
		rc.TotalTokens = rc.InputTokens + rc.OutputTokens
	}
```

**改动 C：替换 extractStreamUsage 函数实现**（当前 line 136–152）

将整个 `extractStreamUsage` 函数替换为：

```go
// extractStreamUsage extracts token usage from an SSE data JSON payload.
// Supports OpenAI, Anthropic (message_start + message_delta), and Gemini (usageMetadata).
func extractStreamUsage(data []byte, rc *model.RequestContext) {
	// OpenAI format: {"usage":{"prompt_tokens":X,"completion_tokens":Y,"total_tokens":Z}}
	var openai struct {
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &openai); err == nil && openai.Usage != nil && openai.Usage.TotalTokens > 0 {
		rc.InputTokens = openai.Usage.PromptTokens
		rc.OutputTokens = openai.Usage.CompletionTokens
		rc.TotalTokens = openai.Usage.TotalTokens
		return
	}

	// Anthropic message_start: {"type":"message_start","message":{"usage":{"input_tokens":X}}}
	var msgStart struct {
		Type    string `json:"type"`
		Message struct {
			Usage struct {
				InputTokens int `json:"input_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if err := json.Unmarshal(data, &msgStart); err == nil && msgStart.Type == "message_start" {
		rc.InputTokens = msgStart.Message.Usage.InputTokens
		// TotalTokens stays 0 until message_delta provides final output count
		return
	}

	// Anthropic message_delta: {"type":"message_delta","usage":{"output_tokens":Y}}
	var msgDelta struct {
		Type  string `json:"type"`
		Usage struct {
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &msgDelta); err == nil && msgDelta.Type == "message_delta" {
		rc.OutputTokens = msgDelta.Usage.OutputTokens
		rc.TotalTokens = rc.InputTokens + rc.OutputTokens
		return
	}

	// Gemini: {"usageMetadata":{"promptTokenCount":X,"candidatesTokenCount":Y,"totalTokenCount":Z}}
	var gemini struct {
		UsageMetadata *struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
			TotalTokenCount      int `json:"totalTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(data, &gemini); err == nil && gemini.UsageMetadata != nil && gemini.UsageMetadata.TotalTokenCount > 0 {
		rc.InputTokens = gemini.UsageMetadata.PromptTokenCount
		rc.OutputTokens = gemini.UsageMetadata.CandidatesTokenCount
		rc.TotalTokens = gemini.UsageMetadata.TotalTokenCount
	}
}

// deltaTextLen extracts the text content character count from an SSE delta chunk.
// Used to accumulate rc.SSEOutputChars for fallback token estimation.
// Returns rune count (correct for CJK), not byte count.
func deltaTextLen(data []byte) int {
	// OpenAI: {"choices":[{"delta":{"content":"..."}}]}
	var openai struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &openai); err == nil && len(openai.Choices) > 0 {
		total := 0
		for _, c := range openai.Choices {
			total += len([]rune(c.Delta.Content))
		}
		return total
	}

	// Anthropic: {"type":"content_block_delta","delta":{"type":"text_delta","text":"..."}}
	var anthropic struct {
		Delta struct {
			Text string `json:"text"`
		} `json:"delta"`
	}
	if err := json.Unmarshal(data, &anthropic); err == nil && anthropic.Delta.Text != "" {
		return len([]rune(anthropic.Delta.Text))
	}

	// Gemini: {"candidates":[{"content":{"parts":[{"text":"..."}]}}]}
	var gemini struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &gemini); err == nil && len(gemini.Candidates) > 0 {
		total := 0
		for _, p := range gemini.Candidates[0].Content.Parts {
			total += len([]rune(p.Text))
		}
		return total
	}

	return 0
}
```

- [ ] **Step 5: 运行测试确认通过**

```
cd D:/github/tokenplatform-gateway && go test ./internal/upstream/ -run "TestExtractStreamUsage|TestDeltaTextLen" -v
```

期望：全部 PASS

- [ ] **Step 6: 运行全量测试确认无回归**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

期望：全部 PASS

- [ ] **Step 7: Commit**

```bash
git add internal/upstream/sse_transport.go internal/upstream/sse_transport_test.go internal/model/request_context.go
git commit -m "fix(metering): multi-format SSE usage extraction for Anthropic/Gemini + char-count fallback"
```

---

## Task 2: Unify quota rollback in postProcess

**P0+P1 问题：** SSE 断连、上游 5xx、路由失败时 quota pending 泄漏。原因：postProcess 里只有 `TotalTokens > 0` 时才 Settle，没有 TotalTokens == 0 时的 Rollback 路径；且 Dispatch 里有两处独立 Rollback 调用，与 postProcess 存在重复调用风险。

**解决方案：** 删除 Dispatch 中两处独立 Rollback，在 postProcess 里统一处理：TotalTokens > 0 → Settle；TotalTokens == 0 且 QuotaReserved > 0 → Rollback。

**Files:**
- Modify: `internal/dispatch/dispatch.go`
- Modify: `internal/dispatch/dispatch_test.go`

---

- [ ] **Step 1: 在 dispatch_test.go 里加 mockSettler 和两个新测试（先 FAIL）**

打开 `internal/dispatch/dispatch_test.go`，在文件末尾追加：

```go
// mockSettler records Settle/Rollback calls for testing postProcess behavior.
type mockSettler struct {
	settled int
	rolled  int
}

func (m *mockSettler) Settle(_ context.Context, _ *model.RequestContext) error {
	m.settled++
	return nil
}
func (m *mockSettler) Rollback(_ context.Context, _ *model.RequestContext) {
	m.rolled++
}

// Design ref: 反思分析 缺口3 — 上游4xx时 pending 未回滚
func TestPostProcess_Rollback_On4xxUpstream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"message":"bad request"}}`))
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.Models["gpt-4o"] = []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1,
	}}
	pool := model.NewKeyPool()
	pool.Keys["openai"] = []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1}}

	planner := routing.NewDefaultPlanner(&routing.FixedOrderSelector{}, &routing.FixedPrioritySelector{})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000}, adapters)
	settler := &mockSettler{}
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, settler, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()
	rc.QuotaReserved = 1000
	rc.QuotaPendingKey = "gw:quota:k1:pending"
	rc.QuotaSettledKey = "gw:quota:k1:settled"

	d.Dispatch(w, r, rc)

	// 400 from upstream → TotalTokens=0 → postProcess must Rollback
	if settler.rolled == 0 {
		t.Error("expected Rollback called when TotalTokens==0 and QuotaReserved>0")
	}
	if settler.settled > 0 {
		t.Error("expected Settle NOT called when TotalTokens==0")
	}
}

// Design ref: 反思分析 缺口3 — Settle 在正常完成时仍然触发
func TestPostProcess_Settle_OnSuccess(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30},
		})
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.Models["gpt-4o"] = []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1,
	}}
	pool := model.NewKeyPool()
	pool.Keys["openai"] = []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1}}

	planner := routing.NewDefaultPlanner(&routing.FixedOrderSelector{}, &routing.FixedPrioritySelector{})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000}, adapters)
	settler := &mockSettler{}
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, settler, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()
	rc.QuotaReserved = 1000
	rc.QuotaPendingKey = "gw:quota:k1:pending"

	d.Dispatch(w, r, rc)

	if settler.settled == 0 {
		t.Error("expected Settle called on successful request with TotalTokens>0")
	}
	if settler.rolled > 0 {
		t.Error("expected Rollback NOT called on success")
	}
}
```

- [ ] **Step 2: 运行新测试确认 FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/dispatch/ -run "TestPostProcess" -v
```

期望：`TestPostProcess_Rollback_On4xxUpstream FAIL`（因为 postProcess 没有 rollback 路径）

- [ ] **Step 3: 修改 dispatch.go — 删除独立 Rollback，统一到 postProcess**

打开 `internal/dispatch/dispatch.go`，做两处改动：

**改动 A：删除路由失败路径中的显式 Rollback**

将：
```go
	// ③ Routing decision
	plans, err := d.planner.Plan(rc, d.catalog, d.keyPool)
	if err != nil {
		// Rollback quota reservation — auth already reserved but won't reach upstream
		if d.settler != nil && rc.QuotaReserved > 0 {
			d.settler.Rollback(r.Context(), rc)
		}
		if err == routing.ErrModelNotFound {
```

替换为（删除 Rollback 调用，让 postProcess 统一处理）：
```go
	// ③ Routing decision
	plans, err := d.planner.Plan(rc, d.catalog, d.keyPool)
	if err != nil {
		if err == routing.ErrModelNotFound {
```

**改动 B：删除 result==nil 路径中的显式 Rollback**

将：
```go
	} else {
		// All attempts failed — rollback quota reservation
		if d.settler != nil && rc.QuotaReserved > 0 {
			d.settler.Rollback(r.Context(), rc)
		}
		d.responder.WriteError(w, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
	}
```

替换为：
```go
	} else {
		d.responder.WriteError(w, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
	}
```

**改动 C：在 postProcess 里统一处理 Settle/Rollback**

将：
```go
	// Quota settlement (⑥ post-deduct actual tokens)
	if d.settler != nil && rc.TotalTokens > 0 {
		d.settler.Settle(ctx, rc)
	}
```

替换为：
```go
	// Quota settlement: settle if we have real usage; rollback if reservation was made but no usage recorded
	if d.settler != nil {
		if rc.TotalTokens > 0 {
			d.settler.Settle(ctx, rc)
		} else if rc.QuotaReserved > 0 {
			// No actual usage (upstream error, SSE disconnect, routing failure) — release reservation
			d.settler.Rollback(ctx, rc)
		}
	}
```

- [ ] **Step 4: 运行测试确认通过**

```
cd D:/github/tokenplatform-gateway && go test ./internal/dispatch/ -v
```

期望：全部 PASS

- [ ] **Step 5: 运行全量测试**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

期望：全部 PASS

- [ ] **Step 6: Commit**

```bash
git add internal/dispatch/dispatch.go internal/dispatch/dispatch_test.go
git commit -m "fix(quota): unify rollback in postProcess — covers SSE disconnect, upstream 4xx/5xx, routing failure"
```

---

## Task 3: Fix input token estimation

**P1 问题：** `inputTokens := rc.BodySize / 4` 把整个 HTTP body（含参数、工具定义等）当消息内容估算，误差大；对中文等多字节字符尤其不准。改为优先从 `rc.Std.Messages` 的内容字节数估算。

**Files:**
- Modify: `internal/auth/quota_admission.go`
- Modify: `internal/auth/quota_admission_test.go`

---

- [ ] **Step 1: 在 quota_admission_test.go 加新测试（先 FAIL）**

打开 `internal/auth/quota_admission_test.go`，在文件末尾追加（需要加 import `encoding/json` 和 `strings`，如果还没有的话）：

```go
// Design ref: 反思分析 缺口2 — 用 Std.Messages 估算输入 token
func TestQuotaAdmission_UsesStdMessages_WhenAvailable(t *testing.T) {
	store := &mockQuotaRedis{used: "97500"}
	c := NewQuotaAdmissionChecker(store)
	rc := model.NewRequestContext(60000)
	rc.KeyID = "k1"
	rc.Meta = &model.KeyMeta{QuotaTotal: 100000}
	rc.MaxTokens = 8000
	rc.BodySize = 0 // no body size — must use Std path
	// 200 ASCII chars in content → 202 bytes (with JSON quotes) → inputTokens = 202/4 = 50
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"` + strings.Repeat("a", 200) + `"`)},
		},
	}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Fatalf("expected nil, got: %v", err)
	}
	// remaining = 100000 - 97500 = 2500
	// inputTokens from Std = 202/4 = 50
	// affordable = 2500 - 50 = 2450
	// max_tokens capped to min(8000, 2450) = 2450
	if rc.MaxTokens != 2450 {
		t.Errorf("expected max_tokens capped to 2450 using Std path, got %d", rc.MaxTokens)
	}
}
```

在文件头部 import 块补充（如尚未有）：
```go
import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)
```

- [ ] **Step 2: 运行确认 FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/auth/ -run "TestQuotaAdmission_UsesStdMessages" -v
```

期望：FAIL — 因为目前 BodySize=0 → inputTokens=0 → capped=2500（不是 2450）

- [ ] **Step 3: 在 quota_admission.go 里添加 estimateInputTokens 并替换估算逻辑**

打开 `internal/auth/quota_admission.go`，将：

```go
	inputTokens := rc.BodySize / 4
	if inputTokens < 1 {
		inputTokens = 1
	}
```

替换为：

```go
	inputTokens := estimateInputTokens(rc)
```

并在文件末尾（`toInt` 函数之前）添加：

```go
// estimateInputTokens estimates input token count for quota admission.
// Uses message content bytes from rc.Std when available (more accurate),
// falls back to rc.BodySize when Std is not populated (e.g. in tests).
func estimateInputTokens(rc *model.RequestContext) int {
	if rc.Std != nil && len(rc.Std.Messages) > 0 {
		total := 0
		for _, msg := range rc.Std.Messages {
			total += len(msg.Content) // json.RawMessage byte length
		}
		tokens := total / 4
		if tokens < 1 {
			tokens = 1
		}
		return tokens
	}
	tokens := rc.BodySize / 4
	if tokens < 1 {
		tokens = 1
	}
	return tokens
}
```

- [ ] **Step 4: 运行全量 auth 测试确认通过**

```
cd D:/github/tokenplatform-gateway && go test ./internal/auth/ -v
```

期望：全部 PASS（现有测试用 nil Std → 走 BodySize fallback，结果不变；新测试用 Std → 走新路径）

- [ ] **Step 5: 运行全量测试**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

期望：全部 PASS

- [ ] **Step 6: Commit**

```bash
git add internal/auth/quota_admission.go internal/auth/quota_admission_test.go
git commit -m "fix(quota): use Std.Messages content for input token estimation, fallback to BodySize"
```

---

## Task 4: Add BudgetBucket settlement

**P1 问题：** `BudgetGate` 只做准入检查（读），不记录实际消耗（写）。每次调用完成后，应将实际 token 数累加到 `gw:budget:{provider_id}:monthly_tokens`，否则厂商账与平台账无法对账。

**Files:**
- Modify: `internal/providerctl/budget_checker.go`
- Modify: `internal/providerctl/budget_checker_test.go`
- Modify: `internal/dispatch/dispatch.go`
- Modify: `cmd/gateway/main.go`

---

- [ ] **Step 1: 在 budget_checker_test.go 加 BudgetSettler 测试（先 FAIL）**

打开 `internal/providerctl/budget_checker_test.go`，在文件末尾追加：

```go
// mockRedisIncrByer implements the IncrBy interface for BudgetSettler.
type mockRedisIncrByer struct {
	data map[string]int64
	err  error
}

func (m *mockRedisIncrByer) IncrBy(_ context.Context, key string, value int64) (int64, error) {
	if m.err != nil {
		return 0, m.err
	}
	m.data[key] += value
	return m.data[key], nil
}

// Design ref: 反思分析 缺口4 — BudgetBucket 结算
func TestBudgetSettler_Settle(t *testing.T) {
	mock := &mockRedisIncrByer{data: make(map[string]int64)}
	settler := NewBudgetSettler(mock)
	settler.Settle(context.Background(), "openai", 1000)

	key := "gw:budget:openai:monthly_tokens"
	if mock.data[key] != 1000 {
		t.Errorf("expected budget key = 1000, got %d", mock.data[key])
	}
}

func TestBudgetSettler_Settle_Cumulative(t *testing.T) {
	mock := &mockRedisIncrByer{data: make(map[string]int64)}
	settler := NewBudgetSettler(mock)
	settler.Settle(context.Background(), "openai", 300)
	settler.Settle(context.Background(), "openai", 700)

	key := "gw:budget:openai:monthly_tokens"
	if mock.data[key] != 1000 {
		t.Errorf("expected cumulative budget = 1000, got %d", mock.data[key])
	}
}

func TestBudgetSettler_Settle_ZeroTokens_NoOp(t *testing.T) {
	mock := &mockRedisIncrByer{data: make(map[string]int64)}
	settler := NewBudgetSettler(mock)
	settler.Settle(context.Background(), "openai", 0)
	if len(mock.data) != 0 {
		t.Error("expected no Redis writes for zero tokens")
	}
}

func TestBudgetSettler_Settle_EmptyProviderID_NoOp(t *testing.T) {
	mock := &mockRedisIncrByer{data: make(map[string]int64)}
	settler := NewBudgetSettler(mock)
	settler.Settle(context.Background(), "", 500)
	if len(mock.data) != 0 {
		t.Error("expected no Redis writes for empty providerID")
	}
}

func TestBudgetSettler_Settle_RedisError_DoesNotPanic(t *testing.T) {
	mock := &mockRedisIncrByer{err: fmt.Errorf("redis down")}
	settler := NewBudgetSettler(mock)
	// should not panic, just log
	settler.Settle(context.Background(), "openai", 100)
}
```

- [ ] **Step 2: 运行确认 FAIL**

```
cd D:/github/tokenplatform-gateway && go test ./internal/providerctl/ -run "TestBudgetSettler" -v
```

期望：FAIL — BudgetSettler 未定义

- [ ] **Step 3: 在 budget_checker.go 里添加 BudgetSettler**

打开 `internal/providerctl/budget_checker.go`，在文件末尾追加：

```go
// RedisIncrByer abstracts Redis IncrBy for budget settlement.
type RedisIncrByer interface {
	IncrBy(ctx context.Context, key string, value int64) (int64, error)
}

// BudgetSettler increments provider monthly token usage after a request completes.
// It writes to the same key that BudgetGate reads, ensuring admission and settlement
// are consistent.
type BudgetSettler struct {
	redis RedisIncrByer
}

// NewBudgetSettler creates a BudgetSettler backed by the given Redis client.
func NewBudgetSettler(redis RedisIncrByer) *BudgetSettler {
	return &BudgetSettler{redis: redis}
}

// Settle adds actualTokens to the provider's monthly budget counter.
// No-op if tokens == 0 or providerID is empty.
func (s *BudgetSettler) Settle(ctx context.Context, providerID string, actualTokens int) {
	if s.redis == nil || actualTokens <= 0 || providerID == "" {
		return
	}
	key := fmt.Sprintf("gw:budget:%s:monthly_tokens", providerID)
	if _, err := s.redis.IncrBy(ctx, key, int64(actualTokens)); err != nil {
		slog.Warn("budget settlement failed", "provider_id", providerID, "tokens", actualTokens, "error", err)
	}
}
```

同时在文件顶部确认 import 包含 `"log/slog"`（如果还没有）。

- [ ] **Step 4: 运行 BudgetSettler 测试确认通过**

```
cd D:/github/tokenplatform-gateway && go test ./internal/providerctl/ -run "TestBudgetSettler" -v
```

期望：全部 PASS

- [ ] **Step 5: 在 dispatch.go 里添加 budgetSettler 字段并在 postProcess 调用**

打开 `internal/dispatch/dispatch.go`，做两处改动：

**改动 A：在 Dispatcher struct 加字段**

在 `idemRedis idemCacheWriter` 字段后加：

```go
	// Optional: budget settler for provider-side token accounting
	budgetSettler budgetSettlerIface
```

并在 `idemCacheWriter` 接口定义下方添加：

```go
// budgetSettlerIface abstracts BudgetSettler for testing.
type budgetSettlerIface interface {
	Settle(ctx context.Context, providerID string, actualTokens int)
}
```

**改动 B：添加 SetBudgetSettler setter**

在 `SetTPMCorrector` 方法后添加：

```go
// SetBudgetSettler sets the provider budget settler for post-request accounting.
func (d *Dispatcher) SetBudgetSettler(s budgetSettlerIface) {
	d.budgetSettler = s
}
```

**改动 C：在 postProcess 末尾（Idempotency cache 管理之前）调用**

在 `// Idempotency cache management` 注释之前插入：

```go
	// Provider budget settlement (supply-side token accounting)
	if d.budgetSettler != nil && rc.TotalTokens > 0 && rc.ProviderID != "" {
		d.budgetSettler.Settle(ctx, rc.ProviderID, rc.TotalTokens)
	}
```

- [ ] **Step 6: 在 main.go 注入 BudgetSettler**

打开 `cmd/gateway/main.go`，在 `dispatcher.SetTPMCorrector(...)` 之后添加：

```go
	dispatcher.SetBudgetSettler(providerctl.NewBudgetSettler(redisClient))
```

同时确认 import 里包含 `"github.com/tokenplatform/gateway/internal/providerctl"`（原本已有）。

- [ ] **Step 7: 运行全量测试**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

期望：全部 PASS

- [ ] **Step 8: Commit**

```bash
git add internal/providerctl/budget_checker.go internal/providerctl/budget_checker_test.go \
        internal/dispatch/dispatch.go cmd/gateway/main.go
git commit -m "feat(metering): add BudgetSettler — write actual token usage to provider monthly budget"
```

---

## Task 5: Fix idempotency empty-string race

**P2 问题：** 当请求失败时，`dispatch.go` 用 `Set("", 1s TTL)` 清除 processing 标记。在 1s 窗口内重试的请求读到空字符串，`idempotency_checker.go` 把空字符串当作 cached response（`rc.IdempotencyCachedResponse = ""`），可能导致服务空响应，而不是允许重试。

**修复：** 在 checker 里将空字符串视为"已清除/允许重试"，而非 cached response。

**Files:**
- Modify: `internal/auth/idempotency_checker.go`

---

- [ ] **Step 1: 在检查逻辑中加入空字符串处理**

打开 `internal/auth/idempotency_checker.go`，找到 `// Found → check state` 注释，将现有的：

```go
	// Found → check state
	if len(cached) > 11 && cached[:11] == "processing:" {
```

替换为：

```go
	// Found → check state
	if cached == "" {
		// Empty value means a prior request failed and the marker was cleared.
		// Allow this request to proceed as a fresh attempt.
		c.redis.Set(r.Context(), scopeKey, "processing:"+bodyHash, 86400)
		rc.IdempotencyKey = scopeKey
		rc.IdempotencyBodyHash = bodyHash
		return nil
	}
	if len(cached) > 11 && cached[:11] == "processing:" {
```

- [ ] **Step 2: 运行全量测试**

```
cd D:/github/tokenplatform-gateway && go test ./... -race -count=1
```

期望：全部 PASS

- [ ] **Step 3: Commit**

```bash
git add internal/auth/idempotency_checker.go
git commit -m "fix(idempotency): treat empty cached value as cleared marker — allow retry after failure"
```

---

## 自检

**Spec coverage 检查：**

| 反思中的缺口 | 对应 Task |
|------------|-----------|
| P0: SSE 非 OpenAI 协议 usage 提取失效 | Task 1 |
| P0: SSE 断连 pending 泄漏 | Task 2 |
| P1: 输入 token 估算粗糙 | Task 3 |
| P1: BudgetBucket 只准入不结算 | Task 4 |
| P1: 上游 5xx 时 pending 未回滚 | Task 2（4xx 路径；5xx 路径原本已通过 result==nil 回滚，改动后由 postProcess 统一处理） |
| P2: 流式无 token 计数 fallback | Task 1（SSEOutputChars + char fallback） |
| P2: 幂等键竞态窗口 | Task 5 |

**Double-rollback 风险确认：**
- Task 2 删除了 Dispatch 中两处独立 Rollback，postProcess 是唯一结算入口
- `AtomicQuotaSettler.Rollback` 内有 `QuotaReserved <= 0` 保护，但 postProcess 通过 `rc.QuotaReserved > 0` 条件保证只触发一次
- 无重复调用风险

**类型一致性：**
- `budgetSettlerIface.Settle(ctx, providerID, actualTokens)` 签名在 dispatch.go 接口定义和 BudgetSettler.Settle 方法签名一致
- `extractStreamUsage` 函数签名不变（`func extractStreamUsage(data []byte, rc *model.RequestContext)`）
- `deltaTextLen` 新函数，无签名冲突
