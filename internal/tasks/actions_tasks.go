package tasks

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

func loadAccountsForTask(platform string, accountIDs []int) []checkAccountRow {
	if len(accountIDs) == 0 {
		return []checkAccountRow{}
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(accountIDs)), ",")
	args := make([]any, 0, len(accountIDs)+1)
	for _, id := range accountIDs {
		args = append(args, id)
	}
	query := "SELECT id, platform, email FROM accounts WHERE id IN (" + placeholders + ")"
	if platform != "" {
		query += " AND platform = ?"
		args = append(args, platform)
	}
	rows, _ := core.QueryAll(query, args...)
	byID := map[int]checkAccountRow{}
	for _, row := range rows {
		id := anyInt(row["id"], 0)
		byID[id] = checkAccountRow{ID: id, Platform: core.Str(row["platform"]), Email: core.Str(row["email"])}
	}
	out := []checkAccountRow{}
	for _, id := range accountIDs {
		if acc, ok := byID[id]; ok {
			out = append(out, acc)
		}
	}
	return out
}

func actionBatchConcurrency(requested any, count int, maximum int) int {
	value := 1
	if requested != nil {
		value = core.ToInt(requested, 1)
	}
	if value < 1 {
		value = 1
	}
	if count < 1 {
		count = 1
	}
	if value > count {
		value = count
	}
	if value > maximum {
		value = maximum
	}
	return value
}

func codexOAuthBatchConcurrency(requested any, count int) int {
	return actionBatchConcurrency(requested, count, MaxCodexOAuthBatchConcurrency)
}

func reloginBatchConcurrency(requested any, count int) int {
	return actionBatchConcurrency(requested, count, MaxReloginBatchConcurrency)
}

func registrationConcurrency(requested any, count int) int {
	return actionBatchConcurrency(requested, count, MaxRegisterConcurrency)
}

// ---- auto-push state helpers ----

func truthyToken(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on", "是", "开启", "启用":
		return true
	}
	return false
}

func getAutoPushState(key, autoPushField string) (state map[string]any) {
	defer func() {
		if rec := recover(); rec != nil {
			state = map[string]any{"enabled": false, "reason": "settings_unavailable", "error": fmt.Sprint(rec)}
		}
	}()
	setting := providers.GetSettingByKey("push", key)
	if setting == nil || !setting.Enabled {
		return map[string]any{"enabled": false, "reason": "target_disabled"}
	}
	runtime := providers.ResolveRuntimeSettings("push", key, nil)
	autoPush := strings.ToLower(strings.TrimSpace(core.Str(runtime[autoPushField])))
	if !truthyToken(autoPush) {
		return map[string]any{"enabled": false, "reason": "auto_push_disabled"}
	}
	driver := key
	if def, _ := providers.GetDefinition("push", key); def != nil && strings.TrimSpace(def.DriverType) != "" {
		driver = def.DriverType
	}
	provider, err := providers.CreatePushProvider(driver, runtime)
	if err != nil || provider == nil {
		return map[string]any{"enabled": false, "reason": "target_not_configured"}
	}
	if strings.TrimSpace(provider.ConfigurationError()) != "" {
		return map[string]any{"enabled": false, "reason": "target_not_configured"}
	}
	return map[string]any{"enabled": true, "reason": ""}
}

// GetNVTokensAutoPushState mirrors application.tasks.get_nvtokens_auto_push_state.
func GetNVTokensAutoPushState() map[string]any {
	return getAutoPushState("nvtokens", "nvtokens_auto_push_after_codex_oauth")
}

// GetCPAAutoPushState mirrors application.tasks.get_cpa_auto_push_state.
func GetCPAAutoPushState() map[string]any {
	return getAutoPushState("cpa", "cpa_auto_push_after_codex_oauth")
}

func enqueueNVTokensPushAfterCodexOAuth(accountID int, platform, taskID, source string) map[string]any {
	if accountID <= 0 {
		return map[string]any{"enqueued": false, "reason": "invalid_account"}
	}
	state := GetNVTokensAutoPushState()
	if !pythonTruthy(state["enabled"]) {
		reason := core.Str(state["reason"])
		if reason == "" {
			reason = "target_disabled"
		}
		return map[string]any{"enqueued": false, "reason": reason}
	}
	if platform == "" {
		platform = "chatgpt"
	}
	if source == "" {
		source = "codex_oauth"
	}
	task := CreateAccountPushTask(platform, []int{accountID}, "nvtokens", "codex", source, taskID, nil)
	if task == nil {
		return map[string]any{"enqueued": false, "reason": "enqueue_failed", "error": "任务创建失败"}
	}
	return map[string]any{"enqueued": true, "task_id": task["id"]}
}

func enqueueCPAPushAfterCodexOAuth(accountID int, platform, taskID, source string) map[string]any {
	if accountID <= 0 {
		return map[string]any{"enqueued": false, "reason": "invalid_account"}
	}
	state := GetCPAAutoPushState()
	if !pythonTruthy(state["enabled"]) {
		reason := core.Str(state["reason"])
		if reason == "" {
			reason = "target_disabled"
		}
		return map[string]any{"enqueued": false, "reason": reason}
	}
	if platform == "" {
		platform = "chatgpt"
	}
	if source == "" {
		source = "codex_oauth"
	}
	task := CreateAccountPushTask(platform, []int{accountID}, "cpa", "codex", source, taskID, nil)
	if task == nil {
		return map[string]any{"enqueued": false, "reason": "enqueue_failed", "error": "任务创建失败"}
	}
	return map[string]any{"enqueued": true, "task_id": task["id"]}
}

func logCodexAutoPushEnqueue(accountID int, logger *TaskLogger, platform, taskID string) map[string]any {
	if platform == "" {
		platform = "chatgpt"
	}
	outcome := enqueueNVTokensPushAfterCodexOAuth(accountID, platform, taskID, "codex_oauth")
	if pythonTruthy(outcome["enqueued"]) {
		logger.Log(fmt.Sprintf("账号 %d: 已创建 NexusVault 后台推送任务", accountID))
	} else if errText := core.Str(outcome["error"]); errText != "" {
		logger.Log(fmt.Sprintf("账号 %d: NexusVault 自动推送任务创建失败，不影响 Codex OAuth: %s", accountID, errText), Level("warning"))
	}
	cpaOutcome := enqueueCPAPushAfterCodexOAuth(accountID, platform, "", "codex_oauth")
	if pythonTruthy(cpaOutcome["enqueued"]) {
		logger.Log(fmt.Sprintf("账号 %d: 已创建 CPA 后台推送任务", accountID))
	} else if errText := core.Str(cpaOutcome["error"]); errText != "" {
		logger.Log(fmt.Sprintf("账号 %d: CPA 自动推送任务创建失败，不影响 Codex OAuth: %s", accountID, errText), Level("warning"))
	}
	taskIDValue := core.Str(outcome["task_id"])
	if taskIDValue == "" {
		taskIDValue = core.Str(cpaOutcome["task_id"])
	}
	return map[string]any{
		"enqueued": pythonTruthy(outcome["enqueued"]) || pythonTruthy(cpaOutcome["enqueued"]),
		"task_id":  taskIDValue,
		"nvtokens": outcome,
		"cpa":      cpaOutcome,
	}
}

// ---- platform action task ----

func executePlatformActionTask(payload map[string]any, logger *TaskLogger) {
	if logger.IsCancelRequested() {
		logger.Finish(StatusCancelled, "任务已取消")
		return
	}
	commandPlatform := core.Str(payload["platform"])
	accountID := anyInt(payload["account_id"], 0)
	actionID := core.Str(payload["action_id"])
	params := map[string]any{}
	if raw, ok := payload["params"].(map[string]any); ok {
		for k, v := range raw {
			params[k] = v
		}
	}
	taskID := logger.TaskID
	logFn := taskLoggerLogFn(logger)
	policy := providers.LoadWorkerProxyPolicy()
	result, err := executeRuntimeActionWithWorkerProxy(
		commandPlatform, accountID, actionID, params, taskID, logFn, logger.IsCancelRequested, policy,
	)
	clearWorkerProxyScope(taskID)
	if err != nil {
		if actionID == "relogin" && err.Error() != "任务已取消" {
			persistReloginActionFailure(commandPlatform, accountID, err, "relogin")
		}
		logger.RecordError(err.Error())
		logger.Finish(StatusFailed, err.Error())
		return
	}
	if logger.IsCancelRequested() || result.Error == "任务已取消" {
		logger.Finish(StatusCancelled, "任务已取消")
		return
	}
	if !result.OK {
		logger.RecordError(result.Error)
		logger.Finish(StatusFailed, result.Error)
		return
	}
	var resultData any = result.Data
	var resultMap map[string]any
	if m, ok := result.Data.(map[string]any); ok {
		resultMap = map[string]any{}
		for k, v := range m {
			resultMap[k] = v
		}
		resultData = resultMap
	}
	if actionID == "codex_oauth_authorize" {
		quotaRefresh := refreshAccountAfterCodexOAuth(accountID, logger, params, taskID, "Codex OAuth")
		if resultMap != nil {
			resultMap["quota_refresh"] = quotaRefresh
		}
		clearWorkerProxyScope(taskID)
		autoPush := true
		if raw, exists := payload["auto_push_after_oauth"]; exists {
			autoPush = pythonTruthy(raw)
		}
		if autoPush {
			logCodexAutoPushEnqueue(accountID, logger, commandPlatform, "")
		}
	} else if actionID == "relogin" {
		accountRefresh := refreshAccountAfterRelogin(accountID, logger, params, taskID)
		if resultMap != nil {
			resultMap["account_refresh"] = accountRefresh
		}
	}
	logger.SetResultData(resultData)
	message := ""
	if resultMap != nil {
		message = core.Str(resultMap["message"])
	}
	if message != "" {
		logger.Log(message, EventType("summary"))
	}
	logger.SetProgress(1, 1)
	logger.Finish(StatusSucceeded, "")
}

// ---- generic batch pool ----

func runAccountBatch(
	accountsList []checkAccountRow,
	concurrency int,
	logger *TaskLogger,
	doOne func(acc checkAccountRow) map[string]any,
) (results []map[string]any, success int, errorsList []string, cancelled bool) {
	total := len(accountsList)
	results = []map[string]any{}
	errorsList = []string{}
	if total == 0 {
		return
	}
	workerCount := concurrency
	if workerCount > total {
		workerCount = total
	}
	if workerCount < 1 {
		workerCount = 1
	}
	jobs := make(chan checkAccountRow, total)
	outcomes := make(chan map[string]any, total)
	for _, acc := range accountsList {
		jobs <- acc
	}
	close(jobs)
	var stopScheduling atomic.Bool
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for acc := range jobs {
				if stopScheduling.Load() {
					continue
				}
				outcomes <- doOne(acc)
			}
		}()
	}
	allDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(allDone)
	}()
	pollTicker := time.NewTicker(200 * time.Millisecond)
	defer pollTicker.Stop()
	completed := 0
	handleOutcome := func(outcome map[string]any) bool {
		if pythonTruthy(outcome["cancelled"]) {
			cancelled = true
			stopScheduling.Store(true)
			return false
		}
		completed++
		if pythonTruthy(outcome["ok"]) {
			success++
		} else {
			errorText := core.Str(outcome["error"])
			if errorText == "" {
				errorText = "unknown"
			}
			errorsList = append(errorsList, errorText)
		}
		results = append(results, outcome)
		logger.SetProgress(completed, total)
		if logger.IsCancelRequested() {
			cancelled = true
			stopScheduling.Store(true)
			return false
		}
		return true
	}
loop:
	for {
		select {
		case outcome := <-outcomes:
			if !handleOutcome(outcome) {
				break loop
			}
		case <-pollTicker.C:
			if logger.IsCancelRequested() {
				cancelled = true
				stopScheduling.Store(true)
				break loop
			}
			select {
			case <-allDone:
				for {
					select {
					case outcome := <-outcomes:
						if !handleOutcome(outcome) {
							break loop
						}
					default:
						break loop
					}
				}
			default:
			}
		case <-allDone:
			for {
				select {
				case outcome := <-outcomes:
					if !handleOutcome(outcome) {
						break loop
					}
				default:
					break loop
				}
			}
		}
	}
	<-allDone
	return
}

func okAccountIDs(results []map[string]any) []int {
	out := []int{}
	for _, item := range results {
		if pythonTruthy(item["ok"]) {
			out = append(out, anyInt(item["account_id"], 0))
		}
	}
	return out
}

// ---- codex oauth batch ----

func executeCodexOAuthBatchTask(payload map[string]any, logger *TaskLogger) {
	platform := core.Str(payload["platform"])
	if platform == "" {
		platform = "chatgpt"
	}
	accountIDs := positiveIntList(payload["account_ids"])
	params := map[string]any{}
	if raw, ok := payload["params"].(map[string]any); ok {
		for k, v := range raw {
			params[k] = v
		}
	}
	autoPush := true
	if raw, exists := payload["auto_push_after_oauth"]; exists {
		autoPush = pythonTruthy(raw)
	}
	if core.Str(params["oauth_mode"]) == "" {
		params["oauth_mode"] = "browser"
	}
	if core.Str(params["browser_mode"]) == "" {
		params["browser_mode"] = "headless"
	}
	if core.Str(params["keep_browser_open"]) == "" {
		params["keep_browser_open"] = "false"
	}
	concurrency := codexOAuthBatchConcurrency(payload["concurrency"], len(accountIDs))
	taskID := logger.TaskID
	accountsList := loadAccountsForTask(platform, accountIDs)
	total := len(accountsList)
	logger.SetProgress(0, total)
	logger.Log(fmt.Sprintf("Codex OAuth 批量授权: %d 个账号，并发 %d", total, concurrency))
	if total == 0 {
		logger.SetResultData(map[string]any{"success": 0, "fail": 0, "accounts": []any{}})
		logger.Finish(StatusSucceeded, "")
		return
	}
	policy := providers.LoadWorkerProxyPolicy()
	doOne := func(acc checkAccountRow) map[string]any {
		accountID := acc.ID
		email := acc.Email
		sl := logger.WithSubtask(fmt.Sprintf("account_%d", accountID), email)
		if sl.IsCancelRequested() {
			return map[string]any{"account_id": accountID, "email": email, "cancelled": true}
		}
		sl.Log(fmt.Sprintf("%s: 开始 Codex OAuth 授权", email))
		logFn := taskLoggerLogFn(sl)
		result, err := executeRuntimeActionWithWorkerProxy(platform, accountID, "codex_oauth_authorize", params, taskID, logFn, sl.IsCancelRequested, policy)
		if err != nil {
			errorText := err.Error()
			sl.RecordError(errorText)
			sl.Log(fmt.Sprintf("%s: Codex OAuth 授权异常: %s", email, errorText), Level("error"))
			return map[string]any{"account_id": accountID, "email": email, "ok": false, "error": errorText}
		}
		if sl.IsCancelRequested() || result.Error == "任务已取消" {
			return map[string]any{"account_id": accountID, "email": email, "cancelled": true}
		}
		if !result.OK {
			errorText := strings.TrimSpace(result.Error)
			if errorText == "" {
				errorText = "Codex OAuth 授权失败"
			}
			sl.RecordError(errorText)
			sl.Log(fmt.Sprintf("%s: Codex OAuth 授权失败: %s", email, errorText), Level("error"))
			return map[string]any{"account_id": accountID, "email": email, "ok": false, "error": errorText}
		}
		sl.RecordSuccess()
		sl.Log(fmt.Sprintf("%s: Codex OAuth 授权完成", email))
		quotaRefresh := refreshAccountAfterCodexOAuth(accountID, sl, params, taskID, "Codex OAuth")
		item := map[string]any{
			"account_id": accountID, "email": email, "ok": true,
			"data": result.Data, "quota_refresh": quotaRefresh,
		}
		if autoPush {
			item["auto_push"] = logCodexAutoPushEnqueue(accountID, sl, platform, "")
		}
		return item
	}
	results, success, errorsList, cancelled := runAccountBatch(accountsList, concurrency, logger, doOne)
	clearWorkerProxyScope(taskID)
	if cancelled {
		logger.Finish(StatusCancelled, "任务已取消")
		return
	}
	resultData := map[string]any{
		"success": success, "fail": len(errorsList), "account_ids": okAccountIDs(results), "accounts": results,
	}
	logger.SetResultData(resultData)
	logger.Log(fmt.Sprintf("Codex OAuth 批量授权完成: 成功 %d 个, 失败 %d 个", success, len(errorsList)), EventType("summary"))
	if len(errorsList) > 0 && success == 0 {
		logger.Finish(StatusFailed, errorsList[0])
	} else {
		logger.Finish(StatusSucceeded, "")
	}
}

// ---- relogin batch ----

func executeReloginBatchTask(payload map[string]any, logger *TaskLogger) {
	platform := core.Str(payload["platform"])
	if platform == "" {
		platform = "chatgpt"
	}
	accountIDs := positiveIntList(payload["account_ids"])
	params := map[string]any{}
	if raw, ok := payload["params"].(map[string]any); ok {
		for k, v := range raw {
			params[k] = v
		}
	}
	actionID := core.Str(payload["action_id"])
	if actionID == "" {
		actionID = "relogin"
	}
	switch actionID {
	case "relogin", "enable_2fa", "reset_password":
	default:
		actionID = "relogin"
	}
	if core.Str(params["browser_mode"]) == "" {
		params["browser_mode"] = "headless"
	}
	if core.Str(params["keep_browser_open"]) == "" {
		params["keep_browser_open"] = "false"
	}
	concurrency := reloginBatchConcurrency(payload["concurrency"], len(accountIDs))
	taskID := logger.TaskID
	batchLabel := "批量重新登录"
	switch actionID {
	case "enable_2fa":
		batchLabel = "批量开启 2FA"
	case "reset_password":
		batchLabel = "批量重置密码"
	}
	accountsList := loadAccountsForTask(platform, accountIDs)
	total := len(accountsList)
	logger.SetProgress(0, total)
	logger.Log(fmt.Sprintf("%s: %d 个账号，并发 %d", batchLabel, total, concurrency))
	if total == 0 {
		logger.SetResultData(map[string]any{"success": 0, "fail": 0, "accounts": []any{}})
		logger.Finish(StatusSucceeded, "")
		return
	}
	doOne := func(acc checkAccountRow) map[string]any {
		accountID := acc.ID
		email := acc.Email
		sl := logger.WithSubtask(fmt.Sprintf("account_%d", accountID), email)
		return executeReloginForAccount(platform, accountID, email, params, sl, taskID, actionID)
	}
	results, success, errorsList, cancelled := runAccountBatch(accountsList, concurrency, logger, doOne)
	clearWorkerProxyScope(taskID)
	if cancelled {
		logger.Finish(StatusCancelled, "任务已取消")
		return
	}
	resultData := map[string]any{
		"success": success, "fail": len(errorsList), "account_ids": okAccountIDs(results), "accounts": results,
	}
	logger.SetResultData(resultData)
	logger.Log(fmt.Sprintf("%s完成: 成功 %d 个, 失败 %d 个", batchLabel, success, len(errorsList)), EventType("summary"))
	if len(errorsList) > 0 && success == 0 {
		logger.Finish(StatusFailed, errorsList[0])
	} else {
		logger.Finish(StatusSucceeded, "")
	}
}

// ---- account push task ----

func executeAccountPushTask(payload map[string]any, logger *TaskLogger) {
	if logger.IsCancelRequested() {
		logger.Finish(StatusCancelled, "任务已取消")
		return
	}
	platform := core.Str(payload["platform"])
	if platform == "" {
		platform = "chatgpt"
	}
	accountIDs := positiveIntList(payload["account_ids"])
	targetKey := core.Str(payload["target_key"])
	payloadFormat := core.Str(payload["payload_format"])
	source := core.Str(payload["source"])
	logger.SetProgress(0, len(accountIDs))

	pushResult := accounts.PushAccountsForTask(platform, accountIDs, targetKey, payloadFormat, source)
	if pushResult == nil {
		pushResult = map[string]any{}
	}
	if logger.IsCancelRequested() {
		logger.Finish(StatusCancelled, "任务已取消")
		return
	}
	rawItems := listOf(pushResult["items"])
	results := []map[string]any{}
	succeeded := 0
	for _, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		normalized := map[string]any{
			"account_id":  anyInt(item["account_id"], 0),
			"email":       core.Str(item["email"]),
			"ok":          pythonTruthy(item["ok"]),
			"http_status": anyInt(item["http_status"], 0),
			"error":       core.Str(item["error"]),
		}
		results = append(results, normalized)
		if pythonTruthy(normalized["ok"]) {
			succeeded++
			logger.RecordSuccess()
		} else {
			errorText := core.Str(normalized["error"])
			if errorText == "" {
				errorText = "推送失败"
			}
			logger.RecordError(errorText)
		}
	}
	if errText := core.Str(pushResult["error"]); errText != "" && len(results) == 0 {
		logger.RecordError(errText)
		logger.Log("账号后台推送失败: "+errText, Level("error"))
		logger.Finish(StatusFailed, errText)
		return
	}
	failed := len(results) - succeeded
	logger.SetProgress(len(results), len(accountIDs))
	targetLabel := targetKey
	if setting := providers.GetSettingByKey("push", targetKey); setting != nil && strings.TrimSpace(setting.DisplayName) != "" {
		targetLabel = setting.DisplayName
	} else if def, _ := providers.GetDefinition("push", targetKey); def != nil && strings.TrimSpace(def.Label) != "" {
		targetLabel = def.Label
	}
	selectedFormat := payloadFormat
	if targetKey == "cpa" {
		selectedFormat = "codex"
	} else {
		if selectedFormat == "" {
			runtime := providers.ResolveRuntimeSettings("push", targetKey, nil)
			selectedFormat = core.Str(runtime[targetKey+"_payload_format"])
		}
		if selectedFormat == "" {
			selectedFormat = "codex"
		}
	}
	resultData := map[string]any{
		"ok":             succeeded == len(results),
		"target_key":     targetKey,
		"target_label":   targetLabel,
		"payload_format": selectedFormat,
		"total":          len(results),
		"succeeded":      succeeded,
		"failed":         failed,
		"results":        results,
	}
	logger.SetResultData(resultData)
	logger.Log(fmt.Sprintf("后台推送完成: 成功 %d 个, 失败 %d 个", succeeded, failed), EventType("summary"))
	if succeeded == len(results) {
		logger.Finish(StatusSucceeded, "")
		return
	}
	firstError := "推送失败"
	for _, item := range results {
		if !pythonTruthy(item["ok"]) {
			if text := core.Str(item["error"]); text != "" {
				firstError = text
			}
			break
		}
	}
	logger.Finish(StatusFailed, firstError)
}

func sortInts(values []int) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// clearAccountRegistrationTask mirrors _clear_account_registration_task.
func clearAccountRegistrationTask(accountID int) {
	if accountID <= 0 {
		return
	}
	row, err := core.QueryOne("SELECT raw_json FROM account_security_profile WHERE account_id=?", accountID)
	if err != nil || row == nil {
		return
	}
	raw := core.ParseJSONObject(core.Str(row["raw_json"]))
	if _, exists := raw["registration_task_id"]; !exists {
		return
	}
	delete(raw, "registration_task_id")
	_, _ = core.DB().Exec("UPDATE account_security_profile SET raw_json=?, updated_at=? WHERE account_id=?",
		core.DumpJSON(raw), core.NowDB(), accountID)
}
