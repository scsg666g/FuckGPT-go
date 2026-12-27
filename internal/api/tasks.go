package api

import (
	"net/http"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/tasks"
)

func RegisterTasks(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		limit := intParam(r, "limit", 50)
		offset := intParam(r, "offset", 0)
		ok(w, tasks.ListTasks(limit, offset, queryStr(r, "status", ""), queryStr(r, "platform", ""), queryStr(r, "type", "")))
	})
	mux.HandleFunc("GET /api/tasks/deletable-ids", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"ids": tasks.DeletableTaskIDs(queryStr(r, "status", ""), queryStr(r, "platform", ""), queryStr(r, "type", ""))})
	})
	mux.HandleFunc("POST /api/tasks/batch-delete", func(w http.ResponseWriter, r *http.Request) {
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		ids := []string{}
		for _, item := range listOf(body["ids"]) {
			ids = append(ids, str(item))
		}
		if len(ids) == 0 {
			fail(w, 422, "ids 不能为空")
			return
		}
		ok(w, tasks.DeleteTaskRecords(ids))
	})
	mux.HandleFunc("GET /api/tasks/{task_id}", func(w http.ResponseWriter, r *http.Request) {
		task := tasks.GetTaskSummary(pathValue(r, "task_id"))
		if task == nil {
			fail(w, 404, "任务不存在")
			return
		}
		ok(w, task)
	})
	mux.HandleFunc("DELETE /api/tasks/{task_id}", func(w http.ResponseWriter, r *http.Request) {
		result := tasks.DeleteTaskRecords([]string{pathValue(r, "task_id")})
		if protected, _ := result["protected_ids"].([]string); len(protected) > 0 {
			fail(w, 409, "任务尚未结束，不能删除")
			return
		}
		if core.ToInt(result["missing"], 0) > 0 {
			fail(w, 404, "任务不存在")
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("GET /api/tasks/{task_id}/events", func(w http.ResponseWriter, r *http.Request) {
		taskID := pathValue(r, "task_id")
		if tasks.GetTask(taskID) == nil {
			fail(w, 404, "任务不存在")
			return
		}
		page := tasks.ListTaskEventsPage(taskID, intParam(r, "since", 0), intParam(r, "before", 0), intParam(r, "limit", 200), core.QueryBool(r, "latest"))
		ok(w, page)
	})
}
