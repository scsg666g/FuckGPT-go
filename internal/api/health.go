package api

import (
	"net/http"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/platforms"
)

// SolverRunning hook is overridden when local Turnstile solver support is wired.
var SolverRunning = func() bool { return false }

func RegisterHealth(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"ok": true, "service": "account-manager-v2"})
	})
	mux.HandleFunc("GET /api/ready", func(w http.ResponseWriter, r *http.Request) {
		dbOK := true
		dbErr := ""
		if err := core.DB().Ping(); err != nil {
			dbOK = false
			dbErr = err.Error()
		}
		registryOK := platforms.PlatformCount() > 0
		ok(w, map[string]any{
			"ok":       dbOK && registryOK,
			"database": map[string]any{"ok": dbOK, "error": dbErr},
			"registry": map[string]any{"ok": registryOK, "platform_count": platforms.PlatformCount(), "error": ""},
			"solver":   map[string]any{"running": SolverRunning()},
		})
	})
}
