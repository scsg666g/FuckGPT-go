package tasks

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

func formatLocalClock(value any) string {
	t := core.EnsureTime(value)
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("15:04:05")
}

// TaskRow is the persisted task record.
type TaskRow struct {
	ID              string
	Type            string
	Platform        string
	Status          string
	PayloadJSON     string
	ResultJSON      string
	ProgressCurrent int
	ProgressTotal   int
	SuccessCount    int
	ErrorCount      int
	Error           string
	StartedAt       any
	FinishedAt      any
	CreatedAt       any
	UpdatedAt       any
}

// LoadTaskRow fetches a task row by id (nil when not found).
func LoadTaskRow(taskID string) *TaskRow {
	row, err := core.QueryOne(`SELECT id, type, platform, status, payload_json, result_json, progress_current, progress_total,
		success_count, error_count, error, started_at, finished_at, created_at, updated_at FROM tasks WHERE id=?`, taskID)
	if err != nil || row == nil {
		return nil
	}
	return rowToTask(row)
}

func rowToTask(row map[string]any) *TaskRow {
	r := &TaskRow{
		ID:              core.Str(row["id"]),
		Type:            core.Str(row["type"]),
		Platform:        core.Str(row["platform"]),
		Status:          core.Str(row["status"]),
		PayloadJSON:     core.Str(row["payload_json"]),
		ResultJSON:      core.Str(row["result_json"]),
		ProgressCurrent: core.ToInt(row["progress_current"], 0),
		ProgressTotal:   core.ToInt(row["progress_total"], 0),
		SuccessCount:    core.ToInt(row["success_count"], 0),
		ErrorCount:      core.ToInt(row["error_count"], 0),
		Error:           core.Str(row["error"]),
		StartedAt:       row["started_at"],
		FinishedAt:      row["finished_at"],
		CreatedAt:       row["created_at"],
		UpdatedAt:       row["updated_at"],
	}
	return r
}

// Payload returns parsed payload JSON.
func (t *TaskRow) Payload() map[string]any { return core.ParseJSONObject(t.PayloadJSON) }

// Result returns parsed result JSON.
func (t *TaskRow) Result() map[string]any { return core.ParseJSONObject(t.ResultJSON) }

// SerializeTask mirrors application.tasks.serialize_task.
func SerializeTask(row *TaskRow) map[string]any {
	if row == nil {
		return nil
	}
	result := row.Result()
	total := row.ProgressTotal
	current := row.ProgressCurrent
	label := "0/0"
	if total != 0 {
		label = fmt.Sprintf("%d/%d", current, total)
	}
	errorsList := []any{}
	if v, ok := result["errors"].([]any); ok {
		errorsList = v
	}
	cashierURLs := []any{}
	if v, ok := result["cashier_urls"].([]any); ok {
		cashierURLs = v
	}
	data := result["data"]
	var dataVal any
	if data != nil {
		dataVal = data
	}
	return map[string]any{
		"id":          row.ID,
		"task_id":     row.ID,
		"type":        row.Type,
		"platform":    row.Platform,
		"status":      row.Status,
		"terminal":    TerminalTaskStatuses[row.Status],
		"cancellable": row.Status == StatusPending || row.Status == StatusClaimed || row.Status == StatusRunning || row.Status == StatusCancelRequested,
		"progress":    label,
		"progress_detail": map[string]any{
			"current": current, "total": total, "label": label,
		},
		"success":      row.SuccessCount,
		"error_count":  row.ErrorCount,
		"errors":       errorsList,
		"cashier_urls": cashierURLs,
		"data":         dataVal,
		"result":       result,
		"error":        row.Error,
		"created_at":   core.SerializeTime(row.CreatedAt),
		"started_at":   core.SerializeTime(row.StartedAt),
		"finished_at":  core.SerializeTime(row.FinishedAt),
		"updated_at":   core.SerializeTime(row.UpdatedAt),
	}
}

// SerializeTaskSummary mirrors application/tasks_query.py TasksQueryService._serialize
// (used by idempotent list/get API endpoints). It omits terminal/cancellable/data.
func SerializeTaskSummary(row *TaskRow) map[string]any {
	full := SerializeTask(row)
	if full == nil {
		return nil
	}
	delete(full, "terminal")
	delete(full, "cancellable")
	delete(full, "data")
	return full
}

// GetTaskSummary returns the API-list serialized task or nil.
func GetTaskSummary(taskID string) map[string]any {
	row := LoadTaskRow(taskID)
	if row == nil {
		return nil
	}
	return SerializeTaskSummary(row)
}

// SerializeEvent mirrors application.tasks.serialize_event.
func SerializeEvent(row map[string]any) map[string]any {
	created := row["created_at"]
	message := core.Str(row["message"])
	return map[string]any{
		"id":         core.ToInt(row["id"], 0),
		"task_id":    core.Str(row["task_id"]),
		"type":       core.Str(row["type"]),
		"level":      core.Str(row["level"]),
		"message":    message,
		"line":       fmt.Sprintf("[%s] %s", formatLocalClock(created), message),
		"detail":     core.ParseJSONObject(core.Str(row["detail_json"])),
		"created_at": core.SerializeTime(created),
	}
}

// GetTask returns serialized task or nil.
func GetTask(taskID string) map[string]any {
	row := LoadTaskRow(taskID)
	if row == nil {
		return nil
	}
	return SerializeTask(row)
}

// ListTaskEventsPage mirrors application.tasks.list_task_events_page.
func ListTaskEventsPage(taskID string, since, before, limit int, latest bool) map[string]any {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	if since < 0 {
		since = 0
	}
	if before < 0 {
		before = 0
	}
	var rows []map[string]any
	hasMoreBefore := false
	var err error
	if before > 0 {
		rows, err = core.QueryAll(`SELECT * FROM task_events WHERE task_id=? AND id < ? ORDER BY id DESC LIMIT ?`, taskID, before, limit+1)
		if err == nil && len(rows) > limit {
			hasMoreBefore = true
			rows = rows[:limit]
		}
		reverseRows(rows)
	} else if latest {
		rows, err = core.QueryAll(`SELECT * FROM task_events WHERE task_id=? ORDER BY id DESC LIMIT ?`, taskID, limit+1)
		if err == nil && len(rows) > limit {
			hasMoreBefore = true
			rows = rows[:limit]
		}
		reverseRows(rows)
	} else {
		rows, err = core.QueryAll(`SELECT * FROM task_events WHERE task_id=? AND id > ? ORDER BY id LIMIT ?`, taskID, since, limit)
	}
	if err != nil {
		rows = []map[string]any{}
	}
	items := make([]map[string]any, 0, len(rows))
	maxID := since
	minID := before
	for _, row := range rows {
		ev := SerializeEvent(row)
		id := core.ToInt(ev["id"], 0)
		if id > maxID {
			maxID = id
		}
		if minID == 0 || (id > 0 && id < minID) {
			minID = id
		}
		items = append(items, ev)
	}
	if len(items) == 0 {
		if maxID == 0 {
			maxID = since
		}
		if minID == 0 {
			minID = before
		}
	}
	return map[string]any{
		"items":           items,
		"cursor":          maxID,
		"before":          minID,
		"has_more_before": hasMoreBefore,
	}
}

func reverseRows(rows []map[string]any) {
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
}

// ListTaskEvents returns just the item list.
func ListTaskEvents(taskID string, since, limit int) []map[string]any {
	page := ListTaskEventsPage(taskID, since, 0, limit, false)
	items, _ := page["items"].([]map[string]any)
	return items
}

func taskFilterSQL(status, platform, taskType string) (string, []any) {
	conds := []string{}
	args := []any{}
	for _, pair := range []struct{ col, val string }{
		{"status", status}, {"platform", platform}, {"type", taskType},
	} {
		if v := strings.TrimSpace(pair.val); v != "" {
			conds = append(conds, pair.col+" = ?")
			args = append(args, v)
		}
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// ListTasks mirrors application.tasks.list_tasks.
func ListTasks(limit, offset int, status, platform, taskType string) map[string]any {
	if limit == 0 {
		limit = 50
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	where, args := taskFilterSQL(status, platform, taskType)
	rows, err := core.QueryAll("SELECT id, type, platform, status, payload_json, result_json, progress_current, progress_total, success_count, error_count, error, started_at, finished_at, created_at, updated_at FROM tasks"+where+" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?", append(args, limit, offset)...)
	if err != nil {
		rows = nil
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, SerializeTaskSummary(rowToTask(row)))
	}
	var total int
	_ = core.DB().QueryRow("SELECT COUNT(*) FROM tasks"+where, args...).Scan(&total)
	active := []any{}
	for s := range ActiveTaskStatuses {
		active = append(active, s)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(active)), ",")
	var running int
	_ = core.DB().QueryRow("SELECT COUNT(*) FROM tasks WHERE status IN ("+placeholders+")", active...).Scan(&running)
	return map[string]any{
		"items": items, "total": total, "running": running, "limit": limit, "offset": offset,
	}
}

// DeletableTaskIDs returns ids of terminal tasks matching filters.
func DeletableTaskIDs(status, platform, taskType string) []string {
	where, args := taskFilterSQL(status, platform, taskType)
	terminal := []any{}
	for s := range TerminalTaskStatuses {
		terminal = append(terminal, s)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(terminal)), ",")
	cond := " WHERE status IN (" + placeholders + ")"
	if where != "" {
		cond += " AND " + strings.TrimPrefix(where, " WHERE ")
	}
	allArgs := append(terminal, args...)
	rows, err := core.QueryAll("SELECT id FROM tasks"+cond, allArgs...)
	if err != nil {
		return []string{}
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, core.Str(row["id"]))
	}
	return out
}

// DeleteTaskRecords mirrors application.tasks.delete_task_records.
func DeleteTaskRecords(ids []string) map[string]any {
	requested := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			requested = append(requested, id)
		}
	}
	finished := []string{}
	protected := []string{}
	db := core.DB()
	tx, err := db.Begin()
	if err != nil {
		return map[string]any{"deleted": 0, "protected_ids": []string{}, "missing": len(requested)}
	}
	defer tx.Rollback()
	for offset := 0; offset < len(requested); offset += 400 {
		end := offset + 400
		if end > len(requested) {
			end = len(requested)
		}
		batch := requested[offset:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, v := range batch {
			args[i] = v
		}
		rows, err := tx.Query("SELECT id, status FROM tasks WHERE id IN ("+placeholders+")", args...)
		if err != nil {
			continue
		}
		for rows.Next() {
			var id, st string
			if rows.Scan(&id, &st) == nil {
				if TerminalTaskStatuses[st] {
					finished = append(finished, id)
				} else {
					protected = append(protected, id)
				}
			}
		}
		rows.Close()
	}
	clearEvents := false
	if len(finished) >= 400 {
		var totalTasks int
		_ = tx.QueryRow("SELECT COUNT(*) FROM tasks").Scan(&totalTasks)
		if len(finished) == totalTasks {
			var unmatched int
			_ = tx.QueryRow("SELECT COUNT(*) FROM task_events e WHERE NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = e.task_id)").Scan(&unmatched)
			if unmatched == 0 {
				if _, err := tx.Exec("DELETE FROM task_events"); err == nil {
					clearEvents = true
				}
			}
		}
	}
	for offset := 0; offset < len(finished); offset += 400 {
		end := offset + 400
		if end > len(finished) {
			end = len(finished)
		}
		batch := finished[offset:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, v := range batch {
			args[i] = v
		}
		if !clearEvents {
			_, _ = tx.Exec("DELETE FROM task_events WHERE task_id IN ("+placeholders+")", args...)
		}
		_, _ = tx.Exec("DELETE FROM tasks WHERE id IN ("+placeholders+")", args...)
	}
	if err := tx.Commit(); err != nil {
		return map[string]any{"deleted": 0, "protected_ids": protected, "missing": len(requested) - len(protected)}
	}
	return map[string]any{
		"deleted": len(finished), "protected_ids": protected,
		"missing": len(requested) - len(finished) - len(protected),
	}
}

// AppendTaskEvent inserts an event when the task still exists, returning the serialized event.
func AppendTaskEvent(taskID, message, eventType, level string, detail map[string]any) map[string]any {
	now := core.NowDB()
	if detail == nil {
		detail = map[string]any{}
	}
	db := core.DB()
	tx, err := db.Begin()
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRow("SELECT 1 FROM tasks WHERE id=?", taskID).Scan(&exists); err != nil {
		return nil
	}
	res, err := tx.Exec("INSERT INTO task_events(task_id, type, level, message, detail_json, created_at) VALUES(?,?,?,?,?,?)",
		taskID, eventType, level, message, core.DumpJSON(detail), now)
	if err != nil {
		return nil
	}
	if err := tx.Commit(); err != nil {
		return nil
	}
	id, _ := res.LastInsertId()
	return SerializeEvent(map[string]any{
		"id": id, "task_id": taskID, "type": eventType, "level": level, "message": message,
		"detail_json": core.DumpJSON(detail), "created_at": now,
	})
}

// RequestCancel mirrors application.tasks.request_cancel.
func RequestCancel(taskID string) map[string]any {
	row := mutateTask(taskID, func(r *TaskRow) {
		if TerminalTaskStatuses[r.Status] {
			return
		}
		now := core.NowDB()
		if r.Status == StatusPending {
			r.Status = StatusCancelled
			r.FinishedAt = now
			if r.Error == "" {
				r.Error = "任务在开始前被取消"
			}
		} else {
			r.Status = StatusCancelRequested
		}
	})
	if row == nil {
		return nil
	}
	AppendTaskEvent(taskID, "已请求取消任务", "state", "warning", nil)
	return GetTask(taskID)
}

// MarkIncompleteTasksInterrupted marks non-terminal tasks interrupted at service startup.
func MarkIncompleteTasksInterrupted() {
	rows, err := core.QueryAll("SELECT id, error FROM tasks WHERE status NOT IN ('succeeded','failed','interrupted','cancelled')")
	if err != nil {
		return
	}
	now := core.NowDB()
	for _, row := range rows {
		id := core.Str(row["id"])
		errMsg := core.Str(row["error"])
		if errMsg == "" {
			errMsg = "任务在服务重启后被中断"
		}
		_, _ = core.DB().Exec("UPDATE tasks SET status=?, error=?, finished_at=?, updated_at=? WHERE id=?", StatusInterrupted, errMsg, now, now, id)
		AppendTaskEvent(id, "任务在服务重启后被标记为中断", "state", "warning", nil)
	}
}

// CreateTask mirrors application.tasks.create_task.
func CreateTask(taskType, platform string, payload map[string]any, progressTotal int, resultSeed map[string]any, taskID string) map[string]any {
	if taskID == "" {
		taskID = fmt.Sprintf("task_%d_%s", time.Now().UnixMilli(), core.RandomID("", 3))
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if progressTotal < 0 {
		progressTotal = 0
	}
	result := map[string]any{"errors": []any{}, "cashier_urls": []any{}, "data": nil}
	for k, v := range resultSeed {
		result[k] = v
	}
	now := core.NowDB()
	res, err := core.DB().Exec(`INSERT OR IGNORE INTO tasks(id, type, platform, status, payload_json, result_json, progress_current, progress_total, success_count, error_count, error, created_at, updated_at)
		VALUES(?,?,?,?,?,?,0,?,0,0,'',?,?)`,
		taskID, taskType, platform, StatusPending, core.DumpJSON(payload), core.DumpJSON(result), progressTotal, now, now)
	if err != nil {
		return nil
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return GetTask(taskID)
	}
	AppendTaskEvent(taskID, "任务已创建: "+taskType, "state", "info", nil)
	return GetTask(taskID)
}

// MarshalJSONValue is a small helper to encode any value without HTML escaping.
func MarshalJSONValue(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

var _ = sql.ErrNoRows
