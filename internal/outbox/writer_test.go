package outbox

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakePG struct {
	execSQL   string
	execArgs  []any
	execTag   pgconn.CommandTag
	execErr   error
	execCount int
}

func (f *fakePG) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.execCount++
	f.execSQL = sql
	f.execArgs = append([]any(nil), args...)
	return f.execTag, f.execErr
}
func (f *fakePG) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, nil }
func (f *fakePG) QueryRow(context.Context, string, ...any) pgx.Row        { return nil }
func (f *fakePG) Begin(context.Context) (pgx.Tx, error)                   { return nil, nil }
func (f *fakePG) Ping(context.Context) error                              { return nil }
func (f *fakePG) Close()                                                  {}

func TestPGWriter_InsertSuccess(t *testing.T) {
	pg := &fakePG{execTag: pgconn.NewCommandTag("INSERT 0 1")}
	w := NewPGWriter(pg)
	err := w.Insert(context.Background(), KindUsage, "req-1", []byte(`{"a":1}`))
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if pg.execCount != 1 {
		t.Fatalf("exec count = %d, want 1", pg.execCount)
	}
	if len(pg.execArgs) != 3 {
		t.Fatalf("exec args = %d, want 3", len(pg.execArgs))
	}
	if pg.execArgs[0] != "req-1" {
		t.Fatalf("arg[0] request_id = %v", pg.execArgs[0])
	}
	if pg.execArgs[1] != string(KindUsage) {
		t.Fatalf("arg[1] kind = %v", pg.execArgs[1])
	}
}

func TestPGWriter_NilClient(t *testing.T) {
	var w *PGWriter
	if err := w.Insert(context.Background(), KindUsage, "r", []byte("{}")); !errors.Is(err, ErrWriterDisabled) {
		t.Fatalf("expected ErrWriterDisabled, got %v", err)
	}
}

func TestPGWriter_RejectsEmptyKind(t *testing.T) {
	w := NewPGWriter(&fakePG{execTag: pgconn.NewCommandTag("INSERT 0 1")})
	if err := w.Insert(context.Background(), "", "r", []byte("{}")); err == nil {
		t.Fatal("expected empty-kind error")
	}
}

func TestPGWriter_RejectsEmptyPayload(t *testing.T) {
	w := NewPGWriter(&fakePG{execTag: pgconn.NewCommandTag("INSERT 0 1")})
	if err := w.Insert(context.Background(), KindUsage, "r", nil); err == nil {
		t.Fatal("expected empty-payload error")
	}
}

func TestPGWriter_PropagatesDBError(t *testing.T) {
	want := errors.New("connection reset")
	pg := &fakePG{execErr: want}
	w := NewPGWriter(pg)
	err := w.Insert(context.Background(), KindUsage, "r", []byte("{}"))
	if err == nil || !errors.Is(err, want) {
		t.Fatalf("expected wrap of %v, got %v", want, err)
	}
}

func TestPGWriter_RejectsZeroRowsAffected(t *testing.T) {
	pg := &fakePG{execTag: pgconn.NewCommandTag("INSERT 0 0")}
	w := NewPGWriter(pg)
	if err := w.Insert(context.Background(), KindUsage, "r", []byte("{}")); err == nil {
		t.Fatal("expected rows_affected guard to fire")
	}
}
