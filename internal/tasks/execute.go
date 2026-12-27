package tasks

import (
	"fmt"

	"fuckgpt-go/internal/core"
)

// executeTaskInternal mirrors application.tasks.execute_task.
func executeTaskInternal(taskID string) {
	row := LoadTaskRow(taskID)
	if row == nil {
		return
	}
	taskType := row.Type
	payload := row.Payload()
	logger := NewTaskLogger(taskID)
	if !logger.MarkRunning() {
		if logger.status() == StatusCancelRequested {
			logger.Finish(StatusCancelled, "任务在启动后立即被取消")
		}
		return
	}
	if logger.IsCancelRequested() {
		logger.Finish(StatusCancelled, "任务在启动后立即被取消")
		return
	}
	switch taskType {
	case TypeRegister:
		executeRegisterTask(payload, logger)
	case TypeAccountCheckAll:
		executeConfiguredAccountCheckTask(payload, logger)
	case TypePlatformAction:
		executePlatformActionTask(payload, logger)
	case TypeCodexOAuthBatch:
		executeCodexOAuthBatchTask(payload, logger)
	case TypeReloginBatch:
		executeReloginBatchTask(payload, logger)
	case TypeAccountPush:
		executeAccountPushTask(payload, logger)
	case TypeWorkflowStep:
		// Workflow child tasks either carry a platform action payload or an
		// account-push payload; delegate to the matching handler.
		if core.Str(payload["action_id"]) != "" && payload["account_id"] != nil {
			executePlatformActionTask(payload, logger)
		} else if payload["target_key"] != nil {
			executeAccountPushTask(payload, logger)
		} else if payload["account_ids"] != nil && payload["params"] != nil {
			executeCodexOAuthBatchTask(payload, logger)
		} else {
			logger.Finish(StatusFailed, fmt.Sprintf("未知任务类型: %s", taskType))
		}
	default:
		logger.Finish(StatusFailed, fmt.Sprintf("未知任务类型: %s", taskType))
	}
}
