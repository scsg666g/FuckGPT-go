package tasks

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
)

var taskLocks sync.Map // taskID -> *sync.Mutex

func taskLock(taskID string) *sync.Mutex {
	value, _ := taskLocks.LoadOrStore(taskID, &sync.Mutex{})
	return value.(*sync.Mutex)
}

const taskRowColumns = `id, type, platform, status, payload_json, result_json, progress_current, progress_total,
	success_count, error_count, error, started_at, finished_at, created_at, updated_at`

func scanTaskFromRow(scan func(dest ...any) error) (*TaskRow, error) {
	var r TaskRow
	var started, finished, created, updated any
	if err := scan(&r.ID, &r.Type, &r.Platform, &r.Status, &r.PayloadJSON, &r.ResultJSON,
		&r.ProgressCurrent, &r.ProgressTotal, &r.SuccessCount, &r.ErrorCount, &r.Error,
		&started, &finished, &created, &updated); err != nil {
		return nil, err
	}
	r.StartedAt = started
	r.FinishedAt = finished
	r.CreatedAt = created
	r.UpdatedAt = updated
	return &r, nil
}

// mutateTask loads one task under its process-local lock, applies fn, and
// writes the mutable fields back. It mirrors Python's _mutate_task.
func mutateTask(taskID string, fn func(row *TaskRow)) *TaskRow {
	mu := taskLock(taskID)
	mu.Lock()
	defer mu.Unlock()

	var lastErr error
	for attempt := range 4 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 50 * time.Millisecond)
		}
		tx, err := core.DB().Begin()
		if err != nil {
			lastErr = err
			continue
		}
		row, scanErr := scanTaskFromRow(tx.QueryRow("SELECT "+taskRowColumns+" FROM tasks WHERE id=?", taskID).Scan)
		if scanErr != nil {
			_ = tx.Rollback()
			if scanErr.Error() == "sql: no rows in result set" {
				return nil
			}
			lastErr = scanErr
			continue
		}
		fn(row)
		row.UpdatedAt = core.NowDB()
		_, err = tx.Exec(`UPDATE tasks SET status=?, result_json=?, progress_current=?, progress_total=?, success_count=?,
			error_count=?, error=?, started_at=?, finished_at=?, updated_at=? WHERE id=?`,
			row.Status, row.ResultJSON, row.ProgressCurrent, row.ProgressTotal, row.SuccessCount,
			row.ErrorCount, row.Error, row.StartedAt, row.FinishedAt, row.UpdatedAt, taskID)
		if err != nil {
			_ = tx.Rollback()
			lastErr = err
			continue
		}
		if err := tx.Commit(); err != nil {
			lastErr = err
			continue
		}
		return row
	}
	if lastErr != nil && !isLockErr(lastErr) {
		fmt.Printf("[task:%s] 更新任务状态失败: %v\n", taskID, lastErr)
	}
	return nil
}

func isLockErr(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "locked") || strings.Contains(text, "busy")
}

type logOptions struct {
	level     string
	eventType string
	detail    map[string]any
}

// LogOption customizes TaskLogger.Log.
type LogOption func(*logOptions)

// Level sets the log event level.
func Level(level string) LogOption { return func(o *logOptions) { o.level = level } }

// EventType sets the log event type.
func EventType(t string) LogOption { return func(o *logOptions) { o.eventType = t } }

// Detail sets the log event detail map.
func Detail(d map[string]any) LogOption { return func(o *logOptions) { o.detail = d } }

// TaskLogger mirrors application.tasks.TaskLogger.
type TaskLogger struct {
	TaskID string

	mu           sync.RWMutex
	subtaskID    string
	subtaskLabel string
}

// NewTaskLogger creates a logger bound to one task.
func NewTaskLogger(taskID string) *TaskLogger { return &TaskLogger{TaskID: taskID} }

// WithSubtask returns a logger whose events carry a fixed subtask id/label.
// Go has no thread-local storage; worker goroutines use derived loggers.
func (l *TaskLogger) WithSubtask(subtaskID, label string) *TaskLogger {
	return &TaskLogger{TaskID: l.TaskID, subtaskID: subtaskID, subtaskLabel: label}
}

// SetSubtask binds a subtask label on this logger instance.
func (l *TaskLogger) SetSubtask(subtaskID, label string) {
	l.mu.Lock()
	l.subtaskID = subtaskID
	l.subtaskLabel = label
	l.mu.Unlock()
}

// ClearSubtask removes the subtask binding from this logger instance.
func (l *TaskLogger) ClearSubtask() {
	l.mu.Lock()
	l.subtaskID = ""
	l.subtaskLabel = ""
	l.mu.Unlock()
}

func (l *TaskLogger) currentSubtask() (string, string) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.subtaskID, l.subtaskLabel
}

// Log appends one task event, injecting the current subtask detail.
func (l *TaskLogger) Log(message string, opts ...LogOption) {
	o := logOptions{level: "info", eventType: "log"}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.level == "" {
		o.level = "info"
	}
	if o.eventType == "" {
		o.eventType = "log"
	}
	if o.eventType != "state" && l.IsCancelRequested() {
		return
	}
	merged := map[string]any{}
	for k, v := range o.detail {
		merged[k] = v
	}
	sid, slabel := l.currentSubtask()
	if sid != "" {
		if _, exists := merged["subtask_id"]; !exists {
			merged["subtask_id"] = sid
		}
	}
	if slabel != "" {
		if _, exists := merged["subtask_label"]; !exists {
			merged["subtask_label"] = slabel
		}
	}
	var detail map[string]any
	if len(merged) > 0 {
		detail = merged
	}
	AppendTaskEvent(l.TaskID, message, o.eventType, o.level, detail)
	prefix := fmt.Sprintf("[task:%s]", l.TaskID)
	if sid != "" {
		prefix += "[" + sid + "]"
	}
	fmt.Printf("%s %s\n", prefix, message)
}

// MarkRunning moves the task into running unless it is already stopping.
func (l *TaskLogger) MarkRunning() bool {
	started := false
	mutateTask(l.TaskID, func(row *TaskRow) {
		if IsStopRequested(row.Status) {
			return
		}
		row.Status = StatusRunning
		if row.StartedAt == nil || core.Str(row.StartedAt) == "" {
			row.StartedAt = core.NowDB()
		}
		started = true
	})
	if started {
		l.Log("任务已开始执行", EventType("state"))
	}
	return started
}

// IsCancelRequested reports whether the task is missing or stop-requested.
func (l *TaskLogger) IsCancelRequested() bool {
	var status string
	err := core.DB().QueryRow("SELECT status FROM tasks WHERE id=?", l.TaskID).Scan(&status)
	if err != nil {
		return true
	}
	return IsStopRequested(status)
}

func (l *TaskLogger) status() string {
	var status string
	if err := core.DB().QueryRow("SELECT status FROM tasks WHERE id=?", l.TaskID).Scan(&status); err != nil {
		return ""
	}
	return status
}

func (l *TaskLogger) isTerminal() bool {
	return TerminalTaskStatuses[l.status()]
}

// SetProgress updates progress counters (total optional, like Python).
func (l *TaskLogger) SetProgress(current int, total ...int) {
	if l.IsCancelRequested() {
		return
	}
	if current < 0 {
		current = 0
	}
	hasTotal := len(total) > 0
	totalValue := 0
	if hasTotal {
		totalValue = total[len(total)-1]
		if totalValue < 0 {
			totalValue = 0
		}
	}
	mutateTask(l.TaskID, func(row *TaskRow) {
		row.ProgressCurrent = current
		if hasTotal {
			row.ProgressTotal = totalValue
		}
	})
}

// RecordSuccess increments the success counter.
func (l *TaskLogger) RecordSuccess() {
	if l.IsCancelRequested() {
		return
	}
	mutateTask(l.TaskID, func(row *TaskRow) { row.SuccessCount++ })
}

// RecordError increments the error counter and appends the error message.
func (l *TaskLogger) RecordError(errMsg string) {
	if l.IsCancelRequested() {
		return
	}
	mutateTask(l.TaskID, func(row *TaskRow) {
		row.ErrorCount++
		result := core.ParseJSONObject(row.ResultJSON)
		errorsList := appendAnyList(result["errors"], errMsg)
		result["errors"] = errorsList
		row.ResultJSON = core.DumpJSON(result)
	})
}

// AddCashierURL appends one cashier URL to result data.
func (l *TaskLogger) AddCashierURL(url string) {
	if l.IsCancelRequested() {
		return
	}
	mutateTask(l.TaskID, func(row *TaskRow) {
		result := core.ParseJSONObject(row.ResultJSON)
		result["cashier_urls"] = appendAnyList(result["cashier_urls"], url)
		row.ResultJSON = core.DumpJSON(result)
	})
}

// SetResultData sets result["data"].
func (l *TaskLogger) SetResultData(data any) {
	if l.IsCancelRequested() {
		return
	}
	mutateTask(l.TaskID, func(row *TaskRow) {
		result := core.ParseJSONObject(row.ResultJSON)
		result["data"] = data
		row.ResultJSON = core.DumpJSON(result)
	})
}

func appendAnyList(raw any, item any) []any {
	list, _ := raw.([]any)
	out := make([]any, 0, len(list)+1)
	out = append(out, list...)
	out = append(out, item)
	return out
}

// Finish atomically completes the task, translating an interleaved cancel
// request into cancelled and leaving another terminal status untouched.
func (l *TaskLogger) Finish(status string, errMsg string) {
	outcome := struct {
		applied bool
		status  string
		errMsg  string
	}{}
	mutateTask(l.TaskID, func(row *TaskRow) {
		currentStatus := row.Status
		if TerminalTaskStatuses[currentStatus] && currentStatus != status {
			return
		}
		finalStatus := status
		finalError := errMsg
		if currentStatus == StatusCancelRequested {
			finalStatus = StatusCancelled
			if status != StatusCancelled || finalError == "" {
				if row.Error != "" {
					finalError = row.Error
				} else {
					finalError = "任务已取消"
				}
			}
		}
		row.Status = finalStatus
		row.FinishedAt = core.NowDB()
		if finalError != "" {
			row.Error = finalError
		}
		outcome.applied = true
		outcome.status = finalStatus
		outcome.errMsg = finalError
	})
	if !outcome.applied {
		return
	}
	level := "info"
	switch outcome.status {
	case StatusFailed:
		level = "error"
	case StatusInterrupted, StatusCancelled:
		level = "warning"
	}
	l.Log("任务结束: "+outcome.status, Level(level), EventType("state"),
		Detail(map[string]any{"status": outcome.status, "error": outcome.errMsg}))
}

func newTaskLogger(taskID string) *TaskLogger { return &TaskLogger{TaskID: taskID} }
