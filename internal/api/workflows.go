package api

import (
	"net/http"
	"strconv"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/workflows"
)

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterWorkflows)
}

func workflowPresetPayload(body map[string]any) map[string]any {
	payload := map[string]any{
		"name":               str(body["name"]),
		"definition_version": parseInt(body["definition_version"], 0),
		"input":              mapOf(body["input"]),
		"launch_mode":        "single",
		"batch_concurrency":  1,
		"batch_count":        5,
	}
	if v, exists := body["launch_mode"]; exists && v != nil {
		payload["launch_mode"] = v
	}
	if v, exists := body["batch_concurrency"]; exists && v != nil {
		payload["batch_concurrency"] = v
	}
	if v, exists := body["batch_count"]; exists && v != nil {
		payload["batch_count"] = v
	}
	if v, exists := body["is_default"]; exists && v != nil {
		payload["is_default"] = v
	}
	return payload
}

func workflowLastUsedPayload(body map[string]any) map[string]any {
	payload := map[string]any{
		"definition_version": parseInt(body["definition_version"], 0),
		"input":              mapOf(body["input"]),
		"launch_mode":        "single",
		"batch_concurrency":  1,
		"batch_count":        5,
	}
	if v, exists := body["launch_mode"]; exists && v != nil {
		payload["launch_mode"] = v
	}
	if v, exists := body["batch_concurrency"]; exists && v != nil {
		payload["batch_concurrency"] = v
	}
	if v, exists := body["batch_count"]; exists && v != nil {
		payload["batch_count"] = v
	}
	return payload
}

func RegisterWorkflows(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/workflows/definitions", func(w http.ResponseWriter, r *http.Request) {
		includeDisabled := core.QueryBool(r, "include_disabled")
		ok(w, map[string]any{"items": workflows.ListWorkflowDefinitions(includeDisabled)})
	})
	mux.HandleFunc("GET /api/workflows/adapters", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"items": workflows.ListWorkflowAdapters()})
	})
	mux.HandleFunc("POST /api/workflows/definitions", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		result, err := workflows.CreateOrUpdateWorkflowDefinition(mapOf(body["definition"]))
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		ok(w, result)
	})

	mux.HandleFunc("GET /api/workflows/definitions/{definition_key}/presets", func(w http.ResponseWriter, r *http.Request) {
		result, err := workflows.ListWorkflowInputPresets(pathValue(r, "definition_key"), intParam(r, "version", 0))
		if err != nil {
			fail(w, http.StatusNotFound, err.Error())
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/workflows/definitions/{definition_key}/presets", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		result, err := workflows.SaveWorkflowInputPreset(pathValue(r, "definition_key"), workflowPresetPayload(body), 0)
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("PUT /api/workflows/definitions/{definition_key}/presets/last-used", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		result, err := workflows.SaveLastUsedWorkflowInput(pathValue(r, "definition_key"), workflowLastUsedPayload(body))
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("PUT /api/workflows/definitions/{definition_key}/presets/{preset_id}", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		presetID, _ := strconv.Atoi(pathValue(r, "preset_id"))
		result, err := workflows.SaveWorkflowInputPreset(pathValue(r, "definition_key"), workflowPresetPayload(body), presetID)
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("DELETE /api/workflows/definitions/{definition_key}/presets/{preset_id}", func(w http.ResponseWriter, r *http.Request) {
		presetID, _ := strconv.Atoi(pathValue(r, "preset_id"))
		if !workflows.DeleteWorkflowInputPreset(pathValue(r, "definition_key"), presetID) {
			fail(w, http.StatusNotFound, "运行配置预设不存在")
			return
		}
		ok(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("GET /api/workflows/batches", func(w http.ResponseWriter, r *http.Request) {
		ok(w, workflows.ListWorkflowBatches(intParam(r, "limit", 50), intParam(r, "offset", 0), queryStr(r, "status", ""), queryStr(r, "definition_key", "")))
	})
	mux.HandleFunc("GET /api/workflows/batches/{batch_id}", func(w http.ResponseWriter, r *http.Request) {
		batch := workflows.GetWorkflowBatch(pathValue(r, "batch_id"), true)
		if batch == nil {
			fail(w, http.StatusNotFound, "工作流批次不存在")
			return
		}
		ok(w, batch)
	})
	mux.HandleFunc("GET /api/workflows/batches/{batch_id}/summary", func(w http.ResponseWriter, r *http.Request) {
		summary := workflows.GetWorkflowBatchSummary(pathValue(r, "batch_id"))
		if summary == nil {
			fail(w, http.StatusNotFound, "工作流批次不存在")
			return
		}
		ok(w, summary)
	})
	mux.HandleFunc("POST /api/workflows/batches/{batch_id}/pause", func(w http.ResponseWriter, r *http.Request) {
		batch := workflows.PauseWorkflowBatch(pathValue(r, "batch_id"))
		if batch == nil {
			fail(w, http.StatusNotFound, "工作流批次不存在")
			return
		}
		ok(w, batch)
	})
	mux.HandleFunc("POST /api/workflows/batches/{batch_id}/resume", func(w http.ResponseWriter, r *http.Request) {
		batch := workflows.ResumeWorkflowBatch(pathValue(r, "batch_id"))
		if batch == nil {
			fail(w, http.StatusNotFound, "工作流批次不存在")
			return
		}
		workflows.WakeUpWorkflowRuntime()
		ok(w, batch)
	})
	mux.HandleFunc("POST /api/workflows/batches/{batch_id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		batch := workflows.CancelWorkflowBatch(pathValue(r, "batch_id"))
		if batch == nil {
			fail(w, http.StatusNotFound, "工作流批次不存在")
			return
		}
		workflows.WakeUpWorkflowRuntime()
		ok(w, batch)
	})
	mux.HandleFunc("POST /api/workflows/batches/{batch_id}/retry-failed", func(w http.ResponseWriter, r *http.Request) {
		batch := workflows.RetryFailedWorkflowBatch(pathValue(r, "batch_id"))
		if batch == nil {
			fail(w, http.StatusNotFound, "工作流批次不存在")
			return
		}
		workflows.WakeUpWorkflowRuntime()
		ok(w, batch)
	})

	mux.HandleFunc("GET /api/workflows/runs", func(w http.ResponseWriter, r *http.Request) {
		ok(w, workflows.ListWorkflowRuns(
			intParam(r, "limit", 50),
			intParam(r, "offset", 0),
			queryStr(r, "status", ""),
			queryStr(r, "definition_key", ""),
			queryStr(r, "batch_id", ""),
		))
	})
	mux.HandleFunc("POST /api/workflows/runs", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		run := workflows.CreateWorkflowRun(workflows.RunCreateOptions{
			DefinitionKey: str(body["definition_key"]),
			Version:       parseInt(body["version"], 0),
			Name:          str(body["name"]),
			Inputs:        mapOf(body["input"]),
		})
		if run == nil {
			fail(w, http.StatusNotFound, "工作流定义不存在或未启用")
			return
		}
		workflows.WakeUpWorkflowRuntime()
		ok(w, run)
	})
	mux.HandleFunc("POST /api/workflows/runs/batch", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		items := []map[string]any{}
		for _, raw := range listOf(body["items"]) {
			item := mapOf(raw)
			items = append(items, map[string]any{
				"name":     str(item["name"]),
				"input":    mapOf(item["input"]),
				"metadata": mapOf(item["metadata"]),
			})
		}
		batch, err := workflows.CreateWorkflowBatch(workflows.BatchCreateOptions{
			DefinitionKey: str(body["definition_key"]),
			Version:       parseInt(body["version"], 0),
			Name:          str(body["name"]),
			Concurrency:   parseInt(body["concurrency"], 1),
			Items:         items,
		})
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if batch == nil {
			fail(w, http.StatusNotFound, "工作流定义不存在或未启用")
			return
		}
		workflows.WakeUpWorkflowRuntime()
		ok(w, batch)
	})

	mux.HandleFunc("GET /api/workflows/runs/{run_id}/summary", func(w http.ResponseWriter, r *http.Request) {
		summary := workflows.GetWorkflowRunSummary(pathValue(r, "run_id"))
		if summary == nil {
			fail(w, http.StatusNotFound, "工作流不存在")
			return
		}
		ok(w, summary)
	})
	mux.HandleFunc("GET /api/workflows/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		run := workflows.GetWorkflowRun(pathValue(r, "run_id"))
		if run == nil {
			fail(w, http.StatusNotFound, "工作流不存在")
			return
		}
		ok(w, run)
	})
	mux.HandleFunc("GET /api/workflows/runs/{run_id}/events", func(w http.ResponseWriter, r *http.Request) {
		events := workflows.ListWorkflowEvents(
			pathValue(r, "run_id"),
			intParam(r, "since", 0),
			intParam(r, "before", 0),
			intParam(r, "limit", 200),
			core.QueryBool(r, "latest"),
		)
		if events == nil {
			fail(w, http.StatusNotFound, "工作流不存在")
			return
		}
		ok(w, events)
	})
	mux.HandleFunc("POST /api/workflows/runs/{run_id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		run := workflows.CancelWorkflowRun(pathValue(r, "run_id"))
		if run == nil {
			fail(w, http.StatusNotFound, "工作流不存在")
			return
		}
		workflows.WakeUpWorkflowRuntime()
		ok(w, run)
	})
	mux.HandleFunc("POST /api/workflows/runs/{run_id}/steps/{step_id}/retry", func(w http.ResponseWriter, r *http.Request) {
		run, err := workflows.RetryWorkflowStep(pathValue(r, "run_id"), pathValue(r, "step_id"))
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if run == nil {
			fail(w, http.StatusNotFound, "工作流或步骤不存在")
			return
		}
		workflows.WakeUpWorkflowRuntime()
		ok(w, run)
	})
	mux.HandleFunc("PATCH /api/workflows/runs/{run_id}/steps/{step_id}/input", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		run, err := workflows.UpdateWorkflowStepInput(pathValue(r, "run_id"), pathValue(r, "step_id"), mapOf(body["input"]))
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if run == nil {
			fail(w, http.StatusNotFound, "工作流或步骤不存在")
			return
		}
		ok(w, run)
	})
}
