package workflows

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
)

type querier interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
}

var dbWriteMu sync.Mutex

// withTx runs fn inside a write transaction serialized through a process mutex.
func withTx(fn func(tx *sql.Tx)) error {
	dbWriteMu.Lock()
	defer dbWriteMu.Unlock()
	tx, err := core.DB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	fn(tx)
	return tx.Commit()
}

func qAll(q querier, query string, args ...any) []map[string]any {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil
	}
	res, err := core.ScanAll(rows)
	if err != nil {
		return nil
	}
	return res
}

func qOne(q querier, query string, args ...any) map[string]any {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	if !rows.Next() {
		return nil
	}
	row, err := core.ScanRow(rows)
	if err != nil {
		return nil
	}
	return row
}

func qExec(q querier, query string, args ...any) {
	_, _ = q.Exec(query, args...)
}

func rowBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return core.ToInt(v, 0) != 0
}

func rowStr(v any) string {
	if v == nil {
		return ""
	}
	return core.Str(v)
}

func rowInt(v any) int {
	if v == nil {
		return 0
	}
	return core.ToInt(v, 0)
}

// nullTime takes an any (nil/string/time.Time) and returns nil or the db string.
func nullTime(v any) any {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case string:
		if t == "" {
			return nil
		}
		return t
	case time.Time:
		if t.IsZero() {
			return nil
		}
		return core.FormatDBTime(t)
	}
	return v
}

func randomHex(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n)
	}
	return hex.EncodeToString(b)[:n]
}

func newRunID() string {
	return fmt.Sprintf("wf_%d_%s", time.Now().UnixMilli(), randomHex(8))
}

func newBatchID() string {
	return fmt.Sprintf("wfb_%d_%s", time.Now().UnixMilli(), randomHex(8))
}

// ---------------- definitions ----------------

const definitionColumns = `id, "key", version, name, description, enabled, definition_json, created_at, updated_at`

type definitionRow struct {
	ID             int
	Key            string
	Version        int
	Name           string
	Description    string
	Enabled        bool
	DefinitionJSON string
	CreatedAt      any
	UpdatedAt      any
}

func definitionFromMap(m map[string]any) *definitionRow {
	if m == nil {
		return nil
	}
	return &definitionRow{
		ID:             rowInt(m["id"]),
		Key:            rowStr(m["key"]),
		Version:        rowInt(m["version"]),
		Name:           rowStr(m["name"]),
		Description:    rowStr(m["description"]),
		Enabled:        rowBool(m["enabled"]),
		DefinitionJSON: rowStr(m["definition_json"]),
		CreatedAt:      m["created_at"],
		UpdatedAt:      m["updated_at"],
	}
}

func (d *definitionRow) definition() map[string]any {
	return loadJSON(d.DefinitionJSON)
}

func (d *definitionRow) versionOrOne() int {
	if d.Version <= 0 {
		return 1
	}
	return d.Version
}

func (d *definitionRow) serialized() map[string]any {
	return map[string]any{
		"id":          d.ID,
		"key":         d.Key,
		"version":     d.Version,
		"name":        d.Name,
		"description": d.Description,
		"enabled":     d.Enabled,
		"definition":  d.definition(),
		"created_at":  core.SerializeTime(d.CreatedAt),
		"updated_at":  core.SerializeTime(d.UpdatedAt),
	}
}

func getDefinitionByID(q querier, id int) *definitionRow {
	return definitionFromMap(qOne(q, `SELECT `+definitionColumns+` FROM workflow_definitions WHERE id=?`, id))
}

func findDefinitionRow(q querier, key string, version int, requireEnabled bool) *definitionRow {
	query := `SELECT ` + definitionColumns + ` FROM workflow_definitions WHERE "key"=?`
	args := []any{key}
	if requireEnabled {
		query += ` AND enabled=1`
	}
	if version > 0 {
		query += ` AND version=?`
		args = append(args, version)
	} else {
		query += ` ORDER BY version DESC LIMIT 1`
	}
	return definitionFromMap(qOne(q, query, args...))
}

func insertDefinition(q querier, d *definitionRow) {
	now := core.NowDB()
	if d.CreatedAt == nil || d.CreatedAt == "" {
		d.CreatedAt = now
	}
	if d.UpdatedAt == nil || d.UpdatedAt == "" {
		d.UpdatedAt = now
	}
	res, err := q.Exec(`INSERT INTO workflow_definitions("key", version, name, description, enabled, definition_json, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?)`,
		d.Key, d.Version, d.Name, d.Description, boolToInt(d.Enabled), d.DefinitionJSON, nullTime(d.CreatedAt), nullTime(d.UpdatedAt))
	if err == nil {
		if id, e := res.LastInsertId(); e == nil {
			d.ID = int(id)
		}
	}
}

func updateDefinition(q querier, d *definitionRow) {
	qExec(q, `UPDATE workflow_definitions SET name=?, description=?, enabled=?, definition_json=?, updated_at=? WHERE id=?`,
		d.Name, d.Description, boolToInt(d.Enabled), d.DefinitionJSON, nullTime(d.UpdatedAt), d.ID)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------- runs ----------------

const runColumns = `id, batch_id, batch_item_index, definition_key, definition_version, name, status, input_json, context_json, output_json, definition_json, metadata_json, current_step_id, error, cancellation_requested_at, started_at, finished_at, created_at, updated_at`

type runRow struct {
	ID                      string
	BatchID                 string
	BatchItemIndex          int
	DefinitionKey           string
	DefinitionVersion       int
	Name                    string
	Status                  string
	InputJSON               string
	ContextJSON             string
	OutputJSON              string
	DefinitionJSON          string
	MetadataJSON            string
	CurrentStepID           string
	Error                   string
	CancellationRequestedAt any
	StartedAt               any
	FinishedAt              any
	CreatedAt               any
	UpdatedAt               any
}

func runFromMap(m map[string]any) *runRow {
	if m == nil {
		return nil
	}
	return &runRow{
		ID:                      rowStr(m["id"]),
		BatchID:                 rowStr(m["batch_id"]),
		BatchItemIndex:          rowInt(m["batch_item_index"]),
		DefinitionKey:           rowStr(m["definition_key"]),
		DefinitionVersion:       rowInt(m["definition_version"]),
		Name:                    rowStr(m["name"]),
		Status:                  rowStr(m["status"]),
		InputJSON:               rowStr(m["input_json"]),
		ContextJSON:             rowStr(m["context_json"]),
		OutputJSON:              rowStr(m["output_json"]),
		DefinitionJSON:          rowStr(m["definition_json"]),
		MetadataJSON:            rowStr(m["metadata_json"]),
		CurrentStepID:           rowStr(m["current_step_id"]),
		Error:                   rowStr(m["error"]),
		CancellationRequestedAt: m["cancellation_requested_at"],
		StartedAt:               m["started_at"],
		FinishedAt:              m["finished_at"],
		CreatedAt:               m["created_at"],
		UpdatedAt:               m["updated_at"],
	}
}

func (r *runRow) input() map[string]any    { return loadJSON(r.InputJSON) }
func (r *runRow) metadata() map[string]any { return loadJSON(r.MetadataJSON) }
func (r *runRow) context() map[string]any  { return loadJSON(r.ContextJSON) }
func (r *runRow) output() map[string]any   { return loadJSON(r.OutputJSON) }
func (r *runRow) definition() map[string]any {
	return loadJSON(r.DefinitionJSON)
}

func (r *runRow) versionOrOne() int {
	if r.DefinitionVersion <= 0 {
		return 1
	}
	return r.DefinitionVersion
}

func getRunRow(q querier, runID string) *runRow {
	return runFromMap(qOne(q, `SELECT `+runColumns+` FROM workflow_runs WHERE id=?`, runID))
}

func insertRun(q querier, r *runRow) {
	qExec(q, `INSERT INTO workflow_runs(id, batch_id, batch_item_index, definition_key, definition_version, name, status, input_json, context_json, output_json, definition_json, metadata_json, current_step_id, error, cancellation_requested_at, started_at, finished_at, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.BatchID, r.BatchItemIndex, r.DefinitionKey, r.DefinitionVersion, r.Name, r.Status,
		r.InputJSON, r.ContextJSON, r.OutputJSON, r.DefinitionJSON, r.MetadataJSON, r.CurrentStepID, r.Error,
		nullTime(r.CancellationRequestedAt), nullTime(r.StartedAt), nullTime(r.FinishedAt), nullTime(r.CreatedAt), nullTime(r.UpdatedAt))
}

func updateRun(q querier, r *runRow) {
	qExec(q, `UPDATE workflow_runs SET batch_id=?, batch_item_index=?, definition_key=?, definition_version=?, name=?, status=?, input_json=?, context_json=?, output_json=?, definition_json=?, metadata_json=?, current_step_id=?, error=?, cancellation_requested_at=?, started_at=?, finished_at=?, updated_at=? WHERE id=?`,
		r.BatchID, r.BatchItemIndex, r.DefinitionKey, r.DefinitionVersion, r.Name, r.Status,
		r.InputJSON, r.ContextJSON, r.OutputJSON, r.DefinitionJSON, r.MetadataJSON, r.CurrentStepID, r.Error,
		nullTime(r.CancellationRequestedAt), nullTime(r.StartedAt), nullTime(r.FinishedAt), r.UpdatedAt, r.ID)
}

func (r *runRow) serialized(steps []*stepRow, includeDefinition bool) map[string]any {
	data := map[string]any{
		"id":                        r.ID,
		"batch_id":                  r.BatchID,
		"batch_item_index":          r.BatchItemIndex,
		"definition_key":            r.DefinitionKey,
		"definition_version":        r.versionOrOne(),
		"name":                      r.Name,
		"status":                    r.Status,
		"terminal":                  runTerminal[r.Status],
		"input":                     r.input(),
		"metadata":                  r.metadata(),
		"context":                   r.context(),
		"output":                    r.output(),
		"current_step_id":           r.CurrentStepID,
		"error":                     r.Error,
		"cancellation_requested_at": core.SerializeTime(nullTime(r.CancellationRequestedAt)),
		"started_at":                core.SerializeTime(nullTime(r.StartedAt)),
		"finished_at":               core.SerializeTime(nullTime(r.FinishedAt)),
		"created_at":                core.SerializeTime(r.CreatedAt),
		"updated_at":                core.SerializeTime(r.UpdatedAt),
	}
	if includeDefinition {
		data["definition"] = r.definition()
	}
	if steps != nil {
		items := make([]map[string]any, 0, len(steps))
		for _, s := range steps {
			items = append(items, s.serialized())
		}
		data["steps"] = items
	}
	return data
}

// ---------------- steps ----------------

const stepColumns = `id, workflow_run_id, step_id, name, adapter_key, status, attempt, max_attempts, input_json, output_json, error_json, external_ref, idempotency_key, next_run_at, timeout_at, started_at, finished_at, created_at, updated_at`

type stepRow struct {
	ID             string
	WorkflowRunID  string
	StepID         string
	Name           string
	AdapterKey     string
	Status         string
	Attempt        int
	MaxAttempts    int
	InputJSON      string
	OutputJSON     string
	ErrorJSON      string
	ExternalRef    string
	IdempotencyKey string
	NextRunAt      any
	TimeoutAt      any
	StartedAt      any
	FinishedAt     any
	CreatedAt      any
	UpdatedAt      any
}

func stepFromMap(m map[string]any) *stepRow {
	if m == nil {
		return nil
	}
	return &stepRow{
		ID:             rowStr(m["id"]),
		WorkflowRunID:  rowStr(m["workflow_run_id"]),
		StepID:         rowStr(m["step_id"]),
		Name:           rowStr(m["name"]),
		AdapterKey:     rowStr(m["adapter_key"]),
		Status:         rowStr(m["status"]),
		Attempt:        rowInt(m["attempt"]),
		MaxAttempts:    rowInt(m["max_attempts"]),
		InputJSON:      rowStr(m["input_json"]),
		OutputJSON:     rowStr(m["output_json"]),
		ErrorJSON:      rowStr(m["error_json"]),
		ExternalRef:    rowStr(m["external_ref"]),
		IdempotencyKey: rowStr(m["idempotency_key"]),
		NextRunAt:      m["next_run_at"],
		TimeoutAt:      m["timeout_at"],
		StartedAt:      m["started_at"],
		FinishedAt:     m["finished_at"],
		CreatedAt:      m["created_at"],
		UpdatedAt:      m["updated_at"],
	}
}

func (s *stepRow) input() map[string]any  { return loadJSON(s.InputJSON) }
func (s *stepRow) output() map[string]any { return loadJSON(s.OutputJSON) }
func (s *stepRow) errInfo() map[string]any {
	return loadJSON(s.ErrorJSON)
}

func (s *stepRow) maxAttemptsOrOne() int {
	if s.MaxAttempts <= 0 {
		return 1
	}
	return s.MaxAttempts
}

func (s *stepRow) serialized() map[string]any {
	duration := 0
	if pyTruthy(s.StartedAt) {
		duration = durationFromStep(s)
	}
	return map[string]any{
		"id":               s.ID,
		"workflow_run_id":  s.WorkflowRunID,
		"step_id":          s.StepID,
		"name":             s.Name,
		"adapter_key":      s.AdapterKey,
		"status":           s.Status,
		"attempt":          s.Attempt,
		"max_attempts":     s.maxAttemptsOrOne(),
		"input":            s.input(),
		"output":           s.output(),
		"error":            s.errInfo(),
		"external_ref":     s.ExternalRef,
		"idempotency_key":  s.IdempotencyKey,
		"next_run_at":      core.SerializeTime(nullTime(s.NextRunAt)),
		"timeout_at":       core.SerializeTime(nullTime(s.TimeoutAt)),
		"started_at":       core.SerializeTime(nullTime(s.StartedAt)),
		"finished_at":      core.SerializeTime(nullTime(s.FinishedAt)),
		"duration_seconds": duration,
		"created_at":       core.SerializeTime(s.CreatedAt),
		"updated_at":       core.SerializeTime(nullTime(s.UpdatedAt)),
	}
}

func stepsForRun(q querier, runID string) []*stepRow {
	rows := qAll(q, `SELECT `+stepColumns+` FROM workflow_step_runs WHERE workflow_run_id=? ORDER BY rowid`, runID)
	out := make([]*stepRow, 0, len(rows))
	for _, m := range rows {
		out = append(out, stepFromMap(m))
	}
	return out
}

func getStepRow(q querier, runID, stepID string) *stepRow {
	return stepFromMap(qOne(q, `SELECT `+stepColumns+` FROM workflow_step_runs WHERE workflow_run_id=? AND step_id=?`, runID, stepID))
}

func insertStep(q querier, s *stepRow) {
	qExec(q, `INSERT INTO workflow_step_runs(id, workflow_run_id, step_id, name, adapter_key, status, attempt, max_attempts, input_json, output_json, error_json, external_ref, idempotency_key, next_run_at, timeout_at, started_at, finished_at, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		s.ID, s.WorkflowRunID, s.StepID, s.Name, s.AdapterKey, s.Status, s.Attempt, s.MaxAttempts,
		s.InputJSON, s.OutputJSON, s.ErrorJSON, s.ExternalRef, s.IdempotencyKey,
		nullTime(s.NextRunAt), nullTime(s.TimeoutAt), nullTime(s.StartedAt), nullTime(s.FinishedAt), nullTime(s.CreatedAt), nullTime(s.UpdatedAt))
}

func updateStep(q querier, s *stepRow) {
	qExec(q, `UPDATE workflow_step_runs SET name=?, adapter_key=?, status=?, attempt=?, max_attempts=?, input_json=?, output_json=?, error_json=?, external_ref=?, idempotency_key=?, next_run_at=?, timeout_at=?, started_at=?, finished_at=?, updated_at=? WHERE id=?`,
		s.Name, s.AdapterKey, s.Status, s.Attempt, s.MaxAttempts, s.InputJSON, s.OutputJSON, s.ErrorJSON,
		s.ExternalRef, s.IdempotencyKey, nullTime(s.NextRunAt), nullTime(s.TimeoutAt), nullTime(s.StartedAt), nullTime(s.FinishedAt), nullTime(s.UpdatedAt), s.ID)
}

// ---------------- batches ----------------

const batchColumns = `id, definition_key, definition_version, name, status, total, concurrency, input_json, created_at, updated_at`

type batchRow struct {
	ID                string
	DefinitionKey     string
	DefinitionVersion int
	Name              string
	Status            string
	Total             int
	Concurrency       int
	InputJSON         string
	CreatedAt         any
	UpdatedAt         any
}

func batchFromMap(m map[string]any) *batchRow {
	if m == nil {
		return nil
	}
	return &batchRow{
		ID:                rowStr(m["id"]),
		DefinitionKey:     rowStr(m["definition_key"]),
		DefinitionVersion: rowInt(m["definition_version"]),
		Name:              rowStr(m["name"]),
		Status:            rowStr(m["status"]),
		Total:             rowInt(m["total"]),
		Concurrency:       rowInt(m["concurrency"]),
		InputJSON:         rowStr(m["input_json"]),
		CreatedAt:         m["created_at"],
		UpdatedAt:         m["updated_at"],
	}
}

func (b *batchRow) input() map[string]any { return loadJSON(b.InputJSON) }

func (b *batchRow) versionOrOne() int {
	if b.DefinitionVersion <= 0 {
		return 1
	}
	return b.DefinitionVersion
}

func (b *batchRow) concurrencyOrOne() int {
	if b.Concurrency <= 0 {
		return 1
	}
	return b.Concurrency
}

func getBatchRow(q querier, batchID string) *batchRow {
	return batchFromMap(qOne(q, `SELECT `+batchColumns+` FROM workflow_batches WHERE id=?`, batchID))
}

func insertBatch(q querier, b *batchRow) {
	qExec(q, `INSERT INTO workflow_batches(id, definition_key, definition_version, name, status, total, concurrency, input_json, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		b.ID, b.DefinitionKey, b.DefinitionVersion, b.Name, b.Status, b.Total, b.Concurrency, b.InputJSON,
		nullTime(b.CreatedAt), nullTime(b.UpdatedAt))
}

func updateBatch(q querier, b *batchRow) {
	qExec(q, `UPDATE workflow_batches SET definition_key=?, definition_version=?, name=?, status=?, total=?, concurrency=?, input_json=?, updated_at=? WHERE id=?`,
		b.DefinitionKey, b.DefinitionVersion, b.Name, b.Status, b.Total, b.Concurrency, b.InputJSON, nullTime(b.UpdatedAt), b.ID)
}

func runsForBatch(q querier, batchID string, ordered bool) []*runRow {
	query := `SELECT ` + runColumns + ` FROM workflow_runs WHERE batch_id=?`
	if ordered {
		query += ` ORDER BY batch_item_index, created_at`
	} else {
		query += ` ORDER BY rowid`
	}
	rows := qAll(q, query, batchID)
	out := make([]*runRow, 0, len(rows))
	for _, m := range rows {
		out = append(out, runFromMap(m))
	}
	return out
}

func serializeBatch(q querier, b *batchRow, includeRuns bool) map[string]any {
	runs := runsForBatch(q, b.ID, true)
	counts := statusCounts(runs)
	status := batchStatusFromCounts(counts)
	if b.Status == RunPaused && !runTerminal[status] {
		status = RunPaused
	}
	total := b.Total
	if total == 0 {
		total = counts["total"]
	}
	var runsOut any
	if includeRuns {
		items := make([]map[string]any, 0, len(runs))
		for _, run := range runs {
			items = append(items, run.serialized(nil, false))
		}
		runsOut = items
	}
	return map[string]any{
		"id":                 b.ID,
		"definition_key":     b.DefinitionKey,
		"definition_version": b.versionOrOne(),
		"name":               b.Name,
		"status":             status,
		"terminal":           runTerminal[status],
		"total":              total,
		"concurrency":        b.concurrencyOrOne(),
		"input":              b.input(),
		"summary":            counts,
		"observability":      batchObservability(runs, nil),
		"created_at":         core.SerializeTime(b.CreatedAt),
		"updated_at":         core.SerializeTime(b.UpdatedAt),
		"runs":               runsOut,
	}
}

// ---------------- events ----------------

func appendEvent(q querier, runID, message, stepID, eventType, level string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	now := core.NowDB()
	qExec(q, `INSERT INTO workflow_events(workflow_run_id, step_id, type, level, message, detail_json, created_at) VALUES(?,?,?,?,?,?,?)`,
		runID, stepID, eventType, level, message, dumpJSON(detail), now)
}

func serializeEvent(m map[string]any) map[string]any {
	created := m["created_at"]
	message := rowStr(m["message"])
	stepID := rowStr(m["step_id"])
	stepPart := ""
	if stepID != "" {
		stepPart = "[" + stepID + "]"
	}
	line := fmt.Sprintf("[%s]%s %s", formatLocalClock(created), stepPart, message)
	return map[string]any{
		"id":              rowInt(m["id"]),
		"workflow_run_id": rowStr(m["workflow_run_id"]),
		"step_id":         stepID,
		"type":            rowStr(m["type"]),
		"level":           rowStr(m["level"]),
		"message":         message,
		"line":            line,
		"detail":          loadJSON(rowStr(m["detail_json"])),
		"created_at":      core.SerializeTime(created),
	}
}
