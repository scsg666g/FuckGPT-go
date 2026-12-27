package tasks

import "strings"

// FACADE CONTRACT: exported task orchestration functions consumed by api,
// workflows and kakaopipe. Implemented by the tasks slice.

// CreateRegisterTask mirrors application.tasks.create_register_task.
func CreateRegisterTask(payload map[string]any) map[string]any {
	if payload == nil {
		payload = map[string]any{}
	}
	count := coreToInt(payload["count"], 1)
	if count < 1 {
		count = 1
	}
	payload["platform"] = "chatgpt"
	return CreateTask(TypeRegister, "chatgpt", payload, count, nil, "")
}

// CreateRegisterTaskWithID mirrors create_register_task(..., task_id=...).
func CreateRegisterTaskWithID(payload map[string]any, taskID string) map[string]any {
	if payload == nil {
		payload = map[string]any{}
	}
	count := coreToInt(payload["count"], 1)
	if count < 1 {
		count = 1
	}
	payload["platform"] = "chatgpt"
	return CreateTask(TypeRegister, "chatgpt", payload, count, nil, taskID)
}

// CreateAccountCheckAllTask mirrors create_account_check_all_task.
func CreateAccountCheckAllTask(opts map[string]any) map[string]any {
	if opts == nil {
		opts = map[string]any{}
	}
	platform := coreStr(opts["platform"])
	rawLimit := coreToInt(opts["limit"], 0)
	if rawLimit == 0 {
		rawLimit = 50
	}
	payload := map[string]any{"platform": platform, "limit": rawLimit}
	if v := coreStr(opts["platform_proxy_mode"]); v != "" {
		payload["platform_proxy_mode"] = v
	}
	if v := coreStr(opts["platform_proxy_value"]); v != "" {
		payload["platform_proxy_value"] = v
	}
	if v := coreToInt(opts["concurrency"], 0); v != 0 {
		payload["concurrency"] = v
	}
	if v := coreToInt(opts["request_timeout_seconds"], 0); v != 0 {
		payload["request_timeout_seconds"] = v
	}
	if coreTruthy(opts["automatic"]) {
		payload["automatic"] = true
	}
	if coreTruthy(opts["relogin_invalid"]) {
		payload["relogin_invalid"] = true
	}
	if coreTruthy(opts["relogin_all"]) {
		payload["relogin_all"] = true
	}
	if coreTruthy(opts["relogin_invalid"]) || coreTruthy(opts["relogin_all"]) {
		reloginParams := map[string]any{}
		if raw, ok := opts["relogin_params"].(map[string]any); ok {
			for k, v := range raw {
				reloginParams[k] = v
			}
		}
		payload["relogin_params"] = reloginParams
	}
	progress := rawLimit
	if progress < 1 {
		progress = 1
	}
	if ids, ok := opts["account_ids"]; ok && ids != nil {
		normalized := []int{}
		switch list := ids.(type) {
		case []int:
			for _, id := range list {
				if id > 0 {
					normalized = append(normalized, id)
				}
			}
		case []any:
			for _, item := range list {
				if id := coreToInt(item, 0); id > 0 {
					normalized = append(normalized, id)
				}
			}
		}
		payload["account_ids"] = normalized
		progress = len(normalized)
	}
	return CreateTask(TypeAccountCheckAll, platform, payload, progress, nil, "")
}

// CreatePlatformActionTask mirrors create_platform_action_task.
func CreatePlatformActionTask(payload map[string]any) map[string]any {
	return CreateTask(TypePlatformAction, coreStr(payload["platform"]), payload, 1, nil, "")
}

// CreateCodexOAuthBatchTask mirrors create_codex_oauth_batch_task.
func CreateCodexOAuthBatchTask(platform string, accountIDs []int, params map[string]any, concurrency int, taskID, source string, workflowContext map[string]any) map[string]any {
	if platform == "" {
		platform = "chatgpt"
	}
	normalizedIDs := []int{}
	for _, id := range accountIDs {
		if id > 0 {
			normalizedIDs = append(normalizedIDs, id)
		}
	}
	normalizedParams := map[string]any{}
	for k, v := range params {
		normalizedParams[k] = v
	}
	if coreStr(normalizedParams["oauth_mode"]) == "" {
		normalizedParams["oauth_mode"] = "browser"
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if strings.TrimSpace(source) == "" {
		source = "manual"
	}
	payload := map[string]any{
		"platform": platform, "account_ids": normalizedIDs, "action_id": "codex_oauth_authorize",
		"params": normalizedParams, "concurrency": concurrency, "auto_push_after_oauth": true, "source": source,
	}
	for k, v := range workflowContext {
		payload[k] = v
	}
	return CreateTask(TypeCodexOAuthBatch, platform, payload, len(normalizedIDs), nil, taskID)
}

// CreateReloginBatchTask mirrors create_relogin_batch_task.
func CreateReloginBatchTask(platform string, accountIDs []int, params map[string]any, concurrency int, actionID string) map[string]any {
	if platform == "" {
		platform = "chatgpt"
	}
	normalizedIDs := []int{}
	for _, id := range accountIDs {
		if id > 0 {
			normalizedIDs = append(normalizedIDs, id)
		}
	}
	normalizedParams := map[string]any{}
	for k, v := range params {
		normalizedParams[k] = v
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if actionID == "" {
		actionID = "relogin"
	}
	payload := map[string]any{
		"platform": platform, "account_ids": normalizedIDs, "action_id": actionID,
		"params": normalizedParams, "concurrency": concurrency,
	}
	return CreateTask(TypeReloginBatch, platform, payload, len(normalizedIDs), nil, "")
}

// CreateAccountPushTask mirrors create_account_push_task.
func CreateAccountPushTask(platform string, accountIDs []int, targetKey, payloadFormat, source, taskID string, workflowContext map[string]any) map[string]any {
	if platform == "" {
		platform = "chatgpt"
	}
	normalizedIDs := []int{}
	for _, id := range accountIDs {
		if id > 0 {
			normalizedIDs = append(normalizedIDs, id)
		}
	}
	if source == "" {
		source = "manual"
	}
	payload := map[string]any{
		"platform": platform, "account_ids": normalizedIDs, "target_key": targetKey,
		"payload_format": payloadFormat, "source": source,
	}
	for k, v := range workflowContext {
		payload[k] = v
	}
	return CreateTask(TypeAccountPush, platform, payload, len(normalizedIDs), nil, taskID)
}

// ExecuteTask runs one claimed/pending task to completion (blocking).
func ExecuteTask(taskID string) { executeTaskHook(taskID) }

// StartTaskRuntime starts the background worker loop.
func StartTaskRuntime() error { return taskRuntimeStartHook() }

// StopTaskRuntime stops the background worker loop.
func StopTaskRuntime() { taskRuntimeStopHook() }

// WakeUpTaskRuntime wakes the worker loop.
func WakeUpTaskRuntime() {
	if RuntimeWakeUp != nil {
		RuntimeWakeUp()
	}
}

var (
	executeTaskHook      = func(taskID string) {}
	taskRuntimeStartHook = func() error { return nil }
	taskRuntimeStopHook  = func() {}
)

// registerRuntimeHooks lets runtime implementation override stubs without import cycles.
func registerRuntimeHooks(exec func(string), start func() error, stop func()) {
	if exec != nil {
		executeTaskHook = exec
	}
	if start != nil {
		taskRuntimeStartHook = start
	}
	if stop != nil {
		taskRuntimeStopHook = stop
	}
}
