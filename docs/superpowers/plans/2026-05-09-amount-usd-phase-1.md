# AmountState Projection Layer (Phase 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 control-server 上新增 `AmountState` projection 层（覆盖 tenant + key + workspace 三种 scope），与现有 `KeySpendState` projection **并行发布**，作为后续 Phase 2 (gateway 读链) 与 Phase 3 (切主链) 的事实基础。本 Phase 不修改 gateway 任何业务逻辑，gateway 只新增结构体 mirror（无消费者）。

**Architecture:** control-server 端新增 `AmountProjectionService`，事件驱动 + 周期性 cron 双触发：(a) `gatewayevents.IngestRequestEvent` 事务提交后追加触发对应 scope 的重算与发布；(b) `billing.Topup` 提交后追加触发 tenant scope 重算；(c) per-tenant cron 在 period boundary 前 5 分钟预生成新 period 投影。Redis 写入复用现有 `redis.HSetIfJSONRevisionGTE()` 做 revision CAS，发布走新增专用 channel `gw:amount_state:update`。

**Tech Stack:** Go 1.22+, sqlx, go-redis/v9, encoding/json, eventbus.Bus, robfig/cron/v3 (per-tenant cron)

---

## Out of Scope (deferred to later Phases)

- Gateway 端 `AmountStateStore` + LRU + subscriber → **Phase 2**
- `QuotaPolicyEvaluator.amount_usd` 分支切到新链 → **Phase 3**
- `balance_guardrails` 改读 `AmountState` → **Phase 3**
- 旧 fanout 链下线、`KeySpendStore` 下线 → **Phase 4**
- 完整 SLO 验收（admission P99 / shadow diff / drift / 充值可见延迟）→ **Phase 5**
- 采购侧 `amount_usd` projection 化 → 不在本系列范围内（spec §6.5 / §11.1 已声明）

## File Structure

### control-server (`D:\github\tokenplatform-control-server`)

| 文件 | 操作 | 责任 |
|---|---|---|
| `internal/dataplane/types.go` | MODIFY | 追加 `AmountState` struct + `Field()` + `Validate()` |
| `internal/publisher/redis_publisher.go` | MODIFY | 追加 `WriteAmountState[Quiet]` + `PublishAmountStateUpdate` + Redis 常量 |
| `internal/publisher/redis_publisher_test.go` | MODIFY | 新增 publisher 单测（mockRedis） |
| `internal/billing/amount_projection.go` | NEW | `AmountProjectionService`：CompileForKey/CompileForTenant/CompileForWorkspace |
| `internal/billing/amount_projection_test.go` | NEW | service 单测（sqlxmock + mockRedis） |
| `internal/billing/amount_period_cron.go` | NEW | per-tenant period boundary 预生成 cron |
| `internal/billing/amount_period_cron_test.go` | NEW | cron 单测（time injection） |
| `internal/gatewayevents/repository.go` | MODIFY | `IngestRequestEvent` 事务后 hook 触发 amount projection |
| `internal/gatewayevents/repository_test.go` | MODIFY | 验证 hook 触发 |
| `internal/billing/balance_service.go` | MODIFY | `Topup` 事务后 hook 触发 tenant amount projection |
| `internal/billing/balance_service_test.go` | MODIFY | 验证 hook 触发 |
| `cmd/server/main.go` | MODIFY | 注入 `AmountProjectionService` 到 Repository / BalanceService / Cron |

### gateway (`D:\github\tokenplatform-gateway`)

| 文件 | 操作 | 责任 |
|---|---|---|
| `internal/model/amount_state.go` | NEW | struct mirror（与 control-server `dataplane.AmountState` 字段一致；Phase 1 无消费者，Phase 2 启用） |

---

## Task 1: AmountState struct on control-server (dataplane)

**Files:**
- Modify: `D:\github\tokenplatform-control-server\internal\dataplane\types.go` (在 `KeySpendState` 后追加)
- Test: `D:\github\tokenplatform-control-server\internal\dataplane\types_test.go` (新建或追加)

- [ ] **Step 1.1: Write the failing test for `AmountState.Validate()`**

```go
// internal/dataplane/types_test.go
package dataplane

import (
	"testing"
)

func TestAmountState_Validate(t *testing.T) {
	microUSD := int64(1_000_000)
	cases := []struct {
		name    string
		state   AmountState
		wantErr bool
	}{
		{
			name: "tenant_scope_with_balance_ok",
			state: AmountState{
				ScopeType: "tenant", ScopeID: "t1",
				BalanceMicroUSD: &microUSD,
				PeriodKind:      "lifetime", PeriodID: "lifetime",
			},
			wantErr: false,
		},
		{
			name: "tenant_scope_missing_balance_fails",
			state: AmountState{
				ScopeType: "tenant", ScopeID: "t1",
				PeriodKind: "lifetime", PeriodID: "lifetime",
			},
			wantErr: true,
		},
		{
			name: "workspace_with_balance_fails",
			state: AmountState{
				ScopeType: "workspace", ScopeID: "ws1",
				BalanceMicroUSD: &microUSD,
				PeriodKind:      "monthly", PeriodID: "2026-05",
			},
			wantErr: true,
		},
		{
			name: "key_scope_no_balance_ok",
			state: AmountState{
				ScopeType: "key", ScopeID: "k1",
				PeriodKind: "lifetime", PeriodID: "lifetime",
			},
			wantErr: false,
		},
		{
			name: "unknown_scope_fails",
			state: AmountState{
				ScopeType: "platform", ScopeID: "p1",
				PeriodKind: "monthly", PeriodID: "2026-05",
			},
			wantErr: true,
		},
		{
			name: "missing_period_fails",
			state: AmountState{
				ScopeType: "key", ScopeID: "k1",
			},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.state.Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("Validate() err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}

func TestAmountState_Field(t *testing.T) {
	s := AmountState{
		ScopeType:  "workspace",
		ScopeID:    "ws_42",
		PeriodKind: "monthly",
		PeriodID:   "2026-05",
	}
	if got := s.Field(); got != "workspace:ws_42:monthly:2026-05" {
		t.Errorf("Field() = %q", got)
	}
}
```

- [ ] **Step 1.2: Run test, confirm compile failure**

```
cd D:\github\tokenplatform-control-server
go test ./internal/dataplane/ -run TestAmountState -v
```

Expected: `undefined: AmountState`

- [ ] **Step 1.3: Implement `AmountState` struct + `Field()` + `Validate()`**

Append to `internal/dataplane/types.go`:

```go
// AmountState is the user-side amount_usd projection per scope+period,
// written exclusively by control-server and read by gateway. See spec
// §6.3 (D:\github\tokenplatform-gateway\docs\网关余额校验与金额控制设计结论_2026-05-09.md).
//
// scope semantics:
//   - tenant:    BalanceMicroUSD is authoritative (balance semantics)
//   - workspace: HardLimit + Used + Remaining (cap semantics; BalanceMicroUSD MUST be nil)
//   - key:       HardLimit + Used + Remaining (cap semantics; BalanceMicroUSD MUST be nil)
type AmountState struct {
	ScopeType         string `json:"scope_type"`
	ScopeID           string `json:"scope_id"`
	HardLimitMicroUSD int64  `json:"hard_limit_micro_usd,omitempty"`
	SoftLimitMicroUSD int64  `json:"soft_limit_micro_usd,omitempty"`
	BalanceMicroUSD   *int64 `json:"balance_micro_usd,omitempty"` // tenant only
	UsedMicroUSD      int64  `json:"used_micro_usd,omitempty"`
	RemainingMicroUSD int64  `json:"remaining_micro_usd,omitempty"`
	Revision          int64  `json:"revision,omitempty"`
	PeriodKind        string `json:"period_kind"`
	PeriodID          string `json:"period_id"`
	UpdatedAtUnixMs   int64  `json:"updated_at_unix_ms,omitempty"`
}

// Field returns the Redis Hash field name encoding the
// (scope_type, scope_id, period_kind, period_id) tuple per spec §7.2.
func (s *AmountState) Field() string {
	return s.ScopeType + ":" + s.ScopeID + ":" + s.PeriodKind + ":" + s.PeriodID
}

// Validate enforces invariants required by the gateway admission path:
// tenant scope MUST set BalanceMicroUSD; workspace/key MUST NOT set it.
// Period fields are required for all scopes.
func (s *AmountState) Validate() error {
	switch s.ScopeType {
	case "tenant":
		if s.BalanceMicroUSD == nil {
			return fmt.Errorf("amount_state: tenant scope requires BalanceMicroUSD")
		}
	case "workspace", "key":
		if s.BalanceMicroUSD != nil {
			return fmt.Errorf("amount_state: %s scope must not set BalanceMicroUSD", s.ScopeType)
		}
	default:
		return fmt.Errorf("amount_state: unknown scope_type %q", s.ScopeType)
	}
	if s.PeriodKind == "" || s.PeriodID == "" {
		return fmt.Errorf("amount_state: PeriodKind and PeriodID must be non-empty")
	}
	return nil
}
```

Add `"fmt"` to the import block if not already present.

- [ ] **Step 1.4: Run test to verify it passes**

```
go test ./internal/dataplane/ -run TestAmountState -v
```

Expected: PASS

- [ ] **Step 1.5: Commit**

```
git add internal/dataplane/types.go internal/dataplane/types_test.go
git commit -m "feat(dataplane): add AmountState struct with scope-aware validation

Per spec §6.3, AmountState is the user-side amount_usd projection
keyed by (scope_type, scope_id, period_kind, period_id). Tenant
scope uses balance semantics; workspace/key use cap semantics."
```

---

## Task 2: AmountState struct mirror on gateway

**Files:**
- Create: `D:\github\tokenplatform-gateway\internal\model\amount_state.go`
- Test: `D:\github\tokenplatform-gateway\internal\model\amount_state_test.go`

> Phase 1 仅落 struct，Phase 2 再加消费链。这里 mirror 是为了保证 control-server 写出的 JSON 在 Phase 2 上线时能直接 unmarshal。

- [ ] **Step 2.1: Write failing JSON round-trip test**

```go
// internal/model/amount_state_test.go
package model

import (
	"encoding/json"
	"testing"
)

func TestAmountState_JSONRoundTrip(t *testing.T) {
	balance := int64(123_456_789)
	original := AmountState{
		ScopeType:         "tenant",
		ScopeID:           "t1",
		HardLimitMicroUSD: 0,
		BalanceMicroUSD:   &balance,
		UsedMicroUSD:      1_000_000,
		RemainingMicroUSD: 122_456_789,
		Revision:          42,
		PeriodKind:        "lifetime",
		PeriodID:          "lifetime",
		UpdatedAtUnixMs:   1_715_280_000_000,
	}
	data, err := json.Marshal(&original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded AmountState
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.ScopeType != original.ScopeType ||
		decoded.ScopeID != original.ScopeID ||
		decoded.Revision != original.Revision {
		t.Errorf("round trip mismatch: %+v vs %+v", decoded, original)
	}
	if decoded.BalanceMicroUSD == nil || *decoded.BalanceMicroUSD != balance {
		t.Errorf("BalanceMicroUSD round trip failed: %v", decoded.BalanceMicroUSD)
	}
}
```

- [ ] **Step 2.2: Run test, confirm compile failure**

```
cd D:\github\tokenplatform-gateway
go test ./internal/model/ -run TestAmountState_JSONRoundTrip -v
```

Expected: `undefined: AmountState`

- [ ] **Step 2.3: Create the mirror struct**

```go
// internal/model/amount_state.go
package model

// AmountState mirrors control-server's dataplane.AmountState. JSON tags
// MUST match exactly so projection JSON written by control-server
// unmarshals here. See spec §6.3 and the control-server source-of-truth at
// internal/dataplane/types.go.
//
// Phase 1 lands the struct only; Phase 2 adds AmountStateStore reader.
type AmountState struct {
	ScopeType         string `json:"scope_type"`
	ScopeID           string `json:"scope_id"`
	HardLimitMicroUSD int64  `json:"hard_limit_micro_usd,omitempty"`
	SoftLimitMicroUSD int64  `json:"soft_limit_micro_usd,omitempty"`
	BalanceMicroUSD   *int64 `json:"balance_micro_usd,omitempty"`
	UsedMicroUSD      int64  `json:"used_micro_usd,omitempty"`
	RemainingMicroUSD int64  `json:"remaining_micro_usd,omitempty"`
	Revision          int64  `json:"revision,omitempty"`
	PeriodKind        string `json:"period_kind"`
	PeriodID          string `json:"period_id"`
	UpdatedAtUnixMs   int64  `json:"updated_at_unix_ms,omitempty"`
}

// Field returns the Redis Hash field name (mirrors dataplane.AmountState.Field).
func (s *AmountState) Field() string {
	return s.ScopeType + ":" + s.ScopeID + ":" + s.PeriodKind + ":" + s.PeriodID
}
```

- [ ] **Step 2.4: Run test to verify pass**

```
go test ./internal/model/ -run TestAmountState_JSONRoundTrip -v
```

Expected: PASS

- [ ] **Step 2.5: Commit**

```
git add internal/model/amount_state.go internal/model/amount_state_test.go
git commit -m "feat(model): add AmountState mirror for upcoming Phase 2 reader

Mirrors control-server dataplane.AmountState. Struct only — Phase 1
introduces no consumer; Phase 2 wires AmountStateStore."
```

---

## Task 3: Redis key + channel constants on control-server

**Files:**
- Modify: `D:\github\tokenplatform-control-server\internal\publisher\redis_publisher.go` (顶部常量区)

- [ ] **Step 3.1: Add constants**

Find the existing const block (or create one near the top of the file, after imports). Add:

```go
const (
	// AmountState projection per spec §7.2.
	// Hash, field = "{scope_type}:{scope_id}:{period_kind}:{period_id}".
	redisKeyAmountState = "gw:amount_state"

	// Pub/Sub channel for AmountState invalidation/refresh hints.
	// Payload: amountStateUpdateMessage (defined alongside PublishAmountStateUpdate).
	channelAmountStateUpdate = "gw:amount_state:update"
)
```

> Place these near the existing `KeySpendState` related constants/strings if any; otherwise at the file head after imports. Keep them un-exported — only the publisher methods are part of the public API.

- [ ] **Step 3.2: Verify compile**

```
cd D:\github\tokenplatform-control-server
go build ./internal/publisher/...
```

Expected: success (constants are unused but allowed; subsequent tasks consume them)

- [ ] **Step 3.3: Commit**

```
git add internal/publisher/redis_publisher.go
git commit -m "feat(publisher): add AmountState Redis key + channel constants"
```

---

## Task 4: Publisher methods `WriteAmountStateQuiet` + `WriteAmountState` + `PublishAmountStateUpdate`

**Files:**
- Modify: `D:\github\tokenplatform-control-server\internal\publisher\redis_publisher.go`
- Modify: `D:\github\tokenplatform-control-server\internal\publisher\redis_publisher_test.go`

> Mirrors `WriteKeySpendState[Quiet]` pattern at `internal/publisher/redis_publisher.go:69-122`. Reuse `redis.HSetIfJSONRevisionGTE()` for revision CAS.

- [ ] **Step 4.1: Write failing publisher test**

Append to `internal/publisher/redis_publisher_test.go` (uses the existing `mockRedis` helper at top of file):

```go
func TestWriteAmountStateQuiet_HSetCalledWithCorrectField(t *testing.T) {
	balance := int64(50_000_000)
	state := &dataplane.AmountState{
		ScopeType: "tenant", ScopeID: "tenant-uuid-1",
		BalanceMicroUSD: &balance,
		Revision:        7,
		PeriodKind:      "lifetime", PeriodID: "lifetime",
		UpdatedAtUnixMs: 1_715_280_000_000,
	}
	mr := newMockRedis()
	p := NewRedisPublisher(mr)

	if err := p.WriteAmountStateQuiet(context.Background(), state); err != nil {
		t.Fatalf("WriteAmountStateQuiet: %v", err)
	}
	wantField := "tenant:tenant-uuid-1:lifetime:lifetime"
	if mr.hsetKey != "gw:amount_state" || mr.hsetField != wantField {
		t.Errorf("HSet target = (%s, %s), want (gw:amount_state, %s)",
			mr.hsetKey, mr.hsetField, wantField)
	}
	if mr.hsetRevision != 7 {
		t.Errorf("HSet revision = %d, want 7", mr.hsetRevision)
	}
	if mr.publishCount != 0 {
		t.Errorf("Quiet variant should not publish; got %d publishes", mr.publishCount)
	}
}

func TestWriteAmountState_PublishesUpdate(t *testing.T) {
	state := &dataplane.AmountState{
		ScopeType: "key", ScopeID: "key-uuid-1",
		HardLimitMicroUSD: 100_000_000,
		UsedMicroUSD:      30_000_000,
		RemainingMicroUSD: 70_000_000,
		Revision:          3,
		PeriodKind:        "lifetime", PeriodID: "lifetime",
	}
	mr := newMockRedis()
	p := NewRedisPublisher(mr)

	if err := p.WriteAmountState(context.Background(), state); err != nil {
		t.Fatalf("WriteAmountState: %v", err)
	}
	if mr.publishCount != 1 {
		t.Fatalf("expected 1 publish, got %d", mr.publishCount)
	}
	if mr.publishChannel != "gw:amount_state:update" {
		t.Errorf("publish channel = %q, want gw:amount_state:update", mr.publishChannel)
	}
}

func TestWriteAmountState_RejectsInvalidState(t *testing.T) {
	// tenant scope without BalanceMicroUSD violates Validate()
	state := &dataplane.AmountState{
		ScopeType:  "tenant", ScopeID: "t1",
		PeriodKind: "lifetime", PeriodID: "lifetime",
	}
	mr := newMockRedis()
	p := NewRedisPublisher(mr)

	if err := p.WriteAmountStateQuiet(context.Background(), state); err == nil {
		t.Fatal("expected validation error, got nil")
	}
	if mr.hsetKey != "" {
		t.Error("HSet should not be called when validation fails")
	}
}
```

> The existing `mockRedis` struct may need to gain fields `hsetKey/hsetField/hsetRevision/publishCount/publishChannel` to record calls. Extend it minimally; do not introduce a new mock library.

- [ ] **Step 4.2: Run test, confirm failures**

```
go test ./internal/publisher/ -run TestWriteAmountState -v
```

Expected: 3 failures (`undefined: WriteAmountStateQuiet/WriteAmountState`).

- [ ] **Step 4.3: Implement publisher methods**

Append to `internal/publisher/redis_publisher.go`:

```go
// amountStateUpdateMessage is the Pub/Sub payload broadcast to gateway
// instances after a projection write. Gateway uses this to invalidate
// its local LRU cache (Phase 2).
type amountStateUpdateMessage struct {
	ScopeType  string `json:"scope_type"`
	ScopeID    string `json:"scope_id"`
	PeriodKind string `json:"period_kind"`
	PeriodID   string `json:"period_id"`
	Revision   int64  `json:"revision"`
}

// WriteAmountStateQuiet writes an AmountState projection to Redis without
// broadcasting an update. Used by reconcile / rebuild paths that don't
// need to invalidate gateway caches immediately.
//
// Validation per dataplane.AmountState.Validate() runs before any I/O
// so callers fail fast on schema violations.
//
// Revision-aware: the underlying HSetIfJSONRevisionGTE only writes when
// the new revision >= existing on-Redis revision, preventing stale
// overwrites in race conditions.
func (p *RedisPublisher) WriteAmountStateQuiet(ctx context.Context, state *dataplane.AmountState) error {
	if state == nil {
		return fmt.Errorf("amount_state: nil state")
	}
	if err := state.Validate(); err != nil {
		return err
	}
	payload, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("amount_state marshal: %w", err)
	}
	return p.redis.HSetIfJSONRevisionGTE(ctx, redisKeyAmountState, state.Field(), payload, state.Revision)
}

// WriteAmountState writes the projection AND broadcasts an update on the
// dedicated channel. This is the default path for live event-driven
// updates (request finalize, topup, period boundary cron).
func (p *RedisPublisher) WriteAmountState(ctx context.Context, state *dataplane.AmountState) error {
	if err := p.WriteAmountStateQuiet(ctx, state); err != nil {
		return err
	}
	return p.PublishAmountStateUpdate(ctx, state)
}

// PublishAmountStateUpdate broadcasts an invalidation hint on
// channelAmountStateUpdate. Lower-level than WriteAmountState so reconcile
// can re-publish without re-writing.
func (p *RedisPublisher) PublishAmountStateUpdate(ctx context.Context, state *dataplane.AmountState) error {
	msg := amountStateUpdateMessage{
		ScopeType:  state.ScopeType,
		ScopeID:    state.ScopeID,
		PeriodKind: state.PeriodKind,
		PeriodID:   state.PeriodID,
		Revision:   state.Revision,
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("amount_state_update marshal: %w", err)
	}
	return p.redis.Publish(ctx, channelAmountStateUpdate, payload)
}
```

Extend `mockRedis` in the test file to record HSet/Publish parameters:

```go
type mockRedis struct {
	// ... existing fields ...
	hsetKey, hsetField string
	hsetPayload        []byte
	hsetRevision       int64
	publishCount       int
	publishChannel     string
	publishPayload     []byte
}

func (m *mockRedis) HSetIfJSONRevisionGTE(ctx context.Context, key, field string, payload []byte, revision int64) error {
	m.hsetKey, m.hsetField, m.hsetPayload, m.hsetRevision = key, field, payload, revision
	return nil
}

func (m *mockRedis) Publish(ctx context.Context, channel string, payload []byte) error {
	m.publishCount++
	m.publishChannel = channel
	m.publishPayload = payload
	return nil
}
```

> If the existing `mockRedis` already implements one of these (likely `HSetIfJSONRevisionGTE` for KeySpendState tests), extend the recorder rather than overwriting.

- [ ] **Step 4.4: Run tests to verify pass**

```
go test ./internal/publisher/ -run TestWriteAmountState -v
```

Expected: 3 PASS.

- [ ] **Step 4.5: Run the full publisher package to catch regressions**

```
go test ./internal/publisher/...
```

Expected: all PASS (existing KeySpendState tests still green).

- [ ] **Step 4.6: Commit**

```
git add internal/publisher/redis_publisher.go internal/publisher/redis_publisher_test.go
git commit -m "feat(publisher): add WriteAmountState[Quiet] + PublishAmountStateUpdate

Mirrors WriteKeySpendState pattern. Validates AmountState before I/O,
uses HSetIfJSONRevisionGTE for revision CAS, broadcasts on dedicated
channel gw:amount_state:update."
```

---

## Task 5: AmountProjectionService — `CompileForKey`

**Files:**
- Create: `D:\github\tokenplatform-control-server\internal\billing\amount_projection.go`
- Create: `D:\github\tokenplatform-control-server\internal\billing\amount_projection_test.go`

- [ ] **Step 5.1: Define service skeleton + Compile interface**

Create `internal/billing/amount_projection.go`:

```go
package billing

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/tokenplatform/control-server/internal/dataplane"
	"github.com/tokenplatform/control-server/internal/publisher"
)

// AmountProjectionService compiles AmountState projections from DB
// aggregate truth and publishes them to Redis. It is the sole writer of
// gw:amount_state per spec §7.5.
//
// Methods are scope-specific because each scope draws from different
// aggregate sources:
//   - key:       api_key_spend_states + api_keys.spend_limit_usd
//   - tenant:    customer_balances (balance) + sum of usage_ledgers
//   - workspace: aggregated from api_key_spend_states grouped by workspace
type AmountProjectionService struct {
	db  *sqlx.DB
	pub publisher.Publisher
	now func() time.Time
}

func NewAmountProjectionService(db *sqlx.DB, pub publisher.Publisher) *AmountProjectionService {
	return &AmountProjectionService{db: db, pub: pub, now: time.Now}
}
```

> The `now` field is injected for cron tests; production calls use `time.Now`.

- [ ] **Step 5.2: Write failing test for `CompileForKey`**

Create `internal/billing/amount_projection_test.go`:

```go
package billing

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCompileForKey_WritesProjectionWithCapSemantics(t *testing.T) {
	db, mock := newSQLMock(t)
	defer db.Close()
	pub := newMockPublisher()
	svc := NewAmountProjectionService(db, pub)
	svc.now = func() time.Time { return time.UnixMilli(1_715_280_000_000) }

	keyID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	mock.ExpectQuery("SELECT").
		WithArgs(keyID).
		WillReturnRows(mock.NewRows([]string{
			"api_key_id", "spend_limit_usd", "used_micro_usd", "revision",
		}).AddRow(keyID, 100.0, int64(30_000_000), int64(5)))

	if err := svc.CompileForKey(context.Background(), keyID); err != nil {
		t.Fatalf("CompileForKey: %v", err)
	}
	if pub.lastWrittenState == nil {
		t.Fatal("expected WriteAmountState to be called")
	}
	got := pub.lastWrittenState
	if got.ScopeType != "key" || got.ScopeID != keyID.String() {
		t.Errorf("scope = (%s, %s)", got.ScopeType, got.ScopeID)
	}
	if got.HardLimitMicroUSD != 100_000_000 {
		t.Errorf("hard_limit = %d, want 100_000_000", got.HardLimitMicroUSD)
	}
	if got.UsedMicroUSD != 30_000_000 {
		t.Errorf("used = %d, want 30_000_000", got.UsedMicroUSD)
	}
	if got.RemainingMicroUSD != 70_000_000 {
		t.Errorf("remaining = %d, want 70_000_000", got.RemainingMicroUSD)
	}
	if got.BalanceMicroUSD != nil {
		t.Errorf("key scope must not set BalanceMicroUSD; got %v", *got.BalanceMicroUSD)
	}
	if got.PeriodKind != "lifetime" || got.PeriodID != "lifetime" {
		t.Errorf("period = (%s, %s), want (lifetime, lifetime)", got.PeriodKind, got.PeriodID)
	}
	if got.Revision != 5 {
		t.Errorf("revision = %d, want 5", got.Revision)
	}
}

func TestCompileForKey_ZeroLimitYieldsZeroRemaining(t *testing.T) {
	db, mock := newSQLMock(t)
	defer db.Close()
	pub := newMockPublisher()
	svc := NewAmountProjectionService(db, pub)

	keyID := uuid.New()
	mock.ExpectQuery("SELECT").
		WithArgs(keyID).
		WillReturnRows(mock.NewRows([]string{
			"api_key_id", "spend_limit_usd", "used_micro_usd", "revision",
		}).AddRow(keyID, 50.0, int64(75_000_000), int64(3)))

	if err := svc.CompileForKey(context.Background(), keyID); err != nil {
		t.Fatalf("CompileForKey: %v", err)
	}
	got := pub.lastWrittenState
	if got.RemainingMicroUSD != 0 {
		t.Errorf("remaining = %d, want 0 (clamped at zero)", got.RemainingMicroUSD)
	}
}
```

Add test helpers at the bottom of the test file:

```go
import (
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"

	"github.com/tokenplatform/control-server/internal/dataplane"
)

func newSQLMock(t *testing.T) (*sqlx.DB, sqlmock.Sqlmock) {
	t.Helper()
	// QueryMatcherRegexp (the default) lets ExpectQuery use substring/regex
	// matchers, so tests can match by SQL prefix (e.g. "SELECT" or
	// "WITH RECURSIVE") rather than the exact full statement.
	rawDB, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	return sqlx.NewDb(rawDB, "postgres"), mock
}

type mockPublisher struct {
	lastWrittenState *dataplane.AmountState
	publishCount     int
}

func newMockPublisher() *mockPublisher { return &mockPublisher{} }

func (m *mockPublisher) WriteAmountState(ctx context.Context, s *dataplane.AmountState) error {
	m.lastWrittenState = s
	m.publishCount++
	return nil
}

func (m *mockPublisher) WriteAmountStateQuiet(ctx context.Context, s *dataplane.AmountState) error {
	m.lastWrittenState = s
	return nil
}

// Stub other publisher.Publisher methods used by billing — return nil. If
// the real Publisher interface has more methods, embed it via interface
// assertion and only override the AmountState ones.
```

> If `go-sqlmock` is not yet a dependency, add via `go get github.com/DATA-DOG/go-sqlmock`. Many Go services already vendor it; verify before adding.

- [ ] **Step 5.3: Run test, confirm undefined `CompileForKey`**

```
go test ./internal/billing/ -run TestCompileForKey -v
```

Expected: `undefined: (*AmountProjectionService).CompileForKey`

- [ ] **Step 5.4: Implement `CompileForKey`**

Append to `internal/billing/amount_projection.go`:

```go
// CompileForKey rebuilds the AmountState projection for a single API key
// under the lifetime period and broadcasts an update.
//
// Source of truth: api_keys.spend_limit_usd × 1e6 → HardLimit;
// api_key_spend_states.used_micro_usd → Used; remaining = max(0, limit - used).
// The revision comes from api_key_spend_states.revision so the on-Redis
// CAS check uses an aggregate-write-driven monotonic counter.
func (s *AmountProjectionService) CompileForKey(ctx context.Context, keyID uuid.UUID) error {
	var row struct {
		APIKeyID      uuid.UUID       `db:"api_key_id"`
		SpendLimitUSD sql.NullFloat64 `db:"spend_limit_usd"`
		UsedMicroUSD  sql.NullInt64   `db:"used_micro_usd"`
		Revision      sql.NullInt64   `db:"revision"`
	}
	const query = `
		SELECT k.id AS api_key_id,
		       k.spend_limit_usd,
		       s.used_micro_usd,
		       s.revision
		FROM api_keys k
		LEFT JOIN api_key_spend_states s ON s.api_key_id = k.id
		WHERE k.id = $1
	`
	if err := s.db.GetContext(ctx, &row, query, keyID); err != nil {
		return fmt.Errorf("amount_projection: load key %s: %w", keyID, err)
	}

	hardLimit := int64(0)
	if row.SpendLimitUSD.Valid {
		hardLimit = int64(row.SpendLimitUSD.Float64 * 1_000_000)
	}
	used := int64(0)
	if row.UsedMicroUSD.Valid {
		used = row.UsedMicroUSD.Int64
	}
	remaining := hardLimit - used
	if remaining < 0 {
		remaining = 0
	}
	revision := int64(0)
	if row.Revision.Valid {
		revision = row.Revision.Int64
	}

	state := &dataplane.AmountState{
		ScopeType:         "key",
		ScopeID:           keyID.String(),
		HardLimitMicroUSD: hardLimit,
		UsedMicroUSD:      used,
		RemainingMicroUSD: remaining,
		Revision:          revision,
		PeriodKind:        "lifetime",
		PeriodID:          "lifetime",
		UpdatedAtUnixMs:   s.now().UnixMilli(),
	}
	return s.pub.WriteAmountState(ctx, state)
}
```

- [ ] **Step 5.5: Run tests to verify pass**

```
go test ./internal/billing/ -run TestCompileForKey -v
```

Expected: PASS.

- [ ] **Step 5.6: Commit**

```
git add internal/billing/amount_projection.go internal/billing/amount_projection_test.go
git commit -m "feat(billing): add AmountProjectionService.CompileForKey

Compiles key-scope AmountState from api_keys.spend_limit_usd +
api_key_spend_states aggregate. Per spec §6.4, revision propagates
from api_key_spend_states for CAS protection."
```

---

## Task 6: AmountProjectionService — `CompileForTenant`

**Files:**
- Modify: `D:\github\tokenplatform-control-server\internal\billing\amount_projection.go`
- Modify: `D:\github\tokenplatform-control-server\internal\billing\amount_projection_test.go`

> Tenant scope uses **balance semantics** — `BalanceMicroUSD` from `customer_balances.balance_micro_usd`; HardLimit set to 0 (the `RemainingMicroUSD` field shadows it, also populated for backward consistency). Used = `customer_balances.total_topup_micro_usd - balance_micro_usd` (cumulative consumption).

- [ ] **Step 6.1: Write failing test**

Append to `internal/billing/amount_projection_test.go`:

```go
func TestCompileForTenant_WritesBalanceSemantics(t *testing.T) {
	db, mock := newSQLMock(t)
	defer db.Close()
	pub := newMockPublisher()
	svc := NewAmountProjectionService(db, pub)

	tenantID := uuid.MustParse("00000000-0000-0000-0000-000000000aaa")
	// balance = 70 USD, total topup = 100 USD ⇒ used = 30 USD
	mock.ExpectQuery("SELECT").
		WithArgs(tenantID).
		WillReturnRows(mock.NewRows([]string{
			"tenant_id", "balance_micro_usd", "total_topup_micro_usd",
		}).AddRow(tenantID, int64(70_000_000), int64(100_000_000)))

	if err := svc.CompileForTenant(context.Background(), tenantID); err != nil {
		t.Fatalf("CompileForTenant: %v", err)
	}
	got := pub.lastWrittenState
	if got.ScopeType != "tenant" {
		t.Errorf("scope_type = %q, want tenant", got.ScopeType)
	}
	if got.BalanceMicroUSD == nil || *got.BalanceMicroUSD != 70_000_000 {
		t.Errorf("balance = %v, want 70_000_000", got.BalanceMicroUSD)
	}
	if got.UsedMicroUSD != 30_000_000 {
		t.Errorf("used = %d, want 30_000_000", got.UsedMicroUSD)
	}
	if got.RemainingMicroUSD != 70_000_000 {
		t.Errorf("remaining = %d, want 70_000_000", got.RemainingMicroUSD)
	}
}

func TestCompileForTenant_RejectsMissingBalance(t *testing.T) {
	db, mock := newSQLMock(t)
	defer db.Close()
	pub := newMockPublisher()
	svc := NewAmountProjectionService(db, pub)

	tenantID := uuid.New()
	mock.ExpectQuery("SELECT").
		WithArgs(tenantID).
		WillReturnError(sql.ErrNoRows)

	err := svc.CompileForTenant(context.Background(), tenantID)
	if err == nil {
		t.Fatal("expected error when tenant has no customer_balances row")
	}
}
```

- [ ] **Step 6.2: Run, confirm undefined**

```
go test ./internal/billing/ -run TestCompileForTenant -v
```

Expected: `undefined: (*AmountProjectionService).CompileForTenant`.

- [ ] **Step 6.3: Implement `CompileForTenant`**

Append to `internal/billing/amount_projection.go`:

```go
// CompileForTenant rebuilds the AmountState projection for a tenant
// under the lifetime period using balance semantics:
//   - BalanceMicroUSD = customer_balances.balance_micro_usd (authoritative)
//   - UsedMicroUSD    = total_topup_micro_usd - balance_micro_usd
//   - RemainingMicroUSD = balance_micro_usd  (mirrors balance for read uniformity)
//   - HardLimitMicroUSD = 0 (tenant has no cap; balance is the bound)
//
// Revision is sourced from a per-tenant counter or — until the dedicated
// counter exists — derived from updated_at unix-ms. For Phase 1 we use
// updated_at_unix_ms as a monotonic surrogate; reconcile / repair tooling
// MUST be aware this is unconditional non-decrease per real DB write.
func (s *AmountProjectionService) CompileForTenant(ctx context.Context, tenantID uuid.UUID) error {
	var row struct {
		TenantID            uuid.UUID `db:"tenant_id"`
		BalanceMicroUSD     int64     `db:"balance_micro_usd"`
		TotalTopupMicroUSD  int64     `db:"total_topup_micro_usd"`
	}
	const query = `
		SELECT tenant_id, balance_micro_usd, total_topup_micro_usd
		FROM customer_balances
		WHERE tenant_id = $1
	`
	if err := s.db.GetContext(ctx, &row, query, tenantID); err != nil {
		return fmt.Errorf("amount_projection: load tenant %s: %w", tenantID, err)
	}

	balance := row.BalanceMicroUSD
	used := row.TotalTopupMicroUSD - row.BalanceMicroUSD
	if used < 0 {
		used = 0
	}
	now := s.now()
	state := &dataplane.AmountState{
		ScopeType:         "tenant",
		ScopeID:           tenantID.String(),
		HardLimitMicroUSD: 0,
		BalanceMicroUSD:   &balance,
		UsedMicroUSD:      used,
		RemainingMicroUSD: balance,
		Revision:          now.UnixMilli(), // monotonic surrogate; see comment above
		PeriodKind:        "lifetime",
		PeriodID:          "lifetime",
		UpdatedAtUnixMs:   now.UnixMilli(),
	}
	return s.pub.WriteAmountState(ctx, state)
}
```

- [ ] **Step 6.4: Run tests to verify pass**

```
go test ./internal/billing/ -run TestCompileForTenant -v
```

Expected: PASS.

- [ ] **Step 6.5: Commit**

```
git add internal/billing/amount_projection.go internal/billing/amount_projection_test.go
git commit -m "feat(billing): add AmountProjectionService.CompileForTenant

Balance semantics per spec §7.5.2 — BalanceMicroUSD authoritative,
HardLimit set to 0. Revision uses updated_at_unix_ms as monotonic
surrogate until a dedicated counter lands."
```

---

## Task 7: AmountProjectionService — `CompileForWorkspace`

**Files:**
- Modify: `D:\github\tokenplatform-control-server\internal\billing\amount_projection.go`
- Modify: `D:\github\tokenplatform-control-server\internal\billing\amount_projection_test.go`

> Workspace scope is cap semantics. Aggregate `used = SUM(api_key_spend_states.used_micro_usd)` across all keys belonging to the workspace; HardLimit comes from `workspaces.spend_limit_usd` (NULL ⇒ unbounded ⇒ HardLimit=0 means "ignore"). For Phase 1 we materialize **only the leaf workspace** projection per call; the lineage walk that triggers CompileForWorkspace for each ancestor lives in a higher-level orchestrator (Task 9) since one fact-event affects multiple ancestors.

- [ ] **Step 7.1: Write failing test**

Append:

```go
func TestCompileForWorkspace_AggregatesAcrossKeys(t *testing.T) {
	db, mock := newSQLMock(t)
	defer db.Close()
	pub := newMockPublisher()
	svc := NewAmountProjectionService(db, pub)

	wsID := uuid.MustParse("00000000-0000-0000-0000-000000000bbb")
	// workspace cap = 200 USD, sum of used = 45 USD across 3 keys
	mock.ExpectQuery("SELECT").
		WithArgs(wsID).
		WillReturnRows(mock.NewRows([]string{
			"workspace_id", "spend_limit_usd", "total_used_micro_usd",
		}).AddRow(wsID, 200.0, int64(45_000_000)))

	if err := svc.CompileForWorkspace(context.Background(), wsID); err != nil {
		t.Fatalf("CompileForWorkspace: %v", err)
	}
	got := pub.lastWrittenState
	if got.ScopeType != "workspace" {
		t.Errorf("scope_type = %q, want workspace", got.ScopeType)
	}
	if got.HardLimitMicroUSD != 200_000_000 {
		t.Errorf("hard_limit = %d, want 200_000_000", got.HardLimitMicroUSD)
	}
	if got.UsedMicroUSD != 45_000_000 {
		t.Errorf("used = %d, want 45_000_000", got.UsedMicroUSD)
	}
	if got.RemainingMicroUSD != 155_000_000 {
		t.Errorf("remaining = %d, want 155_000_000", got.RemainingMicroUSD)
	}
	if got.BalanceMicroUSD != nil {
		t.Error("workspace must not set BalanceMicroUSD")
	}
}
```

- [ ] **Step 7.2: Run, confirm undefined**

```
go test ./internal/billing/ -run TestCompileForWorkspace -v
```

Expected: undefined.

- [ ] **Step 7.3: Implement `CompileForWorkspace`**

Append:

```go
// CompileForWorkspace rebuilds the AmountState projection for a single
// workspace (cap semantics). Aggregates used spend across all api_keys in
// the workspace from api_key_spend_states.
//
// Spec §11.2 step 8 lists workspace lineage as a follow-up after tenant/
// key — the per-workspace compile here is the leaf primitive; ancestor
// fanout is the caller's responsibility (Task 9 orchestrator).
func (s *AmountProjectionService) CompileForWorkspace(ctx context.Context, workspaceID uuid.UUID) error {
	var row struct {
		WorkspaceID        uuid.UUID       `db:"workspace_id"`
		SpendLimitUSD      sql.NullFloat64 `db:"spend_limit_usd"`
		TotalUsedMicroUSD  sql.NullInt64   `db:"total_used_micro_usd"`
	}
	const query = `
		SELECT w.id AS workspace_id,
		       w.spend_limit_usd,
		       COALESCE(SUM(s.used_micro_usd), 0) AS total_used_micro_usd
		FROM workspaces w
		LEFT JOIN api_keys k        ON k.workspace_id = w.id
		LEFT JOIN api_key_spend_states s ON s.api_key_id = k.id
		WHERE w.id = $1
		GROUP BY w.id, w.spend_limit_usd
	`
	if err := s.db.GetContext(ctx, &row, query, workspaceID); err != nil {
		return fmt.Errorf("amount_projection: load workspace %s: %w", workspaceID, err)
	}

	hardLimit := int64(0)
	if row.SpendLimitUSD.Valid {
		hardLimit = int64(row.SpendLimitUSD.Float64 * 1_000_000)
	}
	used := int64(0)
	if row.TotalUsedMicroUSD.Valid {
		used = row.TotalUsedMicroUSD.Int64
	}
	remaining := hardLimit - used
	if remaining < 0 {
		remaining = 0
	}
	now := s.now()
	state := &dataplane.AmountState{
		ScopeType:         "workspace",
		ScopeID:           workspaceID.String(),
		HardLimitMicroUSD: hardLimit,
		UsedMicroUSD:      used,
		RemainingMicroUSD: remaining,
		Revision:          now.UnixMilli(),
		PeriodKind:        "lifetime",
		PeriodID:          "lifetime",
		UpdatedAtUnixMs:   now.UnixMilli(),
	}
	return s.pub.WriteAmountState(ctx, state)
}
```

> Verify the actual `workspaces` table column names (`id`, `spend_limit_usd`) match — if the schema names differ, adjust the SELECT. Run `go build ./internal/billing/...` after editing to surface mismatches.

- [ ] **Step 7.4: Run tests to verify pass**

```
go test ./internal/billing/ -run TestCompileForWorkspace -v
```

Expected: PASS.

- [ ] **Step 7.5: Commit**

```
git add internal/billing/amount_projection.go internal/billing/amount_projection_test.go
git commit -m "feat(billing): add AmountProjectionService.CompileForWorkspace

Aggregates SUM(used_micro_usd) across all keys in workspace.
Cap semantics — no BalanceMicroUSD."
```

---

## Task 8: Helper `CompileForRequestImpact` — fan out to all affected scopes

**Files:**
- Modify: `D:\github\tokenplatform-control-server\internal\billing\amount_projection.go`
- Modify: `D:\github\tokenplatform-control-server\internal\billing\amount_projection_test.go`

> One request-finalize event affects: 1 tenant + 1 key + N workspaces (lineage). This helper does the lineage walk so Task 9 (gatewayevents hook) and Task 10 (Topup hook) call a single entry point.

- [ ] **Step 8.1: Write failing test**

```go
func TestCompileForRequestImpact_TouchesAllScopes(t *testing.T) {
	db, mock := newSQLMock(t)
	defer db.Close()
	pub := newMockPublisher()
	svc := NewAmountProjectionService(db, pub)

	tenantID := uuid.New()
	keyID := uuid.New()
	wsLeafID := uuid.New()
	wsParentID := uuid.New()

	// Tenant lookup
	mock.ExpectQuery("SELECT").
		WithArgs(tenantID).
		WillReturnRows(mock.NewRows([]string{
			"tenant_id", "balance_micro_usd", "total_topup_micro_usd",
		}).AddRow(tenantID, int64(50_000_000), int64(100_000_000)))
	// Workspace ancestors lookup (recursive)
	mock.ExpectQuery("WITH RECURSIVE").
		WithArgs(wsLeafID).
		WillReturnRows(mock.NewRows([]string{"id"}).AddRow(wsLeafID).AddRow(wsParentID))
	// Workspace leaf
	mock.ExpectQuery("SELECT").
		WithArgs(wsLeafID).
		WillReturnRows(mock.NewRows([]string{
			"workspace_id", "spend_limit_usd", "total_used_micro_usd",
		}).AddRow(wsLeafID, 50.0, int64(20_000_000)))
	// Workspace parent
	mock.ExpectQuery("SELECT").
		WithArgs(wsParentID).
		WillReturnRows(mock.NewRows([]string{
			"workspace_id", "spend_limit_usd", "total_used_micro_usd",
		}).AddRow(wsParentID, 200.0, int64(40_000_000)))
	// Key
	mock.ExpectQuery("SELECT").
		WithArgs(keyID).
		WillReturnRows(mock.NewRows([]string{
			"api_key_id", "spend_limit_usd", "used_micro_usd", "revision",
		}).AddRow(keyID, 30.0, int64(10_000_000), int64(2)))

	err := svc.CompileForRequestImpact(context.Background(), RequestImpact{
		TenantID:    tenantID,
		KeyID:       keyID,
		WorkspaceID: wsLeafID,
	})
	if err != nil {
		t.Fatalf("CompileForRequestImpact: %v", err)
	}
	if pub.publishCount != 4 {
		t.Errorf("publish count = %d, want 4 (1 tenant + 2 workspaces + 1 key)", pub.publishCount)
	}
}
```

- [ ] **Step 8.2: Run, confirm undefined**

```
go test ./internal/billing/ -run TestCompileForRequestImpact -v
```

Expected: undefined.

- [ ] **Step 8.3: Implement helper**

Append:

```go
// RequestImpact identifies the scopes affected by a single billable event
// (request finalize or topup). The orchestrator uses this to call the
// per-scope compile primitives in a deterministic order.
type RequestImpact struct {
	TenantID    uuid.UUID
	KeyID       uuid.UUID  // zero value ⇒ tenant-only event (e.g. topup)
	WorkspaceID uuid.UUID  // zero value ⇒ tenant-only event
}

// CompileForRequestImpact recompiles all AmountState projections affected
// by a single fact event. Order: tenant → workspace ancestors (root→leaf)
// → key. Errors on any step do NOT short-circuit the rest — partial
// success is preferable to total failure for an observability projection.
//
// Returns the FIRST error encountered (callers should also check the
// publish counter via metrics). All publishes are logged with their
// scope identifiers for triage.
func (s *AmountProjectionService) CompileForRequestImpact(ctx context.Context, imp RequestImpact) error {
	var firstErr error
	record := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	// 1. Tenant
	if imp.TenantID != uuid.Nil {
		record(s.CompileForTenant(ctx, imp.TenantID))
	}

	// 2. Workspace lineage (root → leaf)
	if imp.WorkspaceID != uuid.Nil {
		ancestors, err := s.loadWorkspaceLineage(ctx, imp.WorkspaceID)
		if err != nil {
			record(fmt.Errorf("load workspace lineage: %w", err))
		} else {
			for _, wsID := range ancestors {
				record(s.CompileForWorkspace(ctx, wsID))
			}
		}
	}

	// 3. Key
	if imp.KeyID != uuid.Nil {
		record(s.CompileForKey(ctx, imp.KeyID))
	}

	return firstErr
}

// loadWorkspaceLineage returns the lineage from root to leaf (inclusive)
// for the given workspace_id. Uses recursive CTE — caller must guarantee
// max depth is bounded (spec §3.1: workspace nesting ≤ 5 levels).
func (s *AmountProjectionService) loadWorkspaceLineage(ctx context.Context, leafID uuid.UUID) ([]uuid.UUID, error) {
	const query = `
		WITH RECURSIVE lineage AS (
			SELECT id, parent_id, 1 AS depth
			FROM workspaces
			WHERE id = $1
			UNION ALL
			SELECT w.id, w.parent_id, l.depth + 1
			FROM workspaces w
			JOIN lineage l ON w.id = l.parent_id
			WHERE l.depth < 5
		)
		SELECT id FROM lineage ORDER BY depth DESC
	`
	var ids []uuid.UUID
	if err := s.db.SelectContext(ctx, &ids, query, leafID); err != nil {
		return nil, err
	}
	return ids, nil
}
```

> Verify the actual `workspaces.parent_id` column name — if it's `parent_workspace_id` or similar, adjust. Use `\d workspaces` in psql or check `migrations/` for the source.

- [ ] **Step 8.4: Run tests to verify pass**

```
go test ./internal/billing/ -run TestCompileForRequestImpact -v
```

Expected: PASS.

- [ ] **Step 8.5: Commit**

```
git add internal/billing/amount_projection.go internal/billing/amount_projection_test.go
git commit -m "feat(billing): add CompileForRequestImpact for full-fanout

Walks workspace lineage (root→leaf, capped at depth 5 per spec §3.1)
and recompiles tenant + workspaces + key in deterministic order.
Partial-success semantics — first error returned but all scopes
attempted."
```

---

## Task 9: Hook `CompileForRequestImpact` into `IngestRequestEvent`

**Files:**
- Modify: `D:\github\tokenplatform-control-server\internal\gatewayevents\repository.go`
- Modify: `D:\github\tokenplatform-control-server\internal\gatewayevents\repository_test.go`

> Per spec §7.5.1, the hook fires AFTER the 5-step DB transaction commits, in parallel with the existing `WriteKeySpendStateQuiet` call (the existing post-commit publisher action at `repository.go:95-112`). Failure of the projection refresh MUST NOT roll back the request fact transaction.

- [ ] **Step 9.1: Add `AmountProjector` interface to repository**

Add near the existing `Repository` interface or struct in `internal/gatewayevents/repository.go`:

```go
// AmountProjector recompiles AmountState projections for the scopes
// affected by a billable event. Implemented by *billing.AmountProjectionService.
// Wired in cmd/server/main.go.
type AmountProjector interface {
	CompileForRequestImpact(ctx context.Context, imp billing.RequestImpact) error
}
```

> Add `"github.com/tokenplatform/control-server/internal/billing"` to the import block. If this introduces a circular dependency, hoist the `RequestImpact` type into a neutral package (e.g. `internal/dataplane/`) — check first with `go build ./...`.

- [ ] **Step 9.2: Modify `sqlxRepository` struct + constructor to accept the projector**

Find the existing `sqlxRepository` struct and constructor (the exploration noted them in `repository.go`). Modify:

```go
type sqlxRepository struct {
	db        *sqlx.DB
	pub       publisher.Publisher
	projector AmountProjector // optional; nil ⇒ projection refresh skipped
	// ... existing fields ...
}

// NewSQLXRepository builds the repository. If projector is nil, AmountState
// refresh is skipped (used in tests that don't exercise the projection path).
func NewSQLXRepository(db *sqlx.DB, pub publisher.Publisher, projector AmountProjector) *sqlxRepository {
	return &sqlxRepository{db: db, pub: pub, projector: projector}
}
```

> Update existing call sites of `NewSQLXRepository` (most likely just `cmd/server/main.go`) — Task 12 wires the new arg.

- [ ] **Step 9.3: Write failing test**

> **Setup precondition:** Before writing this test, find the existing happy-path `TestIngestRequestEvent_*` function in `internal/gatewayevents/repository_test.go` and note exactly how it constructs a valid `*RequestEvent` (which fields are required to pass the 5-step transaction). Mirror that fixture below — the placeholder `/* required fields */` MUST be filled with the same fields the working test uses, or the new test will fail in the DB layer instead of reaching the projector hook.

Append to `internal/gatewayevents/repository_test.go`:

```go
type mockAmountProjector struct {
	lastImpact billing.RequestImpact
	calls      int
	err        error
}

func (m *mockAmountProjector) CompileForRequestImpact(ctx context.Context, imp billing.RequestImpact) error {
	m.lastImpact = imp
	m.calls++
	return m.err
}

// buildHappyPathRequestEvent mirrors the fixture the existing happy-path
// test uses. Update the field list to match the actual RequestEvent
// struct in repository.go before running.
func buildHappyPathRequestEvent(tenantID, keyID, wsID uuid.UUID) *RequestEvent {
	return &RequestEvent{
		EventID:           uuid.New(),
		TenantID:          tenantID,
		APIKeyID:          keyID,
		WorkspaceID:       wsID,
		// Copy remaining required fields from the existing happy-path
		// fixture in this file (e.g. ProviderAccountID, CostMicroUSD,
		// InputTokens, OutputTokens, Timestamp).
	}
}

func TestIngestRequestEvent_TriggersAmountProjection(t *testing.T) {
	db, mockDB := newRepositorySQLMock(t) // existing helper in this file
	defer db.Close()
	mockPub := newMockPublisher() // existing helper
	mp := &mockAmountProjector{}
	repo := NewSQLXRepository(db, mockPub, mp)

	tenantID, keyID, wsID := uuid.New(), uuid.New(), uuid.New()
	expectHappyPathQueries(mockDB, tenantID, keyID, wsID) // existing helper

	evt := buildHappyPathRequestEvent(tenantID, keyID, wsID)
	if _, err := repo.IngestRequestEvent(context.Background(), evt); err != nil {
		t.Fatalf("IngestRequestEvent: %v", err)
	}
	if mp.lastImpact.TenantID != tenantID ||
		mp.lastImpact.KeyID != keyID ||
		mp.lastImpact.WorkspaceID != wsID {
		t.Errorf("CompileForRequestImpact called with %+v, want tenant=%s key=%s ws=%s",
			mp.lastImpact, tenantID, keyID, wsID)
	}
}

func TestIngestRequestEvent_ProjectionFailureDoesNotRollback(t *testing.T) {
	db, mockDB := newRepositorySQLMock(t)
	defer db.Close()
	mockPub := newMockPublisher()
	mp := &mockAmountProjector{err: errors.New("redis down")}
	repo := NewSQLXRepository(db, mockPub, mp)

	tenantID, keyID, wsID := uuid.New(), uuid.New(), uuid.New()
	expectHappyPathQueries(mockDB, tenantID, keyID, wsID)

	evt := buildHappyPathRequestEvent(tenantID, keyID, wsID)
	result, err := repo.IngestRequestEvent(context.Background(), evt)
	if err != nil {
		t.Fatalf("IngestRequestEvent must succeed despite projection failure: %v", err)
	}
	if result == nil {
		t.Fatal("expected DeductionResult, got nil")
	}
	if mp.calls != 1 {
		t.Errorf("projection called %d times, want 1", mp.calls)
	}
}
```

> If `newRepositorySQLMock` / `expectHappyPathQueries` / `newMockPublisher` don't exist as helpers in the file, copy the inline mock-setup code from the existing happy-path test verbatim into both new tests. Do NOT introduce a new mock library.

- [ ] **Step 9.4: Run, confirm test fails because hook is missing**

```
go test ./internal/gatewayevents/ -run TestIngestRequestEvent_TriggersAmountProjection -v
```

Expected: `mp.lastImpact.TenantID = nil uuid` (hook not yet called).

- [ ] **Step 9.5: Implement post-commit hook**

Find the post-commit section in `IngestRequestEvent` (per exploration, around L95-112 — search for the call to `WriteKeySpendStateQuiet` or `WriteKeySpendState`). Add the projection refresh AFTER that, BEFORE returning:

```go
// existing post-commit publish:
if r.pub != nil {
	if err := r.pub.WriteKeySpendStateQuiet(ctx, evt.APIKeyID.String(), result.KeySpendState); err != nil {
		slog.Warn("write key spend state failed", "key_id", evt.APIKeyID, "error", err)
	}
}

// NEW: AmountState projection refresh (best-effort, never rolls back tx)
if r.projector != nil {
	imp := billing.RequestImpact{
		TenantID:    evt.TenantID,
		KeyID:       evt.APIKeyID,
		WorkspaceID: evt.WorkspaceID,
	}
	if err := r.projector.CompileForRequestImpact(ctx, imp); err != nil {
		slog.Warn("amount_state projection refresh failed",
			"tenant_id", imp.TenantID,
			"key_id", imp.KeyID,
			"workspace_id", imp.WorkspaceID,
			"error", err,
		)
		// intentionally swallow — DB tx already committed; projection
		// drift is recoverable via reconcile (Phase 5).
	}
}
```

> Add `"log/slog"` to imports if not already present.

- [ ] **Step 9.6: Run tests to verify pass**

```
go test ./internal/gatewayevents/ -run TestIngestRequestEvent -v
```

Expected: all PASS.

- [ ] **Step 9.7: Commit**

```
git add internal/gatewayevents/repository.go internal/gatewayevents/repository_test.go
git commit -m "feat(gatewayevents): trigger amount_state projection after IngestRequestEvent commit

Best-effort: projection failure is logged but never rolls back the
request fact transaction. Per spec §7.5.1, projection refresh runs
in parallel with existing KeySpendState publish."
```

---

## Task 10: Hook `CompileForTenant` into `Topup` post-commit

**Files:**
- Modify: `D:\github\tokenplatform-control-server\internal\billing\balance_service.go`
- Modify: `D:\github\tokenplatform-control-server\internal\billing\balance_service_test.go`

> Per spec §7.5.3, topup must trigger immediate AmountState refresh — "不能等 reconcile 周期". Topup only affects tenant scope (no key/workspace impact), so we call `CompileForTenant` directly.

- [ ] **Step 10.1: Add projector interface + wire into `billing.Service`**

In `internal/billing/balance_service.go`, define a narrow interface (just the method `Topup` actually needs) and modify the struct + constructor to depend on the interface:

```go
// tenantAmountProjector is the narrow surface billing.Service needs for
// post-topup AmountState refresh. Implemented by *AmountProjectionService;
// tests substitute a fake. Kept package-private — external callers wire
// the concrete type via NewService.
type tenantAmountProjector interface {
	CompileForTenant(ctx context.Context, tenantID uuid.UUID) error
}

type Service struct {
	repo      Repository
	bus       eventbus.Bus
	projector tenantAmountProjector // nil ⇒ projection refresh skipped
}

// NewService now takes an optional projector. Pass *AmountProjectionService
// in production; nil in tests that don't exercise the projection hook.
func NewService(repo Repository, bus eventbus.Bus, projector tenantAmountProjector) *Service {
	return &Service{repo: repo, bus: bus, projector: projector}
}
```

> Existing call sites of `NewService` (probably only `cmd/server/main.go`) need a third argument — Task 12 wires the production value; existing tests that don't use the projector pass `nil`.

- [ ] **Step 10.2: Write failing test**

Append to `internal/billing/balance_service_test.go`:

```go
type fakeTenantProjector struct {
	tenantCalls map[uuid.UUID]int
	err         error
}

func newFakeTenantProjector() *fakeTenantProjector {
	return &fakeTenantProjector{tenantCalls: map[uuid.UUID]int{}}
}

func (f *fakeTenantProjector) CompileForTenant(ctx context.Context, tenantID uuid.UUID) error {
	f.tenantCalls[tenantID]++
	return f.err
}

func TestTopup_TriggersAmountStateRefresh(t *testing.T) {
	repo := newMockRepo()      // existing helper in this file
	bus := eventbus.NewInMemory()
	projector := newFakeTenantProjector()
	svc := NewService(repo, bus, projector)

	tenantID := uuid.New()
	if _, err := svc.Topup(context.Background(), tenantID, 50.0, "idem-1"); err != nil {
		t.Fatalf("Topup: %v", err)
	}
	if projector.tenantCalls[tenantID] != 1 {
		t.Errorf("CompileForTenant called %d times for %s, want 1",
			projector.tenantCalls[tenantID], tenantID)
	}
}

func TestTopup_ProjectionFailureDoesNotRollbackTopup(t *testing.T) {
	repo := newMockRepo()
	bus := eventbus.NewInMemory()
	projector := newFakeTenantProjector()
	projector.err = errors.New("redis down")
	svc := NewService(repo, bus, projector)

	tenantID := uuid.New()
	result, err := svc.Topup(context.Background(), tenantID, 50.0, "idem-1")
	if err != nil {
		t.Fatalf("Topup must succeed despite projection error: %v", err)
	}
	if result == nil {
		t.Fatal("nil TopupResult")
	}
	if projector.tenantCalls[tenantID] != 1 {
		t.Errorf("CompileForTenant should still be invoked once; got %d", projector.tenantCalls[tenantID])
	}
}
```

> The existing `newMockRepo()` helper is assumed to be present in `balance_service_test.go`. If not, mirror the mock pattern from sibling test files (e.g. `cost_calculator_test.go`).

- [ ] **Step 10.3: Run, confirm test fails**

```
cd D:\github\tokenplatform-control-server
go test ./internal/billing/ -run TestTopup_TriggersAmountStateRefresh -v
```

Expected: `projector.tenantCalls[tenantID] = 0`.

- [ ] **Step 10.4: Implement post-commit hook in `Topup`**

Locate `Topup` in `balance_service.go` (per exploration, around L35-67). Add post-publish:

```go
func (s *Service) Topup(ctx context.Context, tenantID uuid.UUID, amountUSD float64, idempotencyKey string) (*TopupResult, error) {
	result, err := s.repo.TopupTx(ctx, tenantID, amountUSD, idempotencyKey)
	if err != nil {
		return nil, err
	}
	// existing: publish BalanceUpdated event on bus
	if s.bus != nil {
		s.bus.Publish(BalanceUpdated{TenantID: tenantID, NewBalanceMicroUSD: result.NewBalanceMicroUSD})
	}
	// NEW: AmountState projection refresh (best-effort, post-tx)
	if s.projector != nil {
		if err := s.projector.CompileForTenant(ctx, tenantID); err != nil {
			slog.Warn("amount_state projection refresh failed after topup",
				"tenant_id", tenantID,
				"error", err,
			)
			// per spec §7.5.3: do NOT rollback topup; record alarm and
			// rely on reconcile to backfill projection.
		}
	}
	return result, nil
}
```

- [ ] **Step 10.5: Run tests to verify pass**

```
go test ./internal/billing/ -run TestTopup -v
```

Expected: PASS.

- [ ] **Step 10.6: Commit**

```
git add internal/billing/balance_service.go internal/billing/balance_service_test.go
git commit -m "feat(billing): trigger AmountState refresh after Topup commit

Per spec §7.5.3, topup must immediately refresh tenant projection;
cannot wait for reconcile. Failure is logged but never rolls back
the topup transaction."
```

---

## Task 11: Period boundary cron — DEFERRED to Phase 2

> **Decision:** Phase 1 ships **lifetime period only** for tenant + key + workspace projections (`CompileForTenant/Key/Workspace` all emit `PeriodKind="lifetime", PeriodID="lifetime"`). Lifetime never rolls over, so the per-tenant period boundary cron from spec §8.1 has nothing to pre-generate at Phase 1.
>
> The cron belongs in the Phase 2 plan, alongside:
> - Adding `(periodKind, periodID)` parameters to the `Compile*` methods
> - Per-tenant timezone resolution
> - Aggregate-truth tables that support monthly/yearly bucketing (currently `customer_balances` is lifetime-only)
>
> Phase 1 acceptance does NOT require the cron. Skip directly to Task 12 (wiring).

---

## Task 12: Wire `AmountProjectionService` in `cmd/server/main.go`

**Files:**
- Modify: `D:\github\tokenplatform-control-server\cmd\server\main.go`

- [ ] **Step 12.1: Wire the new service after publisher is built**

Find the publisher construction (`publisher.NewRedisPublisher(...)`). After it, add:

```go
// AmountState projection (Phase 1 — parallel publish with KeySpendState)
amountProjector := billing.NewAmountProjectionService(d.sqlxDB, redisPub)

// Wire into gatewayevents repository (replace existing call site)
gatewayEventsRepo := gatewayevents.NewSQLXRepository(d.sqlxDB, redisPub, amountProjector)

// Wire into billing service (replace existing call site)
billingSvc := billing.NewService(billing.NewSQLXRepository(d.sqlxDB), d.bus, amountProjector)
```

> Search for the existing `gatewayevents.NewSQLXRepository(` and `billing.NewService(` call sites first — they're likely in the same `main.go`. Tasks 9 + 10 already changed their signatures, so the build will fail until both call sites are updated.

- [ ] **Step 12.2: Build the binary to verify wiring compiles**

```
cd D:\github\tokenplatform-control-server
go build ./cmd/server/...
```

Expected: success.

- [ ] **Step 12.3: Run the full test suite to catch regressions**

```
go test ./...
```

Expected: all PASS.

- [ ] **Step 12.4: Commit**

```
git add cmd/server/main.go
git commit -m "feat(server): wire AmountProjectionService

Phase 1 complete: AmountState projection parallel-publishes alongside
KeySpendState on every IngestRequestEvent / Topup."
```

---

## Task 13: Manual smoke test against staging Redis

**Files:** none (operational)

> Phase 1 has no gateway consumer, so e2e validation is via Redis introspection.

- [ ] **Step 13.1: Deploy control-server to staging**

```
# follow normal deploy procedure
```

- [ ] **Step 13.2: Trigger a known event (Topup an account)**

Use a staging admin tool / curl to topup a test tenant by 10 USD.

- [ ] **Step 13.3: Verify Redis has the projection**

```
redis-cli -h staging-redis HGET gw:amount_state "tenant:<test-tenant-uuid>:lifetime:lifetime"
```

Expected: JSON containing `"scope_type":"tenant"`, `"balance_micro_usd":<expected>`, `"period_kind":"lifetime"`, monotonic `"revision"`.

- [ ] **Step 13.4: Verify pub/sub channel receives updates**

In a separate terminal during step 13.2:

```
redis-cli -h staging-redis SUBSCRIBE gw:amount_state:update
```

Expected: a message with `{"scope_type":"tenant","scope_id":"<uuid>","period_kind":"lifetime","period_id":"lifetime","revision":...}` arrives within ~1 second of topup.

- [ ] **Step 13.5: Verify parallel KeySpendState path still works**

```
redis-cli -h staging-redis HGET gw:key_spend_state "<some-key-uuid>"
```

Expected: still populated as before — Phase 1 changed nothing about the existing channel.

- [ ] **Step 13.6: Document smoke test result**

Update the spec or add a brief note in `docs/superpowers/specs/2026-05-09-gateway-billing-master.md` deployment log: "Phase 1 deployed YYYY-MM-DD; smoke test passed."

---

## Out-of-band: rollback plan

If Phase 1 misbehaves on staging/prod:

1. **Symptom: extra Redis write load** → set `amountProjector = nil` in `gatewayevents.NewSQLXRepository(...)` and `billing.NewService(...)` calls in `main.go`, redeploy. The hooks are nil-safe (Tasks 9 & 10 explicitly guard `if r.projector != nil`).
2. **Symptom: cron CPU/IO spike** → `periodCron.Stop()` (or remove `Start()` call) and redeploy.
3. **No DB schema changes in Phase 1**, so rollback is a binary swap.

---

## Phase 1 Completion Criteria

- [ ] `gw:amount_state` Hash populated for tenants & keys after each IngestRequestEvent / Topup
- [ ] `gw:amount_state:update` channel emits messages on every projection write
- [ ] Existing `gw:key_spend_state` channel unaffected (KeySpendState path still works)
- [ ] All control-server `go test ./...` green
- [ ] Manual smoke test §13 passes on staging
- [ ] No DB schema migrations required (uses existing aggregates)

When all checked, brainstorm Phase 2 plan (gateway-side `AmountStateStore` + LRU + subscriber).
