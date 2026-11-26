// Package migrations embeds gateway-owned SQL migrations into the binary
// so deployments need not ship the db/migrations/ directory alongside
// the executable.
//
// Loaded by internal/dbinit at startup via golang-migrate's iofs source.
// Gateway shares its physical Postgres database with publisher; this
// package only manages tables prefixed `gw_*`, and migration version
// tracking uses a dedicated `gw_schema_migrations` table to coexist with
// publisher's default `schema_migrations`.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
