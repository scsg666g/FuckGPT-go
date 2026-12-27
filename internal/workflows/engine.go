package workflows

import (
	"database/sql"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
)

var claimLock sync.Mutex

func setRunContext(run *runRow, steps []*stepRow) {
	run.ContextJSON = dumpJSON(buildContext(run, steps))
}

func markStepSkipped(q querier, run *runRow, step *stepRow, message string) {
	now := core.NowDB()
	step.Status = StepSkipped
	step.OutputJSON = dumpJSON(map[string]any{"reason": "condition_false"})
	step.ErrorJSON = "{}"
	step.NextRunAt = nil
	step.TimeoutAt = nil
	step.FinishedAt = now
	step.UpdatedAt = now
	updateStep(q, step)
	appendEvent(q, run.ID, message, step.StepID, "state", "info", nil)
}

func batchCanPromoteStep(q querier, run *runRow, now time.Time) bool {
	if run.BatchID == "" {
		return true
	}
	batch := getBatchRow(q, run.BatchID)
	if batch == nil {
		return true
	}
	if batch.Status == RunPaused {
		return false
	}
	concurrency := maxInt(batch.Concurrency, 1)
	if batchRunHoldsLocalSlot(q, run, now) {
		return true
	}
	return batchLocalSlotRunCount(q, run.BatchID, now, run.ID) < concurrency
}

func stepHoldsLocalBatchSlot(step *stepRow, now time.Time) bool {
	if localSlotHeldStepStatuses[step.Status] {
		return true
	}
	if step.Status != StepRetryScheduled {
		return false
	}
	retryAt := core.EnsureTime(step.NextRunAt)
	if retryAt.IsZero() {
		return true
	}
	scheduledAt := core.EnsureTime(step.UpdatedAt)
	if scheduledAt.IsZero() {
		scheduledAt = now
	}
	delay := int(retryAt.Sub(scheduledAt).Seconds())
	if delay < 0 {
		delay = 0
	}
	return delay <= batchRetrySlotHoldSeconds
}

func batchLocalSlotRunCount(q querier, batchID string, now time.Time, excludeRunID string) int {
	if batchID == "" {
		return 0
	}
	rows := qAll(q, `SELECT s.workflow_run_id AS workflow_run_id, s.status AS status, s.next_run_at AS next_run_at, s.updated_at AS updated_at
		FROM workflow_step_runs s JOIN workflow_runs r ON r.id = s.workflow_run_id
		WHERE r.batch_id=? AND s.status IN ('ready','running','retry_scheduled')`, batchID)
	runIDs := map[string]bool{}
	for _, row := range rows {
		runID := rowStr(row["workflow_run_id"])
		if runID == excludeRunID {
			continue
		}
		step := &stepRow{Status: rowStr(row["status"]), NextRunAt: row["next_run_at"], UpdatedAt: row["updated_at"]}
		if stepHoldsLocalBatchSlot(step, now) {
			runIDs[runID] = true
		}
	}
	return len(runIDs)
}

func batchRunHoldsLocalSlot(q querier, run *runRow, now time.Time) bool {
	if run.BatchID == "" {
		return true
	}
	for _, step := range stepsForRun(q, run.ID) {
		if stepHoldsLocalBatchSlot(step, now) {
			return true
		}
	}
	return false
}

func batchCanClaimStep(q querier, run *runRow, step *stepRow, now time.Time) bool {
	if run.BatchID == "" {
		return true
	}
	batch := getBatchRow(q, run.BatchID)
	if batch == nil {
		return true
	}
	if batch.Status == RunPaused {
		return false
	}
	if step.Status == StepWaitingExternal {
		return true
	}
	concurrency := maxInt(batch.Concurrency, 1)
	if batchRunHoldsLocalSlot(q, run, now) {
		return true
	}
	return batchLocalSlotRunCount(q, run.BatchID, now, run.ID) < concurrency
}

func workflowLimits(definition map[string]any) (map[string]any, map[string]any) {
	raw := map[string]any{}
	if m, ok := definition["limits"].(map[string]any); ok {
		raw = m
	}
	adapters := map[string]any{}
	if m, ok := raw["adapters"].(map[string]any); ok {
		adapters = m
	}
	steps := map[string]any{}
	if m, ok := raw["steps"].(map[string]any); ok {
		steps = m
	}
	return adapters, steps
}

func defaultExternalWaitingLimitValue() int {
	raw := os.Getenv("WORKFLOW_DEFAULT_EXTERNAL_WAITING_LIMIT")
	n, err := normPositiveLimit(raw, defaultExternalWaitingLimit, 200)
	if err != nil {
		return defaultExternalWaitingLimit
	}
	return n
}

func inflightAdapterCount(q querier, adapterKey, excludeStepPK string) int {
	row := qOne(q, `SELECT COUNT(*) AS c FROM workflow_step_runs WHERE adapter_key=? AND status IN ('running','waiting_external') AND id != ?`, adapterKey, excludeStepPK)
	return rowInt(row["c"])
}

func waitingExternalAdapterCount(q querier, adapterKey, excludeStepPK string) int {
	row := qOne(q, `SELECT COUNT(*) AS c FROM workflow_step_runs WHERE adapter_key=? AND status='waiting_external' AND id != ?`, adapterKey, excludeStepPK)
	return rowInt(row["c"])
}

func waitingExternalDefinitionStepCount(q querier, run *runRow, step *stepRow) int {
	row := qOne(q, `SELECT COUNT(*) AS c FROM workflow_step_runs s JOIN workflow_runs r ON r.id = s.workflow_run_id
		WHERE r.definition_key=? AND r.definition_version=? AND s.step_id=? AND s.status='waiting_external' AND s.id != ?`,
		run.DefinitionKey, run.DefinitionVersion, step.StepID, step.ID)
	return rowInt(row["c"])
}

func inflightDefinitionStepCount(q querier, run *runRow, step *stepRow) int {
	row := qOne(q, `SELECT COUNT(*) AS c FROM workflow_step_runs s JOIN workflow_runs r ON r.id = s.workflow_run_id
		WHERE r.definition_key=? AND r.definition_version=? AND s.step_id=? AND s.status IN ('running','waiting_external') AND s.id != ?`,
		run.DefinitionKey, run.DefinitionVersion, step.StepID, step.ID)
	return rowInt(row["c"])
}

func stepCanClaimByLimits(q querier, run *runRow, step *stepRow) bool {
	definition := run.definition()
	defs := stepDefMap(definition)
	spec := defs[step.StepID]
	if spec == nil {
		spec = map[string]any{}
	}
	adapterLimits, stepLimits := workflowLimits(definition)
	adapterLimit, _ := normPositiveLimit(adapterLimits[step.AdapterKey], 0, 200)
	if adapterLimit > 0 && inflightAdapterCount(q, step.AdapterKey, step.ID) >= adapterLimit {
		return false
	}
	stepLimitRaw := spec["concurrency"]
	if !pyTruthy(stepLimitRaw) {
		stepLimitRaw = stepLimits[step.StepID]
	}
	stepLimit, _ := normPositiveLimit(stepLimitRaw, 0, 200)
	if stepLimit > 0 && inflightDefinitionStepCount(q, run, step) >= stepLimit {
		return false
	}
	if step.Status != StepWaitingExternal {
		externalAdapterLimit := adapterLimit
		if externalAdapterLimit == 0 {
			externalAdapterLimit = defaultExternalWaitingLimitValue()
		}
		if externalAdapterLimit > 0 && waitingExternalAdapterCount(q, step.AdapterKey, step.ID) >= externalAdapterLimit {
			return false
		}
		if stepLimit > 0 && waitingExternalDefinitionStepCount(q, run, step) >= stepLimit {
			return false
		}
	}
	return true
}

func promoteReadySteps(q querier, run *runRow) bool {
	changed := false
	definition := run.definition()
	defs := stepDefMap(definition)
	if run.BatchID != "" {
		batch := getBatchRow(q, run.BatchID)
		if batch != nil && batch.Status == RunPaused {
			return false
		}
	}
	for {
		loopChanged := false
		steps := stepsForRun(q, run.ID)
		byID := map[string]*stepRow{}
		for _, step := range steps {
			byID[step.StepID] = step
		}
		context := buildContext(run, steps)
		for _, step := range steps {
			if step.Status != StepPending {
				continue
			}
			spec := defs[step.StepID]
			if spec == nil {
				spec = map[string]any{}
			}
			needs := []string{}
			for _, item := range toAnyListDefault(spec["needs"]) {
				needs = append(needs, core.Str(item))
			}
			depsReady := true
			for _, dep := range needs {
				d := byID[dep]
				if d == nil || !stepTerminal[d.Status] {
					depsReady = false
					break
				}
			}
			if !depsReady {
				continue
			}
			depFailed := false
			for _, dep := range needs {
				d := byID[dep]
				if d != nil && (d.Status == StepFailed || d.Status == StepCancelled) {
					depFailed = true
					break
				}
			}
			if depFailed {
				continue
			}
			shouldRun, err := EvaluateCondition(spec["if"], context)
			if err != nil {
				step.Status = StepNeedsAttention
				step.ErrorJSON = dumpJSON(map[string]any{"code": "condition_invalid", "message": err.Error()})
				step.UpdatedAt = core.NowDB()
				updateStep(q, step)
				appendEvent(q, run.ID, fmt.Sprintf("步骤条件无法判断: %v", err), step.StepID, "state", "warning", nil)
				loopChanged = true
				continue
			}
			if !shouldRun {
				markStepSkipped(q, run, step, "步骤条件未满足，已跳过")
				loopChanged = true
				continue
			}
			now := utcNow()
			nowDB := core.FormatDBTime(now)
			if !batchCanPromoteStep(q, run, now) {
				continue
			}
			stepInput := map[string]any{}
			if m, ok := spec["input"].(map[string]any); ok {
				stepInput = m
			}
			step.InputJSON = dumpJSON(ResolveValue(stepInput, context))
			step.Status = StepReady
			step.NextRunAt = nowDB
			step.UpdatedAt = nowDB
			updateStep(q, step)
			appendEvent(q, run.ID, "步骤已就绪", step.StepID, "state", "info", nil)
			loopChanged = true
		}
		if !loopChanged {
			break
		}
		changed = true
	}
	steps := stepsForRun(q, run.ID)
	setRunContext(run, steps)
	updateRun(q, run)
	return changed
}

func finishRun(q querier, run *runRow, status, errMsg string, steps []*stepRow) {
	now := core.NowDB()
	run.Status = status
	run.Error = errMsg
	run.FinishedAt = now
	run.UpdatedAt = now
	if !pyTruthy(run.StartedAt) {
		run.StartedAt = now
	}
	if steps == nil {
		steps = stepsForRun(q, run.ID)
	}
	run.OutputJSON = dumpJSON(runOutputFromSteps(steps))
	setRunContext(run, steps)
	updateRun(q, run)
}

func refreshBatchStatus(q querier, batchID string) {
	if batchID == "" {
		return
	}
	batch := getBatchRow(q, batchID)
	if batch == nil {
		return
	}
	runs := runsForBatch(q, batchID, false)
	nextStatus := batchStatusFromCounts(statusCounts(runs))
	if batch.Status == RunPaused && !runTerminal[nextStatus] {
		nextStatus = RunPaused
	}
	batch.Status = nextStatus
	batch.UpdatedAt = core.NowDB()
	updateBatch(q, batch)
}

func refreshRunStatus(q querier, run *runRow) {
	steps := stepsForRun(q, run.ID)
	statuses := make([]string, len(steps))
	anyNonPending := false
	for i, step := range steps {
		statuses[i] = step.Status
		if step.Status != StepPending {
			anyNonPending = true
		}
	}
	now := utcNow()
	nowDB := core.FormatDBTime(now)
	syncBatch := func() { refreshBatchStatus(q, run.BatchID) }

	if pyTruthy(run.CancellationRequestedAt) {
		for _, step := range steps {
			if step.Status == StepRunning {
				run.Status = RunCancelRequested
				run.UpdatedAt = nowDB
				setRunContext(run, steps)
				updateRun(q, run)
				syncBatch()
				return
			}
			if !stepTerminal[step.Status] {
				step.Status = StepCancelled
				step.ErrorJSON = dumpJSON(map[string]any{"code": "workflow_cancelled", "message": "工作流已取消"})
				step.NextRunAt = nil
				step.TimeoutAt = nil
				step.FinishedAt = nowDB
				step.UpdatedAt = nowDB
				updateStep(q, step)
			}
		}
		finishRun(q, run, RunCancelled, "工作流已取消", steps)
		syncBatch()
		return
	}

	var failedStep *stepRow
	for _, step := range steps {
		if step.Status == StepFailed {
			failedStep = step
			break
		}
	}
	if failedStep != nil {
		errMsg := "工作流步骤失败"
		errInfo := failedStep.errInfo()
		if pyTruthy(errInfo["message"]) {
			errMsg = core.Str(errInfo["message"])
		}
		for _, step := range steps {
			if !stepTerminal[step.Status] {
				step.Status = StepCancelled
				step.ErrorJSON = dumpJSON(map[string]any{"code": "dependency_failed", "message": "依赖步骤失败"})
				step.NextRunAt = nil
				step.TimeoutAt = nil
				step.FinishedAt = nowDB
				step.UpdatedAt = nowDB
				updateStep(q, step)
			}
		}
		finishRun(q, run, RunFailed, errMsg, steps)
		syncBatch()
		return
	}

	allDone := true
	for _, st := range statuses {
		if st != StepSucceeded && st != StepSkipped {
			allDone = false
			break
		}
	}
	if allDone {
		finishRun(q, run, RunSucceeded, "", steps)
		syncBatch()
		return
	}

	hasAttention, hasRunningOrReady, hasRetry, hasWaiting := false, false, false, false
	for _, st := range statuses {
		switch st {
		case StepNeedsAttention:
			hasAttention = true
		case StepRunning, StepReady:
			hasRunningOrReady = true
		case StepRetryScheduled:
			hasRetry = true
		case StepWaitingExternal:
			hasWaiting = true
		}
	}
	switch {
	case hasAttention:
		run.Status = RunNeedsAttention
	case hasRunningOrReady:
		run.Status = RunRunning
	case hasRetry:
		run.Status = RunRetryScheduled
	case hasWaiting:
		run.Status = RunWaitingExternal
	default:
		run.Status = RunPending
	}
	if run.Status != RunPending || anyNonPending {
		if !pyTruthy(run.StartedAt) {
			run.StartedAt = nowDB
		}
	}
	run.UpdatedAt = nowDB
	setRunContext(run, steps)
	updateRun(q, run)
	syncBatch()
}

// RunCreateOptions mirrors keyword arguments of create_workflow_run.
type RunCreateOptions struct {
	DefinitionKey  string
	Inputs         map[string]any
	Version        int
	Name           string
	BatchID        string
	BatchItemIndex int
	Metadata       map[string]any
	Activate       *bool // nil means true
}

// CreateWorkflowRun mirrors application.workflows.create_workflow_run.
func CreateWorkflowRun(opts RunCreateOptions) map[string]any {
	activate := true
	if opts.Activate != nil {
		activate = *opts.Activate
	}
	var result map[string]any
	_ = withTx(func(tx *sql.Tx) {
		model := findDefinitionRow(tx, opts.DefinitionKey, opts.Version, true)
		if model == nil {
			return
		}
		definition := model.definition()
		runID := newRunID()
		now := core.NowDB()
		inputs := opts.Inputs
		if inputs == nil {
			inputs = map[string]any{}
		}
		metadata := opts.Metadata
		if metadata == nil {
			metadata = map[string]any{}
		}
		itemIndex := opts.BatchItemIndex
		if itemIndex < 0 {
			itemIndex = 0
		}
		name := opts.Name
		if name == "" {
			name = model.Name
		}
		run := &runRow{
			ID:                runID,
			BatchID:           opts.BatchID,
			BatchItemIndex:    itemIndex,
			DefinitionKey:     model.Key,
			DefinitionVersion: model.versionOrOne(),
			Name:              name,
			Status:            RunPending,
			InputJSON:         dumpJSON(inputs),
			ContextJSON:       dumpJSON(map[string]any{"workflow": map[string]any{"inputs": inputs}, "steps": map[string]any{}}),
			OutputJSON:        "{}",
			DefinitionJSON:    dumpJSON(definition),
			MetadataJSON:      dumpJSON(metadata),
			CurrentStepID:     "",
			Error:             "",
			StartedAt:         nil,
			FinishedAt:        nil,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		insertRun(tx, run)
		for _, spec := range stepDefs(definition) {
			stepID := core.Str(spec["id"])
			stepName := stepID
			if pyTruthy(spec["name"]) {
				stepName = core.Str(spec["name"])
			}
			maxAttempts := 1
			if pyTruthy(spec["max_attempts"]) {
				maxAttempts = maxInt(jsonInt(spec["max_attempts"]), 1)
			}
			step := &stepRow{
				ID:             runID + "_" + stepID,
				WorkflowRunID:  runID,
				StepID:         stepID,
				Name:           stepName,
				AdapterKey:     core.Str(spec["uses"]),
				Status:         StepPending,
				Attempt:        0,
				MaxAttempts:    maxAttempts,
				InputJSON:      "{}",
				OutputJSON:     "{}",
				ErrorJSON:      "{}",
				ExternalRef:    "",
				IdempotencyKey: runID + "_" + stepID,
				CreatedAt:      now,
				UpdatedAt:      now,
			}
			insertStep(tx, step)
		}
		appendEvent(tx, run.ID, "工作流已创建: "+run.Name, "", "state", "info", map[string]any{
			"definition_key":     run.DefinitionKey,
			"definition_version": run.DefinitionVersion,
		})
		if activate {
			promoteReadySteps(tx, run)
			refreshRunStatus(tx, run)
		}
		steps := sortStepsByDefinition(stepsForRun(tx, run.ID), definition)
		result = run.serialized(steps, true)
	})
	return result
}

// BatchCreateOptions mirrors keyword arguments of create_workflow_batch.
type BatchCreateOptions struct {
	DefinitionKey string
	Items         []map[string]any
	Version       int
	Name          string
	Concurrency   int
}

// CreateWorkflowBatch mirrors application.workflows.create_workflow_batch.
func CreateWorkflowBatch(opts BatchCreateOptions) (map[string]any, error) {
	normalized := make([]map[string]any, 0, len(opts.Items))
	for index, raw := range opts.Items {
		item := raw
		if item == nil {
			item = map[string]any{}
		}
		itemInput := item
		if m, ok := item["input"].(map[string]any); ok {
			itemInput = m
		}
		if itemInput == nil {
			itemInput = map[string]any{}
		}
		metadata := map[string]any{}
		if m, ok := item["metadata"].(map[string]any); ok {
			metadata = m
		}
		name := ""
		if pyTruthy(item["name"]) {
			name = core.Str(item["name"])
		}
		normalized = append(normalized, map[string]any{
			"input": itemInput, "name": name, "metadata": metadata, "index": index + 1,
		})
	}
	if len(normalized) == 0 {
		return nil, fmt.Errorf("批量启动至少需要一个输入项")
	}
	if len(normalized) > 200 {
		return nil, fmt.Errorf("单次批量启动最多 200 个工作流")
	}
	concurrency := opts.Concurrency
	if concurrency == 0 {
		concurrency = 1
	}
	concurrency = clampInt(concurrency, 1, 50)

	batchID := ""
	modelFound := false
	_ = withTx(func(tx *sql.Tx) {
		model := findDefinitionRow(tx, opts.DefinitionKey, opts.Version, true)
		if model == nil {
			return
		}
		modelFound = true
		batchID = newBatchID()
		now := core.NowDB()
		batchName := opts.Name
		if batchName == "" {
			batchName = model.Name + " 批量"
		}
		itemsInput := make([]any, 0, len(normalized))
		for _, item := range normalized {
			itemsInput = append(itemsInput, item["input"])
		}
		batch := &batchRow{
			ID:                batchID,
			DefinitionKey:     model.Key,
			DefinitionVersion: model.versionOrOne(),
			Name:              batchName,
			Status:            RunPending,
			Total:             len(normalized),
			Concurrency:       concurrency,
			InputJSON:         dumpJSON(map[string]any{"items": itemsInput}),
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		insertBatch(tx, batch)
	})
	if !modelFound {
		return nil, nil
	}

	createdRuns := []map[string]any{}
	for _, item := range normalized {
		itemName := core.Str(item["name"])
		if itemName == "" {
			base := opts.Name
			if base == "" {
				base = opts.DefinitionKey
			}
			itemName = fmt.Sprintf("%s #%d", base, jsonInt(item["index"]))
		}
		activate := false
		run := CreateWorkflowRun(RunCreateOptions{
			DefinitionKey:  opts.DefinitionKey,
			Version:        opts.Version,
			Name:           itemName,
			Inputs:         core.AsAnyMap(item["input"]),
			BatchID:        batchID,
			BatchItemIndex: jsonInt(item["index"]),
			Metadata:       core.AsAnyMap(item["metadata"]),
			Activate:       &activate,
		})
		if run != nil {
			createdRuns = append(createdRuns, run)
		}
	}

	var payload map[string]any
	_ = withTx(func(tx *sql.Tx) {
		batch := getBatchRow(tx, batchID)
		if batch == nil {
			return
		}
		runs := runsForBatch(tx, batchID, true)
		for _, run := range runs {
			promoteReadySteps(tx, run)
			refreshRunStatus(tx, run)
		}
		if freshBatch := getBatchRow(tx, batchID); freshBatch != nil {
			batch = freshBatch
		}
		batch.UpdatedAt = core.NowDB()
		updateBatch(tx, batch)
		payload = serializeBatch(tx, batch, true)
		reloaded := runsForBatch(tx, batchID, true)
		runItems := make([]map[string]any, 0, len(reloaded))
		for _, run := range reloaded {
			steps := sortStepsByDefinition(stepsForRun(tx, run.ID), run.definition())
			runItems = append(runItems, run.serialized(steps, false))
		}
		if len(runItems) > 0 {
			payload["runs"] = runItems
		} else {
			payload["runs"] = createdRuns
		}
	})
	return payload, nil
}

// ---------------- step claiming ----------------

type claimResult struct {
	cancelled      bool
	timedOut       bool
	runID          string
	stepID         string
	adapterKey     string
	input          map[string]any
	externalRef    string
	idempotencyKey string
	attempt        int
}

type runSortKey struct {
	batchID     string
	promoteFlag int
	negProgress int
	itemIndex   int
	createdAt   time.Time
	id          string
}

func runProgress(q querier, run *runRow) int {
	return runStepsProgressCount(stepsForRun(q, run.ID))
}

func runSortKeyOf(q querier, run *runRow) runSortKey {
	progress := runProgress(q, run)
	flag := 1
	if progress > 0 {
		flag = 0
	}
	return runSortKey{
		batchID:     run.BatchID,
		promoteFlag: flag,
		negProgress: -progress,
		itemIndex:   run.BatchItemIndex,
		createdAt:   core.EnsureTime(run.CreatedAt),
		id:          run.ID,
	}
}

func runKeyLess(a, b runSortKey) bool {
	if a.batchID != b.batchID {
		return a.batchID < b.batchID
	}
	if a.promoteFlag != b.promoteFlag {
		return a.promoteFlag < b.promoteFlag
	}
	if a.negProgress != b.negProgress {
		return a.negProgress < b.negProgress
	}
	if a.itemIndex != b.itemIndex {
		return a.itemIndex < b.itemIndex
	}
	if !a.createdAt.Equal(b.createdAt) {
		return a.createdAt.Before(b.createdAt)
	}
	return a.id < b.id
}

type stepSortKey struct {
	hasRun          bool
	batchID         string
	promoteFlag     int
	negProgress     int
	itemIndex       int
	definitionOrder int
	statusPriority  int
	nextRunAt       time.Time
	createdAt       time.Time
	id              string
}

func stepSortKeyOf(q querier, step *stepRow) stepSortKey {
	run := getRunRow(q, step.WorkflowRunID)
	if run == nil {
		return stepSortKey{hasRun: false}
	}
	progress := runProgress(q, run)
	flag := 1
	if progress > 0 {
		flag = 0
	}
	order := stepOrder(run.definition())
	priority := 9
	switch step.Status {
	case StepWaitingExternal:
		priority = 0
	case StepRetryScheduled:
		priority = 1
	case StepReady:
		priority = 2
	}
	return stepSortKey{
		hasRun:          true,
		batchID:         run.BatchID,
		promoteFlag:     flag,
		negProgress:     -progress,
		itemIndex:       run.BatchItemIndex,
		definitionOrder: order[step.StepID],
		statusPriority:  priority,
		nextRunAt:       core.EnsureTime(step.NextRunAt),
		createdAt:       core.EnsureTime(step.CreatedAt),
		id:              step.ID,
	}
}

func stepKeyLess(a, b stepSortKey) bool {
	if a.hasRun != b.hasRun {
		return !a.hasRun // missing run sorts last (python tuple starts with 9)
	}
	if !a.hasRun {
		if !a.nextRunAt.Equal(b.nextRunAt) {
			return a.nextRunAt.Before(b.nextRunAt)
		}
		if !a.createdAt.Equal(b.createdAt) {
			return a.createdAt.Before(b.createdAt)
		}
		return a.id < b.id
	}
	if a.batchID != b.batchID {
		return a.batchID < b.batchID
	}
	if a.promoteFlag != b.promoteFlag {
		return a.promoteFlag < b.promoteFlag
	}
	if a.negProgress != b.negProgress {
		return a.negProgress < b.negProgress
	}
	if a.itemIndex != b.itemIndex {
		return a.itemIndex < b.itemIndex
	}
	if a.definitionOrder != b.definitionOrder {
		return a.definitionOrder < b.definitionOrder
	}
	if a.statusPriority != b.statusPriority {
		return a.statusPriority < b.statusPriority
	}
	if !a.nextRunAt.Equal(b.nextRunAt) {
		return a.nextRunAt.Before(b.nextRunAt)
	}
	if !a.createdAt.Equal(b.createdAt) {
		return a.createdAt.Before(b.createdAt)
	}
	return a.id < b.id
}

func claimNextDueStep() *claimResult {
	_ = withTx(func(tx *sql.Tx) {
		rows := qAll(tx, `SELECT `+runColumns+` FROM workflow_runs WHERE status NOT IN ('succeeded','failed','cancelled') ORDER BY rowid`)
		activeRuns := make([]*runRow, 0, len(rows))
		for _, m := range rows {
			activeRuns = append(activeRuns, runFromMap(m))
		}
		type keyedRun struct {
			run *runRow
			key runSortKey
		}
		keyed := make([]keyedRun, 0, len(activeRuns))
		for _, run := range activeRuns {
			keyed = append(keyed, keyedRun{run: run, key: runSortKeyOf(tx, run)})
		}
		sort.SliceStable(keyed, func(i, j int) bool { return runKeyLess(keyed[i].key, keyed[j].key) })
		for _, item := range keyed {
			promoteReadySteps(tx, item.run)
			refreshRunStatus(tx, item.run)
		}
	})

	now := utcNow()
	var result *claimResult
	_ = withTx(func(tx *sql.Tx) {
		candidateRows := qAll(tx, `SELECT `+stepColumns+` FROM workflow_step_runs WHERE status IN ('ready','retry_scheduled','waiting_external') ORDER BY next_run_at, created_at`)
		type keyedStep struct {
			step *stepRow
			key  stepSortKey
		}
		keyed := make([]keyedStep, 0, len(candidateRows))
		for _, m := range candidateRows {
			step := stepFromMap(m)
			keyed = append(keyed, keyedStep{step: step, key: stepSortKeyOf(tx, step)})
		}
		sort.SliceStable(keyed, func(i, j int) bool { return stepKeyLess(keyed[i].key, keyed[j].key) })
		for _, item := range keyed {
			step := item.step
			if !dueAt(step.NextRunAt, now) {
				continue
			}
			run := getRunRow(tx, step.WorkflowRunID)
			if run == nil || runTerminal[run.Status] {
				continue
			}
			if pyTruthy(run.CancellationRequestedAt) {
				refreshRunStatus(tx, run)
				result = &claimResult{cancelled: true}
				return
			}
			if !batchCanClaimStep(tx, run, step, now) {
				continue
			}
			if !stepCanClaimByLimits(tx, run, step) {
				continue
			}
			if pyTruthy(step.TimeoutAt) {
				timeoutAt := core.EnsureTime(step.TimeoutAt)
				if !timeoutAt.IsZero() && !timeoutAt.After(now) {
					transition := Failed("步骤执行超时", TransitionOptions{Code: "step_timeout", Retryable: true})
					applyStepTransitionTx(tx, run, step, transition)
					result = &claimResult{timedOut: true}
					return
				}
			}

			previousStatus := step.Status
			externalRef := step.ExternalRef
			if previousStatus == StepReady || previousStatus == StepRetryScheduled {
				if previousStatus == StepRetryScheduled || step.Attempt <= 0 {
					step.Attempt++
				}
				if previousStatus == StepRetryScheduled {
					externalRef = ""
					step.ExternalRef = ""
				}
				if len(loadJSON(step.InputJSON)) == 0 {
					definition := run.definition()
					spec := stepDefMap(definition)[step.StepID]
					if spec == nil {
						spec = map[string]any{}
					}
					context := buildContext(run, stepsForRun(tx, run.ID))
					stepInput := map[string]any{}
					if m, ok := spec["input"].(map[string]any); ok {
						stepInput = m
					}
					step.InputJSON = dumpJSON(ResolveValue(stepInput, context))
				}
				timeoutSeconds := 0
				if spec := stepDefMap(run.definition())[step.StepID]; spec != nil {
					timeoutSeconds = ParseDurationSeconds(spec["timeout"], 0)
				}
				if timeoutSeconds > 0 {
					step.TimeoutAt = core.FormatDBTime(now.Add(time.Duration(timeoutSeconds) * time.Second))
				} else {
					step.TimeoutAt = nil
				}
			}
			nowDB := core.FormatDBTime(now)
			step.Status = StepRunning
			step.NextRunAt = nil
			if !pyTruthy(step.StartedAt) {
				step.StartedAt = nowDB
			}
			step.UpdatedAt = nowDB
			run.Status = RunRunning
			run.CurrentStepID = step.StepID
			if !pyTruthy(run.StartedAt) {
				run.StartedAt = nowDB
			}
			run.FinishedAt = nil
			run.UpdatedAt = nowDB
			updateStep(tx, step)
			updateRun(tx, run)
			attempt := step.Attempt
			if attempt == 0 {
				attempt = 1
			}
			result = &claimResult{
				runID:          run.ID,
				stepID:         step.StepID,
				adapterKey:     step.AdapterKey,
				input:          step.input(),
				externalRef:    externalRef,
				idempotencyKey: step.IdempotencyKey,
				attempt:        attempt,
			}
			return
		}
	})
	return result
}

// ---------------- transitions ----------------

func applyStepTransitionTx(q querier, run *runRow, step *stepRow, transition StepTransition) {
	now := utcNow()
	nowDB := core.FormatDBTime(now)
	previousStatus := step.Status
	message := transition.Message

	if pyTruthy(run.CancellationRequestedAt) {
		step.Status = StepCancelled
		step.ErrorJSON = dumpJSON(map[string]any{"code": "workflow_cancelled", "message": "工作流已取消"})
		step.NextRunAt = nil
		step.TimeoutAt = nil
		step.FinishedAt = nowDB
		step.UpdatedAt = nowDB
		updateStep(q, step)
		appendEvent(q, run.ID, "步骤已取消", step.StepID, "state", "warning", nil)
		refreshRunStatus(q, run)
		return
	}

	switch transition.Status {
	case StepWaitingExternal:
		step.Status = StepWaitingExternal
		step.OutputJSON = dumpJSON(transition.Output)
		step.ErrorJSON = "{}"
		if transition.ExternalRef != "" {
			step.ExternalRef = transition.ExternalRef
		}
		if transition.NextRunAt != nil {
			step.NextRunAt = core.FormatDBTime(*transition.NextRunAt)
		} else {
			step.NextRunAt = core.FormatDBTime(now.Add(time.Second))
		}
		step.UpdatedAt = nowDB
		updateStep(q, step)
		if previousStatus != StepWaitingExternal {
			msg := message
			if msg == "" {
				msg = "步骤等待外部结果"
			}
			appendEvent(q, run.ID, msg, step.StepID, "state", "info", map[string]any{"external_ref": step.ExternalRef})
		}
		refreshRunStatus(q, run)
		return

	case StepFailed:
		step.ErrorJSON = dumpJSON(transition.Error)
		step.OutputJSON = dumpJSON(transition.Output)
		step.NextRunAt = nil
		step.TimeoutAt = nil
		step.UpdatedAt = nowDB
		spec := stepDefMap(run.definition())[step.StepID]
		if spec == nil {
			spec = map[string]any{}
		}
		if transition.Retryable && step.Attempt < step.maxAttemptsOrOne() {
			delaySeconds := ParseDurationSeconds(spec["retry_delay"], 30)
			step.Status = StepRetryScheduled
			step.NextRunAt = core.FormatDBTime(now.Add(time.Duration(delaySeconds) * time.Second))
			msg := message
			if msg == "" {
				msg = "步骤失败，将自动重试"
			}
			appendEvent(q, run.ID, msg, step.StepID, "state", "warning", map[string]any{
				"retry_at": core.SerializeTime(step.NextRunAt),
				"attempt":  step.Attempt,
			})
		} else {
			onFailure := core.Str(spec["on_failure"])
			if onFailure == "" {
				onFailure = failurePolicyFail
			}
			switch onFailure {
			case failurePolicyNeedsAttention:
				step.Status = StepNeedsAttention
				step.FinishedAt = nil
				msg := message
				if msg == "" {
					msg = "步骤失败，已转人工处理"
				}
				appendEvent(q, run.ID, msg, step.StepID, "state", "warning", transition.Error)
			case failurePolicySkip:
				step.Status = StepSkipped
				step.FinishedAt = nowDB
				msg := message
				if msg == "" {
					msg = "步骤失败，按策略跳过"
				}
				appendEvent(q, run.ID, msg, step.StepID, "state", "warning", transition.Error)
			default:
				step.Status = StepFailed
				step.FinishedAt = nowDB
				msg := message
				if msg == "" {
					msg = "步骤失败"
				}
				appendEvent(q, run.ID, msg, step.StepID, "state", "error", transition.Error)
			}
		}
		updateStep(q, step)
		if step.Status == StepSkipped {
			promoteReadySteps(q, run)
		}
		refreshRunStatus(q, run)
		return

	case StepNeedsAttention:
		step.Status = StepNeedsAttention
		step.ErrorJSON = dumpJSON(transition.Error)
		step.OutputJSON = dumpJSON(transition.Output)
		step.NextRunAt = nil
		step.UpdatedAt = nowDB
		updateStep(q, step)
		msg := message
		if msg == "" {
			msg = "步骤需要人工处理"
		}
		appendEvent(q, run.ID, msg, step.StepID, "state", "warning", transition.Error)
		refreshRunStatus(q, run)
		return

	case StepSucceeded, StepSkipped, StepCancelled:
		step.Status = transition.Status
		step.OutputJSON = dumpJSON(transition.Output)
		step.ErrorJSON = dumpJSON(transition.Error)
		if transition.ExternalRef != "" {
			step.ExternalRef = transition.ExternalRef
		}
		step.NextRunAt = nil
		step.TimeoutAt = nil
		step.FinishedAt = nowDB
		step.UpdatedAt = nowDB
		updateStep(q, step)
		msg := message
		if msg == "" {
			if transition.Status == StepSkipped {
				msg = "步骤已跳过"
			} else {
				msg = "步骤已完成"
			}
		}
		level := "info"
		if transition.Status == StepCancelled {
			level = "warning"
		}
		appendEvent(q, run.ID, msg, step.StepID, "state", level, transition.Output)
		promoteReadySteps(q, run)
		refreshRunStatus(q, run)
		return
	}

	step.Status = StepFailed
	step.ErrorJSON = dumpJSON(map[string]any{"code": "invalid_transition", "message": fmt.Sprintf("未知步骤状态: %s", transition.Status)})
	step.FinishedAt = nowDB
	step.UpdatedAt = nowDB
	updateStep(q, step)
	refreshRunStatus(q, run)
}

// ApplyStepTransition mirrors application.workflows.apply_step_transition.
func ApplyStepTransition(runID, stepID string, transition StepTransition) map[string]any {
	found := false
	_ = withTx(func(tx *sql.Tx) {
		run := getRunRow(tx, runID)
		step := getStepRow(tx, runID, stepID)
		if run == nil || step == nil {
			return
		}
		found = true
		applyStepTransitionTx(tx, run, step, transition)
	})
	if !found {
		return nil
	}
	return GetWorkflowRun(runID)
}

func adapterTransitionForClaim(claim *claimResult) (transition StepTransition) {
	defer func() {
		if r := recover(); r != nil {
			transition = Failed(fmt.Sprint(r), TransitionOptions{Code: "adapter_exception"})
		}
	}()
	adapter, ok := GetStepAdapter(claim.adapterKey)
	if !ok || adapter == nil {
		return Failed(fmt.Sprintf("未注册工作流步骤 adapter: %s", claim.adapterKey), TransitionOptions{Code: "adapter_exception"})
	}
	inputs := claim.input
	if inputs == nil {
		inputs = map[string]any{}
	}
	if claim.externalRef != "" {
		return adapter.Resume(inputs, claim.externalRef, claim.attempt)
	}
	return adapter.Start(inputs, claim.idempotencyKey, claim.attempt)
}

// RunDueWorkflowOnce mirrors application.workflows.run_due_workflow_once.
func RunDueWorkflowOnce() bool {
	claimLock.Lock()
	claim := claimNextDueStep()
	claimLock.Unlock()
	if claim == nil {
		return false
	}
	if claim.cancelled || claim.timedOut {
		return true
	}
	transition := adapterTransitionForClaim(claim)
	ApplyStepTransition(claim.runID, claim.stepID, transition)
	return true
}

// RecoverIncompleteWorkflowRuns mirrors recover_incomplete_workflow_runs.
func RecoverIncompleteWorkflowRuns() {
	_ = withTx(func(tx *sql.Tx) {
		now := utcNow()
		nowDB := core.FormatDBTime(now)
		rows := qAll(tx, `SELECT `+runColumns+` FROM workflow_runs WHERE status NOT IN ('succeeded','failed','cancelled') ORDER BY rowid`)
		for _, m := range rows {
			run := runFromMap(m)
			run.FinishedAt = nil
			for _, step := range stepsForRun(tx, run.ID) {
				if step.Status == StepRunning {
					if step.ExternalRef != "" {
						step.Status = StepWaitingExternal
					} else {
						step.Status = StepReady
					}
					step.NextRunAt = nowDB
					step.UpdatedAt = nowDB
					updateStep(tx, step)
					appendEvent(tx, run.ID, "步骤在服务重启后恢复调度", step.StepID, "state", "warning", nil)
				}
			}
			promoteReadySteps(tx, run)
			refreshRunStatus(tx, run)
		}
	})
}

// CancelWorkflowRun mirrors cancel_workflow_run.
func CancelWorkflowRun(runID string) map[string]any {
	type cancelCall struct {
		adapterKey  string
		inputs      map[string]any
		externalRef string
	}
	cancelCalls := []cancelCall{}
	var early map[string]any
	_ = withTx(func(tx *sql.Tx) {
		run := getRunRow(tx, runID)
		if run == nil {
			return
		}
		if runTerminal[run.Status] {
			early = run.serialized(stepsForRun(tx, run.ID), true)
			return
		}
		nowDB := core.NowDB()
		run.Status = RunCancelRequested
		if !pyTruthy(run.CancellationRequestedAt) {
			run.CancellationRequestedAt = nowDB
		}
		run.UpdatedAt = nowDB
		for _, step := range stepsForRun(tx, run.ID) {
			if step.Status == StepWaitingExternal && step.ExternalRef != "" {
				cancelCalls = append(cancelCalls, cancelCall{step.AdapterKey, step.input(), step.ExternalRef})
			}
			if stepTerminal[step.Status] || step.Status == StepRunning {
				continue
			}
			step.Status = StepCancelled
			step.ErrorJSON = dumpJSON(map[string]any{"code": "workflow_cancelled", "message": "工作流已取消"})
			step.NextRunAt = nil
			step.TimeoutAt = nil
			step.FinishedAt = nowDB
			step.UpdatedAt = nowDB
			updateStep(tx, step)
		}
		updateRun(tx, run)
		appendEvent(tx, run.ID, "已请求取消工作流", "", "state", "warning", nil)
		refreshRunStatus(tx, run)
	})
	if early != nil {
		return early
	}
	for _, call := range cancelCalls {
		adapter, ok := GetStepAdapter(call.adapterKey)
		if !ok || adapter == nil {
			continue
		}
		func() {
			defer func() { _ = recover() }()
			adapter.Cancel(call.inputs, call.externalRef)
		}()
	}
	return GetWorkflowRun(runID)
}

func descendantStepIDs(definition map[string]any, stepID string) map[string]bool {
	children := map[string][]string{}
	for _, spec := range stepDefs(definition) {
		for _, need := range toAnyListDefault(spec["needs"]) {
			needID := core.Str(need)
			children[needID] = append(children[needID], core.Str(spec["id"]))
		}
	}
	result := map[string]bool{}
	stack := append([]string{}, children[stepID]...)
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if result[cur] {
			continue
		}
		result[cur] = true
		stack = append(stack, children[cur]...)
	}
	return result
}

// RetryWorkflowStep mirrors retry_workflow_step.
func RetryWorkflowStep(runID, stepID string) (map[string]any, error) {
	var validationErr error
	found := false
	_ = withTx(func(tx *sql.Tx) {
		run := getRunRow(tx, runID)
		step := getStepRow(tx, runID, stepID)
		if run == nil || step == nil {
			return
		}
		found = true
		allowed := map[string]bool{StepFailed: true, StepNeedsAttention: true, StepCancelled: true}
		if !allowed[step.Status] {
			validationErr = fmt.Errorf("只有失败、已取消或需人工处理的步骤可以人工重试")
			return
		}
		now := core.NowDB()
		descendants := descendantStepIDs(run.definition(), stepID)
		for _, item := range stepsForRun(tx, run.ID) {
			if !descendants[item.StepID] {
				continue
			}
			item.Status = StepPending
			item.Attempt = 0
			item.InputJSON = "{}"
			item.OutputJSON = "{}"
			item.ErrorJSON = "{}"
			item.ExternalRef = ""
			item.NextRunAt = nil
			item.TimeoutAt = nil
			item.StartedAt = nil
			item.FinishedAt = nil
			item.UpdatedAt = now
			updateStep(tx, item)
		}
		step.Status = StepRetryScheduled
		step.MaxAttempts = maxInt(step.maxAttemptsOrOne(), step.Attempt+1)
		step.ErrorJSON = "{}"
		step.OutputJSON = "{}"
		step.ExternalRef = ""
		step.NextRunAt = now
		step.TimeoutAt = nil
		step.FinishedAt = nil
		step.UpdatedAt = now
		run.Status = RunRetryScheduled
		run.Error = ""
		run.FinishedAt = nil
		run.CancellationRequestedAt = nil
		run.UpdatedAt = now
		updateStep(tx, step)
		updateRun(tx, run)
		appendEvent(tx, run.ID, "步骤已安排人工重试", step.StepID, "state", "warning", nil)
		refreshRunStatus(tx, run)
	})
	if validationErr != nil {
		return nil, validationErr
	}
	if !found {
		return nil, nil
	}
	return GetWorkflowRun(runID), nil
}

// UpdateWorkflowStepInput mirrors update_workflow_step_input.
func UpdateWorkflowStepInput(runID, stepID string, inputs map[string]any) (map[string]any, error) {
	var validationErr error
	found := false
	_ = withTx(func(tx *sql.Tx) {
		run := getRunRow(tx, runID)
		step := getStepRow(tx, runID, stepID)
		if run == nil || step == nil {
			return
		}
		found = true
		if step.Status == StepRunning || step.Status == StepWaitingExternal {
			validationErr = fmt.Errorf("运行中或等待外部结果的步骤不能直接修改输入")
			return
		}
		now := core.NowDB()
		step.InputJSON = dumpJSON(inputs)
		step.UpdatedAt = now
		updateStep(tx, step)
		appendEvent(tx, run.ID, "步骤输入已更新", step.StepID, "state", "warning", nil)
		setRunContext(run, stepsForRun(tx, run.ID))
		updateRun(tx, run)
	})
	if validationErr != nil {
		return nil, validationErr
	}
	if !found {
		return nil, nil
	}
	return GetWorkflowRun(runID), nil
}

// ---------------- batch control ----------------

// PauseWorkflowBatch mirrors pause_workflow_batch.
func PauseWorkflowBatch(batchID string) map[string]any {
	notFound := false
	_ = withTx(func(tx *sql.Tx) {
		batch := getBatchRow(tx, batchID)
		if batch == nil {
			notFound = true
			return
		}
		runs := runsForBatch(tx, batchID, false)
		computed := batchStatusFromCounts(statusCounts(runs))
		nowDB := core.NowDB()
		if runTerminal[computed] {
			batch.Status = computed
			batch.UpdatedAt = nowDB
			updateBatch(tx, batch)
			return
		}
		batch.Status = RunPaused
		batch.UpdatedAt = nowDB
		updateBatch(tx, batch)
		for _, run := range runs {
			if runTerminal[run.Status] {
				continue
			}
			appendEvent(tx, run.ID, "批次已暂停，后续步骤暂不调度", "", "state", "warning", nil)
		}
	})
	if notFound {
		return nil
	}
	batch := getBatchRow(core.DB(), batchID)
	if batch == nil {
		return nil
	}
	return serializeBatch(core.DB(), batch, true)
}

// ResumeWorkflowBatch mirrors resume_workflow_batch.
func ResumeWorkflowBatch(batchID string) map[string]any {
	notFound := false
	_ = withTx(func(tx *sql.Tx) {
		batch := getBatchRow(tx, batchID)
		if batch == nil {
			notFound = true
			return
		}
		runs := runsForBatch(tx, batchID, false)
		batch.Status = batchStatusFromCounts(statusCounts(runs))
		batch.UpdatedAt = core.NowDB()
		updateBatch(tx, batch)
		for _, run := range runs {
			if runTerminal[run.Status] {
				continue
			}
			appendEvent(tx, run.ID, "批次已恢复，等待调度器继续执行", "", "state", "info", nil)
		}
	})
	if notFound {
		return nil
	}
	batch := getBatchRow(core.DB(), batchID)
	if batch == nil {
		return nil
	}
	return serializeBatch(core.DB(), batch, true)
}

// CancelWorkflowBatch mirrors cancel_workflow_batch.
func CancelWorkflowBatch(batchID string) map[string]any {
	notFound := false
	runIDs := []string{}
	_ = withTx(func(tx *sql.Tx) {
		batch := getBatchRow(tx, batchID)
		if batch == nil {
			notFound = true
			return
		}
		batch.Status = RunCancelRequested
		batch.UpdatedAt = core.NowDB()
		updateBatch(tx, batch)
		for _, run := range runsForBatch(tx, batchID, false) {
			if runTerminal[run.Status] {
				continue
			}
			runIDs = append(runIDs, run.ID)
		}
	})
	if notFound {
		return nil
	}
	for _, runID := range runIDs {
		CancelWorkflowRun(runID)
	}
	return GetWorkflowBatchSummary(batchID)
}

// RetryFailedWorkflowBatch mirrors retry_failed_workflow_batch.
func RetryFailedWorkflowBatch(batchID string) map[string]any {
	batch := getBatchRow(core.DB(), batchID)
	if batch == nil {
		return nil
	}
	type retryTarget struct {
		runID  string
		stepID string
	}
	targets := []retryTarget{}
	for _, run := range runsForBatch(core.DB(), batchID, true) {
		if run.Status != RunFailed && run.Status != RunNeedsAttention && run.Status != RunCancelled {
			continue
		}
		steps := sortStepsByDefinition(stepsForRun(core.DB(), run.ID), run.definition())
		var target *stepRow
		for _, step := range steps {
			if step.Status == StepFailed || step.Status == StepNeedsAttention || step.Status == StepCancelled {
				target = step
				break
			}
		}
		if target != nil {
			targets = append(targets, retryTarget{run.ID, target.StepID})
		}
	}
	retried := 0
	for _, target := range targets {
		result, err := RetryWorkflowStep(target.runID, target.stepID)
		if err == nil && result != nil {
			retried++
		}
	}
	summary := GetWorkflowBatchSummary(batchID)
	if summary != nil {
		summary["retried"] = retried
	}
	return summary
}
