package workflows

import (
	"errors"
	"fmt"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/tasks"
)

// workflowContextFromIdempotencyKey mirrors PersistentTaskAdapter._workflow_context.
func workflowContextFromIdempotencyKey(idempotencyKey string) map[string]any {
	text := strings.TrimSpace(idempotencyKey)
	ctx := map[string]any{
		"source":                   "workflow",
		"workflow_idempotency_key": text,
	}
	if strings.HasPrefix(text, "wf_") {
		parts := strings.Split(text, "_")
		if len(parts) >= 4 {
			ctx["workflow_run_id"] = strings.Join(parts[:3], "_")
			ctx["workflow_step_id"] = strings.Join(parts[3:], "_")
		}
	}
	return ctx
}

func defaultTaskSucceeded(task map[string]any, inputs map[string]any) StepTransition {
	return Succeeded(map[string]any{"task_id": task["id"], "task_result": task["data"]}, "")
}

func observePersistentTask(task map[string]any, inputs map[string]any, pollSeconds int, onSucceeded func(task map[string]any, inputs map[string]any) StepTransition) StepTransition {
	if task == nil {
		return Failed("子任务创建失败", TransitionOptions{Code: "child_task_create_failed", Retryable: true})
	}
	status := core.Str(task["status"])
	switch status {
	case tasks.StatusSucceeded:
		if onSucceeded == nil {
			return defaultTaskSucceeded(task, inputs)
		}
		return onSucceeded(task, inputs)
	case tasks.StatusFailed, tasks.StatusInterrupted:
		msg := "子任务执行失败"
		if pyTruthy(task["error"]) {
			msg = core.Str(task["error"])
		}
		return Failed(msg, TransitionOptions{Code: "child_task_" + status, Retryable: status == tasks.StatusInterrupted})
	case tasks.StatusCancelled:
		return Failed("子任务已取消", TransitionOptions{Code: "child_task_cancelled"})
	}
	output := map[string]any{"task_id": task["id"], "task_status": status}
	return Waiting(core.Str(task["id"]), pollSeconds, output, "等待子任务完成")
}

// PersistentTaskAdapter mirrors application.workflow_adapters.PersistentTaskAdapter.
type PersistentTaskAdapter struct {
	AdapterKey        string
	PollSeconds       int
	CreateTaskFunc    func(inputs map[string]any, taskID string, workflowContext map[string]any) map[string]any
	TaskSucceededFunc func(task map[string]any, inputs map[string]any) StepTransition
}

func (a PersistentTaskAdapter) pollSeconds() int {
	if a.PollSeconds > 0 {
		return a.PollSeconds
	}
	return 1
}

// Key returns the adapter key.
func (a PersistentTaskAdapter) Key() string { return a.AdapterKey }

// Start creates the child task and observes it.
func (a PersistentTaskAdapter) Start(inputs map[string]any, idempotencyKey string, attempt int) StepTransition {
	taskID := fmt.Sprintf("task_wf_%s_%d", idempotencyKey, attempt)
	if a.CreateTaskFunc == nil {
		return Failed("子任务 adapter 未实现 create_task", TransitionOptions{Code: "adapter_exception"})
	}
	task := a.CreateTaskFunc(inputs, taskID, workflowContextFromIdempotencyKey(idempotencyKey))
	return observePersistentTask(task, inputs, a.pollSeconds(), a.TaskSucceededFunc)
}

// Resume observes an existing child task.
func (a PersistentTaskAdapter) Resume(inputs map[string]any, externalRef string, attempt int) StepTransition {
	task := tasks.GetTask(externalRef)
	if task == nil {
		return Failed("关联子任务不存在", TransitionOptions{Code: "child_task_missing", Retryable: true})
	}
	return observePersistentTask(task, inputs, a.pollSeconds(), a.TaskSucceededFunc)
}

// Cancel requests cancellation of the child task.
func (a PersistentTaskAdapter) Cancel(inputs map[string]any, externalRef string) {
	if externalRef != "" {
		tasks.RequestCancel(externalRef)
	}
}

// ---------------- account.register ----------------

// RegisterAccountAdapter mirrors RegisterAccountAdapter (key account.register).
type RegisterAccountAdapter struct{}

// Key returns the adapter key.
func (RegisterAccountAdapter) Key() string { return "account.register" }

// CreateTask builds and creates the register child task.
func (RegisterAccountAdapter) CreateTask(inputs map[string]any, taskID string, workflowContext map[string]any) map[string]any {
	payload := map[string]any{}
	if m, ok := inputs["payload"].(map[string]any); ok && len(m) > 0 {
		for k, v := range m {
			payload[k] = v
		}
	} else {
		for k, v := range inputs {
			payload[k] = v
		}
	}
	payload["count"] = 1
	payload["concurrency"] = 1
	for k, v := range workflowContext {
		payload[k] = v
	}
	extra := map[string]any{}
	if m, ok := payload["extra"].(map[string]any); ok {
		for k, v := range m {
			extra[k] = v
		}
	}
	extra["auto_codex_oauth_after_register"] = "false"
	payload["extra"] = extra
	return tasks.CreateRegisterTaskWithID(payload, taskID)
}

// TaskSucceeded handles a succeeded register task.
func (RegisterAccountAdapter) TaskSucceeded(task map[string]any, inputs map[string]any) StepTransition {
	data := map[string]any{}
	if m, ok := task["data"].(map[string]any); ok {
		data = m
	}
	accountIDs := []int{}
	for _, item := range toAnyListDefault(data["account_ids"]) {
		id := jsonInt(item)
		if id > 0 {
			accountIDs = append(accountIDs, id)
		}
	}
	if len(accountIDs) != 1 {
		return Failed("注册任务未返回唯一账号", TransitionOptions{Code: "registration_result_invalid"})
	}
	account := map[string]any{}
	for _, item := range toAnyListDefault(data["accounts"]) {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if jsonInt(m["account_id"]) == accountIDs[0] {
			account = m
			break
		}
	}
	return Succeeded(map[string]any{
		"account_id": accountIDs[0],
		"account":    account,
		"task_id":    task["id"],
	}, "账号注册完成")
}

// Start creates the register task and observes it.
func (a RegisterAccountAdapter) Start(inputs map[string]any, idempotencyKey string, attempt int) StepTransition {
	taskID := fmt.Sprintf("task_wf_%s_%d", idempotencyKey, attempt)
	task := a.CreateTask(inputs, taskID, workflowContextFromIdempotencyKey(idempotencyKey))
	return observePersistentTask(task, inputs, 1, a.TaskSucceeded)
}

// Resume observes an existing register task.
func (a RegisterAccountAdapter) Resume(inputs map[string]any, externalRef string, attempt int) StepTransition {
	task := tasks.GetTask(externalRef)
	if task == nil {
		return Failed("关联子任务不存在", TransitionOptions{Code: "child_task_missing", Retryable: true})
	}
	return observePersistentTask(task, inputs, 1, a.TaskSucceeded)
}

// Cancel requests cancellation of the register task.
func (a RegisterAccountAdapter) Cancel(inputs map[string]any, externalRef string) {
	if externalRef != "" {
		tasks.RequestCancel(externalRef)
	}
}

// ---------------- codex.authorize ----------------

// CodexAuthorizeAdapter mirrors CodexAuthorizeAdapter (key codex.authorize).
type CodexAuthorizeAdapter struct{}

// Key returns the adapter key.
func (CodexAuthorizeAdapter) Key() string { return "codex.authorize" }

// CreateTask builds and creates the codex oauth batch child task.
func (CodexAuthorizeAdapter) CreateTask(inputs map[string]any, taskID string, workflowContext map[string]any) (map[string]any, error) {
	accountID := jsonInt(inputs["account_id"])
	if accountID <= 0 {
		return nil, errors.New("Codex 授权步骤缺少 account_id")
	}
	platform := "chatgpt"
	if pyTruthy(inputs["platform"]) {
		platform = core.Str(inputs["platform"])
	}
	params := map[string]any{}
	if m, ok := inputs["params"].(map[string]any); ok {
		for k, v := range m {
			params[k] = v
		}
	}
	if !pyTruthy(params["oauth_mode"]) {
		params["oauth_mode"] = "browser"
	}
	payload := map[string]any{
		"platform":              platform,
		"account_ids":           []int{accountID},
		"action_id":             "codex_oauth_authorize",
		"params":                params,
		"concurrency":           1,
		"auto_push_after_oauth": false,
		"source":                "workflow",
	}
	for k, v := range workflowContext {
		payload[k] = v
	}
	return tasks.CreateTask(tasks.TypeCodexOAuthBatch, platform, payload, 1, nil, taskID), nil
}

// Start creates the codex oauth task (skipping when the account is already authorized).
func (a CodexAuthorizeAdapter) Start(inputs map[string]any, idempotencyKey string, attempt int) StepTransition {
	accountID := jsonInt(inputs["account_id"])
	if accountID > 0 {
		row := qOne(core.DB(), `SELECT has_access_token, has_refresh_token FROM account_codex_auth WHERE account_id=?`, accountID)
		if row != nil && rowBool(row["has_access_token"]) && rowBool(row["has_refresh_token"]) {
			return Skipped(map[string]any{"account_id": accountID, "already_authorized": true}, "账号已有 Codex 授权，已跳过")
		}
	}
	taskID := fmt.Sprintf("task_wf_%s_%d", idempotencyKey, attempt)
	task, err := a.CreateTask(inputs, taskID, workflowContextFromIdempotencyKey(idempotencyKey))
	if err != nil {
		return Failed(err.Error(), TransitionOptions{Code: "adapter_exception"})
	}
	return observePersistentTask(task, inputs, 1, a.TaskSucceeded)
}

// Resume observes an existing codex oauth task.
func (a CodexAuthorizeAdapter) Resume(inputs map[string]any, externalRef string, attempt int) StepTransition {
	task := tasks.GetTask(externalRef)
	if task == nil {
		return Failed("关联子任务不存在", TransitionOptions{Code: "child_task_missing", Retryable: true})
	}
	return observePersistentTask(task, inputs, 1, a.TaskSucceeded)
}

// Cancel requests cancellation of the codex oauth task.
func (a CodexAuthorizeAdapter) Cancel(inputs map[string]any, externalRef string) {
	if externalRef != "" {
		tasks.RequestCancel(externalRef)
	}
}

// TaskSucceeded handles a succeeded codex oauth task.
func (CodexAuthorizeAdapter) TaskSucceeded(task map[string]any, inputs map[string]any) StepTransition {
	accountID := jsonInt(inputs["account_id"])
	data := map[string]any{}
	if m, ok := task["data"].(map[string]any); ok {
		data = m
	}
	var result map[string]any
	for _, item := range toAnyListDefault(data["accounts"]) {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if jsonInt(m["account_id"]) == accountID {
			result = m
			break
		}
	}
	if result == nil || !pyTruthy(result["ok"]) {
		msg := "Codex 授权未成功"
		if result != nil && pyTruthy(result["error"]) {
			msg = core.Str(result["error"])
		}
		return Failed(msg, TransitionOptions{Code: "codex_account_failed"})
	}
	return Succeeded(map[string]any{
		"account_id": accountID,
		"task_id":    task["id"],
		"result":     result,
	}, "Codex 授权完成")
}

// ---------------- account.push ----------------

// PushAccountAdapter mirrors PushAccountAdapter (key account.push).
type PushAccountAdapter struct{}

// Key returns the adapter key.
func (PushAccountAdapter) Key() string { return "account.push" }

// CreateTask builds and creates the account push child task.
func (PushAccountAdapter) CreateTask(inputs map[string]any, taskID string, workflowContext map[string]any) (map[string]any, error) {
	accountID := jsonInt(inputs["account_id"])
	targetKey := ""
	if pyTruthy(inputs["target_key"]) {
		targetKey = strings.TrimSpace(core.Str(inputs["target_key"]))
	}
	if accountID <= 0 {
		return nil, errors.New("推送步骤缺少 account_id")
	}
	if targetKey == "" {
		return nil, errors.New("推送步骤缺少 target_key")
	}
	platform := "chatgpt"
	if pyTruthy(inputs["platform"]) {
		platform = core.Str(inputs["platform"])
	}
	payloadFormat := "codex"
	if pyTruthy(inputs["payload_format"]) {
		payloadFormat = core.Str(inputs["payload_format"])
	}
	return tasks.CreateAccountPushTask(platform, []int{accountID}, targetKey, payloadFormat, "workflow", taskID, workflowContext), nil
}

// Start creates the account push task (needs attention when target missing).
func (a PushAccountAdapter) Start(inputs map[string]any, idempotencyKey string, attempt int) StepTransition {
	targetKey := ""
	if pyTruthy(inputs["target_key"]) {
		targetKey = strings.TrimSpace(core.Str(inputs["target_key"]))
	}
	if targetKey == "" {
		return NeedsAttention("未选择推送目标", TransitionOptions{Code: "push_target_missing"})
	}
	taskID := fmt.Sprintf("task_wf_%s_%d", idempotencyKey, attempt)
	task, err := a.CreateTask(inputs, taskID, workflowContextFromIdempotencyKey(idempotencyKey))
	if err != nil {
		return Failed(err.Error(), TransitionOptions{Code: "adapter_exception"})
	}
	return observePersistentTask(task, inputs, 1, a.TaskSucceeded)
}

// Resume observes an existing account push task.
func (a PushAccountAdapter) Resume(inputs map[string]any, externalRef string, attempt int) StepTransition {
	task := tasks.GetTask(externalRef)
	if task == nil {
		return Failed("关联子任务不存在", TransitionOptions{Code: "child_task_missing", Retryable: true})
	}
	return observePersistentTask(task, inputs, 1, a.TaskSucceeded)
}

// Cancel requests cancellation of the account push task.
func (a PushAccountAdapter) Cancel(inputs map[string]any, externalRef string) {
	if externalRef != "" {
		tasks.RequestCancel(externalRef)
	}
}

// TaskSucceeded handles a succeeded account push task.
func (PushAccountAdapter) TaskSucceeded(task map[string]any, inputs map[string]any) StepTransition {
	data := map[string]any{}
	if m, ok := task["data"].(map[string]any); ok {
		data = m
	}
	failed := jsonInt(data["failed"])
	succeeded := jsonInt(data["succeeded"])
	if failed > 0 || succeeded < 1 {
		results := toAnyListDefault(data["results"])
		errMsg := "账号推送失败"
		for _, item := range results {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if !pyTruthy(m["ok"]) {
				if pyTruthy(m["error"]) {
					errMsg = core.Str(m["error"])
				} else {
					errMsg = ""
				}
				break
			}
		}
		retryable := false
		for _, item := range results {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			status := jsonInt(m["http_status"])
			if status == 0 || status == 429 || status >= 500 {
				retryable = true
				break
			}
		}
		return Failed(errMsg, TransitionOptions{Code: "push_failed", Retryable: retryable})
	}
	return Succeeded(map[string]any{
		"account_id": jsonInt(inputs["account_id"]),
		"task_id":    task["id"],
		"delivery":   data,
	}, "账号推送完成")
}

// ---------------- builtin components ----------------

// RegisterBuiltinWorkflowComponents mirrors register_builtin_workflow_components.
func RegisterBuiltinWorkflowComponents() {
	RegisterStepAdapter(RegisterAccountAdapter{})
	RegisterStepAdapter(CodexAuthorizeAdapter{})
	RegisterStepAdapter(PushAccountAdapter{})
	_ = RegisterWorkflowDefinition(builtinRegisterCodexPushDefinition())
}

func builtinRegisterCodexPushDefinition() map[string]any {
	options := func(pairs ...string) []any {
		out := make([]any, 0, len(pairs)/2)
		for i := 0; i+1 < len(pairs); i += 2 {
			out = append(out, map[string]any{"label": pairs[i], "value": pairs[i+1]})
		}
		return out
	}
	return map[string]any{
		"key":         "register_codex_push",
		"version":     1,
		"name":        "注册 → Codex 授权 → 推送",
		"description": "注册单个 ChatGPT 账号，完成 Codex 授权后推送到指定目标。",
		"sample_input": map[string]any{
			"registration": map[string]any{
				"count":                1,
				"concurrency":          1,
				"executor_type":        "browser",
				"platform_proxy_mode":  "direct",
				"platform_proxy_value": "",
				"extra": map[string]any{
					"identity_provider": "mailbox",
					"browser_visible":   false,
				},
			},
			"codex": map[string]any{
				"oauth_mode":           "browser",
				"browser_mode":         "headless",
				"keep_browser_open":    "false",
				"platform_proxy_mode":  "direct",
				"platform_proxy_value": "",
			},
			"push": map[string]any{"target_key": "nvtokens", "payload_format": "codex"},
		},
		"input_schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"registration": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"count":                map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
						"concurrency":          map[string]any{"type": "integer", "minimum": 1, "maximum": 20},
						"executor_type":        map[string]any{"type": "string", "enum": []any{"browser_protocol", "browser"}},
						"platform_proxy_mode":  map[string]any{"type": "string", "enum": []any{"direct", "manual", "proxy_service"}},
						"platform_proxy_value": map[string]any{"type": "string"},
						"extra": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"browser_visible": map[string]any{"type": "boolean"},
							},
						},
					},
				},
				"codex": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"oauth_mode":           map[string]any{"type": "string", "enum": []any{"browser", "browser_protocol", "protocol"}},
						"browser_mode":         map[string]any{"type": "string", "enum": []any{"headless", "headed"}},
						"keep_browser_open":    map[string]any{"type": "string", "enum": []any{"false", "true"}},
						"platform_proxy_mode":  map[string]any{"type": "string", "enum": []any{"direct", "manual", "proxy_service"}},
						"platform_proxy_value": map[string]any{"type": "string"},
					},
				},
				"push": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"target_key":     map[string]any{"type": "string"},
						"payload_format": map[string]any{"type": "string", "enum": []any{"codex", "account"}},
					},
				},
			},
		},
		"ui_schema": map[string]any{
			"sections": []any{
				map[string]any{
					"title": "注册",
					"fields": []any{
						map[string]any{"path": "registration.count", "label": "注册数量", "type": "number", "min": 1, "max": 200},
						map[string]any{"path": "registration.concurrency", "label": "注册并发", "type": "number", "min": 1, "max": 20},
						map[string]any{
							"path": "registration.executor_type", "label": "注册执行器", "type": "select",
							"options": options("浏览器协议模式", "browser_protocol", "浏览器模式", "browser"),
						},
						map[string]any{
							"path": "registration.extra.browser_visible", "label": "显示浏览器窗口", "type": "boolean",
							"helper": "适用于浏览器协议模式和浏览器模式；关闭时在后台运行。",
						},
						map[string]any{
							"path": "registration.platform_proxy_mode", "label": "注册代理模式", "type": "select",
							"options": options("直连", "direct", "手动代理", "manual", "代理服务", "proxy_service"),
						},
						map[string]any{
							"path": "registration.platform_proxy_value", "label": "注册手动代理", "type": "text",
							"placeholder": "http://user:pass@host:port",
						},
					},
				},
				map[string]any{
					"title": "Codex",
					"fields": []any{
						map[string]any{
							"path": "codex.oauth_mode", "label": "授权模式", "type": "select",
							"options": options("浏览器模式", "browser", "浏览器协议模式（Fetch 优先）", "browser_protocol", "协议模式（复用已有会话）", "protocol"),
							"helper":  "协议模式不启动浏览器，需要账号已保存可复用 session/cookies。",
						},
						map[string]any{
							"path": "codex.browser_mode", "label": "浏览器模式", "type": "select",
							"options": options("无头模式", "headless", "可视模式", "headed"),
						},
						map[string]any{"path": "codex.keep_browser_open", "label": "保持浏览器打开", "type": "boolean"},
						map[string]any{
							"path": "codex.platform_proxy_mode", "label": "Codex 代理模式", "type": "select",
							"options": options("直连", "direct", "手动代理", "manual", "代理服务", "proxy_service"),
						},
						map[string]any{
							"path": "codex.platform_proxy_value", "label": "Codex 手动代理", "type": "text",
							"placeholder": "http://user:pass@host:port",
						},
					},
				},
				map[string]any{
					"title": "推送",
					"fields": []any{
						map[string]any{"path": "push.target_key", "label": "推送目标", "type": "text", "placeholder": "nvtokens"},
						map[string]any{
							"path": "push.payload_format", "label": "推送格式", "type": "select",
							"options": options("Codex", "codex", "账号", "account"),
						},
					},
				},
			},
		},
		"steps": []any{
			map[string]any{
				"id": "register", "name": "注册账号", "uses": "account.register",
				"input":        map[string]any{"payload": map[string]any{"$path": "workflow.inputs.registration"}},
				"timeout":      "30m",
				"max_attempts": 1,
			},
			map[string]any{
				"id": "codex", "name": "Codex 授权", "uses": "codex.authorize",
				"needs": []any{"register"},
				"input": map[string]any{
					"account_id": map[string]any{"$path": "steps.register.output.account_id"},
					"platform":   "chatgpt",
					"params":     map[string]any{"$path": "workflow.inputs.codex"},
				},
				"timeout": "20m", "max_attempts": 2, "retry_delay": "10s",
			},
			map[string]any{
				"id": "push", "name": "推送账号", "uses": "account.push",
				"needs": []any{"codex"},
				"if":    map[string]any{"path": "workflow.inputs.push.target_key", "op": "exists"},
				"input": map[string]any{
					"account_id":     map[string]any{"$path": "steps.register.output.account_id"},
					"platform":       "chatgpt",
					"target_key":     map[string]any{"$path": "workflow.inputs.push.target_key"},
					"payload_format": map[string]any{"$path": "workflow.inputs.push.payload_format"},
				},
				"timeout": "5m", "max_attempts": 3, "retry_delay": "30s",
			},
		},
	}
}
