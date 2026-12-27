package kakaopipe

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

// Pipeline mirrors core.db.KakaoPipelineModel.
type Pipeline struct {
	ID            int
	AccountID     int
	State         string
	PaymentMethod string

	SupplierSettingID           sql.NullInt64
	SupplierName                string
	SupplierBaseURL             string
	SupplierCDKKey              string
	SupplierOrderID             string
	SupplierCustomerToken       string
	SupplierPollURL             string
	SupplierStatus              string
	SupplierResponseJSON        string
	SupplierProcessingStartedAt sql.NullString
	SupplierDeadlineAt          sql.NullString

	PaymentURL string

	ScannerSettingID             sql.NullInt64
	ScannerDriver                string
	ScannerName                  string
	ScannerBaseURL               string
	ScannerCDKKey                string
	ScannerOrderID               string
	ScannerCustomerToken         string
	ScannerPollURL               string
	ScannerStatus                string
	ScannerResponseJSON          string
	ScanURL                      string
	ScanExpiresAt                string
	ScannerSubmitAttempts        int
	ScannerCompensationAttempted bool
	ScannerPollFailures          int
	ScannerRecoveryReason        string
	ScannerRecoveryCheckCount    int
	ScannerRecoveryStartedAt     sql.NullString
	ScannerRecoveryNextCheckAt   sql.NullString
	ScannerRecoveryDeadlineAt    sql.NullString
	ScannerProcessingStartedAt   sql.NullString
	ScannerDeadlineAt            sql.NullString

	PlusStatus          string
	FinalResult         string
	CompletionSource    string
	PlusCheckCount      int
	PlusCheckStartedAt  sql.NullString
	PlusNextCheckAt     sql.NullString
	PlusCheckDeadlineAt sql.NullString
	PlusCheckPausedAt   sql.NullString

	CodexPostActionArmed       bool
	CodexTaskID                string
	CodexAttemptCount          int
	CodexInterruptedRetryCount int
	CodexSkippedAt             sql.NullString
	CodexEnqueueError          string
	CodexPushTaskID            string
	CodexPushAttemptCount      int
	CodexPushSkipReason        string
	CodexPushEnqueueError      string
	CodexPostActionDoneAt      sql.NullString

	LastErrorCode    string
	LastErrorMessage string
	EventsJSON       string

	CreatedAt          string
	UpdatedAt          string
	CompletedAt        sql.NullString
	ArchivedAt         sql.NullString
	ArchiveReason      string
	ArchiveDisposition string
	PurgedAt           sql.NullString
}

const pipelineColumns = `id, account_id, state, payment_method,
	supplier_setting_id, supplier_name, supplier_base_url, supplier_cdk_key, supplier_order_id,
	supplier_customer_token, supplier_poll_url, supplier_status, supplier_response_json,
	supplier_processing_started_at, supplier_deadline_at, payment_url,
	scanner_setting_id, scanner_driver, scanner_name, scanner_base_url, scanner_cdk_key,
	scanner_order_id, scanner_customer_token, scanner_poll_url, scanner_status, scanner_response_json,
	scan_url, scan_expires_at, scanner_submit_attempts, scanner_compensation_attempted,
	scanner_poll_failures, scanner_recovery_reason, scanner_recovery_check_count,
	scanner_recovery_started_at, scanner_recovery_next_check_at, scanner_recovery_deadline_at,
	scanner_processing_started_at, scanner_deadline_at,
	plus_status, final_result, completion_source, plus_check_count,
	plus_check_started_at, plus_next_check_at, plus_check_deadline_at, plus_check_paused_at,
	codex_post_action_armed, codex_task_id, codex_attempt_count, codex_interrupted_retry_count,
	codex_skipped_at, codex_enqueue_error, codex_push_task_id, codex_push_attempt_count,
	codex_push_skip_reason, codex_push_enqueue_error, codex_post_action_done_at,
	last_error_code, last_error_message, events_json, created_at, updated_at,
	completed_at, archived_at, archive_reason, archive_disposition, purged_at`

func rowValueString(v any) string {
	switch value := v.(type) {
	case time.Time:
		return dbTimeString(value)
	case []byte:
		return string(value)
	}
	return core.Str(v)
}

func rowNullStr(row map[string]any, key string) sql.NullString {
	v, ok := row[key]
	if !ok || v == nil {
		return sql.NullString{}
	}
	if t, isTime := v.(time.Time); isTime {
		return nullDBTime(t)
	}
	return sql.NullString{String: rowValueString(v), Valid: true}
}

func rowStr(row map[string]any, key string) string {
	v, ok := row[key]
	if !ok || v == nil {
		return ""
	}
	return rowValueString(v)
}

func rowInt(row map[string]any, key string) int {
	v, ok := row[key]
	if !ok || v == nil {
		return 0
	}
	return pyInt(v)
}

func rowBool(row map[string]any, key string) bool {
	v, ok := row[key]
	if !ok || v == nil {
		return false
	}
	return pyTruthy(v)
}

func rowNullInt(row map[string]any, key string) sql.NullInt64 {
	v, ok := row[key]
	if !ok || v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(pyInt(v)), Valid: true}
}

func pipelineFromRow(row map[string]any) *Pipeline {
	return &Pipeline{
		ID:            rowInt(row, "id"),
		AccountID:     rowInt(row, "account_id"),
		State:         rowStr(row, "state"),
		PaymentMethod: rowStr(row, "payment_method"),

		SupplierSettingID:           rowNullInt(row, "supplier_setting_id"),
		SupplierName:                rowStr(row, "supplier_name"),
		SupplierBaseURL:             rowStr(row, "supplier_base_url"),
		SupplierCDKKey:              rowStr(row, "supplier_cdk_key"),
		SupplierOrderID:             rowStr(row, "supplier_order_id"),
		SupplierCustomerToken:       rowStr(row, "supplier_customer_token"),
		SupplierPollURL:             rowStr(row, "supplier_poll_url"),
		SupplierStatus:              rowStr(row, "supplier_status"),
		SupplierResponseJSON:        rowStr(row, "supplier_response_json"),
		SupplierProcessingStartedAt: rowNullStr(row, "supplier_processing_started_at"),
		SupplierDeadlineAt:          rowNullStr(row, "supplier_deadline_at"),

		PaymentURL: rowStr(row, "payment_url"),

		ScannerSettingID:             rowNullInt(row, "scanner_setting_id"),
		ScannerDriver:                rowStr(row, "scanner_driver"),
		ScannerName:                  rowStr(row, "scanner_name"),
		ScannerBaseURL:               rowStr(row, "scanner_base_url"),
		ScannerCDKKey:                rowStr(row, "scanner_cdk_key"),
		ScannerOrderID:               rowStr(row, "scanner_order_id"),
		ScannerCustomerToken:         rowStr(row, "scanner_customer_token"),
		ScannerPollURL:               rowStr(row, "scanner_poll_url"),
		ScannerStatus:                rowStr(row, "scanner_status"),
		ScannerResponseJSON:          rowStr(row, "scanner_response_json"),
		ScanURL:                      rowStr(row, "scan_url"),
		ScanExpiresAt:                rowStr(row, "scan_expires_at"),
		ScannerSubmitAttempts:        rowInt(row, "scanner_submit_attempts"),
		ScannerCompensationAttempted: rowBool(row, "scanner_compensation_attempted"),
		ScannerPollFailures:          rowInt(row, "scanner_poll_failures"),
		ScannerRecoveryReason:        rowStr(row, "scanner_recovery_reason"),
		ScannerRecoveryCheckCount:    rowInt(row, "scanner_recovery_check_count"),
		ScannerRecoveryStartedAt:     rowNullStr(row, "scanner_recovery_started_at"),
		ScannerRecoveryNextCheckAt:   rowNullStr(row, "scanner_recovery_next_check_at"),
		ScannerRecoveryDeadlineAt:    rowNullStr(row, "scanner_recovery_deadline_at"),
		ScannerProcessingStartedAt:   rowNullStr(row, "scanner_processing_started_at"),
		ScannerDeadlineAt:            rowNullStr(row, "scanner_deadline_at"),

		PlusStatus:          rowStr(row, "plus_status"),
		FinalResult:         rowStr(row, "final_result"),
		CompletionSource:    rowStr(row, "completion_source"),
		PlusCheckCount:      rowInt(row, "plus_check_count"),
		PlusCheckStartedAt:  rowNullStr(row, "plus_check_started_at"),
		PlusNextCheckAt:     rowNullStr(row, "plus_next_check_at"),
		PlusCheckDeadlineAt: rowNullStr(row, "plus_check_deadline_at"),
		PlusCheckPausedAt:   rowNullStr(row, "plus_check_paused_at"),

		CodexPostActionArmed:       rowBool(row, "codex_post_action_armed"),
		CodexTaskID:                rowStr(row, "codex_task_id"),
		CodexAttemptCount:          rowInt(row, "codex_attempt_count"),
		CodexInterruptedRetryCount: rowInt(row, "codex_interrupted_retry_count"),
		CodexSkippedAt:             rowNullStr(row, "codex_skipped_at"),
		CodexEnqueueError:          rowStr(row, "codex_enqueue_error"),
		CodexPushTaskID:            rowStr(row, "codex_push_task_id"),
		CodexPushAttemptCount:      rowInt(row, "codex_push_attempt_count"),
		CodexPushSkipReason:        rowStr(row, "codex_push_skip_reason"),
		CodexPushEnqueueError:      rowStr(row, "codex_push_enqueue_error"),
		CodexPostActionDoneAt:      rowNullStr(row, "codex_post_action_done_at"),

		LastErrorCode:    rowStr(row, "last_error_code"),
		LastErrorMessage: rowStr(row, "last_error_message"),
		EventsJSON:       rowStr(row, "events_json"),

		CreatedAt:          rowStr(row, "created_at"),
		UpdatedAt:          rowStr(row, "updated_at"),
		CompletedAt:        rowNullStr(row, "completed_at"),
		ArchivedAt:         rowNullStr(row, "archived_at"),
		ArchiveReason:      rowStr(row, "archive_reason"),
		ArchiveDisposition: rowStr(row, "archive_disposition"),
		PurgedAt:           rowNullStr(row, "purged_at"),
	}
}

func newPipeline(accountID int) *Pipeline {
	now := dbTimeString(nowUTC())
	return &Pipeline{
		AccountID:            accountID,
		State:                "idle",
		PaymentMethod:        "kakao_pay",
		SupplierResponseJSON: "{}",
		ScannerDriver:        "customer_api",
		ScannerResponseJSON:  "{}",
		EventsJSON:           "[]",
		CreatedAt:            now,
		UpdatedAt:            now,
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (p *Pipeline) columnValues() ([]string, []any) {
	var settingID any
	if p.SupplierSettingID.Valid {
		settingID = p.SupplierSettingID.Int64
	}
	var scannerSettingID any
	if p.ScannerSettingID.Valid {
		scannerSettingID = p.ScannerSettingID.Int64
	}
	nullable := func(ns sql.NullString) any {
		if !ns.Valid {
			return nil
		}
		return ns.String
	}
	cols := []string{
		"id", "account_id", "state", "payment_method",
		"supplier_setting_id", "supplier_name", "supplier_base_url", "supplier_cdk_key", "supplier_order_id",
		"supplier_customer_token", "supplier_poll_url", "supplier_status", "supplier_response_json",
		"supplier_processing_started_at", "supplier_deadline_at", "payment_url",
		"scanner_setting_id", "scanner_driver", "scanner_name", "scanner_base_url", "scanner_cdk_key",
		"scanner_order_id", "scanner_customer_token", "scanner_poll_url", "scanner_status", "scanner_response_json",
		"scan_url", "scan_expires_at", "scanner_submit_attempts", "scanner_compensation_attempted",
		"scanner_poll_failures", "scanner_recovery_reason", "scanner_recovery_check_count",
		"scanner_recovery_started_at", "scanner_recovery_next_check_at", "scanner_recovery_deadline_at",
		"scanner_processing_started_at", "scanner_deadline_at",
		"plus_status", "final_result", "completion_source", "plus_check_count",
		"plus_check_started_at", "plus_next_check_at", "plus_check_deadline_at", "plus_check_paused_at",
		"codex_post_action_armed", "codex_task_id", "codex_attempt_count", "codex_interrupted_retry_count",
		"codex_skipped_at", "codex_enqueue_error", "codex_push_task_id", "codex_push_attempt_count",
		"codex_push_skip_reason", "codex_push_enqueue_error", "codex_post_action_done_at",
		"last_error_code", "last_error_message", "events_json", "created_at", "updated_at",
		"completed_at", "archived_at", "archive_reason", "archive_disposition", "purged_at",
	}
	vals := []any{
		p.ID, p.AccountID, p.State, p.PaymentMethod,
		settingID, p.SupplierName, p.SupplierBaseURL, p.SupplierCDKKey, p.SupplierOrderID,
		p.SupplierCustomerToken, p.SupplierPollURL, p.SupplierStatus, p.SupplierResponseJSON,
		nullable(p.SupplierProcessingStartedAt), nullable(p.SupplierDeadlineAt), p.PaymentURL,
		scannerSettingID, p.ScannerDriver, p.ScannerName, p.ScannerBaseURL, p.ScannerCDKKey,
		p.ScannerOrderID, p.ScannerCustomerToken, p.ScannerPollURL, p.ScannerStatus, p.ScannerResponseJSON,
		p.ScanURL, p.ScanExpiresAt, p.ScannerSubmitAttempts, boolInt(p.ScannerCompensationAttempted),
		p.ScannerPollFailures, p.ScannerRecoveryReason, p.ScannerRecoveryCheckCount,
		nullable(p.ScannerRecoveryStartedAt), nullable(p.ScannerRecoveryNextCheckAt), nullable(p.ScannerRecoveryDeadlineAt),
		nullable(p.ScannerProcessingStartedAt), nullable(p.ScannerDeadlineAt),
		p.PlusStatus, p.FinalResult, p.CompletionSource, p.PlusCheckCount,
		nullable(p.PlusCheckStartedAt), nullable(p.PlusNextCheckAt), nullable(p.PlusCheckDeadlineAt), nullable(p.PlusCheckPausedAt),
		boolInt(p.CodexPostActionArmed), p.CodexTaskID, p.CodexAttemptCount, p.CodexInterruptedRetryCount,
		nullable(p.CodexSkippedAt), p.CodexEnqueueError, p.CodexPushTaskID, p.CodexPushAttemptCount,
		p.CodexPushSkipReason, p.CodexPushEnqueueError, nullable(p.CodexPostActionDoneAt),
		p.LastErrorCode, p.LastErrorMessage, p.EventsJSON, p.CreatedAt, p.UpdatedAt,
		nullable(p.CompletedAt), nullable(p.ArchivedAt), p.ArchiveReason, p.ArchiveDisposition, nullable(p.PurgedAt),
	}
	return cols, vals
}

// Save inserts or updates the pipeline row.
func (p *Pipeline) Save() error {
	if p.ID <= 0 {
		if p.CreatedAt == "" {
			p.CreatedAt = dbTimeString(nowUTC())
		}
		if p.UpdatedAt == "" {
			p.UpdatedAt = p.CreatedAt
		}
		cols, vals := p.columnValues()
		insertCols := make([]string, 0, len(cols))
		insertVals := make([]any, 0, len(cols))
		placeholders := make([]string, 0, len(cols))
		for i, col := range cols {
			if col == "id" {
				continue
			}
			insertCols = append(insertCols, col)
			insertVals = append(insertVals, vals[i])
			placeholders = append(placeholders, "?")
		}
		query := fmt.Sprintf("INSERT INTO kakao_pipelines(%s) VALUES(%s)", strings.Join(insertCols, ","), strings.Join(placeholders, ","))
		res, err := core.DB().Exec(query, insertVals...)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		p.ID = int(id)
		return nil
	}
	cols, vals := p.columnValues()
	setParts := make([]string, 0, len(cols))
	args := make([]any, 0, len(cols))
	for i, col := range cols {
		if col == "id" || col == "account_id" || col == "created_at" {
			continue
		}
		setParts = append(setParts, col+"=?")
		args = append(args, vals[i])
	}
	args = append(args, p.ID)
	_, err := core.DB().Exec("UPDATE kakao_pipelines SET "+strings.Join(setParts, ",")+" WHERE id=?", args...)
	return err
}

func loadPipelineByAccount(accountID int) *Pipeline {
	row, err := core.QueryOne("SELECT "+pipelineColumns+" FROM kakao_pipelines WHERE account_id=?", accountID)
	if err != nil || row == nil {
		return nil
	}
	return pipelineFromRow(row)
}

// loadPipeline mirrors KakaoPipelineService._pipeline_for_account.
func loadPipeline(accountID int, create bool, allowArchived bool) (*Pipeline, error) {
	model := loadPipelineByAccount(accountID)
	if model != nil && isValidNullString(model.ArchivedAt) && !allowArchived {
		return nil, fmt.Errorf("Kakao 流水线已归档，请先恢复后再操作")
	}
	if model == nil && create {
		model = newPipeline(accountID)
	}
	return model, nil
}

func (p *Pipeline) supplierResponse() map[string]any {
	return core.ParseJSONObject(p.SupplierResponseJSON)
}

func (p *Pipeline) scannerResponse() map[string]any {
	return core.ParseJSONObject(p.ScannerResponseJSON)
}

func (p *Pipeline) events() []any {
	return core.ParseJSONList(p.EventsJSON)
}

func (p *Pipeline) appendEvent(message, level string, detail map[string]any) {
	events := p.events()
	if detail == nil {
		detail = map[string]any{}
	}
	events = append(events, map[string]any{
		"time":    formatNowZ(),
		"level":   level,
		"message": truncateRunes(message, 1000),
		"detail":  sanitizeRemote(detail, ""),
	})
	if len(events) > 200 {
		events = events[len(events)-200:]
	}
	p.EventsJSON = dumpJSON(events, "[]")
}

func (p *Pipeline) setError(state, code, message string) {
	p.State = state
	if strings.TrimSpace(code) == "" {
		code = "unknown_error"
	}
	p.LastErrorCode = truncateRunes(strings.TrimSpace(code), 120)
	if strings.TrimSpace(message) == "" {
		message = "未知错误"
	}
	p.LastErrorMessage = truncateRunes(strings.TrimSpace(message), 1000)
	p.UpdatedAt = dbTimeString(nowUTC())
	p.appendEvent(p.LastErrorMessage, "error", map[string]any{"code": p.LastErrorCode})
}

func (p *Pipeline) appendWarning(message string) {
	p.appendEvent(message, "warning", nil)
}

// serializePipeline mirrors KakaoPipelineService._serialize_pipeline.
func serializePipeline(p *Pipeline, detail bool, accountID int, postCtx *postActionsContext) map[string]any {
	if p == nil {
		return map[string]any{
			"state":               "idle",
			"supplier_status":     "",
			"scanner_status":      "",
			"plus_status":         "",
			"final_result":        "",
			"last_error_code":     "",
			"last_error_message":  "",
			"latest_event_at":     nil,
			"archived_at":         nil,
			"archive_reason":      "",
			"archive_disposition": "",
			"purged_at":           nil,
			"post_actions":        serializePostActions(nil, accountID, postCtx),
		}
	}
	supplier := p.supplierResponse()
	scanner := p.scannerResponse()
	events := p.events()
	var latestEventAt any
	if len(events) > 0 {
		if last, ok := events[len(events)-1].(map[string]any); ok && last != nil {
			if v := text(last["time"]); v != "" {
				latestEventAt = v
			}
		}
	}
	supplierData := asAnyMap(supplier["data"])
	scannerData := asAnyMap(scanner["data"])
	extraction := asAnyMap(supplierData["extraction"])
	subscription := asAnyMap(scannerData["subscription"])
	scannerDriver := p.ScannerDriver
	if scannerDriver == "" {
		scannerDriver = "customer_api"
	}
	payload := map[string]any{
		"id":                             p.ID,
		"account_id":                     p.AccountID,
		"state":                          p.State,
		"payment_method":                 p.PaymentMethod,
		"supplier_name":                  p.SupplierName,
		"supplier_status":                p.SupplierStatus,
		"supplier_order_id":              p.SupplierOrderID,
		"supplier_stage":                 pyInt(extraction["stage"]),
		"supplier_stage_total":           pyInt(extraction["stageTotal"]),
		"supplier_stage_name":            text(extraction["stageName"]),
		"supplier_processing_started_at": formatDBISO(p.SupplierProcessingStartedAt),
		"supplier_deadline_at":           formatDBISO(p.SupplierDeadlineAt),
		"payment_url":                    p.PaymentURL,
		"scanner_driver":                 scannerDriver,
		"scanner_name":                   p.ScannerName,
		"scanner_status":                 p.ScannerStatus,
		"scanner_order_id":               p.ScannerOrderID,
		"scanner_subscription_status":    text(subscription["status"]),
		"scan_url":                       p.ScanURL,
		"scan_expires_at":                p.ScanExpiresAt,
		"scanner_submit_attempts":        p.ScannerSubmitAttempts,
		"scanner_compensation_attempted": p.ScannerCompensationAttempted,
		"scanner_poll_failures":          p.ScannerPollFailures,
		"scanner_recovery_reason":        p.ScannerRecoveryReason,
		"scanner_recovery_check_count":   p.ScannerRecoveryCheckCount,
		"scanner_recovery_started_at":    formatDBISO(p.ScannerRecoveryStartedAt),
		"scanner_recovery_next_check_at": formatDBISO(p.ScannerRecoveryNextCheckAt),
		"scanner_recovery_deadline_at":   formatDBISO(p.ScannerRecoveryDeadlineAt),
		"scanner_processing_started_at":  formatDBISO(p.ScannerProcessingStartedAt),
		"scanner_deadline_at":            formatDBISO(p.ScannerDeadlineAt),
		"plus_status":                    p.PlusStatus,
		"final_result":                   p.FinalResult,
		"completion_source":              p.CompletionSource,
		"plus_check_count":               p.PlusCheckCount,
		"plus_check_started_at":          formatDBISO(p.PlusCheckStartedAt),
		"plus_next_check_at":             formatDBISO(p.PlusNextCheckAt),
		"plus_check_deadline_at":         formatDBISO(p.PlusCheckDeadlineAt),
		"plus_check_paused_at":           formatDBISO(p.PlusCheckPausedAt),
		"last_error_code":                p.LastErrorCode,
		"last_error_message":             p.LastErrorMessage,
		"created_at":                     formatAnyISO(p.CreatedAt),
		"updated_at":                     formatAnyISO(p.UpdatedAt),
		"latest_event_at":                latestEventAt,
		"completed_at":                   formatDBISO(p.CompletedAt),
		"archived_at":                    formatDBISO(p.ArchivedAt),
		"archive_reason":                 p.ArchiveReason,
		"archive_disposition":            p.ArchiveDisposition,
		"purged_at":                      formatDBISO(p.PurgedAt),
		"post_actions":                   serializePostActions(p, 0, postCtx),
	}
	if detail {
		payload["events"] = events
		payload["supplier_response"] = sanitizeRemote(supplier, "")
		payload["scanner_response"] = sanitizeRemote(scanner, "")
	}
	return payload
}
