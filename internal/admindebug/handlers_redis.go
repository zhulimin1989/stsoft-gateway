package admindebug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/infra"
)

// handleRedisScan iterates keys matching ?prefix= using the KeyScanner
// interface. Returns up to ?limit= matches plus the next cursor. Stable
// against very large keyspaces.
func (m *module) handleRedisScan(w http.ResponseWriter, r *http.Request) {
	scanner, ok := m.deps.Redis.(interface {
		Scan(ctx context.Context, cursor uint64, pattern string, count int64) ([]string, uint64, error)
	})
	if !ok {
		writeError(w, http.StatusNotImplemented, "redis client does not support SCAN")
		return
	}
	prefix := r.URL.Query().Get("prefix")
	if prefix == "" {
		prefix = "gw:"
	}
	pattern := prefix + "*"
	limit, _ := strconv.ParseInt(r.URL.Query().Get("limit"), 10, 64)
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	cursor, _ := strconv.ParseUint(r.URL.Query().Get("cursor"), 10, 64)

	all := []string{}
	var nextCursor uint64
	// Iterate up to limit, possibly across multiple SCAN cursor steps.
	for int64(len(all)) < limit {
		keys, next, err := scanner.Scan(r.Context(), cursor, pattern, limit-int64(len(all)))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		all = append(all, keys...)
		nextCursor = next
		if next == 0 || int64(len(all)) >= limit {
			break
		}
		cursor = next
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pattern":     pattern,
		"keys":        all,
		"count":       len(all),
		"next_cursor": nextCursor,
		"done":        nextCursor == 0,
	})
}

func redisKeyQuery(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	q := r.URL.Query()
	if key := q.Get("redis_key"); key != "" {
		return key
	}
	return q.Get("key")
}

// handleRedisInspect returns the value of a single Redis key. Auto-
// detects the key's type (string vs hash vs set) by trying each in
// order, with the cheapest first. Output type is reported explicitly so
// the UI can render the right widget.
func (m *module) handleRedisInspect(w http.ResponseWriter, r *http.Request) {
	key := redisKeyQuery(r)
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{
				"message":     "missing ?redis_key= or ?key= query param",
				"code":        http.StatusBadRequest,
				"path":        r.URL.Path,
				"raw_query":   r.URL.RawQuery,
				"request_uri": r.RequestURI,
			},
		})
		return
	}
	ctx := r.Context()
	field := r.URL.Query().Get("field")

	// Hash field drill-down avoids pulling large control-plane hashes
	// such as gw:model_catalog when operators only need one model row.
	if field != "" {
		val, err := m.deps.Redis.HGet(ctx, key, field)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"key":     key,
				"field":   field,
				"type":    "hash_field",
				"value":   tryParseJSON(val),
				"raw_len": len(val),
			})
			return
		}
		if !errors.Is(err, infra.ErrRedisNil) {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"key":   key,
			"field": field,
			"type":  "missing",
			"value": nil,
		})
		return
	}

	// Redis tab returns RAW values, no masking. Rationale:
	//   - operators debug schema / ciphertext / hash drift here; mask
	//     hides exactly the bytes they need to byte-compare against
	//     publisher-side storage
	//   - vendor api keys in Redis are already enc:* ciphertext, useless
	//     without the AES key — encryption already does the masking
	//   - user keymeta hashes are HMAC outputs, already non-reversible
	//   - state-handler tabs still apply MaskJSONInPlace where they
	//     project the in-memory gateway snapshot (which may briefly
	//     hold decrypted plaintext); the Redis raw view is a different
	//     surface with different semantics.
	// Try string first (most common).
	if val, err := m.deps.Redis.Get(ctx, key); err == nil {
		body := tryParseJSON(val)
		writeJSON(w, http.StatusOK, map[string]any{
			"key":     key,
			"type":    "string",
			"value":   body,
			"raw_len": len(val),
		})
		return
	}

	// Try hash.
	if h, err := m.deps.Redis.HGetAll(ctx, key); err == nil && len(h) > 0 {
		parsed := map[string]any{}
		for field, raw := range h {
			parsed[field] = tryParseJSON(raw)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"key":         key,
			"type":        "hash",
			"value":       parsed,
			"field_count": len(h),
		})
		return
	}

	// Try set.
	if members, err := m.deps.Redis.SMembers(ctx, key); err == nil && len(members) > 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"key":          key,
			"type":         "set",
			"value":        members,
			"member_count": len(members),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"key":   key,
		"type":  "missing",
		"value": nil,
	})
}

// tryParseJSON attempts to detect if v is a JSON-serialised value. If so
// it returns the parsed structure; otherwise the original string.
func tryParseJSON(v string) any {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return v
	}
	first := trimmed[0]
	if first != '{' && first != '[' {
		return v
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		return parsed
	}
	return v
}

// handleRedisSet writes a string, hash field, or set member to Redis.
// Body shape:
//
//	{ "type":"string", "key":"gw:foo", "value":"bar", "ttl_sec":60 }
//	{ "type":"hash",   "key":"gw:h",  "field":"f", "value":"v" }
//	{ "type":"set",    "key":"gw:s",  "member":"m", "op":"add"|"rem" }
func (m *module) handleRedisSet(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	defer r.Body.Close()
	var req struct {
		Type   string `json:"type"`
		Key    string `json:"key"`
		Value  string `json:"value"`
		Field  string `json:"field"`
		Member string `json:"member"`
		Op     string `json:"op"`
		TTLSec int    `json:"ttl_sec"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "parse body: "+err.Error())
		return
	}
	if req.Key == "" {
		writeError(w, http.StatusBadRequest, "key required")
		return
	}
	ctx := r.Context()
	switch req.Type {
	case "string":
		if err := m.deps.Redis.Set(ctx, req.Key, req.Value, req.TTLSec); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	case "hash":
		if req.Field == "" {
			writeError(w, http.StatusBadRequest, "hash requires field")
			return
		}
		if err := m.deps.Redis.HSet(ctx, req.Key, req.Field, req.Value); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	case "set":
		writeError(w, http.StatusNotImplemented, "set add/rem not supported via debug UI — use publisher SRE API instead")
		return
	default:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown type %q (expected: string|hash)", req.Type))
		return
	}
	slog.Warn("admin debug redis SET",
		"type", req.Type, "key", req.Key, "field", req.Field,
		"value_len", len(req.Value), "ttl_sec", req.TTLSec)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRedisDel removes a string key, a hash field, or a set member.
// Query params:
//
//	?redis_key=...                 → DEL key
//	?redis_key=...&field=...       → HDEL key field
//	?key=...                       → legacy alias; avoid from UI because
//	                                  ingress treats ?key= as Gemini API auth.
func (m *module) handleRedisDel(w http.ResponseWriter, r *http.Request) {
	key := redisKeyQuery(r)
	field := r.URL.Query().Get("field")
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing ?redis_key= or ?key= query param")
		return
	}
	ctx := r.Context()
	if field != "" {
		if err := m.deps.Redis.HDel(ctx, key, field); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		slog.Warn("admin debug redis HDEL", "key", key, "field", field)
	} else {
		// PR-22AS: use exact-key DEL instead of UnlinkAllWithPrefix(key, 1).
		// Old behaviour was a SCAN-by-prefix delete: passing key=gw:foo
		// would also remove gw:foo_bar / gw:foo:baz etc — a surprising
		// "del" semantics. Now matches the API name: delete the exact key.
		if err := m.deps.Redis.Del(ctx, key); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		slog.Warn("admin debug redis DEL", "key", key)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
