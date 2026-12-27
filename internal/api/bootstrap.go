package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// ExtraRegistrars collects route registration callbacks registered by each API slice's init().
var ExtraRegistrars []func(*http.ServeMux)

// RegisterAll registers every API route on the mux.
func RegisterAll(mux *http.ServeMux) {
	RegisterHealth(mux)
	RegisterAuth(mux)
	RegisterConfig(mux)
	RegisterPlatforms(mux)
	RegisterProviderDefs(mux)
	RegisterProviderSettings(mux)
	RegisterSystem(mux)
	RegisterTasks(mux)
	for _, fn := range ExtraRegistrars {
		if fn != nil {
			fn(mux)
		}
	}
}

// MountStatic serves the built SPA from web/static with index.html fallback.
func MountStatic(mux *http.ServeMux, staticDir string) {
	assetsDir := filepath.Join(staticDir, "assets")
	if info, err := os.Stat(assetsDir); err == nil && info.IsDir() {
		mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServer(http.Dir(assetsDir))))
	}
	for _, name := range []string{"favicon.svg", "icons.svg"} {
		file := filepath.Join(staticDir, name)
		if _, err := os.Stat(file); err == nil {
			f := file
			mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
				http.ServeFile(w, r, f)
			})
		}
	}
	index := filepath.Join(staticDir, "index.html")
	if _, err := os.Stat(index); err == nil {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api") {
				fail(w, http.StatusNotFound, "Not Found")
				return
			}
			// Serve real static files if present, otherwise SPA fallback.
			candidate := filepath.Join(staticDir, filepath.Clean("/"+r.URL.Path))
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				http.ServeFile(w, r, candidate)
				return
			}
			http.ServeFile(w, r, index)
		})
	}
}
