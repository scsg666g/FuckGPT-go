package kakaopipe

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"
)

func nextPlusDelaySeconds(checkCount int) int {
	index := checkCount - 1
	if index < 0 {
		index = 0
	}
	if index < len(plusConfirmInitialDelays) {
		return plusConfirmInitialDelays[index]
	}
	return rand.IntN(plusConfirmMaxIntervalSeconds-plusConfirmMinIntervalSeconds+1) + plusConfirmMinIntervalSeconds
}

func nextUntrackedPlusDelaySeconds(checkCount int) int {
	index := checkCount - 1
	if index < 0 {
		index = 0
	}
	if index < len(untrackedPlusInitialDelays) {
		return untrackedPlusInitialDelays[index]
	}
	return rand.IntN(plusConfirmMaxIntervalSeconds-plusConfirmMinIntervalSeconds+1) + plusConfirmMinIntervalSeconds
}

func ensurePlusWindow(p *Pipeline) {
	if !isValidNullString(p.PlusCheckStartedAt) {
		if strings.TrimSpace(p.UpdatedAt) != "" {
			p.PlusCheckStartedAt = sql.NullString{String: p.UpdatedAt, Valid: true}
		} else {
			p.PlusCheckStartedAt = nullDBTime(nowUTC())
		}
	}
	started, ok := parseDateTime(p.PlusCheckStartedAt)
	if !ok {
		started = nowUTC()
	}
	expected := started.Add(plusConfirmWindowSeconds * time.Second)
	if !isValidNullString(p.PlusCheckDeadlineAt) {
		p.PlusCheckDeadlineAt = nullDBTime(expected)
		return
	}
	deadline, ok := parseDateTime(p.PlusCheckDeadlineAt)
	if !ok || deadline.After(expected) {
		p.PlusCheckDeadlineAt = nullDBTime(expected)
	}
}

func plusWindowExpired(p *Pipeline) bool {
	if !isValidNullString(p.PlusCheckDeadlineAt) {
		return false
	}
	deadline, ok := parseDateTime(p.PlusCheckDeadlineAt)
	if !ok {
		return false
	}
	return !deadline.After(nowUTC())
}

func pausePlusConfirmation(p *Pipeline, message string) {
	p.State = "plus_unconfirmed"
	if p.PlusStatus == "" {
		p.PlusStatus = "unconfirmed"
	}
	p.FinalResult = "not_plus"
	p.PlusNextCheckAt = sql.NullString{}
	p.PlusCheckPausedAt = nullDBTime(nowUTC())
	p.LastErrorCode = "plus_unconfirmed"
	if message == "" {
		message = "扫码平台已完成，但 10 分钟内尚未确认 Plus"
	}
	p.LastErrorMessage = message
	p.UpdatedAt = dbTimeString(nowUTC())
	p.appendWarning(message)
}

func ensureUntrackedPlusWindow(p *Pipeline) {
	if !isValidNullString(p.ScannerRecoveryStartedAt) {
		if strings.TrimSpace(p.UpdatedAt) != "" {
			p.ScannerRecoveryStartedAt = sql.NullString{String: p.UpdatedAt, Valid: true}
		} else {
			p.ScannerRecoveryStartedAt = nullDBTime(nowUTC())
		}
	}
	started, ok := parseDateTime(p.ScannerRecoveryStartedAt)
	if !ok {
		started = nowUTC()
	}
	expected := started.Add(untrackedPlusWindowSeconds * time.Second)
	if !isValidNullString(p.ScannerRecoveryDeadlineAt) {
		p.ScannerRecoveryDeadlineAt = nullDBTime(expected)
	} else if deadline, ok := parseDateTime(p.ScannerRecoveryDeadlineAt); !ok || deadline.After(expected) {
		p.ScannerRecoveryDeadlineAt = nullDBTime(expected)
	}
	if !isValidNullString(p.ScannerRecoveryNextCheckAt) {
		if p.ScannerRecoveryCheckCount == 0 {
			deadline, _ := parseDateTime(p.ScannerRecoveryDeadlineAt)
			next := started.Add(untrackedPlusInitialDelaySecs * time.Second)
			if !deadline.IsZero() && next.After(deadline) {
				next = deadline
			}
			p.ScannerRecoveryNextCheckAt = nullDBTime(next)
		} else {
			p.ScannerRecoveryNextCheckAt = nullDBTime(nowUTC())
		}
	}
}

func untrackedPlusWindowExpired(p *Pipeline) bool {
	if !isValidNullString(p.ScannerRecoveryDeadlineAt) {
		return false
	}
	deadline, ok := parseDateTime(p.ScannerRecoveryDeadlineAt)
	if !ok {
		return false
	}
	return !deadline.After(nowUTC())
}

func pauseUntrackedPlusConfirmation(p *Pipeline, message string) {
	p.State = "scanner_recovery_unconfirmed"
	if p.PlusStatus == "" {
		p.PlusStatus = "unconfirmed"
	}
	p.FinalResult = "not_plus"
	p.ScannerRecoveryNextCheckAt = sql.NullString{}
	p.LastErrorCode = "untracked_plus_unconfirmed"
	if message == "" {
		message = "上游已接收链接，但 30 分钟内尚未确认 Plus"
	}
	p.LastErrorMessage = message
	p.UpdatedAt = dbTimeString(nowUTC())
	p.appendWarning(message)
}

// CheckPlus mirrors KakaoPipelineService.check_plus.
func (s *Service) CheckPlus(accountID int, advancePipeline bool, enablePostActions *bool) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	return s.checkPlusLocked(accountID, advancePipeline, enablePostActions)
}

func (s *Service) checkPlusLocked(accountID int, advancePipeline bool, enablePostActions *bool) (map[string]any, error) {
	checkStartedAt := nowUTC()
	p, err := loadPipeline(accountID, true, false)
	if err != nil {
		return nil, err
	}
	preserveCompleted := p.State == "completed"
	if preserveCompleted {
		advancePipeline = false
	} else if enablePostActions != nil {
		p.CodexPostActionArmed = *enablePostActions
		p.CodexPostActionDoneAt = sql.NullString{}
	}
	if advancePipeline && (p.State == "scanner_accepted_untracked" || p.State == "scanner_recovery_unconfirmed" || p.State == "scanner_submit_unconfirmed") {
		if err := p.Save(); err != nil {
			return nil, err
		}
		return s.checkUntrackedPlusLocked(accountID)
	}
	if advancePipeline {
		switch p.State {
		case "scanner_succeeded", "plus_checking", "plus_pending", "plus_check_failed", "plus_unconfirmed":
		default:
			return nil, fmt.Errorf("当前流水线状态不能推进 Plus 复检")
		}
	}
	if !preserveCompleted {
		p.PlusStatus = "checking"
	}
	manualPausedCheck := false
	if advancePipeline {
		manualPausedCheck = p.State == "plus_unconfirmed"
		ensurePlusWindow(p)
		if manualPausedCheck {
			p.State = "plus_unconfirmed"
		} else {
			p.State = "plus_checking"
		}
		p.LastErrorCode = ""
		p.LastErrorMessage = ""
	}
	p.UpdatedAt = dbTimeString(nowUTC())
	eventMessage := "开始人工检测账号 Plus 状态"
	if manualPausedCheck {
		eventMessage = "开始人工检测暂停任务的 Plus 状态"
	} else if advancePipeline {
		eventMessage = "开始流水线 Plus 复检"
	}
	p.appendEvent(eventMessage, "info", nil)
	if err := p.Save(); err != nil {
		return nil, err
	}

	result, authRecovery := s.queryAccountStateWithRelogin(accountID)
	if !result.Ok {
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr != nil {
			return nil, lerr
		}
		if latest == nil {
			return serializePipeline(nil, true, 0, nil), nil
		}
		if preserveCompleted {
			latest.UpdatedAt = dbTimeString(nowUTC())
			message := result.Error
			if message == "" {
				message = "Plus 检测失败"
			}
			latest.appendWarning(message)
			if err := latest.Save(); err != nil {
				return nil, err
			}
			return serializePipeline(latest, true, 0, nil), nil
		}
		latest.PlusStatus = "error"
		errorMessage := result.Error
		if errorMessage == "" {
			errorMessage = "Plus 检测失败"
		}
		if advancePipeline {
			if authRecovery.RecoveryFailed {
				message := result.Error
				if message == "" {
					message = "账号失效且自动重新登录失败，Plus 确认已暂停"
				}
				pausePlusConfirmation(latest, message)
				latest.LastErrorCode = "plus_relogin_failed"
			} else if manualPausedCheck {
				latest.State = "plus_unconfirmed"
				latest.LastErrorCode = "plus_check_failed"
				latest.LastErrorMessage = truncateRunes(errorMessage, 1000)
				latest.UpdatedAt = dbTimeString(nowUTC())
				latest.appendWarning(latest.LastErrorMessage)
			} else {
				ensurePlusWindow(latest)
				latest.PlusCheckCount++
				if plusWindowExpired(latest) {
					pausePlusConfirmation(latest, "Plus 查询持续失败，10 分钟确认窗口已结束")
				} else {
					latest.State = "plus_pending"
					next := nowUTC().Add(time.Duration(nextPlusDelaySeconds(latest.PlusCheckCount)) * time.Second)
					if deadline, ok := parseDateTime(latest.PlusCheckDeadlineAt); ok && next.After(deadline) {
						next = deadline
					}
					latest.PlusNextCheckAt = nullDBTime(next)
					latest.LastErrorCode = "plus_check_failed"
					latest.LastErrorMessage = truncateRunes(errorMessage, 1000)
					latest.UpdatedAt = dbTimeString(nowUTC())
					latest.appendWarning(latest.LastErrorMessage)
				}
			}
		} else {
			latest.UpdatedAt = dbTimeString(nowUTC())
			latest.appendEvent(errorMessage, "error", nil)
		}
		if err := latest.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(latest, true, 0, nil), nil
	}

	isPlus, plan, planState, freshCheck := s.accountPlusFromSnapshot(accountID, checkStartedAt)
	latest, lerr := loadPipeline(accountID, false, false)
	if lerr != nil {
		return nil, lerr
	}
	if latest == nil {
		return serializePipeline(nil, true, 0, nil), nil
	}
	if preserveCompleted {
		latest.UpdatedAt = dbTimeString(nowUTC())
		message := "账号状态已刷新，已完成流水线保持不变"
		level := "warning"
		if isPlus {
			message = "已完成账号仍为 Plus"
			level = "info"
		}
		latest.appendEvent(message, level, nil)
		if err := latest.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(latest, true, 0, nil), nil
	}
	if isPlus {
		latest.PlusStatus = "plus"
		latest.FinalResult = "plus"
	} else {
		statusText := firstTruthyText(plan, planState)
		if statusText == "" {
			statusText = "free"
		}
		latest.PlusStatus = statusText
		latest.FinalResult = "not_plus"
	}
	if advancePipeline {
		if isPlus {
			latest.State = "completed"
			latest.CompletedAt = nullDBTime(nowUTC())
			latest.CompletionSource = "normal_scanner"
			if latest.CodexPostActionArmed {
				latest.CodexPostActionDoneAt = sql.NullString{}
			}
			latest.PlusNextCheckAt = sql.NullString{}
			latest.PlusCheckPausedAt = sql.NullString{}
			latest.LastErrorCode = ""
			latest.LastErrorMessage = ""
		} else if manualPausedCheck {
			latest.State = "plus_unconfirmed"
			latest.PlusNextCheckAt = sql.NullString{}
			latest.LastErrorCode = "plus_unconfirmed"
			if !freshCheck {
				latest.LastErrorMessage = "本次检测结果缺少刷新时间，任务继续保持暂停"
			} else {
				latest.LastErrorMessage = "本次人工检测仍未确认 Plus"
			}
		} else {
			ensurePlusWindow(latest)
			latest.PlusCheckCount++
			if plusWindowExpired(latest) {
				pausePlusConfirmation(latest, "")
			} else {
				latest.State = "plus_pending"
				next := nowUTC().Add(time.Duration(nextPlusDelaySeconds(latest.PlusCheckCount)) * time.Second)
				if deadline, ok := parseDateTime(latest.PlusCheckDeadlineAt); ok && next.After(deadline) {
					next = deadline
				}
				latest.PlusNextCheckAt = nullDBTime(next)
			}
		}
	}
	latest.UpdatedAt = dbTimeString(nowUTC())
	message := fmt.Sprintf("本地复检尚未发现 Plus（%s）", firstNonEmptyString(plan, planState, "unknown"))
	level := "warning"
	if isPlus {
		message = "账号已确认升级为 Plus"
		level = "info"
	} else if !freshCheck {
		message = "Plus 检测结果缺少本次刷新时间，暂不采信"
	}
	latest.appendEvent(message, level, nil)
	if err := latest.Save(); err != nil {
		return nil, err
	}
	if advancePipeline && isPlus && latest.CodexPostActionArmed {
		return s.startCodexLocked(accountID, true, false)
	}
	return serializePipeline(latest, true, 0, nil), nil
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// CheckUntrackedPlus mirrors KakaoPipelineService.check_untracked_plus.
func (s *Service) CheckUntrackedPlus(accountID int) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	return s.checkUntrackedPlusLocked(accountID)
}

func (s *Service) checkUntrackedPlusLocked(accountID int) (map[string]any, error) {
	checkStartedAt := nowUTC()
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil || (p.State != "scanner_accepted_untracked" && p.State != "scanner_recovery_unconfirmed" && p.State != "scanner_submit_unconfirmed") {
		return nil, fmt.Errorf("当前流水线不需要无单号 Plus 确认")
	}
	wasUnconfirmed := p.State == "scanner_recovery_unconfirmed" || p.State == "scanner_submit_unconfirmed" || p.State == "scanner_poll_failed"
	p.PlusStatus = "checking_untracked"
	p.ScannerRecoveryCheckCount++
	attempt := p.ScannerRecoveryCheckCount
	p.UpdatedAt = dbTimeString(nowUTC())
	p.appendEvent(fmt.Sprintf("开始第 %d 次无单号 Plus 确认", attempt), "info", nil)
	if err := p.Save(); err != nil {
		return nil, err
	}

	result, authRecovery := s.queryAccountStateWithRelogin(accountID)
	if !result.Ok {
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr != nil {
			return nil, lerr
		}
		if latest == nil {
			return serializePipeline(nil, true, 0, nil), nil
		}
		latest.PlusStatus = "check_error"
		latest.LastErrorCode = "untracked_plus_check_failed"
		message := result.Error
		if message == "" {
			message = "无单号 Plus 确认失败"
		}
		latest.LastErrorMessage = truncateRunes(message, 1000)
		latest.UpdatedAt = dbTimeString(nowUTC())
		latest.appendWarning(latest.LastErrorMessage)
		if authRecovery.RecoveryFailed {
			errText := result.Error
			if errText == "" {
				errText = "账号失效且自动重新登录失败，Plus 确认已暂停"
			}
			pauseUntrackedPlusConfirmation(latest, errText)
			latest.LastErrorCode = "untracked_plus_relogin_failed"
		} else if wasUnconfirmed {
			pauseUntrackedPlusConfirmation(latest, "本次人工检测失败，任务继续保持暂停")
		} else {
			ensureUntrackedPlusWindow(latest)
			if untrackedPlusWindowExpired(latest) {
				pauseUntrackedPlusConfirmation(latest, "无单号 Plus 查询持续失败，30 分钟观察窗口已结束")
			} else {
				latest.State = "scanner_accepted_untracked"
				next := nowUTC().Add(time.Duration(nextUntrackedPlusDelaySeconds(latest.ScannerRecoveryCheckCount)) * time.Second)
				if deadline, ok := parseDateTime(latest.ScannerRecoveryDeadlineAt); ok && next.After(deadline) {
					next = deadline
				}
				latest.ScannerRecoveryNextCheckAt = nullDBTime(next)
			}
		}
		if err := latest.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(latest, true, 0, nil), nil
	}

	isPlus, plan, planState, freshCheck := s.accountPlusFromSnapshot(accountID, checkStartedAt)
	latest, lerr := loadPipeline(accountID, false, false)
	if lerr != nil {
		return nil, lerr
	}
	if latest == nil {
		return serializePipeline(nil, true, 0, nil), nil
	}
	if isPlus {
		latest.PlusStatus = "plus"
		latest.FinalResult = "plus"
	} else {
		statusText := firstTruthyText(plan, planState)
		if statusText == "" {
			statusText = "free"
		}
		latest.PlusStatus = statusText
		latest.FinalResult = "not_plus"
	}
	latest.LastErrorCode = ""
	latest.LastErrorMessage = ""
	if isPlus {
		latest.State = "completed"
		latest.CompletedAt = nullDBTime(nowUTC())
		if latest.CodexPostActionArmed {
			latest.CodexPostActionDoneAt = sql.NullString{}
		}
		latest.ScannerRecoveryNextCheckAt = sql.NullString{}
		duplicateConfirmed := latest.ScannerStatus == "DUPLICATE_ACCEPTED"
		if duplicateConfirmed {
			latest.CompletionSource = "duplicate_submission_untracked"
			latest.appendEvent("重复提交后的无单号 Plus 确认成功，账号已升级为 Plus", "info", nil)
		} else {
			latest.CompletionSource = "untracked_scanner_confirmation"
			latest.appendEvent("扫码状态不可追踪，但本地已确认账号升级为 Plus", "info", nil)
		}
	} else if wasUnconfirmed {
		pauseUntrackedPlusConfirmation(latest, "本次人工检测仍未确认 Plus，任务继续保持暂停")
	} else {
		ensureUntrackedPlusWindow(latest)
		if untrackedPlusWindowExpired(latest) {
			pauseUntrackedPlusConfirmation(latest, "")
		} else {
			latest.State = "scanner_accepted_untracked"
			next := nowUTC().Add(time.Duration(nextUntrackedPlusDelaySeconds(latest.ScannerRecoveryCheckCount)) * time.Second)
			if deadline, ok := parseDateTime(latest.ScannerRecoveryDeadlineAt); ok && next.After(deadline) {
				next = deadline
			}
			latest.ScannerRecoveryNextCheckAt = nullDBTime(next)
			latest.UpdatedAt = dbTimeString(nowUTC())
			message := fmt.Sprintf("无单号确认尚未发现 Plus（%s）", firstNonEmptyString(plan, planState, "unknown"))
			if !freshCheck {
				message = "无单号确认结果缺少本次刷新时间，暂不采信 Plus 状态"
			}
			latest.appendWarning(message)
		}
	}
	if err := latest.Save(); err != nil {
		return nil, err
	}
	if isPlus && latest.CodexPostActionArmed {
		return s.startCodexLocked(accountID, true, false)
	}
	return serializePipeline(latest, true, 0, nil), nil
}
