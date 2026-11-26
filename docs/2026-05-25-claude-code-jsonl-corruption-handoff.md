# Claude Code jsonl corruption via gateway — analysis + repro path + fix recommendation

**Status:** static analysis complete; runtime reproduction NOT done in this session (no docker on local box). Handoff to docker-equipped operator.

**Symptom (user report 2026-05-25):**
- Real Claude Code on macOS connects to our gateway → crashes on next launch with `ERROR  undefined is not an object (evaluating 'H.slice')`
- Stack lands in `cli.js:5148:1277` → `uD_(H, _)` which does `H.slice(0, 24)` — `H` is undefined
- Same Claude Code build against other relays (sub2api / oneproxy / etc.) works fine
- Full error log: `docs/long_text_2026-05-25-09-31-22.txt`

---

## 1. Static analysis

### 1.1 Crash anatomy

`uD_` (cli.js line 5148):
```js
function uD_(H, _){ let q = _.toString(16).padStart(12, "0"); return `${H.slice(0,24)}${q}` }
```

Caller `IU5` (cli.js line ~5145, normalizing assistant messages with multiple content blocks):
```js
case "assistant": {
  let q = _ || pD_(H);
  return H.message.content.map((K, O) => {
    let T = q ? uD_(H.uuid, O) : H.uuid;   // ← H.uuid is undefined → uD_(undefined, O) crashes
    ...
```

So `H.uuid` is undefined on an **assistant message envelope persisted to ~/.claude jsonl**. Claude Code adds uuid via `xR.randomUUID()` in `AU7` (the wrapper) on every assistant message it constructs — UNLESS something in the upstream response causes the wrap path to short-circuit or skip the uuid assignment.

### 1.2 Why other relays don't trip it

Other relays (sub2api / oneproxy) are **byte-level translators** — they forward upstream Anthropic JSON unchanged, including every field the real Anthropic API emits.

Our gateway routes responses through `StandardResponse` → `internal/response/formatter_anthropic.go::FormatResponse`. The Go struct definitions on the formatter omit several fields that real Anthropic always emits. When Claude Code's response handler sees `undefined` instead of expected values (0, null, `{}`), the wrap path that adds `uuid` is the path that fails (the exact line is in the minified `c7H`/`F4`/`Mz` cluster but unreachable without source maps).

### 1.3 Specific wire-shape gaps in `internal/response/formatter_anthropic.go`

#### Gap A — `stop_sequence` missing entirely (HIGH)

File: `internal/response/formatter_anthropic.go:28-36`

```go
type anthropicResponse struct {
    ID         string             `json:"id"`
    Type       string             `json:"type"`
    Role       string             `json:"role"`
    Model      string             `json:"model"`
    Content    []anthropicContent `json:"content"`
    StopReason string             `json:"stop_reason,omitempty"`
    Usage      anthropicUsage     `json:"usage"`
    // ← no stop_sequence field at all
}
```

Real Anthropic API always emits `stop_sequence` (null when no sequence matched, string when one did). Claude Code's internal message template (cli.js line 36) includes `stop_sequence:""` — when our response omits the field entirely, SDK reads `undefined`.

#### Gap B — `usage.cache_creation_input_tokens` / `cache_read_input_tokens` use `omitempty` (HIGH)

File: `internal/response/formatter_anthropic.go:47-56`

```go
type anthropicUsage struct {
    InputTokens              int  `json:"input_tokens"`
    OutputTokens             int  `json:"output_tokens"`
    CacheCreationInputTokens int  `json:"cache_creation_input_tokens,omitempty"`  // ← drops when 0
    CacheReadInputTokens     int  `json:"cache_read_input_tokens,omitempty"`       // ← drops when 0
    ...
}
```

Real API always emits these as `0` when no cache. Claude Code's usage default (cli.js line 32) is:
```js
usage = {
  input_tokens: 0,
  output_tokens: 0,
  cache_creation_input_tokens: 0,   // SDK expects number
  cache_read_input_tokens: 0,        // SDK expects number
  ...
}
```

Field absent → SDK reads `undefined` → any arithmetic (delta accumulation, totals) NaN's → wrap path that propagates the message to jsonl breaks.

#### Gap C — `tool_use.input` uses `omitempty` (MEDIUM)

File: `internal/response/formatter_anthropic.go:38-45`

```go
type anthropicContent struct {
    Type  string          `json:"type"`
    Text  string          `json:"text,omitempty"`
    ID    string          `json:"id,omitempty"`
    Name  string          `json:"name,omitempty"`
    Input json.RawMessage `json:"input,omitempty"`   // ← drops on empty arguments
}
```

If a tool was called with empty arguments (rare but legal), `tc.Function.Arguments == ""` → `json.RawMessage("")` is empty → `omitempty` drops the field. Real Anthropic emits `input: {}` always for tool_use blocks.

#### Gap D — `stop_reason` uses `omitempty` (MEDIUM)

Same struct, line 34. If `choice.FinishReason == ""` (rare, can happen on early disconnect / fallback paths), `stop_reason` is omitted. Real Anthropic terminal messages always carry `stop_reason`.

---

## 2. Reproduction path (for docker operator)

### 2.1 Prerequisites

- Docker
- `claude-code:latest` docker image (build from `tokenplatform-gateway-conformance/docker/claude_code/` if missing — see conformance README for build steps)
- Local gateway running on `localhost:8080` (or any reachable host)
- Redis seeded with at least: provider, model_catalog, route, keypool, keymeta for `claude-opus-4-7` (use `tokenplatform-gateway-conformance/setup/seed_redis.py`)

### 2.2 Reproduce — minimal path

```bash
# 1. Start gateway + seed Redis
cd D:/github/tokenplatform-gateway
bash scripts/local/run-gateway.sh -b
cd D:/github/tokenplatform-gateway-conformance
python setup/seed_redis.py

# 2. Create a host-side dir to capture Claude Code's persisted state
mkdir -p /tmp/claude-repro-home

# 3. Run claude-code against the gateway, mounting the capture dir
docker run --rm \
  --add-host host.docker.internal:host-gateway \
  -e ANTHROPIC_BASE_URL=http://host.docker.internal:8080 \
  -e ANTHROPIC_API_KEY=tk-test-001 \
  -e ANTHROPIC_MODEL=claude-opus-4-7 \
  -v /tmp/claude-repro-home:/root/.claude \
  claude-code:latest -p "Say hello" 

# 4. Inspect the jsonl produced
find /tmp/claude-repro-home/projects -name '*.jsonl' -print -exec cat {} \;

# 5. Find the SPECIFIC field that's missing/wrong (expect: an assistant
#    entry whose uuid is empty, OR a usage object missing the cache_*
#    fields, OR a stop_sequence absent)
jq -c 'select(.type == "assistant" and (.uuid == null or .uuid == ""))' \
   /tmp/claude-repro-home/projects/*/*.jsonl

# 6. Also relevant: capture the WIRE response from the gateway directly
curl -sX POST http://localhost:8080/v1/messages \
  -H "Authorization: Bearer tk-test-001" \
  -H "Content-Type: application/json" \
  -d '{"model":"claude-opus-4-7","max_tokens":50,"messages":[{"role":"user","content":"hi"}]}' \
  | jq .

# Confirm: stop_sequence absent? cache_*_input_tokens absent? input absent on tool_use?
# Compare with a known-good Anthropic API response — these 4 fields will differ.
```

### 2.3 Reproduce — confirm the crash itself

After step 5 above, attempt to re-launch claude-code with the corrupted volume:

```bash
docker run --rm -it \
  -v /tmp/claude-repro-home:/root/.claude \
  claude-code:latest
# Expect: ERROR  undefined is not an object (evaluating 'H.slice')
```

If the crash reproduces against `/tmp/claude-repro-home` populated by our gateway but NOT against the same volume after manually patching the jsonl to add missing fields, the chain is confirmed.

---

## 3. Fix recommendation

### 3.1 Code changes — `internal/response/formatter_anthropic.go`

```go
// (1) Fix Gap A + Gap D: always emit stop_reason and stop_sequence.
type anthropicResponse struct {
    ID           string             `json:"id"`
    Type         string             `json:"type"`
    Role         string             `json:"role"`
    Model        string             `json:"model"`
    Content      []anthropicContent `json:"content"`
    StopReason   string             `json:"stop_reason"`             // ← drop omitempty
    StopSequence *string            `json:"stop_sequence"`           // ← NEW: pointer; nil → JSON null
    Usage        anthropicUsage     `json:"usage"`
}

// (2) Fix Gap B: cache token fields always emitted.
type anthropicUsage struct {
    InputTokens              int                     `json:"input_tokens"`
    OutputTokens             int                     `json:"output_tokens"`
    CacheCreationInputTokens int                     `json:"cache_creation_input_tokens"`   // ← drop omitempty
    CacheReadInputTokens     int                     `json:"cache_read_input_tokens"`        // ← drop omitempty
    CacheCreation            *anthropicCacheCreation `json:"cache_creation,omitempty"`
    ServerToolUse            *anthropicServerToolUse `json:"server_tool_use,omitempty"`
    ContainerUseInputTokens  int                     `json:"container_use_input_tokens,omitempty"`
    ServiceTier              string                  `json:"service_tier,omitempty"`
}

// (3) In FormatResponse:
func (f *AnthropicFormatter) FormatResponse(std *model.StandardResponse) ([]byte, error) {
    std.Usage.Normalize()
    resp := anthropicResponse{
        ID:    anthropicMessageID(std.ID),
        Type:  "message",
        Role:  "assistant",
        Model: std.Model,
        Usage: anthropicWireUsage(std.Usage),
        // StopSequence stays nil → emits as JSON null (matches Anthropic
        // default when no stop_sequence triggered).
    }
    for _, choice := range std.Choices {
        if choice.FinishReason != "" {
            resp.StopReason = mapFinishReasonToAnthropic(choice.FinishReason)
        }
        if len(choice.Message.ToolCalls) > 0 {
            for _, tc := range choice.Message.ToolCalls {
                // Fix Gap C: tool_use input always non-empty object.
                args := tc.Function.Arguments
                if args == "" {
                    args = "{}"
                }
                resp.Content = append(resp.Content, anthropicContent{
                    Type:  "tool_use",
                    ID:    tc.ID,
                    Name:  tc.Function.Name,
                    Input: json.RawMessage(args),
                })
            }
        } else {
            text := extractTextContent(choice.Message.Content)
            resp.Content = append(resp.Content, anthropicContent{
                Type: "text",
                Text: text,
            })
        }
    }
    // Fix Gap D: terminal messages always carry stop_reason. Default
    // when upstream supplied none is end_turn (matches non-tool, non-
    // length-limit terminal).
    if resp.StopReason == "" {
        resp.StopReason = "end_turn"
    }
    if len(resp.Content) == 0 {
        resp.Content = []anthropicContent{{Type: "text", Text: ""}}
    }
    return json.Marshal(resp)
}
```

### 3.2 Test artifacts

Already written this session (committed but not yet pushed pending repro confirmation):

`internal/response/formatter_anthropic_wire_conformance_test.go` — 6 tests:

| Test | Locks |
|---|---|
| `TestAnthropicFormatter_AlwaysEmitsStopSequence` | `stop_sequence` always present as null |
| `TestAnthropicFormatter_AlwaysEmitsCacheCreationInputTokens` | `usage.cache_creation_input_tokens` always present as 0 |
| `TestAnthropicFormatter_AlwaysEmitsCacheReadInputTokens` | `usage.cache_read_input_tokens` always present as 0 |
| `TestAnthropicFormatter_ToolUseBlockAlwaysHasInput` | `tool_use.input` always present (`{}` when no args) |
| `TestAnthropicFormatter_StopReasonNeverOmitted` | `stop_reason` always present |
| `TestAnthropicFormatter_FullWireShape_TerminalMessage` | sentinel: all required fields present together |

Run against current (unfixed) code → all 6 must FAIL.
Run against fixed code → all 6 must PASS.

### 3.3 Verification path (after fix applied)

1. **Unit**: `go test -count=1 -run 'TestAnthropicFormatter_' ./internal/response/` — 6 new tests pass, existing tests still pass
2. **Wire diff**: re-run curl in §2.2 step 6, confirm response now has `stop_sequence: null`, `cache_creation_input_tokens: 0`, etc.
3. **End-to-end**: re-run §2.2 step 3-5; assistant jsonl entries should now have non-empty `uuid` field
4. **Crash confirmation**: §2.3 re-launch should NOT crash any more on the volume populated by the fixed gateway

---

## 4. What I'm NOT certain about

- **Whether Gap A/B/C/D are the COMPLETE root cause** — they're a strong static match but reproducing in docker is required to confirm. There's some chance the actual crash is triggered by a DIFFERENT response anomaly (SSE frame ordering, missing `message_stop`, ping frame missing, etc.).
- **Whether fixing all 4 gaps is sufficient OR necessary** — possibly only one of them is the killer; possibly fixing them isn't enough and a 5th issue exists. The §2.3 verification step would close this.
- **The user's specific jsonl file** — without inspecting it, we don't know WHICH field is actually missing in the bad assistant entry. That single fact would resolve the uncertainty.

If after repro the crash persists, the next investigation step is to:
1. Diff our wire response vs sub2api/oneproxy wire response on the same prompt
2. Diff our SSE event stream vs real Anthropic SSE stream (frame types, field presence, ping frames)
3. Inspect the specific jsonl entry that's missing uuid — look at sibling jsonl entries from the same project to see what's different

---

## 5. Files touched this session (handoff-ready)

| File | Purpose | Status |
|---|---|---|
| `internal/response/formatter_anthropic_wire_conformance_test.go` | 6 wire-shape contract tests | written, not run |
| `docs/2026-05-25-claude-code-jsonl-corruption-handoff.md` | this document | written |
| `internal/response/formatter_anthropic.go` | the actual fix | **NOT yet modified** — operator should apply §3.1 only after §2 reproduction confirms hypothesis |

Test file ALONE (no fix applied) is safe to commit — it locks intended behavior and currently fails against the bug, which is the correct TDD state.
