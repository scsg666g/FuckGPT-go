package tasks

import (
	"strings"

	"fuckgpt-go/internal/accounts"
)

func positiveIntsFromAny(raw any) []int {
	switch list := raw.(type) {
	case []int:
		out := []int{}
		for _, v := range list {
			if v > 0 {
				out = append(out, v)
			}
		}
		return out
	case []any:
		out := []int{}
		for _, item := range list {
			v := anyInt(item, 0)
			if v > 0 {
				out = append(out, v)
			}
		}
		return out
	case []string:
		out := []int{}
		for _, item := range list {
			v := coreToInt(item, 0)
			if v > 0 {
				out = append(out, v)
			}
		}
		return out
	}
	return []int{}
}

// CheckAllAsync mirrors application.account_checks.AccountChecksService.check_all_async.
// opts keys mirror the HTTP request body: ids (absent/nil means None), select_all
// (absent/nil means None), status_filter, search_filter, filters,
// platform_proxy_mode, platform_proxy_value, concurrency,
// request_timeout_seconds, relogin_invalid, relogin_all, relogin_params.
func CheckAllAsync(platform string, opts map[string]any) map[string]any {
	if opts == nil {
		opts = map[string]any{}
	}
	if strings.TrimSpace(platform) == "" {
		platform = "chatgpt"
	}
	selectAllRaw, hasSelectAll := opts["select_all"]
	selectAllNil := !hasSelectAll || selectAllRaw == nil
	selectAll := pythonTruthy(selectAllRaw)
	idsRaw, hasIDs := opts["ids"]
	idsNil := !hasIDs || idsRaw == nil
	normalizedIDs := positiveIntsFromAny(idsRaw)
	statusFilter := coreStr(opts["status_filter"])
	searchFilter := coreStr(opts["search_filter"])
	filters := map[string]any{}
	if raw, ok := opts["filters"].(map[string]any); ok {
		for k, v := range raw {
			filters[k] = v
		}
	}
	proxyMode := coreStr(opts["platform_proxy_mode"])
	proxyValue := coreStr(opts["platform_proxy_value"])
	concurrency := anyInt(opts["concurrency"], 0)
	requestTimeout := anyInt(opts["request_timeout_seconds"], 0)
	reloginInvalid := pythonTruthy(opts["relogin_invalid"])
	reloginAll := pythonTruthy(opts["relogin_all"])
	reloginParams := map[string]any{}
	if raw, ok := opts["relogin_params"].(map[string]any); ok {
		for k, v := range raw {
			reloginParams[k] = v
		}
	}

	if selectAllNil && idsNil && statusFilter == "" && searchFilter == "" && len(filters) == 0 {
		settings := getAccountCheckSettings()
		task := CreateAccountCheckAllTask(map[string]any{
			"platform":                platform,
			"limit":                   settings.BatchLimit,
			"platform_proxy_mode":     proxyMode,
			"platform_proxy_value":    proxyValue,
			"concurrency":             firstNonZeroInt(concurrency, settings.Concurrency),
			"request_timeout_seconds": firstNonZeroInt(requestTimeout, settings.RequestTimeoutSeconds),
			"relogin_invalid":         reloginInvalid,
			"relogin_all":             reloginAll,
			"relogin_params":          reloginParams,
		})
		WakeUpTaskRuntime()
		return task
	}

	if !selectAll && len(normalizedIDs) == 0 {
		task := CreateAccountCheckAllTask(map[string]any{
			"platform":                platform,
			"account_ids":             []int{},
			"platform_proxy_mode":     proxyMode,
			"platform_proxy_value":    proxyValue,
			"concurrency":             concurrency,
			"request_timeout_seconds": requestTimeout,
			"relogin_invalid":         reloginInvalid,
			"relogin_all":             reloginAll,
			"relogin_params":          reloginParams,
		})
		WakeUpTaskRuntime()
		return task
	}

	selected := accounts.SelectForTask(platform, normalizedIDs, selectAll, statusFilter, searchFilter, filters)
	if selected == nil {
		selected = []int{}
	}
	task := CreateAccountCheckAllTask(map[string]any{
		"platform":                platform,
		"account_ids":             selected,
		"platform_proxy_mode":     proxyMode,
		"platform_proxy_value":    proxyValue,
		"concurrency":             concurrency,
		"request_timeout_seconds": requestTimeout,
		"relogin_invalid":         reloginInvalid,
		"relogin_all":             reloginAll,
		"relogin_params":          reloginParams,
	})
	WakeUpTaskRuntime()
	return task
}

func firstNonZeroInt(value, def int) int {
	if value != 0 {
		return value
	}
	return def
}
