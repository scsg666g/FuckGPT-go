package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const currentVersion = "dev"
const releaseAPI = "https://api.github.com/repos/Jinxuans/FuckGPT/releases/latest"

var (
	versionCacheMu sync.Mutex
	versionCache   map[string]any
	versionCacheAt time.Time
)

func fetchLatestRelease() map[string]any {
	versionCacheMu.Lock()
	if versionCache != nil && time.Since(versionCacheAt) < 10*time.Minute {
		cached := versionCache
		versionCacheMu.Unlock()
		return cached
	}
	versionCacheMu.Unlock()
	client := &http.Client{Timeout: 15 * time.Second}
	req, _ := http.NewRequest("GET", releaseAPI, nil)
	req.Header.Set("User-Agent", "fuckgpt-go")
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil
	}
	body := str(payload["body"])
	if len(body) > 2000 {
		body = body[:2000]
	}
	result := map[string]any{
		"tag":          strings.TrimLeft(str(payload["tag_name"]), "v"),
		"name":         str(payload["name"]),
		"html_url":     str(payload["html_url"]),
		"body":         body,
		"published_at": str(payload["published_at"]),
	}
	versionCacheMu.Lock()
	versionCache = result
	versionCacheAt = time.Now()
	versionCacheMu.Unlock()
	return result
}

func parseVersionParts(s string) []int {
	parts := []int{}
	for _, chunk := range strings.Split(s, ".") {
		num := ""
		for _, ch := range chunk {
			if ch >= '0' && ch <= '9' {
				num += string(ch)
			} else {
				break
			}
		}
		n, _ := strconv.Atoi(num)
		parts = append(parts, n)
	}
	return parts
}

func versionNewer(latest, current string) bool {
	if latest == "" || current == "" || current == "dev" {
		return latest != "" && current != latest
	}
	a, b := parseVersionParts(latest), parseVersionParts(current)
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			return av > bv
		}
	}
	return false
}

func RegisterSystem(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/system/version", func(w http.ResponseWriter, r *http.Request) {
		latest := fetchLatestRelease()
		hasUpdate := false
		if latest != nil {
			hasUpdate = versionNewer(str(latest["tag"]), currentVersion)
		}
		ok(w, map[string]any{"current": currentVersion, "latest": latest, "has_update": hasUpdate})
	})
}

func strconvItoa(n int) string { return strconv.Itoa(n) }
