package admindebug

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

// publisher_outbox table schema is intentionally hardcoded here. Source:
// tokenplatform-publisher/migrations/0001_publisher_outbox.up.sql and
// tokenplatform-publisher/migrations/0004_actor_id.up.sql.
// Update this constant when publisher migrations change shape.
const (
	publisherOutboxTable = "publisher_outbox"
	outboxListCols       = "id, batch_id, seq_in_batch, op, redis_key, redis_field, redis_member, " +
		"status, attempt_count, last_error, method_name, caller_service, caller_trace_id, actor_id, " +
		"next_attempt_at, created_at, delivered_at"
	outboxDetailCols = "id, batch_id, seq_in_batch, op, redis_key, redis_field, redis_member, " +
		"payload, status, attempt_count, last_error, method_name, caller_service, caller_trace_id, actor_id, " +
		"next_attempt_at, created_at, delivered_at"
)

// outboxRow mirrors publisher_outbox columns the UI shows. payload kept
// as []byte so the UI can decide whether to render JSON / base64.
type outboxRow struct {
	ID             int64      `json:"id"`
	BatchID        string     `json:"batch_id"`
	SeqInBatch     int        `json:"seq_in_batch"`
	Op             string     `json:"op"`
	RedisKey       *string    `json:"redis_key,omitempty"`
	RedisField     *string    `json:"redis_field,omitempty"`
	RedisMember    *string    `json:"redis_member,omitempty"`
	Status         string     `json:"status"`
	AttemptCount   int        `json:"attempt_count"`
	LastError      *string    `json:"last_error,omitempty"`
	MethodName     string     `json:"method_name"`
	CallerService  *string    `json:"caller_service,omitempty"`
	CallerTraceID  *string    `json:"caller_trace_id,omitempty"`
	ActorID        *string    `json:"actor_id,omitempty"`
	NextAttemptAt  time.Time  `json:"next_attempt_at"`
	CreatedAt      time.Time  `json:"created_at"`
	DeliveredAt    *time.Time `json:"delivered_at,omitempty"`
	Payload        []byte     `json:"-"`
	PayloadDecoded any        `json:"payload,omitempty"`
}

func (m *module) handleOutboxStats(w http.ResponseWriter, r *http.Request) {
	db, err := m.publisherDB(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	rows, err := db.QueryContext(r.Context(),
		"SELECT status, COUNT(*) FROM "+publisherOutboxTable+" GROUP BY status")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	stats := map[string]int64{}
	for rows.Next() {
		var s string
		var n int64
		if err := rows.Scan(&s, &n); err == nil {
			stats[s] = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"stats": stats})
}

func (m *module) handleOutboxList(w http.ResponseWriter, r *http.Request) {
	db, err := m.publisherDB(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	status := r.URL.Query().Get("status")
	limit, _ := strconv.ParseInt(r.URL.Query().Get("limit"), 10, 64)
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	var (
		rows *sql.Rows
	)
	if status != "" {
		rows, err = db.QueryContext(r.Context(),
			"SELECT "+outboxListCols+" FROM "+publisherOutboxTable+
				" WHERE status=$1 ORDER BY id DESC LIMIT $2", status, limit)
	} else {
		rows, err = db.QueryContext(r.Context(),
			"SELECT "+outboxListCols+" FROM "+publisherOutboxTable+
				" ORDER BY id DESC LIMIT $1", limit)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []outboxRow{}
	for rows.Next() {
		var row outboxRow
		if err := rows.Scan(
			&row.ID, &row.BatchID, &row.SeqInBatch, &row.Op,
			&row.RedisKey, &row.RedisField, &row.RedisMember,
			&row.Status, &row.AttemptCount, &row.LastError,
			&row.MethodName, &row.CallerService, &row.CallerTraceID, &row.ActorID,
			&row.NextAttemptAt, &row.CreatedAt, &row.DeliveredAt,
		); err != nil {
			continue
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rows":  out,
		"count": len(out),
	})
}

func (m *module) handleOutboxGet(w http.ResponseWriter, r *http.Request) {
	db, err := m.publisherDB(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id: "+err.Error())
		return
	}
	row := db.QueryRowContext(r.Context(),
		"SELECT "+outboxDetailCols+" FROM "+publisherOutboxTable+" WHERE id=$1", id)
	var out outboxRow
	err = row.Scan(
		&out.ID, &out.BatchID, &out.SeqInBatch, &out.Op,
		&out.RedisKey, &out.RedisField, &out.RedisMember,
		&out.Payload, &out.Status, &out.AttemptCount, &out.LastError,
		&out.MethodName, &out.CallerService, &out.CallerTraceID, &out.ActorID,
		&out.NextAttemptAt, &out.CreatedAt, &out.DeliveredAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("outbox id=%d not found", id))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Try to render payload as JSON for readability.
	if len(out.Payload) > 0 {
		var decoded any
		if json.Unmarshal(out.Payload, &decoded) == nil {
			MaskJSONInPlace(decoded)
			out.PayloadDecoded = decoded
		} else {
			// Non-JSON payload — show base64.
			out.PayloadDecoded = map[string]any{
				"format":      "non-json",
				"size_bytes":  len(out.Payload),
				"base64_head": base64Head(out.Payload, 256),
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (m *module) handleOutboxRetry(w http.ResponseWriter, r *http.Request) {
	db, err := m.publisherDB(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	res, err := db.ExecContext(r.Context(),
		"UPDATE "+publisherOutboxTable+
			" SET status='pending', next_attempt_at=NOW(), attempt_count=0, last_error=NULL"+
			" WHERE id=$1 AND status IN ('dead_letter','failed')", id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	n, _ := res.RowsAffected()
	slog.Warn("admin debug outbox retry", "id", id, "rows_affected", n)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rows_affected": n})
}

func (m *module) handleOutboxDelete(w http.ResponseWriter, r *http.Request) {
	db, err := m.publisherDB(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	res, err := db.ExecContext(r.Context(),
		"DELETE FROM "+publisherOutboxTable+" WHERE id=$1", id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	n, _ := res.RowsAffected()
	slog.Warn("admin debug outbox DELETE", "id", id, "rows_affected", n)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rows_affected": n})
}

func base64Head(b []byte, n int) string {
	if n > len(b) {
		n = len(b)
	}
	// Cheap base64 head — only for preview; not used for transport.
	const tbl = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	out := make([]byte, 0, ((n+2)/3)*4)
	for i := 0; i < n; i += 3 {
		var a, c, d byte
		a = b[i]
		var x uint32 = uint32(a) << 16
		if i+1 < n {
			c = b[i+1]
			x |= uint32(c) << 8
		}
		if i+2 < n {
			d = b[i+2]
			x |= uint32(d)
		}
		out = append(out, tbl[(x>>18)&0x3F], tbl[(x>>12)&0x3F])
		if i+1 < n {
			out = append(out, tbl[(x>>6)&0x3F])
		} else {
			out = append(out, '=')
		}
		if i+2 < n {
			out = append(out, tbl[x&0x3F])
		} else {
			out = append(out, '=')
		}
	}
	return string(out)
}
