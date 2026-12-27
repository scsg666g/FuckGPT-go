package api

import (
	"net/http"
	"strconv"
	"strings"

	"fuckgpt-go/internal/core"
)

// pathValue extracts a path parameter from Go 1.22 mux patterns.
func pathValue(r *http.Request, name string) string {
	v := r.PathValue(name)
	return v
}

func queryStr(r *http.Request, key, def string) string {
	if v, ok := r.URL.Query()[key]; ok && len(v) > 0 {
		return v[0]
	}
	return def
}

func queryHas(r *http.Request, key string) bool {
	_, ok := r.URL.Query()[key]
	return ok
}

func parseInt(v any, def int) int { return core.ToInt(v, def) }

func parseBool(v any) bool { return core.Truthy(v) }

func ok(w http.ResponseWriter, payload any) { core.WriteOK(w, payload) }

func fail(w http.ResponseWriter, status int, detail any) { core.WriteError(w, status, detail) }

func handleErr(w http.ResponseWriter, err error) bool { return core.HandleErr(w, err) }

func str(v any) string { return core.Str(v) }

func mapOf(v any) map[string]any { return core.AsAnyMap(v) }

func listOf(v any) []any { return core.AsAnyList(v) }

func intParam(r *http.Request, key string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

func statusOK(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }

// AuthMiddleware delegates to core.AuthMiddleware.
func AuthMiddleware(next http.Handler) http.Handler { return core.AuthMiddleware(next) }

// CORSMiddleware delegates to core.CORSMiddleware.
func CORSMiddleware(next http.Handler) http.Handler { return core.CORSMiddleware(next) }
