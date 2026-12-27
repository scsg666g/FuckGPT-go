package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"fuckgpt-go/internal/tasks"
)

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterAutoRegister)
}

var autoRegisterIntBounds = map[string][2]int{
	"auto_register_concurrency":                  {1, 10},
	"auto_register_poll_seconds":                 {2, 3600},
	"auto_register_failure_cooldown_seconds":     {0, 86400},
	"auto_register_failure_max_retries":          {1, 20},
	"auto_register_recovery_otp_timeout_seconds": {30, 1800},
	"auto_register_recovery_concurrency":         {1, 10},
	"auto_register_recovery_max_attempts":        {1, 10},
	"auto_register_recovery_cooldown_seconds":    {0, 86400},
}

func strictIntValue(v any) (int, bool) {
	switch value := v.(type) {
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return int(n), true
		}
		return 0, false
	case int:
		return value, true
	case int64:
		return int(value), true
	case float64:
		if value == float64(int(value)) {
			return int(value), true
		}
		return 0, false
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return 0, false
		}
		n, err := strconv.Atoi(trimmed)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func RegisterAutoRegister(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auto-register/status", func(w http.ResponseWriter, r *http.Request) {
		ok(w, tasks.DefaultAutoRegister.Snapshot())
	})

	mux.HandleFunc("PUT /api/auto-register/config", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		data := map[string]any{}
		for key := range tasks.AutoRegisterDefaults {
			raw, exists := body[key]
			if !exists || raw == nil {
				continue
			}
			if bounds, isInt := autoRegisterIntBounds[key]; isInt {
				n, good := strictIntValue(raw)
				if !good {
					fail(w, 422, fmt.Sprintf("%s 须为整数", key))
					return
				}
				if n < bounds[0] || n > bounds[1] {
					fail(w, 422, fmt.Sprintf("%s 取值范围为 %d 至 %d", key, bounds[0], bounds[1]))
					return
				}
				data[key] = n
				continue
			}
			data[key] = raw
		}
		saved := tasks.SaveAutoRegisterConfig(data)
		ok(w, map[string]any{
			"ok": true, "config": saved, "status": tasks.DefaultAutoRegister.Snapshot(),
		})
	})

	mux.HandleFunc("POST /api/auto-register/start", func(w http.ResponseWriter, r *http.Request) {
		saved := tasks.SaveAutoRegisterConfig(map[string]any{"auto_register_enabled": true})
		tasks.DefaultAutoRegister.Start()
		ok(w, map[string]any{
			"ok": true, "config": saved, "status": tasks.DefaultAutoRegister.Snapshot(),
		})
	})

	mux.HandleFunc("POST /api/auto-register/stop", func(w http.ResponseWriter, r *http.Request) {
		saved := tasks.SaveAutoRegisterConfig(map[string]any{"auto_register_enabled": false})
		tasks.DefaultAutoRegister.Stop()
		ok(w, map[string]any{
			"ok": true, "config": saved, "status": tasks.DefaultAutoRegister.Snapshot(),
		})
	})

	mux.HandleFunc("POST /api/auto-register/reset-retries", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		email := ""
		if raw, exists := body["email"]; exists && raw != nil {
			email = str(raw)
		}
		ok(w, tasks.DefaultAutoRegister.ResetRetryStates(email))
	})

	mux.HandleFunc("POST /api/auto-register/recover", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		resourceID := parseInt(body["resource_id"], 0)
		if _, ok := body["resource_id"]; !ok || resourceID < 1 {
			fail(w, 422, "resource_id 须为大于等于 1 的整数")
			return
		}
		result, startErr := tasks.DefaultAutoRegister.StartRecovery(resourceID, true)
		if startErr != nil {
			fail(w, 500, startErr.Error())
			return
		}
		out := map[string]any{}
		for k, v := range result {
			out[k] = v
		}
		out["status"] = tasks.DefaultAutoRegister.Snapshot()
		ok(w, out)
	})

	parseResourceIDs := func(w http.ResponseWriter, body map[string]any) ([]any, bool) {
		raw, exists := body["resource_ids"]
		if !exists || raw == nil {
			fail(w, 422, "resource_ids 不能为空")
			return nil, false
		}
		list, isList := raw.([]any)
		if !isList {
			fail(w, 422, "resource_ids 必须是数组")
			return nil, false
		}
		if len(list) < 1 || len(list) > 200 {
			fail(w, 422, "resource_ids 数量须在 1 至 200 之间")
			return nil, false
		}
		out := make([]any, 0, len(list))
		for _, item := range list {
			n, good := strictIntValue(item)
			if !good {
				fail(w, 422, "resource_ids 只能包含整数")
				return nil, false
			}
			out = append(out, n)
		}
		return out, true
	}

	mux.HandleFunc("POST /api/auto-register/recover-batch", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		ids, valid := parseResourceIDs(w, body)
		if !valid {
			return
		}
		result := tasks.DefaultAutoRegister.StartRecoveries(ids, true)
		out := map[string]any{}
		for k, v := range result {
			out[k] = v
		}
		out["status"] = tasks.DefaultAutoRegister.Snapshot()
		ok(w, out)
	})

	mux.HandleFunc("POST /api/auto-register/recovery/delete", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		ids, valid := parseResourceIDs(w, body)
		if !valid {
			return
		}
		result := tasks.DefaultAutoRegister.DeleteRecoveries(ids)
		out := map[string]any{}
		for k, v := range result {
			out[k] = v
		}
		out["status"] = tasks.DefaultAutoRegister.Snapshot()
		ok(w, out)
	})
}
