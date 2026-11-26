// Package debugsurface is the only gateway-facing adapter for optional
// admin debug routes. Keep cmd/gateway depending on this package instead of
// internal/admindebug directly so deleting admindebug later is a one-package
// no-op change.
package debugsurface

import (
	"net/http"
	"os"
	"strconv"

	"github.com/tokenplatform/gateway/internal/admindebug"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/runtime"
)

// KeyMetaStoreSnapshot is the minimal cache snapshot surface needed by the
// debug UI. Duplicated here so cmd/gateway never imports admindebug types.
type KeyMetaStoreSnapshot interface {
	Keys() []string
}

// Deps is the gateway-owned dependency bag for optional debug surfaces. It is
// intentionally isomorphic to admindebug.Deps today, but keeps that concrete
// type out of cmd/gateway so the underlying module can be removed later.
type Deps struct {
	Redis          infra.RedisClient
	Loader         *configsync.ConfigLoader
	Profiles       *providerprofile.Registry
	AdminToken     string
	AllowWrites    bool
	PublisherPGDSN string
	PublisherURL   string
	PublisherToken string
	NodeID         string
	Region         string
	ScopedCB       *runtime.ScopedCB
	Publisher      *configsync.ConfigPublisher
	KeyMetaStore   KeyMetaStoreSnapshot
}

func Enabled() bool {
	return admindebug.Enabled()
}

func AllowWritesEnabled() bool {
	return admindebug.AllowWritesEnabled()
}

// RegisterRoutes mounts optional debug routes. If the debug UI is disabled,
// this function is a no-op and no /admindebug/* routes are registered.
func RegisterRoutes(mux *http.ServeMux, deps *Deps) {
	if !Enabled() || deps == nil {
		return
	}
	admindebug.RegisterRoutes(mux, &admindebug.Deps{
		Redis:          deps.Redis,
		Loader:         deps.Loader,
		Profiles:       deps.Profiles,
		AdminToken:     deps.AdminToken,
		AllowWrites:    deps.AllowWrites,
		PublisherPGDSN: deps.PublisherPGDSN,
		PublisherURL:   deps.PublisherURL,
		PublisherToken: deps.PublisherToken,
		NodeID:         deps.NodeID,
		Region:         deps.Region,
		ScopedCB:       deps.ScopedCB,
		Publisher:      deps.Publisher,
		KeyMetaStore:   deps.KeyMetaStore,
	})
}

// InstallEmitRecorderFromEnv wires the optional in-memory emit recorder used
// by the debug UI. Keeping this behind the debugsurface adapter avoids a
// permanent admindebug concern in gateway startup.
func InstallEmitRecorderFromEnv() {
	if !Enabled() {
		return
	}
	cap := 1000
	if v := os.Getenv("GATEWAY_EMIT_RECORDER_CAP"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cap = n
		}
	}
	observe.SetEmitRecorder(observe.NewInMemoryEmitRecorder(cap))
}
