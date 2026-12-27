package core

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
)

// HTTPError is an error carrying an HTTP status and JSON detail payload.
type HTTPError struct {
	Status int
	Detail any
}

func (e *HTTPError) Error() string {
	if s, ok := e.Detail.(string); ok {
		return s
	}
	return DumpJSON(e.Detail)
}

// Err creates a HTTPError with string detail.
func Err(status int, detail any) *HTTPError {
	return &HTTPError{Status: status, Detail: detail}
}

// WriteJSON writes JSON with utf-8 content type.
func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

// WriteOK writes 200 JSON.
func WriteOK(w http.ResponseWriter, payload any) { WriteJSON(w, http.StatusOK, payload) }

// WriteError writes an error JSON following FastAPI's {"detail": ...} shape.
func WriteError(w http.ResponseWriter, status int, detail any) {
	WriteJSON(w, status, map[string]any{"detail": detail})
}

// HandleErr writes HTTPError (or 500) and returns true when err != nil.
func HandleErr(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if he, ok := err.(*HTTPError); ok {
		WriteError(w, he.Status, he.Detail)
		return true
	}
	WriteError(w, http.StatusInternalServerError, err.Error())
	return true
}

// DecodeJSON reads the request body into v. Empty body leaves v unchanged.
func DecodeJSON(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		if err.Error() == "EOF" {
			return nil
		}
		return Err(http.StatusBadRequest, "请求体不是合法 JSON")
	}
	return nil
}

// ReadJSONMap decodes body into map[string]any (empty map when empty).
func ReadJSONMap(r *http.Request) (map[string]any, error) {
	out := map[string]any{}
	if r.Body == nil {
		return out, nil
	}
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	err := dec.Decode(&out)
	if err != nil {
		if err.Error() == "EOF" {
			return out, nil
		}
		return nil, Err(http.StatusBadRequest, "请求体不是合法 JSON")
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// QueryInt fetches an int query parameter with default.
func QueryInt(r *http.Request, key string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	return ToInt(raw, def)
}

// QueryBool fetches a boolean query parameter.
func QueryBool(r *http.Request, key string) bool {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return false
	}
	return Truthy(raw)
}

// AuthMiddleware implements APP_PASSWORD protection mirroring Python.
func AuthMiddleware(next http.Handler) http.Handler {
	publicPrefixes := []string{"/api/health", "/api/ready", "/api/auth/"}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		password := strings.TrimSpace(os.Getenv("APP_PASSWORD"))
		if password == "" {
			next.ServeHTTP(w, r)
			return
		}
		path := r.URL.Path
		for _, p := range publicPrefixes {
			if strings.HasPrefix(path, p) {
				next.ServeHTTP(w, r)
				return
			}
		}
		if !strings.HasPrefix(path, "/api") {
			next.ServeHTTP(w, r)
			return
		}
		authHeader := r.Header.Get("Authorization")
		if strings.HasPrefix(authHeader, "Bearer ") && authHeader[7:] == password {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie("_auth"); err == nil && c.Value == password {
			next.ServeHTTP(w, r)
			return
		}
		WriteError(w, http.StatusUnauthorized, "Unauthorized")
	})
}

// CORSMiddleware mirrors permissive FastAPI CORS config.
func CORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			origin = "*"
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}
