package outbox

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type probeTx struct {
	execErr    error
	execTag    pgconn.CommandTag
	rolledBack bool
	committed  bool
}

func (t *probeTx) Begin(context.Context) (pgx.Tx, error) { return nil, errors.New("unused") }
func (t *probeTx) Commit(context.Context) error {
	t.committed = true
	return nil
}
func (t *probeTx) Rollback(context.Context) error {
	t.rolledBack = true
	return nil
}
func (t *probeTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, errors.New("unused")
}
func (t *probeTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }
func (t *probeTx) LargeObjects() pgx.LargeObjects                         { return pgx.LargeObjects{} }
func (t *probeTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, errors.New("unused")
}
func (t *probeTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return t.execTag, t.execErr
}
func (t *probeTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unused")
}
func (t *probeTx) QueryRow(context.Context, string, ...any) pgx.Row { return nil }
func (t *probeTx) Conn() *pgx.Conn                                  { return nil }

type probePG struct {
	tx       pgx.Tx
	beginErr error
}

func (p *probePG) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (p *probePG) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, nil }
func (p *probePG) QueryRow(context.Context, string, ...any) pgx.Row        { return nil }
func (p *probePG) Begin(context.Context) (pgx.Tx, error)                   { return p.tx, p.beginErr }
func (p *probePG) Ping(context.Context) error                              { return nil }
func (p *probePG) Close()                                                  {}

func TestProbeWritable_InsertsInsideRolledBackTransaction(t *testing.T) {
	tx := &probeTx{execTag: pgconn.NewCommandTag("INSERT 0 1")}
	if err := ProbeWritable(context.Background(), &probePG{tx: tx}); err != nil {
		t.Fatalf("ProbeWritable: %v", err)
	}
	if !tx.rolledBack {
		t.Fatal("probe transaction was not rolled back")
	}
	if tx.committed {
		t.Fatal("probe transaction must never commit")
	}
}

func TestProbeWritable_FailsWhenInsertCannotBePersisted(t *testing.T) {
	want := errors.New("permission denied")
	tx := &probeTx{execErr: want}
	err := ProbeWritable(context.Background(), &probePG{tx: tx})
	if err == nil || !errors.Is(err, want) {
		t.Fatalf("error = %v, want wrapped %v", err, want)
	}
	if !tx.rolledBack {
		t.Fatal("failed probe transaction was not rolled back")
	}
}
