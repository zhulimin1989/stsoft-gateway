package outbox

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// recordingRows replays a fixed result set as pgx.Rows. The worker only
// reads via Next + Scan; FieldDescriptions / Values / RawValues are
// stubbed out.
type recordingRows struct {
	data []claimedRow
	cur  int
	err  error
}

func (r *recordingRows) Close()                                       {}
func (r *recordingRows) Err() error                                   { return r.err }
func (r *recordingRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *recordingRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *recordingRows) Next() bool {
	if r.cur >= len(r.data) {
		return false
	}
	r.cur++
	return true
}
func (r *recordingRows) Scan(dest ...any) error {
	row := r.data[r.cur-1]
	*(dest[0].(*int64)) = row.id
	*(dest[1].(*string)) = row.requestID
	*(dest[2].(*string)) = string(row.eventType)
	*(dest[3].(*[]byte)) = row.payload
	*(dest[4].(*int)) = row.attemptCount
	*(dest[5].(*string)) = row.lastErrorPrev
	return nil
}
func (r *recordingRows) Values() ([]any, error) { return nil, nil }
func (r *recordingRows) RawValues() [][]byte    { return nil }
func (r *recordingRows) Conn() *pgx.Conn        { return nil }

// scalarRow stubs pgx.Row for the metrics query.
type scalarRow struct {
	pending, dead int64
	age           float64
}

func (s *scalarRow) Scan(dest ...any) error {
	*(dest[0].(*int64)) = s.pending
	*(dest[1].(*int64)) = s.dead
	*(dest[2].(*float64)) = s.age
	return nil
}

// workerFakePG is a richer test double than writer_test.go's fakePG:
// it routes claim/mark/reschedule/metrics queries by SQL substring so
// the worker can exercise full lifecycle in a single test.
type workerFakePG struct {
	mu            sync.Mutex
	pending       []claimedRow
	delivered     []int64
	deadLet       []int64
	resched       []int64
	stats         scalarRow
	queryRowCalls int // F9 (audit): spy for RefreshMetrics call count
}

func (p *workerFakePG) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case strings.Contains(sql, "status = 'delivered'"):
		p.delivered = append(p.delivered, args[0].(int64))
	case strings.Contains(sql, "status = 'dead_letter'"):
		p.deadLet = append(p.deadLet, args[1].(int64))
	default:
		// reschedule
		p.resched = append(p.resched, args[2].(int64))
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (p *workerFakePG) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := &recordingRows{data: append([]claimedRow(nil), p.pending...)}
	p.pending = nil // simulate the claim consuming them
	return out, nil
}

func (p *workerFakePG) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queryRowCalls++
	return &scalarRow{pending: p.stats.pending, dead: p.stats.dead, age: p.stats.age}
}

func (p *workerFakePG) Begin(context.Context) (pgx.Tx, error) { return nil, nil }
func (p *workerFakePG) Ping(context.Context) error            { return nil }
func (p *workerFakePG) Close()                                {}

type fakeReplayer struct {
	mu       sync.Mutex
	calls    []EventKind
	failKind EventKind
}

func (r *fakeReplayer) Replay(_ context.Context, k EventKind, _ string, _ []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, k)
	if r.failKind != "" && k == r.failKind {
		return errors.New("kafka still down")
	}
	return nil
}

type topicEventuallyCreatedReplayer struct {
	mu           sync.Mutex
	topicExists  bool
	calls        []EventKind
	payloads     [][]byte
	partitionKey []string
}

func (r *topicEventuallyCreatedReplayer) Replay(_ context.Context, k EventKind, partitionKey string, payload []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, k)
	r.partitionKey = append(r.partitionKey, partitionKey)
	r.payloads = append(r.payloads, append([]byte(nil), payload...))
	if !r.topicExists {
		return errors.New("kafka replay raw_body: [3] Unknown Topic Or Partition")
	}
	return nil
}

func (r *topicEventuallyCreatedReplayer) createTopic() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.topicExists = true
}

func TestWorker_DeliversPendingRow(t *testing.T) {
	pg := &workerFakePG{
		pending: []claimedRow{{
			id: 1, requestID: "req-1", eventType: KindUsage,
			payload: []byte(`{"x":1}`), attemptCount: 1,
		}},
	}
	rp := &fakeReplayer{}
	w := NewWorker(pg, rp, WorkerConfig{})
	w.sweep(context.Background())

	if len(rp.calls) != 1 || rp.calls[0] != KindUsage {
		t.Fatalf("replayer calls = %+v", rp.calls)
	}
	if len(pg.delivered) != 1 || pg.delivered[0] != 1 {
		t.Fatalf("delivered = %+v", pg.delivered)
	}
	if len(pg.deadLet) != 0 || len(pg.resched) != 0 {
		t.Fatalf("unexpected dead/resched: dead=%+v resched=%+v", pg.deadLet, pg.resched)
	}
}

func TestWorker_UnknownTopicThenReplayAfterTopicCreated(t *testing.T) {
	row := claimedRow{
		id: 42, requestID: "req-raw-42", eventType: KindRawBody,
		payload: []byte(`{"event_type":"raw_body","request_id":"req-raw-42"}`), attemptCount: 1,
	}
	pg := &workerFakePG{pending: []claimedRow{row}}
	rp := &topicEventuallyCreatedReplayer{}
	w := NewWorker(pg, rp, WorkerConfig{MaxAttempts: 3})

	w.sweep(context.Background())
	if len(pg.resched) != 1 || pg.resched[0] != row.id {
		t.Fatalf("unknown topic must reschedule outbox row, resched=%+v", pg.resched)
	}
	if len(pg.delivered) != 0 || len(pg.deadLet) != 0 {
		t.Fatalf("unknown topic must not mark delivered/dead, delivered=%+v dead=%+v", pg.delivered, pg.deadLet)
	}

	rp.createTopic()
	row.attemptCount = 2
	pg.mu.Lock()
	pg.pending = []claimedRow{row}
	pg.mu.Unlock()
	w.sweep(context.Background())

	if len(pg.delivered) != 1 || pg.delivered[0] != row.id {
		t.Fatalf("after topic creation row must be delivered, delivered=%+v", pg.delivered)
	}
	if len(pg.deadLet) != 0 {
		t.Fatalf("row must not dead-letter after successful replay, dead=%+v", pg.deadLet)
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if len(rp.calls) != 2 || rp.calls[0] != KindRawBody || rp.calls[1] != KindRawBody {
		t.Fatalf("expected two raw_body replay attempts, got %+v", rp.calls)
	}
	if string(rp.payloads[1]) != string(row.payload) || rp.partitionKey[1] != row.requestID {
		t.Fatalf("successful replay must preserve partition key and payload, partition=%q payload=%s", rp.partitionKey[1], string(rp.payloads[1]))
	}
}

func TestWorker_ReschedulesOnFailure(t *testing.T) {
	pg := &workerFakePG{
		pending: []claimedRow{{
			id: 2, requestID: "req-2", eventType: KindOps,
			payload: []byte(`{}`), attemptCount: 1,
		}},
	}
	rp := &fakeReplayer{failKind: KindOps}
	w := NewWorker(pg, rp, WorkerConfig{})
	w.sweep(context.Background())

	if len(pg.resched) != 1 || pg.resched[0] != 2 {
		t.Fatalf("resched = %+v", pg.resched)
	}
	if len(pg.delivered) != 0 || len(pg.deadLet) != 0 {
		t.Fatalf("unexpected delivered/dead: %+v / %+v", pg.delivered, pg.deadLet)
	}
}

func TestWorker_RescheduleSQLUsesTypedInterval(t *testing.T) {
	if strings.Contains(rescheduleSQL, "|| ' seconds'") {
		t.Fatalf("rescheduleSQL must not concatenate integer arg as text: %s", rescheduleSQL)
	}
	if !strings.Contains(rescheduleSQL, "make_interval(secs => $1::double precision)") {
		t.Fatalf("rescheduleSQL must cast $1 before interval arithmetic: %s", rescheduleSQL)
	}
}

func TestWorker_PromotesToDeadLetterAfterMaxAttempts(t *testing.T) {
	pg := &workerFakePG{
		pending: []claimedRow{{
			id: 3, requestID: "req-3", eventType: KindUsage,
			payload: []byte(`{}`), attemptCount: DefaultMaxAttempts, // claim already bumped to 12
		}},
	}
	rp := &fakeReplayer{failKind: KindUsage}
	w := NewWorker(pg, rp, WorkerConfig{})
	w.sweep(context.Background())

	if len(pg.deadLet) != 1 || pg.deadLet[0] != 3 {
		t.Fatalf("deadLetter = %+v", pg.deadLet)
	}
	if len(pg.resched) != 0 {
		t.Fatalf("unexpected reschedule: %+v", pg.resched)
	}
}

func TestWorker_PausedSkipsSweep(t *testing.T) {
	pg := &workerFakePG{
		pending: []claimedRow{{id: 4, requestID: "r", eventType: KindUsage, payload: []byte(`{}`), attemptCount: 1}},
	}
	rp := &fakeReplayer{}
	// paused is read by the worker goroutine and flipped by the test
	// goroutine — atomic.Bool so -race doesn't flag the cross-goroutine access.
	var paused atomic.Bool
	paused.Store(true)
	w := NewWorker(pg, rp, WorkerConfig{Paused: func() bool { return paused.Load() }})

	// Worker.Start calls newTicker twice (sweep + metrics). Hand each a
	// distinct channel so the test can tick the sweep timer in isolation
	// without races against the metrics refresh case.
	sweepTicker := newManualTicker()
	metricsTicker := newManualTicker()
	tickerCalls := 0
	w.newTicker = func(time.Duration) workerTicker {
		tickerCalls++
		if tickerCalls == 1 {
			return sweepTicker
		}
		return metricsTicker
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	defer w.Stop()

	sweepTicker.tick()
	time.Sleep(20 * time.Millisecond)

	if len(rp.calls) != 0 {
		t.Fatalf("paused worker still ran: %+v", rp.calls)
	}
	// Unpause: a tick now drains.
	paused.Store(false)
	sweepTicker.tick()
	deadline := time.After(time.Second)
	for {
		rp.mu.Lock()
		n := len(rp.calls)
		rp.mu.Unlock()
		if n == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("unpaused tick failed to drain")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

type manualTicker struct{ ch chan time.Time }

func newManualTicker() *manualTicker {
	return &manualTicker{ch: make(chan time.Time, 4)}
}
func (t *manualTicker) Chan() <-chan time.Time { return t.ch }
func (t *manualTicker) Stop()                  {}
func (t *manualTicker) tick()                  { t.ch <- time.Now() }

// F9 (audit): previously a self-described "smoke test" with no actionable
// assertion. Now asserts the stats query was actually issued. Prom-registry
// value verification stays under metrics_test integration; here we only
// guarantee refreshMetrics reaches the SQL layer.
func TestWorker_RefreshMetricsScansStats(t *testing.T) {
	pg := &workerFakePG{stats: scalarRow{pending: 5, dead: 1, age: 12.5}}
	rp := &fakeReplayer{}
	w := NewWorker(pg, rp, WorkerConfig{})

	w.refreshMetrics(context.Background())

	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.queryRowCalls == 0 {
		t.Fatalf("refreshMetrics must hit the stats QueryRow at least once; got 0 calls")
	}
}
