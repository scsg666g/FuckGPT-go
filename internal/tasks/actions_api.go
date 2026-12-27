package tasks

import (
	"errors"

	"fuckgpt-go/internal/platforms"
)

// ExecuteActionService mirrors application.actions.ActionsService.execute_action.
// Sync actions execute immediately and return {"sync":true,"ok","data","error"};
// async actions create a platform_action task and wake the runtime.
func ExecuteActionService(platform string, accountID int, actionID string, params map[string]any) (map[string]any, error) {
	if platform == "" {
		platform = "chatgpt"
	}
	if params == nil {
		params = map[string]any{}
	}
	isSync := false
	for _, descriptor := range platforms.ListActionDescriptors(platform) {
		if coreStr(descriptor["id"]) == actionID && pythonTruthy(descriptor["sync"]) {
			isSync = true
			break
		}
	}
	if isSync {
		result := executePlatformRuntimeAction(platform, accountID, actionID, params, nil, nil)
		return map[string]any{
			"sync": true, "ok": result.OK, "data": result.Data, "error": result.Error,
		}, nil
	}
	task := CreatePlatformActionTask(map[string]any{
		"platform":   platform,
		"account_id": accountID,
		"action_id":  actionID,
		"params":     params,
	})
	if task == nil {
		return nil, errors.New("任务创建失败")
	}
	WakeUpTaskRuntime()
	return task, nil
}
