package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/tasks"
)

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterAccountChecks)
}

func RegisterAccountChecks(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/accounts/check-all", func(w http.ResponseWriter, r *http.Request) {
		queryPlatform := queryStr(r, "platform", "chatgpt")
		var rawBody []byte
		if r.Body != nil {
			rawBody, _ = io.ReadAll(r.Body)
		}
		trimmedBody := strings.TrimSpace(string(rawBody))
		if trimmedBody == "" {
			ok(w, tasks.CheckAllAsync(queryPlatform, nil))
			return
		}
		body := map[string]any{}
		dec := json.NewDecoder(strings.NewReader(trimmedBody))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			fail(w, 400, "请求体不是合法 JSON")
			return
		}
		if body == nil {
			body = map[string]any{}
		}
		platform := str(body["platform"])
		if strings.TrimSpace(platform) == "" {
			platform = queryPlatform
		}
		if strings.TrimSpace(platform) == "" {
			platform = "chatgpt"
		}
		opts := map[string]any{}
		// ids default_factory=list means an explicit JSON body always carries [].
		ids := []int{}
		if raw, exists := body["ids"]; exists {
			if raw == nil {
				fail(w, 422, "ids 必须是整数数组")
				return
			}
			list, isList := raw.([]any)
			if !isList {
				fail(w, 422, "ids 必须是整数数组")
				return
			}
			for _, item := range list {
				ids = append(ids, parseInt(item, 0))
			}
		}
		opts["ids"] = ids
		if raw, exists := body["select_all"]; exists && raw != nil {
			opts["select_all"] = parseBool(raw)
		}
		statusFilter := ""
		if raw, exists := body["status_filter"]; exists && raw != nil {
			statusFilter = str(raw)
		}
		opts["status_filter"] = statusFilter
		searchFilter := ""
		if raw, exists := body["search_filter"]; exists && raw != nil {
			searchFilter = str(raw)
		}
		opts["search_filter"] = searchFilter
		filters := map[string]any{}
		if raw, exists := body["filters"]; exists && raw != nil {
			m, isMap := raw.(map[string]any)
			if !isMap {
				fail(w, 422, "filters 必须是对象")
				return
			}
			for k, v := range m {
				filters[k] = v
			}
		}
		opts["filters"] = filters
		for _, key := range []string{"platform_proxy_mode", "platform_proxy_value"} {
			value := ""
			if raw, exists := body[key]; exists && raw != nil {
				value = str(raw)
			}
			opts[key] = value
		}
		opts["concurrency"] = parseInt(body["concurrency"], 0)
		opts["request_timeout_seconds"] = parseInt(body["request_timeout_seconds"], 0)
		opts["relogin_invalid"] = parseBool(body["relogin_invalid"])
		opts["relogin_all"] = parseBool(body["relogin_all"])
		reloginParams := map[string]any{}
		if raw, exists := body["relogin_params"]; exists && raw != nil {
			m, isMap := raw.(map[string]any)
			if !isMap {
				fail(w, 422, "relogin_params 必须是对象")
				return
			}
			for k, v := range m {
				reloginParams[k] = v
			}
		}
		opts["relogin_params"] = reloginParams
		ok(w, tasks.CheckAllAsync(platform, opts))
	})
}

var _ = core.ToInt
