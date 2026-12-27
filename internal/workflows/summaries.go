package workflows

import (
	"fmt"

	"fuckgpt-go/internal/core"
)

const (
	failurePolicyFail           = "fail"
	failurePolicyNeedsAttention = "needs_attention"
	failurePolicySkip           = "skip"
)

var failurePolicies = map[string]bool{
	failurePolicyFail: true, failurePolicyNeedsAttention: true, failurePolicySkip: true,
}

const (
	defaultStuckSeconds         = 30 * 60
	defaultExternalWaitingLimit = 20
	batchRetrySlotHoldSeconds   = 60
)

var localSlotHeldStepStatuses = map[string]bool{StepReady: true, StepRunning: true}

func statusCounts(runs []*runRow) map[string]int {
	counts := map[string]int{
		"total": len(runs), "pending": 0, "running": 0, "waiting_external": 0,
		"retry_scheduled": 0, "needs_attention": 0, "cancel_requested": 0,
		"succeeded": 0, "failed": 0, "cancelled": 0, "terminal": 0, "active": 0,
	}
	for _, run := range runs {
		status := run.Status
		if _, ok := counts[status]; ok && status != "total" && status != "terminal" && status != "active" {
			counts[status]++
		}
		if runTerminal[status] {
			counts["terminal"]++
		} else {
			counts["active"]++
		}
	}
	return counts
}

func batchStatusFromCounts(counts map[string]int) string {
	total := counts["total"]
	if total <= 0 {
		return RunPending
	}
	if counts["active"] <= 0 {
		if counts["failed"] > 0 {
			return RunFailed
		}
		if counts["cancelled"] > 0 {
			return RunCancelled
		}
		return RunSucceeded
	}
	if counts["cancel_requested"] > 0 {
		return RunCancelRequested
	}
	if counts["needs_attention"] > 0 {
		return RunNeedsAttention
	}
	if counts["running"] > 0 {
		return RunRunning
	}
	if counts["waiting_external"] > 0 {
		return RunWaitingExternal
	}
	if counts["retry_scheduled"] > 0 {
		return RunRetryScheduled
	}
	return RunPending
}

func runStepsProgressCount(steps []*stepRow) int {
	count := 0
	for _, step := range steps {
		if (step.Status != StepPending && step.Status != StepReady) || step.Attempt > 0 {
			count++
		}
	}
	return count
}

func stepDefs(definition map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, item := range toAnyListDefault(definition["steps"]) {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func stepDefMap(definition map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, item := range stepDefs(definition) {
		out[core.Str(item["id"])] = item
	}
	return out
}

func stepOrder(definition map[string]any) map[string]int {
	out := map[string]int{}
	for index, item := range stepDefs(definition) {
		out[core.Str(item["id"])] = index
	}
	return out
}

func sortStepsByDefinition(steps []*stepRow, definition map[string]any) []*stepRow {
	order := stepOrder(definition)
	out := make([]*stepRow, len(steps))
	copy(out, steps)
	// stable insertion sort keeps original order for unknown step ids (order 0 ties)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			a := order[out[j-1].StepID]
			b := order[out[j].StepID]
			if b < a {
				out[j-1], out[j] = out[j], out[j-1]
			} else {
				break
			}
		}
	}
	return out
}

func stuckThresholdSeconds(definition map[string]any, stepID string) int {
	spec := map[string]any{}
	if stepID != "" {
		if item, ok := stepDefMap(definition)[stepID]; ok {
			spec = item
		}
	}
	var raw any
	if pyTruthy(spec["stuck_after"]) {
		raw = spec["stuck_after"]
	} else if pyTruthy(definition["stuck_after"]) {
		raw = definition["stuck_after"]
	} else {
		raw = "30m"
	}
	return ParseDurationSeconds(raw, defaultStuckSeconds)
}

func stepStuckInfo(step *stepRow, definition map[string]any) (bool, string) {
	switch step.Status {
	case StepReady, StepRunning, StepWaitingExternal, StepRetryScheduled:
	default:
		return false, ""
	}
	threshold := stuckThresholdSeconds(definition, step.StepID)
	if threshold <= 0 {
		return false, ""
	}
	now := utcNow()
	if step.Status == StepRunning {
		age := secondsBetween(firstSet(step.StartedAt, step.UpdatedAt), now)
		if age >= threshold {
			return true, fmt.Sprintf("步骤执行超过 %d 秒", threshold)
		}
	}
	switch step.Status {
	case StepReady, StepWaitingExternal, StepRetryScheduled:
		due := core.EnsureTime(step.NextRunAt)
		if !due.IsZero() && !due.After(now) && int(now.Sub(due).Seconds()) >= threshold {
			return true, fmt.Sprintf("步骤超过 %d 秒未被继续调度", threshold)
		}
	}
	return false, ""
}

func runStuckInfo(run *runRow, steps []*stepRow) (bool, string, string) {
	definition := run.definition()
	for _, step := range steps {
		if stuck, reason := stepStuckInfo(step, definition); stuck {
			return true, reason, step.StepID
		}
	}
	return false, "", ""
}

func stepSummary(step *stepRow, definition map[string]any) map[string]any {
	errInfo := step.errInfo()
	code := core.Str(errInfo["code"])
	message := core.Str(errInfo["message"])
	category := core.Str(errInfo["category"])
	hint := core.Str(errInfo["operator_hint"])
	stuck, stuckReason := stepStuckInfo(step, definition)
	duration := 0
	if pyTruthy(step.StartedAt) {
		duration = durationFromStep(step)
	}
	return map[string]any{
		"step_id":          step.StepID,
		"name":             step.Name,
		"status":           step.Status,
		"adapter_key":      step.AdapterKey,
		"attempt":          step.Attempt,
		"max_attempts":     step.maxAttemptsOrOne(),
		"error_code":       code,
		"error_message":    message,
		"error_category":   category,
		"operator_hint":    hint,
		"external_ref":     step.ExternalRef,
		"duration_seconds": duration,
		"stuck":            stuck,
		"stuck_reason":     stuckReason,
	}
}

func currentSummaryStep(run *runRow, steps []*stepRow) *stepRow {
	for _, step := range steps {
		if step.Status == StepNeedsAttention || step.Status == StepFailed {
			return step
		}
	}
	for _, status := range []string{StepRunning, StepReady, StepWaitingExternal, StepRetryScheduled} {
		for _, step := range steps {
			if step.Status == status {
				return step
			}
		}
	}
	if run.CurrentStepID != "" {
		for _, step := range steps {
			if step.StepID == run.CurrentStepID {
				return step
			}
		}
	}
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Status != StepPending {
			return steps[i]
		}
	}
	return nil
}

func batchObservability(runs []*runRow, summaries []map[string]any) map[string]any {
	durations := make([]int, 0, len(runs))
	for _, run := range runs {
		if pyTruthy(run.StartedAt) || pyTruthy(run.CreatedAt) {
			durations = append(durations, durationFromRun(run))
		}
	}
	stuckCount := 0
	if summaries != nil {
		for _, item := range summaries {
			if pyTruthy(item["stuck"]) {
				stuckCount++
			}
		}
	}
	avg := 0
	maxVal := 0
	if len(durations) > 0 {
		sum := 0
		for _, d := range durations {
			sum += d
			if d > maxVal {
				maxVal = d
			}
		}
		avg = sum / len(durations)
	}
	return map[string]any{
		"duration_seconds_avg": avg,
		"duration_seconds_max": maxVal,
		"stuck":                stuckCount,
	}
}

func runSummaryWithBatchState(run *runRow, steps []*stepRow, batchPaused bool) map[string]any {
	definition := run.definition()
	byStatus := map[string]bool{}
	for _, step := range steps {
		byStatus[step.Status] = true
	}
	var register *stepRow
	for _, step := range steps {
		if step.StepID == "register" {
			register = step
			break
		}
	}
	registerOutput := map[string]any{}
	if register != nil {
		registerOutput = register.output()
	}
	account := map[string]any{}
	if m, ok := registerOutput["account"].(map[string]any); ok {
		account = m
	}
	accountIDVal := registerOutput["account_id"]
	if !pyTruthy(accountIDVal) {
		accountIDVal = account["account_id"]
	}
	if !pyTruthy(accountIDVal) {
		accountIDVal = 0
	}
	accountID := jsonInt(accountIDVal)
	email := ""
	if pyTruthy(account["email"]) {
		email = core.Str(account["email"])
	}
	currentStep := currentSummaryStep(run, steps)
	currentError := map[string]any{}
	if currentStep != nil {
		currentError = currentStep.errInfo()
	}
	stepLabel := run.CurrentStepID
	if currentStep != nil {
		stepLabel = currentStep.Name
	}
	if stepLabel == "" {
		stepLabel = "-"
	}
	var displayStatus, operatorAction string
	if batchPaused && !runTerminal[run.Status] {
		if run.Status == RunNeedsAttention {
			msg := ""
			if pyTruthy(currentError["message"]) {
				msg = core.Str(currentError["message"])
			} else {
				msg = stepLabel
			}
			displayStatus = "批次已暂停: " + msg
			operatorAction = "处理问题后恢复批次"
		} else {
			displayStatus = "批次已暂停: " + stepLabel
			operatorAction = "恢复批次后继续"
		}
	} else {
		switch run.Status {
		case RunSucceeded:
			displayStatus = "工作流已完成"
			operatorAction = "无需操作"
		case RunFailed:
			if pyTruthy(currentError["message"]) {
				displayStatus = core.Str(currentError["message"])
			} else if run.Error != "" {
				displayStatus = run.Error
			} else {
				displayStatus = "工作流失败"
			}
			if pyTruthy(currentError["operator_hint"]) {
				operatorAction = core.Str(currentError["operator_hint"])
			} else {
				operatorAction = "查看失败步骤后重试"
			}
		case RunNeedsAttention:
			if pyTruthy(currentError["message"]) {
				displayStatus = core.Str(currentError["message"])
			} else {
				displayStatus = "需要人工处理"
			}
			if pyTruthy(currentError["operator_hint"]) {
				operatorAction = core.Str(currentError["operator_hint"])
			} else {
				operatorAction = "处理后重试"
			}
		case RunWaitingExternal:
			displayStatus = "等待外部结果: " + stepLabel
			operatorAction = "等待自动推进"
		case RunRetryScheduled:
			displayStatus = "等待自动重试"
			operatorAction = "可等待或人工重试"
		case RunRunning:
			if currentStep != nil && currentStep.Status == StepRunning {
				displayStatus = "正在执行: " + stepLabel
				operatorAction = "等待执行完成"
			} else if currentStep != nil && currentStep.Status == StepReady {
				displayStatus = "等待执行: " + stepLabel
				operatorAction = "等待 worker 接手"
			} else {
				displayStatus = "正在推进: " + stepLabel
				operatorAction = "等待自动推进"
			}
		default:
			displayStatus = "等待调度"
			operatorAction = "等待启动"
		}
	}
	risk := "none"
	if byStatus[StepNeedsAttention] {
		risk = "needs_attention"
	} else if byStatus[StepFailed] {
		risk = "failed"
	}
	stuck, stuckReason, stuckStepID := runStuckInfo(run, steps)
	stepSummaries := make([]map[string]any, 0, len(steps))
	for _, step := range steps {
		stepSummaries = append(stepSummaries, stepSummary(step, definition))
	}
	return map[string]any{
		"run_id":           run.ID,
		"batch_id":         run.BatchID,
		"batch_item_index": run.BatchItemIndex,
		"definition_key":   run.DefinitionKey,
		"status":           run.Status,
		"terminal":         runTerminal[run.Status],
		"batch_paused":     batchPaused && !runTerminal[run.Status],
		"account_id":       accountID,
		"email":            email,
		"current_stage":    currentStageValue(currentStep, run),
		"display_status":   displayStatus,
		"operator_action":  operatorAction,
		"risk":             risk,
		"duration_seconds": durationFromRun(run),
		"stuck":            stuck,
		"stuck_reason":     stuckReason,
		"stuck_step_id":    stuckStepID,
		"steps":            stepSummaries,
	}
}

func currentStageValue(currentStep *stepRow, run *runRow) string {
	if currentStep != nil {
		return currentStep.StepID
	}
	return run.CurrentStepID
}

func buildContext(run *runRow, steps []*stepRow) map[string]any {
	context := run.context()
	workflowContext := map[string]any{}
	if m, ok := context["workflow"].(map[string]any); ok {
		workflowContext = m
	}
	workflowContext["inputs"] = run.input()
	context["workflow"] = workflowContext
	stepsContext := make(map[string]any, len(steps))
	for _, step := range steps {
		stepsContext[step.StepID] = map[string]any{
			"status":       step.Status,
			"input":        step.input(),
			"output":       step.output(),
			"error":        step.errInfo(),
			"external_ref": step.ExternalRef,
			"attempt":      step.Attempt,
		}
	}
	context["steps"] = stepsContext
	return context
}

func runOutputFromSteps(steps []*stepRow) map[string]any {
	stepOutputs := make(map[string]any, len(steps))
	for _, step := range steps {
		stepOutputs[step.StepID] = map[string]any{
			"status":       step.Status,
			"output":       step.output(),
			"external_ref": step.ExternalRef,
		}
	}
	return map[string]any{"steps": stepOutputs}
}
