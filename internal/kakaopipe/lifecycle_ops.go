package kakaopipe

import (
	"database/sql"
	"fmt"
)

// RestoreAccounts mirrors KakaoPipelineService.restore_accounts.
func (s *Service) RestoreAccounts(accountIDs []int) (map[string]any, error) {
	normalized, err := normalizeArchiveAccountIDs(accountIDs)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(normalized))
	for _, accountID := range normalized {
		lock := accountLock(accountID)
		lock.Lock()
		item, rerr := s.restoreAccountLocked(accountID)
		lock.Unlock()
		if rerr != nil {
			items = append(items, map[string]any{"account_id": accountID, "ok": false, "error": rerr.Error()})
			continue
		}
		items = append(items, item)
	}
	return archiveBatchResult("restore", items), nil
}

func (s *Service) restoreAccountLocked(accountID int) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, true)
	if err != nil {
		return nil, err
	}
	if p == nil || !isValidNullString(p.ArchivedAt) {
		return nil, fmt.Errorf("Kakao 流水线未归档")
	}
	if isValidNullString(p.PurgedAt) {
		return nil, fmt.Errorf("Kakao 归档已清除详情，不能恢复")
	}
	disposition := p.ArchiveDisposition
	p.ArchivedAt = sql.NullString{}
	p.ArchiveReason = ""
	p.ArchiveDisposition = ""
	p.UpdatedAt = dbTimeString(nowUTC())
	p.appendEvent("Kakao 流水线已从归档恢复", "info", map[string]any{"previous_disposition": disposition})
	if err := p.Save(); err != nil {
		return nil, err
	}
	return map[string]any{
		"account_id": accountID,
		"ok":         true,
		"changed":    true,
		"pipeline":   serializePipeline(p, false, 0, nil),
		"warnings":   []any{},
	}, nil
}

// PurgeArchivedAccounts mirrors KakaoPipelineService.purge_archived_accounts.
func (s *Service) PurgeArchivedAccounts(accountIDs []int) (map[string]any, error) {
	normalized, err := normalizeArchiveAccountIDs(accountIDs)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(normalized))
	for _, accountID := range normalized {
		lock := accountLock(accountID)
		lock.Lock()
		item, perr := s.purgeArchivedAccountLocked(accountID)
		lock.Unlock()
		if perr != nil {
			items = append(items, map[string]any{"account_id": accountID, "ok": false, "error": perr.Error()})
			continue
		}
		items = append(items, item)
	}
	return archiveBatchResult("purge", items), nil
}

func (s *Service) purgeArchivedAccountLocked(accountID int) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, true)
	if err != nil {
		return nil, err
	}
	if p == nil || !isValidNullString(p.ArchivedAt) {
		return nil, fmt.Errorf("只能清除已归档的 Kakao 流水线")
	}
	if isValidNullString(p.PurgedAt) {
		return map[string]any{
			"account_id": accountID,
			"ok":         true,
			"changed":    false,
			"pipeline":   serializePipeline(p, false, 0, nil),
			"warnings":   []any{},
		}, nil
	}
	if len(activeLinkedTaskIDs(p)) > 0 {
		return nil, fmt.Errorf("关联本地任务仍在取消或执行，请稍后再清除")
	}
	clearPipelineForPurge(p)
	if err := p.Save(); err != nil {
		return nil, err
	}
	return map[string]any{
		"account_id": accountID,
		"ok":         true,
		"changed":    true,
		"pipeline":   serializePipeline(p, false, 0, nil),
		"warnings":   []any{},
	}, nil
}

func clearPipelineForPurge(p *Pipeline) {
	now := nowUTC()
	nowText := dbTimeString(now)
	p.State = "idle"
	p.PaymentMethod = "kakao_pay"
	p.SupplierSettingID = sql.NullInt64{}
	p.SupplierName = ""
	p.SupplierBaseURL = ""
	p.SupplierCDKKey = ""
	p.SupplierOrderID = ""
	p.SupplierCustomerToken = ""
	p.SupplierPollURL = ""
	p.SupplierStatus = ""
	p.SupplierResponseJSON = "{}"
	p.SupplierProcessingStartedAt = sql.NullString{}
	p.SupplierDeadlineAt = sql.NullString{}
	p.PaymentURL = ""
	p.ScannerSettingID = sql.NullInt64{}
	p.ScannerDriver = "customer_api"
	p.ScannerName = ""
	p.ScannerBaseURL = ""
	p.ScannerCDKKey = ""
	p.ScannerOrderID = ""
	p.ScannerCustomerToken = ""
	p.ScannerPollURL = ""
	p.ScannerStatus = ""
	p.ScannerResponseJSON = "{}"
	p.ScanURL = ""
	p.ScanExpiresAt = ""
	p.ScannerSubmitAttempts = 0
	p.ScannerCompensationAttempted = false
	p.ScannerPollFailures = 0
	p.ScannerRecoveryReason = ""
	p.ScannerRecoveryCheckCount = 0
	p.ScannerRecoveryStartedAt = sql.NullString{}
	p.ScannerRecoveryNextCheckAt = sql.NullString{}
	p.ScannerRecoveryDeadlineAt = sql.NullString{}
	p.ScannerProcessingStartedAt = sql.NullString{}
	p.ScannerDeadlineAt = sql.NullString{}
	p.PlusStatus = ""
	p.FinalResult = ""
	p.CompletionSource = ""
	p.PlusCheckCount = 0
	p.PlusCheckStartedAt = sql.NullString{}
	p.PlusNextCheckAt = sql.NullString{}
	p.PlusCheckDeadlineAt = sql.NullString{}
	p.PlusCheckPausedAt = sql.NullString{}
	p.CodexPostActionArmed = false
	p.CodexTaskID = ""
	p.CodexAttemptCount = 0
	p.CodexInterruptedRetryCount = 0
	p.CodexSkippedAt = sql.NullString{}
	p.CodexEnqueueError = ""
	p.CodexPushTaskID = ""
	p.CodexPushAttemptCount = 0
	p.CodexPushSkipReason = ""
	p.CodexPushEnqueueError = ""
	p.CodexPostActionDoneAt = sql.NullString{}
	p.LastErrorCode = ""
	p.LastErrorMessage = ""
	p.EventsJSON = "[]"
	p.CompletedAt = sql.NullString{}
	p.PurgedAt = nullDBTime(now)
	p.UpdatedAt = nowText
}
