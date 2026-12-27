package api

import (
	"net/http"
	"os"
	"strings"
)

func RegisterAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/check", func(w http.ResponseWriter, r *http.Request) {
		password := strings.TrimSpace(os.Getenv("APP_PASSWORD"))
		ok(w, map[string]any{"required": password != ""})
	})
	mux.HandleFunc("POST /api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		password := strings.TrimSpace(os.Getenv("APP_PASSWORD"))
		if password == "" {
			ok(w, map[string]any{"ok": true})
			return
		}
		if str(body["password"]) == password {
			ok(w, map[string]any{"ok": true, "token": password})
			return
		}
		ok(w, map[string]any{"ok": false, "error": "密码错误"})
	})
}
