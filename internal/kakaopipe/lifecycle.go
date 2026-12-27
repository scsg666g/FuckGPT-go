package kakaopipe

import (
	"fmt"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/tasks"
)

func normalizeArchiveAccountIDs(accountIDs []int) ([]int, error) {
	if len(accountIDs) == 0 {
		return nil, fmt.Errorf("至少选择一个账号")
	}
	if len(accountIDs) > maxArchiveBatchSize {
		return nil, fmt.Errorf("单次最多处理 %d 个账号", maxArchiveBatchSize)
	}
	normalized := make([]int, 0, len(accountIDs))
	seen := map[int]bool{}
	for _, id := range accountIDs {
		if id <= 0 {
			return nil, fmt.Errorf("账号 ID 必须是正整数")
		}
		if !seen[id] {
			seen[id] = true
			normalized = append(normalized, id)
		}
	}
	return normalized, nil
}

func archiveBatchResult(action string, items []map[string]any) map[string]any {
	successCount := 0
	for _, item := range items {
		if pyTruthy(item["ok"]) {
			successCount++
		}
	}
	errorCount := len(items) - successCount
	list := make([]any, len(items))
	for i, item := range items {
		list[i] = item
	}
	return map[string]any{
		"ok":            errorCount == 0,
		"action":        action,
		"total":         len(items),
		"success_count": successCount,
		"error_count":   errorCount,
		"items":         list,
	}
}

func stringWarnings(warnings []string) []any {
	out := make([]any, len(warnings))
	for i, w := range warnings {
		out[i] = w
	}
	return out
}

func activeLinkedTaskIDs(p *Pipeline) []string {
	ids := make([]string, 0, 2)
	for _, taskID := range []string{p.CodexTaskID, p.CodexPushTaskID} {
		if taskID == "" {
			continue
		}
		if t := tasks.LoadTaskRow(taskID); t != nil && taskActiveStatuses[t.Status] {
			ids = append(ids, taskID)
		}
	}
	return ids
}

// ArchiveAccounts mirrors KakaoPipelineService.archive_accounts.
func (s *Service) ArchiveAccounts(accountIDs []int, reason, disposition string, force bool) (map[string]any, error) {
	archiveReason := truncateRunes(text(reason), 1000)
	selectedDisposition := strings.ToLower(text(disposition))
	if selectedDisposition == "" {
		selectedDisposition = "auto"
	}
	if !archiveDispositions[selectedDisposition] {
		return nil, fmt.Errorf("未知 Kakao 归档处置类型")
	}
	normalized, err := normalizeArchiveAccountIDs(accountIDs)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(normalized))
	for _, accountID := range normalized {
		lock := accountLock(accountID)
		lock.Lock()
		item, aerr := s.archiveAccountLocked(accountID, archiveReason, selectedDisposition, force)
		lock.Unlock()
		if aerr != nil {
			items = append(items, map[string]any{"account_id": accountID, "ok": false, "error": aerr.Error()})
			continue
		}
		items = append(items, item)
	}
	return archiveBatchResult("archive", items), nil
}

func (s *Service) archiveAccountLocked(accountID int, reason, disposition string, force bool) (map[string]any, error) {
	warnings := []string{}
	changed := false
	row, err := core.QueryOne("SELECT id, platform FROM accounts WHERE id=?", accountID)
	if err != nil || row == nil || rowStr(row, "platform") != "chatgpt" {
		return nil, fmt.Errorf("ChatGPT 账号不存在")
	}
	p, err := loadPipeline(accountID, true, true)
	if err != nil {
		return nil, err
	}
	activeTaskIDs := activeLinkedTaskIDs(p)
	if isValidNullString(p.ArchivedAt) {
		if !(force && len(activeTaskIDs) > 0) {
			return map[string]any{
				"account_id": accountID,
				"ok":         true,
				"changed":    false,
				"pipeline":   serializePipeline(p, false, 0, nil),
				"warnings":   []any{},
			}, nil
		}
	} else {
		pipelineActive := activeStates[p.State]
		pipelineUncertain := archiveUncertainStates[p.State]
		if (pipelineActive || pipelineUncertain || len(activeTaskIDs) > 0) && !force {
			return nil, fmt.Errorf("Kakao 流水线或关联本地任务仍在执行；请使用 force 强制归档")
		}
		now := nowUTC()
		pipelineCompleted := p.State == "completed" || p.FinalResult == "plus"
		if disposition == "completed" && !pipelineCompleted {
			return nil, fmt.Errorf("尚未完成的 Kakao 流水线不能归档为 completed")
		}
		if disposition == "abandoned" && pipelineCompleted {
			return nil, fmt.Errorf("已完成的 Kakao 流水线不能归档为 abandoned")
		}
		p.ArchivedAt = nullDBTime(now)
		p.ArchiveReason = reason
		if disposition == "auto" {
			if pipelineCompleted {
				p.ArchiveDisposition = "completed"
			} else {
				p.ArchiveDisposition = "abandoned"
			}
		} else {
			p.ArchiveDisposition = disposition
		}
		p.UpdatedAt = dbTimeString(now)
		if (pipelineActive || pipelineUncertain) && force {
			warnings = append(warnings, "已强制归档；远端供应商/扫码任务或最终结果无法从本地取消或确认，可能仍会继续执行")
		}
		level := "info"
		if len(warnings) > 0 {
			level = "warning"
		}
		p.appendEvent("Kakao 流水线已归档", level, map[string]any{
			"reason":      reason,
			"disposition": p.ArchiveDisposition,
			"forced":      force,
		})
		if err := p.Save(); err != nil {
			return nil, err
		}
		changed = true
	}
	if force && len(activeTaskIDs) > 0 {
		for _, taskID := range activeTaskIDs {
			if tasks.RequestCancel(taskID) == nil {
				warnings = append(warnings, fmt.Sprintf("关联本地任务 %s 取消失败: 任务不存在", taskID))
			}
		}
	}
	updated, err := loadPipeline(accountID, false, true)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, fmt.Errorf("Kakao pipeline does not exist")
	}
	return map[string]any{
		"account_id": accountID,
		"ok":         true,
		"changed":    changed,
		"pipeline":   serializePipeline(updated, false, 0, nil),
		"warnings":   stringWarnings(warnings),
	}, nil
}
