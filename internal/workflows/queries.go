package workflows

import (
	"strings"

	"fuckgpt-go/internal/core"
)

const eventColumns = `id, workflow_run_id, step_id, type, level, message, detail_json, created_at`

// ListWorkflowRuns mirrors application.workflows.list_workflow_runs.
func ListWorkflowRuns(limit, offset int, status, definitionKey, batchID string) map[string]any {
	if limit == 0 {
		limit = 50
	}
	limit = clampInt(limit, 1, 100)
	if offset < 0 {
		offset = 0
	}
	query := `SELECT ` + runColumns + ` FROM workflow_runs`
	countQuery := `SELECT COUNT(*) AS c FROM workflow_runs`
	conds := []string{}
	args := []any{}
	if status != "" {
		conds = append(conds, "status=?")
		args = append(args, status)
	}
	if definitionKey != "" {
		conds = append(conds, "definition_key=?")
		args = append(args, definitionKey)
	}
	if batchID != "" {
		conds = append(conds, "batch_id=?")
		args = append(args, batchID)
	}
	if len(conds) > 0 {
		where := " WHERE " + strings.Join(conds, " AND ")
		query += where
		countQuery += where
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?"
	qArgs := append(append([]any{}, args...), limit, offset)
	rows := qAll(core.DB(), query, qArgs...)
	items := make([]map[string]any, 0, len(rows))
	for _, m := range rows {
		items = append(items, runFromMap(m).serialized(nil, false))
	}
	total := rowInt(qOne(core.DB(), countQuery, args...)["c"])
	running := rowInt(qOne(core.DB(), `SELECT COUNT(*) AS c FROM workflow_runs WHERE status NOT IN ('succeeded','failed','cancelled')`)["c"])
	return map[string]any{
		"items":   items,
		"total":   total,
		"running": running,
		"limit":   limit,
		"offset":  offset,
	}
}

// ListWorkflowBatches mirrors application.workflows.list_workflow_batches.
func ListWorkflowBatches(limit, offset int, status, definitionKey string) map[string]any {
	if limit == 0 {
		limit = 50
	}
	limit = clampInt(limit, 1, 100)
	if offset < 0 {
		offset = 0
	}
	query := `SELECT ` + batchColumns + ` FROM workflow_batches`
	countQuery := `SELECT COUNT(*) AS c FROM workflow_batches`
	conds := []string{}
	args := []any{}
	if status != "" {
		conds = append(conds, "status=?")
		args = append(args, status)
	}
	if definitionKey != "" {
		conds = append(conds, "definition_key=?")
		args = append(args, definitionKey)
	}
	if len(conds) > 0 {
		where := " WHERE " + strings.Join(conds, " AND ")
		query += where
		countQuery += where
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?"
	qArgs := append(append([]any{}, args...), limit, offset)
	rows := qAll(core.DB(), query, qArgs...)
	items := make([]map[string]any, 0, len(rows))
	for _, m := range rows {
		items = append(items, serializeBatch(core.DB(), batchFromMap(m), false))
	}
	total := rowInt(qOne(core.DB(), countQuery, args...)["c"])
	return map[string]any{
		"items":  items,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	}
}

// GetWorkflowBatch mirrors get_workflow_batch.
func GetWorkflowBatch(batchID string, includeRuns bool) map[string]any {
	batch := getBatchRow(core.DB(), batchID)
	if batch == nil {
		return nil
	}
	return serializeBatch(core.DB(), batch, includeRuns)
}

// GetWorkflowRun mirrors get_workflow_run.
func GetWorkflowRun(runID string) map[string]any {
	run := getRunRow(core.DB(), runID)
	if run == nil {
		return nil
	}
	steps := sortStepsByDefinition(stepsForRun(core.DB(), run.ID), run.definition())
	return run.serialized(steps, true)
}

// GetWorkflowRunSummary mirrors get_workflow_run_summary.
func GetWorkflowRunSummary(runID string) map[string]any {
	run := getRunRow(core.DB(), runID)
	if run == nil {
		return nil
	}
	steps := sortStepsByDefinition(stepsForRun(core.DB(), run.ID), run.definition())
	batchPaused := false
	if run.BatchID != "" {
		batch := getBatchRow(core.DB(), run.BatchID)
		batchPaused = batch != nil && batch.Status == RunPaused
	}
	return runSummaryWithBatchState(run, steps, batchPaused)
}

// GetWorkflowBatchSummary mirrors get_workflow_batch_summary.
func GetWorkflowBatchSummary(batchID string) map[string]any {
	batch := getBatchRow(core.DB(), batchID)
	if batch == nil {
		return nil
	}
	runs := runsForBatch(core.DB(), batchID, true)
	counts := statusCounts(runs)
	status := batchStatusFromCounts(counts)
	batchPaused := batch.Status == RunPaused && !runTerminal[status]
	summaries := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		steps := sortStepsByDefinition(stepsForRun(core.DB(), run.ID), run.definition())
		summaries = append(summaries, runSummaryWithBatchState(run, steps, batchPaused))
	}
	if batch.Status == RunPaused && !runTerminal[status] {
		status = RunPaused
	}
	total := batch.Total
	if total == 0 {
		total = counts["total"]
	}
	return map[string]any{
		"id":                 batch.ID,
		"definition_key":     batch.DefinitionKey,
		"definition_version": batch.versionOrOne(),
		"name":               batch.Name,
		"status":             status,
		"terminal":           runTerminal[status],
		"total":              total,
		"concurrency":        batch.concurrencyOrOne(),
		"summary":            counts,
		"observability":      batchObservability(runs, summaries),
		"runs":               summaries,
		"created_at":         core.SerializeTime(batch.CreatedAt),
		"updated_at":         core.SerializeTime(batch.UpdatedAt),
	}
}

func reverseRows(rows []map[string]any) []map[string]any {
	out := make([]map[string]any, len(rows))
	for i := range rows {
		out[i] = rows[len(rows)-1-i]
	}
	return out
}

// ListWorkflowEvents mirrors application.workflows.list_workflow_events.
func ListWorkflowEvents(runID string, since, before, limit int, latest bool) map[string]any {
	if limit == 0 {
		limit = 200
	}
	limit = clampInt(limit, 1, 1000)
	if since < 0 {
		since = 0
	}
	if before < 0 {
		before = 0
	}
	if getRunRow(core.DB(), runID) == nil {
		return nil
	}
	var items []map[string]any
	hasMoreBefore := false
	if before > 0 {
		raw := qAll(core.DB(), `SELECT `+eventColumns+` FROM workflow_events WHERE workflow_run_id=? AND id < ? ORDER BY id DESC LIMIT ?`, runID, before, limit+1)
		hasMoreBefore = len(raw) > limit
		if len(raw) > limit {
			raw = raw[:limit]
		}
		items = reverseRows(raw)
	} else if latest {
		raw := qAll(core.DB(), `SELECT `+eventColumns+` FROM workflow_events WHERE workflow_run_id=? ORDER BY id DESC LIMIT ?`, runID, limit+1)
		hasMoreBefore = len(raw) > limit
		if len(raw) > limit {
			raw = raw[:limit]
		}
		items = reverseRows(raw)
	} else {
		items = qAll(core.DB(), `SELECT `+eventColumns+` FROM workflow_events WHERE workflow_run_id=? AND id > ? ORDER BY id LIMIT ?`, runID, since, limit)
	}
	serialized := make([]map[string]any, 0, len(items))
	for _, m := range items {
		serialized = append(serialized, serializeEvent(m))
	}
	cursor := since
	beforeValue := before
	if len(serialized) > 0 {
		cursor = rowInt(serialized[0]["id"])
		beforeValue = rowInt(serialized[0]["id"])
		for _, item := range serialized {
			id := rowInt(item["id"])
			if id > cursor {
				cursor = id
			}
			if id < beforeValue {
				beforeValue = id
			}
		}
	}
	return map[string]any{
		"items":           serialized,
		"cursor":          cursor,
		"before":          beforeValue,
		"has_more_before": hasMoreBefore,
	}
}
