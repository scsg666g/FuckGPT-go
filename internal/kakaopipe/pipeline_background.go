package kakaopipe

import (
	"strings"

	"fuckgpt-go/internal/core"
)

// ListBackgroundWork mirrors KakaoPipelineService.list_background_work.
func (s *Service) ListBackgroundWork(limits ...int) []map[string]any {
	limit := 100
	if len(limits) > 0 {
		limit = limits[0]
	}
	bounded := limit
	if bounded < 1 {
		bounded = 1
	}
	if bounded > 500 {
		bounded = 500
	}
	now := nowUTC()
	work := make([]map[string]any, 0)

	states := make([]string, 0, len(remoteBackgroundPollStates))
	for state := range remoteBackgroundPollStates {
		states = append(states, state)
	}
	placeholders := make([]string, len(states))
	args := make([]any, len(states))
	for i, state := range states {
		placeholders[i] = "?"
		args[i] = state
	}
	rows, err := core.QueryAll("SELECT "+pipelineColumns+" FROM kakao_pipelines WHERE archived_at IS NULL AND state IN ("+strings.Join(placeholders, ",")+") ORDER BY updated_at ASC, id ASC", args...)
	if err == nil {
		for _, row := range rows {
			p := pipelineFromRow(row)
			if p.State == "plus_pending" && isValidNullString(p.PlusNextCheckAt) {
				if next, ok := parseDateTime(p.PlusNextCheckAt); ok && next.After(now) {
					continue
				}
			}
			if p.State == "scanner_accepted_untracked" && isValidNullString(p.ScannerRecoveryNextCheckAt) {
				if next, ok := parseDateTime(p.ScannerRecoveryNextCheckAt); ok && next.After(now) {
					continue
				}
			}
			work = append(work, map[string]any{"account_id": p.AccountID, "state": p.State})
			if len(work) >= bounded {
				break
			}
		}
	}
	remaining := bounded - len(work)
	if remaining > 0 {
		postRows, perr := core.QueryAll("SELECT "+pipelineColumns+" FROM kakao_pipelines WHERE archived_at IS NULL AND state = ? AND final_result = ? AND codex_post_action_armed = 1 AND codex_post_action_done_at IS NULL ORDER BY updated_at ASC, id ASC LIMIT ?",
			"completed", "plus", remaining)
		if perr == nil {
			for _, row := range postRows {
				p := pipelineFromRow(row)
				work = append(work, map[string]any{"account_id": p.AccountID, "state": codexPostActionState})
			}
		}
	}
	return work
}

// AdvanceBackground mirrors KakaoPipelineService.advance_background.
func (s *Service) AdvanceBackground(accountID int, expectedStates ...string) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	expectedState := ""
	if len(expectedStates) > 0 {
		expectedState = expectedStates[0]
	}
	return s.advanceBackgroundLocked(accountID, expectedState)
}

func (s *Service) advanceBackgroundLocked(accountID int, expectedState string) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return serializePipeline(nil, false, 0, nil), nil
	}
	state := p.State
	if expectedState == codexPostActionState {
		if state != "completed" || p.FinalResult != "plus" || !p.CodexPostActionArmed {
			return serializePipeline(p, false, 0, nil), nil
		}
		return s.reconcileCodexPostActionsLocked(accountID)
	}
	if expectedState != "" && state != expectedState {
		return serializePipeline(p, false, 0, nil), nil
	}
	if !remoteBackgroundPollStates[state] {
		return serializePipeline(p, false, 0, nil), nil
	}
	switch state {
	case "supplier_processing":
		current, cerr := loadPipeline(accountID, false, false)
		if cerr != nil {
			return nil, cerr
		}
		if current == nil {
			return serializePipeline(nil, false, 0, nil), nil
		}
		ensureSupplierProcessingWindow(current)
		if supplierProcessingExpired(current) {
			current.setError("supplier_poll_failed", "supplier_processing_timeout", "提链供应商处理超过 15 分钟，已停止自动查询")
			if err := current.Save(); err != nil {
				return nil, err
			}
			return serializePipeline(current, true, 0, nil), nil
		}
		if err := current.Save(); err != nil {
			return nil, err
		}
		return s.pollSupplierLocked(accountID)
	case "supplier_submitting":
		current, cerr := loadPipeline(accountID, false, false)
		if cerr != nil {
			return nil, cerr
		}
		if current != nil && ageSeconds(current.UpdatedAt) < submitRecoveryGraceSeconds {
			return serializePipeline(current, false, 0, nil), nil
		}
		return s.markInterruptedSupplierSubmitLocked(accountID)
	case "scanner_submitting":
		current, cerr := loadPipeline(accountID, false, false)
		if cerr != nil {
			return nil, cerr
		}
		if current != nil && ageSeconds(current.UpdatedAt) < submitRecoveryGraceSeconds {
			return serializePipeline(current, false, 0, nil), nil
		}
		return s.resumeScannerSubmitLocked(accountID)
	case "scanner_processing":
		current, cerr := loadPipeline(accountID, false, false)
		if cerr != nil {
			return nil, cerr
		}
		if current == nil {
			return serializePipeline(nil, false, 0, nil), nil
		}
		ensureScannerProcessingWindow(current)
		if scannerProcessingExpired(current) {
			current.setError("scanner_poll_failed", "scanner_processing_timeout", "扫码订单处理超过 30 分钟，已停止自动查询，可手动继续查询原订单")
			if err := current.Save(); err != nil {
				return nil, err
			}
			return serializePipeline(current, true, 0, nil), nil
		}
		if err := current.Save(); err != nil {
			return nil, err
		}
		result, pollErr := s.pollScannerLocked(accountID)
		if pollErr != nil {
			return nil, pollErr
		}
		if text(result["state"]) == "scanner_succeeded" {
			return s.checkPlusLocked(accountID, true, nil)
		}
		return result, nil
	case "scanner_accepted_untracked":
		current, cerr := loadPipeline(accountID, false, false)
		if cerr != nil {
			return nil, cerr
		}
		if current == nil {
			return serializePipeline(nil, false, 0, nil), nil
		}
		ensureUntrackedPlusWindow(current)
		if untrackedPlusWindowExpired(current) {
			pauseUntrackedPlusConfirmation(current, "")
			if err := current.Save(); err != nil {
				return nil, err
			}
			return serializePipeline(current, true, 0, nil), nil
		}
		if isValidNullString(current.ScannerRecoveryNextCheckAt) {
			if next, ok := parseDateTime(current.ScannerRecoveryNextCheckAt); ok && next.After(nowUTC()) {
				if err := current.Save(); err != nil {
					return nil, err
				}
				return serializePipeline(current, false, 0, nil), nil
			}
		}
		if err := current.Save(); err != nil {
			return nil, err
		}
		return s.checkUntrackedPlusLocked(accountID)
	case "plus_pending", "plus_checking":
		current, cerr := loadPipeline(accountID, false, false)
		if cerr != nil {
			return nil, cerr
		}
		if current == nil {
			return serializePipeline(nil, false, 0, nil), nil
		}
		ensurePlusWindow(current)
		if plusWindowExpired(current) {
			pausePlusConfirmation(current, "")
			if err := current.Save(); err != nil {
				return nil, err
			}
			return serializePipeline(current, true, 0, nil), nil
		}
		if isValidNullString(current.PlusNextCheckAt) {
			if next, ok := parseDateTime(current.PlusNextCheckAt); ok && next.After(nowUTC()) {
				return serializePipeline(current, false, 0, nil), nil
			}
		}
		return s.checkPlusLocked(accountID, true, nil)
	}
	return s.checkPlusLocked(accountID, true, nil)
}
