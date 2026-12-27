package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/tasks"
)

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterTaskCommands)
}

const maxOutlookSubaddressCount = 6

var validExecutorTypes = map[string]bool{
	"protocol": true, "browser_protocol": true, "browser": true, "headless": true, "headed": true,
}

func truthyPoolFlag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func splitLocalMSPoolLine(line string) []string {
	text := strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
	if text == "" {
		return nil
	}
	if strings.Contains(text, "----") {
		parts := strings.Split(text, "----")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			out = append(out, strings.TrimSpace(part))
		}
		return out
	}
	if strings.Contains(text, "\t") {
		parts := strings.Split(text, "\t")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			out = append(out, strings.TrimSpace(part))
		}
		return out
	}
	if strings.Contains(text, "，") {
		parts := strings.Split(text, "，")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			out = append(out, strings.TrimSpace(strings.Trim(part, `"`)))
		}
		return out
	}
	if strings.Contains(text, ",") {
		parts := strings.Split(text, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			out = append(out, strings.TrimSpace(strings.Trim(part, `"`)))
		}
		return out
	}
	return strings.Fields(text)
}

func localMSHeaderRow(parts []string) bool {
	if len(parts) < 4 {
		return false
	}
	norm := make([]string, 4)
	for i := range 4 {
		norm[i] = strings.ToLower(strings.TrimSpace(parts[i]))
	}
	first := map[string]bool{"account": true, "email": true, "mail": true, "账号": true, "郵箱": true, "邮箱": true}
	second := map[string]bool{"password": true, "pass": true, "pwd": true, "密码": true, "密碼": true}
	third := map[string]bool{"id": true, "clientid": true, "client_id": true, "client id": true}
	fourth := map[string]bool{"token": true, "refreshtoken": true, "refresh_token": true, "refresh token": true}
	return first[norm[0]] && second[norm[1]] && third[norm[2]] && fourth[norm[3]]
}

func parseLocalMSPoolRowCount(text string) int {
	seen := map[string]bool{}
	count := 0
	for _, rawLine := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "'") {
			continue
		}
		parts := splitLocalMSPoolLine(line)
		if len(parts) == 0 || localMSHeaderRow(parts) {
			continue
		}
		email := ""
		if len(parts) == 4 && strings.Contains(parts[0], "@") && strings.TrimSpace(parts[2]) != "" && strings.TrimSpace(parts[3]) != "" {
			email = strings.TrimSpace(parts[0])
		} else {
			email = strings.TrimSpace(parts[0])
			if !strings.Contains(email, "@") {
				continue
			}
		}
		key := strings.ToLower(email)
		if seen[key] {
			continue
		}
		seen[key] = true
		count++
	}
	return count
}

func RegisterTaskCommands(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/tasks/register", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		executorType := "browser"
		if raw, exists := body["executor_type"]; exists {
			if raw == nil {
				fail(w, 422, "executor_type 参数无效")
				return
			}
			executorType = str(raw)
		}
		if !validExecutorTypes[executorType] {
			fail(w, 422, "executor_type 参数无效")
			return
		}
		count := parseInt(body["count"], 1)
		concurrency := parseInt(body["concurrency"], 1)
		captchaSolver := "auto"
		if raw, exists := body["captcha_solver"]; exists && raw != nil && str(raw) != "" {
			captchaSolver = str(raw)
		}
		payload := map[string]any{
			"email":                nil,
			"password":             nil,
			"count":                count,
			"concurrency":          concurrency,
			"proxy":                nil,
			"platform_proxy_mode":  "",
			"platform_proxy_value": "",
			"mailbox_proxy_mode":   "direct",
			"mailbox_proxy_value":  "",
			"executor_type":        executorType,
			"captcha_solver":       captchaSolver,
		}
		for _, key := range []string{"email", "password", "proxy"} {
			if raw, exists := body[key]; exists {
				if raw == nil {
					payload[key] = nil
				} else {
					payload[key] = str(raw)
				}
			}
		}
		for _, key := range []string{"platform_proxy_mode", "platform_proxy_value"} {
			if raw, exists := body[key]; exists && raw != nil {
				payload[key] = str(raw)
			}
		}
		extra := map[string]any{}
		if raw, exists := body["extra"]; exists && raw != nil {
			m, isMap := raw.(map[string]any)
			if !isMap {
				fail(w, 422, "extra 必须是对象")
				return
			}
			for k, v := range m {
				extra[k] = v
			}
		}
		extra["identity_provider"] = "mailbox"
		mailProvider := strings.TrimSpace(str(extra["mail_provider"]))
		mailboxAddressID := strings.TrimSpace(str(extra["mailbox_address_id"]))
		if mailboxAddressID != "" && (count != 1 || concurrency != 1) {
			fail(w, 400, "指定邮箱注册只支持单账号任务")
			return
		}
		if executorType == "protocol" {
			if mailboxAddressID != "" {
				fail(w, 400, "指定邮箱注册暂不支持纯协议模式，请使用 browser_protocol/browser")
				return
			}
			poolText := strings.TrimSpace(str(extra["local_ms_pool_text"]))
			poolFile := strings.TrimSpace(str(extra["local_ms_pool_file"]))
			if poolText != "" || poolFile != "" {
				extra["local_ms_pool_alias_count"] = maxOutlookSubaddressCount
				if poolText != "" {
					rowCount := parseLocalMSPoolRowCount(poolText)
					if rowCount == 0 {
						fail(w, 400, "Outlook 账号池未解析到有效账号，请检查输入格式")
						return
					}
					allowReuse := truthyPoolFlag(str(extra["local_ms_pool_allow_reuse"]))
					capacity := rowCount * maxOutlookSubaddressCount
					if !allowReuse && capacity < count {
						fail(w, 400, fmt.Sprintf("Outlook 子邮箱容量 %d 少于注册数量 %d（每个母邮箱最多 6 个）", capacity, count))
						return
					}
				}
				mailProvider = "local_ms_pool"
				extra["mail_provider"] = mailProvider
			}
		}
		payload["extra"] = extra
		if mailProvider != "" {
			extra["mail_provider"] = mailProvider
		}
		task := tasks.CreateRegisterTask(payload)
		tasks.WakeUpTaskRuntime()
		ok(w, task)
	})

	mux.HandleFunc("POST /api/tasks/{task_id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		task := tasks.RequestCancel(pathValue(r, "task_id"))
		if task == nil {
			fail(w, 404, "任务不存在")
			return
		}
		tasks.WakeUpTaskRuntime()
		ok(w, task)
	})

	mux.HandleFunc("GET /api/tasks/{task_id}/logs/stream", func(w http.ResponseWriter, r *http.Request) {
		taskID := pathValue(r, "task_id")
		if tasks.GetTask(taskID) == nil {
			fail(w, 404, "任务不存在")
			return
		}
		flusher, canFlush := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		writeRaw := func(text string) bool {
			if _, err := w.Write([]byte(text)); err != nil {
				return false
			}
			if canFlush {
				flusher.Flush()
			}
			return true
		}
		if !writeRaw("retry: 5000\n") {
			return
		}
		if !writeRaw(": connected\n\n") {
			return
		}
		cursor := intParam(r, "since", 0)
		terminalSent := false
		heartbeatInterval := 10 * time.Second
		lastActivity := time.Now()
		for {
			if r.Context().Err() != nil {
				return
			}
			emitted := false
			items := tasks.ListTaskEvents(taskID, cursor, 200)
			for _, item := range items {
				id := parseInt(item["id"], 0)
				if id > cursor {
					cursor = id
				}
				if !writeRaw("data: " + marshalSSEJSON(item) + "\n\n") {
					return
				}
				emitted = true
			}
			current := tasks.GetTask(taskID)
			if current == nil {
				writeRaw("data: " + marshalSSEJSON(map[string]any{"done": true, "status": tasks.StatusFailed, "line": "任务不存在"}) + "\n\n")
				return
			}
			status := str(current["status"])
			if tasks.TerminalTaskStatuses[status] {
				if len(items) > 0 {
					continue
				}
				if !terminalSent {
					terminalSent = true
					line := "任务已完成"
					switch status {
					case tasks.StatusInterrupted:
						line = "任务已中断"
					case tasks.StatusCancelled:
						line = "任务已取消"
					case tasks.StatusFailed:
						if errText := strings.TrimSpace(str(current["error"])); errText != "" {
							line = errText
						} else {
							line = "任务失败"
						}
					}
					if !writeRaw("data: " + marshalSSEJSON(map[string]any{"done": true, "status": status, "line": line}) + "\n\n") {
						return
					}
				}
				return
			}
			if emitted {
				lastActivity = time.Now()
			} else if time.Since(lastActivity) >= heartbeatInterval {
				if !writeRaw(": ping\n\n") {
					return
				}
				lastActivity = time.Now()
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	})
}

func marshalSSEJSON(value any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return "{}"
	}
	return strings.TrimRight(buf.String(), "\n")
}

var _ = core.ToInt
