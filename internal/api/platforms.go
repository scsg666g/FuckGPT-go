package api

import (
	"net/http"

	"fuckgpt-go/internal/platforms"
)

func RegisterPlatforms(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/platforms", func(w http.ResponseWriter, r *http.Request) {
		items := []map[string]any{}
		for _, p := range platforms.ListPlatforms() {
			items = append(items, platforms.SerializePlatform(p))
		}
		ok(w, items)
	})
	mux.HandleFunc("GET /api/platforms/{platform}/desktop-state", func(w http.ResponseWriter, r *http.Request) {
		ok(w, platforms.GetDesktopState(pathValue(r, "platform")))
	})
}
