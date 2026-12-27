package api

import (
	"net/http"
	"strconv"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/platforms"
	"fuckgpt-go/internal/tasks"
)

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterActions)
}

func RegisterActions(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/actions/chatgpt", func(w http.ResponseWriter, r *http.Request) {
		descriptors := platforms.ListActionDescriptors("chatgpt")
		actions := make([]map[string]any, 0, len(descriptors))
		for _, desc := range descriptors {
			params := []map[string]any{}
			if list, ok := desc["params"].([]map[string]any); ok {
				for _, param := range list {
					options := param["options"]
					if options == nil {
						options = []any{}
					}
					paramType := str(param["type"])
					if paramType == "" {
						paramType = "text"
					}
					params = append(params, map[string]any{
						"key": str(param["key"]), "label": str(param["label"]),
						"type": paramType, "options": options,
					})
				}
			} else if list, ok := desc["params"].([]any); ok {
				for _, raw := range list {
					param := mapOf(raw)
					options := param["options"]
					if options == nil {
						options = []any{}
					}
					paramType := str(param["type"])
					if paramType == "" {
						paramType = "text"
					}
					params = append(params, map[string]any{
						"key": str(param["key"]), "label": str(param["label"]),
						"type": paramType, "options": options,
					})
				}
			}
			actions = append(actions, map[string]any{
				"id": str(desc["id"]), "label": str(desc["label"]),
				"sync": parseBool(desc["sync"]), "params": params,
			})
		}
		ok(w, map[string]any{"actions": actions})
	})

	mux.HandleFunc("POST /api/actions/chatgpt/{account_id}/{action_id}", func(w http.ResponseWriter, r *http.Request) {
		accountID, err := strconv.Atoi(strings.TrimSpace(pathValue(r, "account_id")))
		if err != nil {
			fail(w, 422, "account_id 参数无效")
			return
		}
		actionID := pathValue(r, "action_id")
		body, readErr := coreReadMap(r)
		if readErr != nil {
			handleErr(w, readErr)
			return
		}
		params := map[string]any{}
		if raw, exists := body["params"]; exists && raw != nil {
			m, isMap := raw.(map[string]any)
			if !isMap {
				fail(w, 422, "params 必须是对象")
				return
			}
			for k, v := range m {
				params[k] = v
			}
		}
		result, execErr := tasks.ExecuteActionService("chatgpt", accountID, actionID, params)
		if execErr != nil {
			fail(w, 400, execErr.Error())
			return
		}
		if result == nil {
			fail(w, 400, "任务创建失败")
			return
		}
		ok(w, result)
	})
}

var _ = core.WriteJSON
