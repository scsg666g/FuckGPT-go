package tasks

import (
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/bg"
	"fuckgpt-go/internal/core"
)

func init() {
	registerRuntimeHooks(executeTaskInternal, defaultTaskRuntime.Start, defaultTaskRuntime.Stop)
	RuntimeWakeUp = defaultTaskRuntime.WakeUp
	bg.Register(func() error { return defaultTaskRuntime.Start() }, func() { defaultTaskRuntime.Stop() })
	bg.Register(func() error {
		cfg := GetAutoRegisterConfig()
		if pythonTruthy(cfg["auto_register_enabled"]) || pythonTruthy(cfg["auto_register_recovery_enabled"]) {
			DefaultAutoRegister.Start()
		}
		return nil
	}, func() { DefaultAutoRegister.Stop() })
}

func boundedIntValue(value any, def, minimum, maximum int) int {
	raw := ""
	if value != nil {
		raw = strings.TrimSpace(core.Str(value))
	}
	if raw == "" {
		raw = strconv.Itoa(def)
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		parsed = def
	}
	if parsed < minimum {
		parsed = minimum
	}
	if maximum > 0 && parsed > maximum {
		parsed = maximum
	}
	return parsed
}

type taskWorkerState struct {
	done        chan struct{}
	platform    string
	taskType    string
	scope       string
	accountKeys []string
}

func (s *taskWorkerState) alive() bool {
	if s == nil || s.done == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// TaskRuntime mirrors services.task_runtime.TaskRuntime.
type TaskRuntime struct {
	MaxParallelPerType  int
	MaxParallelPerScope int
	PollInterval        time.Duration

	mu             sync.Mutex
	running        bool
	dispatcherDone chan struct{}
	workers        map[string]*taskWorkerState
	wakeCh         chan struct{}
	stopCh         chan struct{}
}

func newTaskRuntime() *TaskRuntime {
	envInt := func(key string) string {
		return strings.TrimSpace(os.Getenv(key))
	}
	configuredPerType := envInt("TASK_MAX_PARALLEL_PER_TYPE")
	if configuredPerType == "" {
		configuredPerType = envInt("TASK_MAX_PARALLEL")
	}
	perType := boundedIntValue(configuredPerType, 10, 1, 10)
	perScope := boundedIntValue(strings.TrimSpace(os.Getenv("TASK_MAX_PARALLEL_PER_SCOPE")), 10, 1, 10)
	return &TaskRuntime{
		MaxParallelPerType:  perType,
		MaxParallelPerScope: perScope,
		PollInterval:        500 * time.Millisecond,
		workers:             map[string]*taskWorkerState{},
		wakeCh:              make(chan struct{}, 1),
	}
}

var defaultTaskRuntime = newTaskRuntime()

// Start launches the dispatcher loop once.
func (r *TaskRuntime) Start() error {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return nil
	}
	r.running = true
	r.stopCh = make(chan struct{})
	r.wakeCh = make(chan struct{}, 1)
	done := make(chan struct{})
	r.dispatcherDone = done
	r.mu.Unlock()

	MarkIncompleteTasksInterrupted()
	go r.loop(done)
	fmt.Println("[TaskRuntime] 已启动")
	return nil
}

// Stop asks the dispatcher loop to stop and waits briefly for it.
func (r *TaskRuntime) Stop() {
	r.mu.Lock()
	wasRunning := r.running
	r.running = false
	var stopCh chan struct{}
	if wasRunning {
		stopCh = r.stopCh
	}
	done := r.dispatcherDone
	r.mu.Unlock()
	if wasRunning && stopCh != nil {
		close(stopCh)
	}
	fmt.Println("[TaskRuntime] 停止中")
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

// WakeUp nudges the dispatcher loop to poll immediately.
func (r *TaskRuntime) WakeUp() {
	r.mu.Lock()
	ch := r.wakeCh
	r.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (r *TaskRuntime) isRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

func (r *TaskRuntime) loop(done chan struct{}) {
	defer close(done)
	for r.isRunning() {
		retryDelay := r.PollInterval
		if retryDelay <= 0 {
			retryDelay = 500 * time.Millisecond
		}
		if err := r.dispatchOnce(); err != nil {
			if retryDelay < time.Second {
				retryDelay = time.Second
			}
			log.Printf("[TaskRuntime] 任务调度异常，将在 %.1f 秒后重试: %v", retryDelay.Seconds(), err)
		}
		r.mu.Lock()
		stopCh := r.stopCh
		wakeCh := r.wakeCh
		r.mu.Unlock()
		timer := time.NewTimer(retryDelay)
		select {
		case <-timer.C:
		case <-stopCh:
			timer.Stop()
			r.reapWorkers()
			return
		case <-wakeCh:
			timer.Stop()
		}
	}
	r.reapWorkers()
}

func (r *TaskRuntime) dispatchOnce() error {
	r.reapWorkers()
	runningType, runningScope, busyKeys := r.accountingSnapshot()
	var dispatchErr error
	for r.isRunning() {
		info := ClaimNextRunnableTask(runningType, runningScope, busyKeys, r.MaxParallelPerType, r.MaxParallelPerScope)
		if info == nil {
			break
		}
		taskID := core.Str(info["id"])
		platform := core.Str(info["platform"])
		taskType := core.Str(info["type"])
		scope := core.Str(info["scope"])
		accountKeys := toStringSlice(info["account_keys"])
		state := &taskWorkerState{
			done:        make(chan struct{}),
			platform:    platform,
			taskType:    taskType,
			scope:       scope,
			accountKeys: accountKeys,
		}
		r.mu.Lock()
		r.workers[taskID] = state
		runningType[taskType] = runningType[taskType] + 1
		if scope != "" {
			runningScope[scope] = runningScope[scope] + 1
		}
		for _, key := range accountKeys {
			busyKeys[key] = true
		}
		r.mu.Unlock()
		go func(id string, st *taskWorkerState) {
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("[TaskRuntime] 任务 %s 执行异常: %v", id, rec)
				}
				close(st.done)
			}()
			ExecuteTask(id)
		}(taskID, state)
	}
	return dispatchErr
}

func (r *TaskRuntime) accountingSnapshot() (map[string]int, map[string]int, map[string]bool) {
	r.mu.Lock()
	states := make([]*taskWorkerState, 0, len(r.workers))
	for _, st := range r.workers {
		states = append(states, st)
	}
	r.mu.Unlock()

	runningType := map[string]int{}
	runningScope := map[string]int{}
	busyKeys := map[string]bool{}
	for _, st := range states {
		if !st.alive() {
			continue
		}
		runningType[st.taskType] = runningType[st.taskType] + 1
		if st.scope != "" {
			runningScope[st.scope] = runningScope[st.scope] + 1
		}
		for _, key := range st.accountKeys {
			busyKeys[key] = true
		}
	}
	return runningType, runningScope, busyKeys
}

func (r *TaskRuntime) reapWorkers() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for taskID, st := range r.workers {
		if !st.alive() {
			delete(r.workers, taskID)
		}
	}
}

func toIntList(value any) []int {
	out := []int{}
	switch list := value.(type) {
	case []int:
		out = append(out, list...)
	case []any:
		for _, item := range list {
			out = append(out, core.ToInt(item, 0))
		}
	case []string:
		for _, item := range list {
			out = append(out, core.ToInt(item, 0))
		}
	}
	return out
}

func positiveIntList(value any) []int {
	out := []int{}
	for _, id := range toIntList(value) {
		if id > 0 {
			out = append(out, id)
		}
	}
	return out
}

func toStringSlice(value any) []string {
	switch list := value.(type) {
	case []string:
		return append([]string{}, list...)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			out = append(out, core.Str(item))
		}
		return out
	}
	return []string{}
}

func taskAccountKeys(taskType string, payload map[string]any) []string {
	if taskType == TypePlatformAction {
		accountID := core.ToInt(payload["account_id"], 0)
		if accountID > 0 {
			return []string{fmt.Sprintf("account:%d", accountID)}
		}
	}
	switch taskType {
	case TypeAccountCheckAll, TypeCodexOAuthBatch, TypeReloginBatch:
		out := []string{}
		for _, id := range positiveIntList(payload["account_ids"]) {
			out = append(out, fmt.Sprintf("account:%d", id))
		}
		return out
	case TypeAccountPush:
		if strings.TrimSpace(core.Str(payload["source"])) == "codex_oauth" {
			return []string{}
		}
		out := []string{}
		for _, id := range positiveIntList(payload["account_ids"]) {
			out = append(out, fmt.Sprintf("account:%d", id))
		}
		return out
	}
	return []string{}
}

func isWorkflowChildTask(payload map[string]any) bool {
	return strings.ToLower(strings.TrimSpace(core.Str(payload["source"]))) == "workflow"
}

func workflowChildScope(taskType, platform string, payload map[string]any, taskID string) string {
	parts := []string{}
	for _, key := range []string{"workflow_run_id", "workflow_step_id", "workflow_idempotency_key"} {
		if value := strings.TrimSpace(core.Str(payload[key])); value != "" {
			parts = append(parts, value)
		}
	}
	if strings.TrimSpace(taskID) != "" {
		parts = append(parts, taskID)
	}
	scopeKey := strings.Join(parts, ":")
	if scopeKey == "" {
		scopeKey = "child"
	}
	return fmt.Sprintf("%s:%s:workflow:%s", platform, taskType, scopeKey)
}

func taskScope(taskType, platform string, payload map[string]any, taskID string) string {
	if taskType == TypeCodexOAuthBatch {
		ids := positiveIntList(payload["account_ids"])
		unique := map[int]bool{}
		sorted := []int{}
		for _, id := range ids {
			if !unique[id] {
				unique[id] = true
				sorted = append(sorted, id)
			}
		}
		sort.Ints(sorted)
		if len(sorted) == 1 {
			return fmt.Sprintf("%s:%s:account:%d", platform, taskType, sorted[0])
		}
		if len(sorted) > 0 {
			scopeID := taskID
			if scopeID == "" {
				scopeID = "pending"
			}
			return fmt.Sprintf("%s:%s:batch:%s", platform, taskType, scopeID)
		}
	}
	if isWorkflowChildTask(payload) {
		return workflowChildScope(taskType, platform, payload, taskID)
	}
	if taskType == TypePlatformAction && core.Str(payload["action_id"]) == "codex_oauth_authorize" {
		accountID := core.ToInt(payload["account_id"], 0)
		if accountID > 0 {
			return fmt.Sprintf("%s:%s:codex_oauth_authorize:%d", platform, taskType, accountID)
		}
	}
	if taskType == TypeAccountPush && core.Str(payload["source"]) == "codex_oauth" {
		ids := positiveIntList(payload["account_ids"])
		if len(ids) == 1 {
			targetKey := core.Str(payload["target_key"])
			if targetKey == "" {
				targetKey = "default"
			}
			return fmt.Sprintf("%s:%s:%s:%d", platform, taskType, targetKey, ids[0])
		}
	}
	return fmt.Sprintf("%s:%s", platform, taskType)
}

// ClaimNextRunnableTask mirrors application.tasks.claim_next_runnable_task.
func ClaimNextRunnableTask(
	runningTypeCounts map[string]int,
	runningScopeCounts map[string]int,
	busyAccountKeys map[string]bool,
	maxParallelPerType int,
	maxParallelPerScope int,
) map[string]any {
	if maxParallelPerType <= 0 {
		maxParallelPerType = 10
	}
	if maxParallelPerScope <= 0 {
		maxParallelPerScope = 10
	}
	if runningTypeCounts == nil {
		runningTypeCounts = map[string]int{}
	}
	if runningScopeCounts == nil {
		runningScopeCounts = map[string]int{}
	}
	if busyAccountKeys == nil {
		busyAccountKeys = map[string]bool{}
	}
	rows, err := core.QueryAll(`SELECT id, type, platform, status, payload_json, result_json, progress_current, progress_total,
		success_count, error_count, error, started_at, finished_at, created_at, updated_at
		FROM tasks WHERE status=? ORDER BY created_at ASC, rowid ASC`, StatusPending)
	if err != nil {
		return nil
	}
	for _, row := range rows {
		task := rowToTask(row)
		payload := task.Payload()
		taskType := task.Type
		platform := task.Platform
		if platform == "" {
			platform = core.Str(payload["platform"])
		}
		accountKeys := taskAccountKeys(taskType, payload)
		scope := taskScope(taskType, platform, payload, task.ID)
		if runningTypeCounts[taskType] >= maxParallelPerType {
			continue
		}
		if scope != "" && runningScopeCounts[scope] >= maxParallelPerScope {
			continue
		}
		if len(accountKeys) > 0 {
			conflict := false
			for _, key := range accountKeys {
				if busyAccountKeys[key] {
					conflict = true
					break
				}
			}
			if conflict {
				continue
			}
		}
		now := core.NowDB()
		mu := taskLock(task.ID)
		mu.Lock()
		res, err := core.DB().Exec(`UPDATE tasks SET status=?, started_at=COALESCE(started_at, ?), updated_at=?
			WHERE id=? AND status=?`, StatusClaimed, now, now, task.ID, StatusPending)
		n, _ := res.RowsAffected()
		mu.Unlock()
		if err != nil {
			continue
		}
		if n != 1 {
			continue
		}
		return map[string]any{
			"id":           task.ID,
			"platform":     platform,
			"type":         taskType,
			"scope":        scope,
			"account_keys": accountKeys,
		}
	}
	return nil
}
