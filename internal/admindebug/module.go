// Package admindebug is a self-contained debug console that mounts on
// gateway's admin port. Provides a single-page HTML UI plus the JSON
// endpoints it consumes to view + edit + delete data across:
//
//   - gateway's own in-memory snapshot (ModelCatalog / KeyPool / etc.)
//   - the Redis data plane (gw:* keys)
//   - publisher's PG outbox (directly, no HTTP hop)
//   - publisher's admin HTTP API (forwarded for writes)
//
// Module independence: only inbound dependency from cmd/gateway wiring,
// no outbound dependencies on dispatch / auth / ingress packages.
// Switching off (GATEWAY_DEBUG_UI != "true") leaves zero registered
// routes — the module's code is unreachable in production builds.
//
// Lifecycle: temporary tool. Delete when codesphere-admin grows real
// operator workflows for these data sources.
package admindebug

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"os"
	"sync"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/runtime"
)

// Deps is the closed set of dependencies the debug module reads from.
// The module always pulls live state via the Loader (cheap HGETALLs) so
// hot reloads are visible without explicit subscription wiring.
type Deps struct {
	Redis          infra.RedisClient
	Loader         *configsync.ConfigLoader
	Profiles       *providerprofile.Registry
	AdminToken     string // GATEWAY_ADMIN_SECRET — shared bearer
	AllowWrites    bool   // GATEWAY_DEBUG_ALLOW_WRITES
	PublisherPGDSN string // GATEWAY_DEBUG_PUBLISHER_PG_DSN
	PublisherURL   string // e.g. http://publisher.internal — for HTTP proxy
	PublisherToken string // admin-service bearer from CALLERS_JSON

	// NodeID + Region identify which gateway pod produced this admindebug
	// response. Surfaced in handleStateSummary so a multi-region / multi-AZ
	// operator can tell at a glance which cluster they are looking at,
	// without correlating logs by request_id. Empty string = unknown.
	NodeID string
	Region string

	// ScopedCB exposes circuit-breaker introspection + admin write ops
	// (PR-22AP: unquarantine). Optional — nil when CB wiring isn't set up
	// (e.g. some test harnesses); handlers that need it return 503.
	ScopedCB *runtime.ScopedCB

	// Publisher emits the same Redis Pub/Sub messages a real publisher
	// would, so admindebug edits to gw:providers / gw:routes / ... can
	// trigger the gateway's ConfigSubscriber to reload + swap memory
	// atomically. Optional — nil disables write handlers that rely on
	// publish-after-mutate (e.g. /admindebug/providers/{id}/api-types).
	Publisher *configsync.ConfigPublisher

	// KeyMetaStore exposes the in-memory keymeta LRU cache for the
	// /admindebug/state/keymeta_diff endpoint. Optional — nil makes the
	// diff endpoint surface every Redis-side hash as "redis_only" so
	// the page still shows useful state when this dependency hasn't
	// been wired (e.g. legacy builds, isolated test harness).
	//
	// Typed as KeyMetaStoreSnapshot rather than *auth.RedisKeyMetaStore
	// to keep admindebug's import graph free of the auth package —
	// admindebug used to be a self-contained module and adding auth as
	// a direct dep would invite a future cycle once auth grows its own
	// debug surfaces.
	KeyMetaStore KeyMetaStoreSnapshot

	// publisher PG connection (lazy-initialised on first outbox query)
	pgOnce sync.Once
	pgDB   *sql.DB
	pgErr  error
}

// Enabled returns true when GATEWAY_DEBUG_UI=true (default off). Callers
// in cmd/gateway should gate RegisterRoutes on this so production builds
// without the env never expose the debug surface.
func Enabled() bool {
	return os.Getenv("GATEWAY_DEBUG_UI") == "true"
}

// AllowWritesEnabled reads the second-level gate. Default off — even
// with the UI on, write/delete handlers return 403 until this is true.
func AllowWritesEnabled() bool {
	return os.Getenv("GATEWAY_DEBUG_ALLOW_WRITES") == "true"
}

// RegisterRoutes attaches the debug module's handlers to mux. Every
// route lives under the /admindebug/ prefix so it's trivial to wall off
// (single LB path rule, one nginx location, one log filter) from the
// /control/* surface (kill switches, latency shadow) and from pprof/metrics.
func RegisterRoutes(mux *http.ServeMux, deps *Deps) {
	if deps == nil {
		return
	}
	m := &module{deps: deps}

	// HTML UI — deliberately NOT auth-gated. The page itself is static
	// markup (no secrets); browsing to it without a token shows the
	// token-entry modal. All JSON endpoints below DO require a token,
	// so an unauthenticated visitor sees the form but can't do anything.
	mux.HandleFunc("GET /admindebug/ui", m.handleUI)

	// Gateway in-memory state (read-only)
	mux.HandleFunc("GET /admindebug/state/summary", m.auth(m.handleStateSummary))
	mux.HandleFunc("GET /admindebug/state/providers", m.auth(m.handleStateProviders))
	mux.HandleFunc("GET /admindebug/state/models", m.auth(m.handleStateModels))
	mux.HandleFunc("GET /admindebug/state/routes", m.auth(m.handleStateRoutes))
	mux.HandleFunc("GET /admindebug/state/keypool", m.auth(m.handleStateKeyPool))
	mux.HandleFunc("GET /admindebug/state/platform", m.auth(m.handleStatePlatform))
	mux.HandleFunc("GET /admindebug/state/profiles", m.auth(m.handleStateProfiles))
	mux.HandleFunc("GET /admindebug/state/security", m.auth(m.handleStateSecurity))
	mux.HandleFunc("GET /admindebug/state/keymeta", m.auth(m.handleStateKeyMeta))
	// Memory↔Redis diff for the keymeta LRU. Surfaces stale-cache and
	// never-read entries so operators can spot a missed Pub/Sub revoke
	// before the periodic audit reconciles it.
	mux.HandleFunc("GET /admindebug/state/keymeta_diff", m.auth(m.handleStateKeyMetaDiff))
	// PR-22I: model resolvability join (ModelCatalog × Routes × Providers × KeyPool).
	mux.HandleFunc("GET /admindebug/state/model_map", m.auth(m.handleStateModelMap))
	// PR-22J: runtime dry-run via routing.ExplainRouting (alias / capability / compliance / required_params).
	mux.HandleFunc("GET /admindebug/state/resolve_model", m.auth(m.handleStateResolveModel))
	mux.HandleFunc("POST /admindebug/state/resolve_model", m.auth(m.handleStateResolveModel))

	// PR-22G emit recorder (debug-only; remove this whole block + handlers_emit.go
	// when the emit observation surface is no longer needed).
	mux.HandleFunc("GET /admindebug/state/emit_stats", m.auth(m.handleEmitStats))
	mux.HandleFunc("GET /admindebug/state/emit_events", m.auth(m.handleEmitEvents))

	// Redis (read + gated write/delete)
	mux.HandleFunc("GET /admindebug/redis/scan", m.auth(m.handleRedisScan))
	mux.HandleFunc("GET /admindebug/redis/inspect", m.auth(m.handleRedisInspect))
	mux.HandleFunc("PUT /admindebug/redis/set", m.auth(m.requireWrites(m.handleRedisSet)))
	mux.HandleFunc("DELETE /admindebug/redis/del", m.auth(m.requireWrites(m.handleRedisDel)))

	// Publisher PG (read + gated retry/delete)
	mux.HandleFunc("GET /admindebug/publisher/outbox/stats", m.auth(m.handleOutboxStats))
	mux.HandleFunc("GET /admindebug/publisher/outbox/list", m.auth(m.handleOutboxList))
	mux.HandleFunc("GET /admindebug/publisher/outbox/{id}", m.auth(m.handleOutboxGet))
	mux.HandleFunc("POST /admindebug/publisher/outbox/{id}/retry", m.auth(m.requireWrites(m.handleOutboxRetry)))
	mux.HandleFunc("DELETE /admindebug/publisher/outbox/{id}", m.auth(m.requireWrites(m.handleOutboxDelete)))

	// Publisher HTTP proxy (writes flow through here so the UI can use one token)
	mux.HandleFunc("/admindebug/proxy/publisher/", m.auth(m.requireWrites(m.handleProxy)))

	// Gateway ops (gated)
	mux.HandleFunc("POST /admindebug/ops/reload-config", m.auth(m.requireWrites(m.handleReloadConfig)))
	mux.HandleFunc("POST /admindebug/ops/flush-gw-keys", m.auth(m.requireWrites(m.handleFlushGWKeys)))

	// In-flight SSE stream observability + emergency drain (Phase 4.5)
	mux.HandleFunc("GET /admindebug/streams/status", m.auth(m.handleStreamsStatus))
	mux.HandleFunc("POST /admindebug/streams/drain", m.auth(m.requireWrites(m.handleStreamsDrain)))

	// Circuit-breaker admin (PR-22AP: unquarantine + PR-22AQ: state introspection + PR-22AR: remove entry)
	mux.HandleFunc("GET /admindebug/state/cb", m.auth(m.handleCBState))
	mux.HandleFunc("POST /admindebug/cb/unquarantine", m.auth(m.requireWrites(m.handleCBUnquarantine)))
	mux.HandleFunc("POST /admindebug/cb/remove", m.auth(m.requireWrites(m.handleCBRemoveEntry)))

	// Provider hot-edit (PR-22AN support — lets ops swap ApiTypes
	// without restarting publisher). Mutates Redis + Publishes the
	// canonical provider_update event so the subscriber path matches
	// production semantics. The UI page is kept in its own file
	// (ui/provider_tab.html) so the whole feature is one-file-removable.
	mux.HandleFunc("GET /admindebug/ui/provider", m.handleProviderUI)
	mux.HandleFunc("GET /admindebug/providers/{id}", m.auth(m.handleProviderGet))
	mux.HandleFunc("PUT /admindebug/providers/{id}/api-types", m.auth(m.requireWrites(m.handleProviderUpdateApiTypes)))

	slog.Info("admin debug UI enabled",
		"ui_path", "/admindebug/ui",
		"writes_allowed", deps.AllowWrites,
		"publisher_pg", deps.PublisherPGDSN != "",
		"publisher_http", deps.PublisherURL != "",
	)
}

type module struct {
	deps *Deps
}

// handleUI returns the embedded debug console HTML.
func (m *module) handleUI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	_, _ = w.Write(uiHTML())
}

// closePGOnShutdown is called from main on signal. Safe to call even if
// the lazy PG connection was never initialised.
func (d *Deps) Close() {
	if d == nil || d.pgDB == nil {
		return
	}
	_ = d.pgDB.Close()
}

// publisherDB returns the lazy-initialised connection to publisher's PG.
// Empty DSN returns sql.ErrConnDone so callers surface a clean error.
func (m *module) publisherDB(ctx context.Context) (*sql.DB, error) {
	m.deps.pgOnce.Do(func() {
		if m.deps.PublisherPGDSN == "" {
			m.deps.pgErr = errPublisherPGNotConfigured
			return
		}
		db, err := sql.Open("pgx", m.deps.PublisherPGDSN)
		if err != nil {
			m.deps.pgErr = err
			return
		}
		// Conservative pool — debug traffic is sparse.
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(1)
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()
			m.deps.pgErr = err
			return
		}
		m.deps.pgDB = db
	})
	if m.deps.pgErr != nil {
		return nil, m.deps.pgErr
	}
	return m.deps.pgDB, nil
}
