package tasks

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/platforms"
	"fuckgpt-go/internal/providers"
)

// runSingleAccountCheck mirrors application.tasks._run_single_account_check.
func runSingleAccountCheck(
	accountID int,
	logger *TaskLogger,
	proxy string,
	disableProxyPool bool,
	strictProxy bool,
	requestTimeoutSeconds int,
	trackInvalidAttempt bool,
) (bool, map[string]any, error) {
	chainedProxy := strings.TrimSpace(providers.ChainProxyURL(strings.TrimSpace(proxy)))
	if timeout := requestTimeoutSeconds; timeout < 5 {
		requestTimeoutSeconds = 5
	}
	account := accounts.BuildPlatformAccount(accountID)
	if account == nil {
		return false, nil, errors.New("账号不存在")
	}
	accountCopy := map[string]any{}
	for k, v := range account {
		accountCopy[k] = v
	}
	extra := map[string]any{}
	if existing, ok := account["extra"].(map[string]any); ok {
		for k, v := range existing {
			extra[k] = v
		}
	}
	extra["disable_proxy_pool"] = disableProxyPool
	extra["strict_proxy"] = strictProxy
	extra["request_timeout_seconds"] = requestTimeoutSeconds
	extra["raise_check_errors"] = true
	accountCopy["extra"] = extra
	platformName := core.Str(accountCopy["platform"])
	valid, overview := platforms.CheckAccount(platformName, accountCopy, chainedProxy, true, requestTimeoutSeconds)
	if overview == nil {
		overview = map[string]any{}
	}
	if errText := strings.TrimSpace(core.Str(overview["_error"])); errText != "" {
		return false, nil, errors.New(errText)
	}
	failureCode := core.Str(overview["failure_code"])
	countInvalid := trackInvalidAttempt
	if failureCode == "token_revoked" || failureCode == "credential_invalid" {
		countInvalid = false
	}
	recoveredToken := strings.TrimSpace(core.Str(overview["_recovered_access_token"]))
	applyOverview := map[string]any{}
	for k, v := range overview {
		if strings.HasPrefix(k, "_") {
			continue
		}
		applyOverview[k] = v
	}
	if err := accounts.ApplyCheckResult(accountID, platformName, valid, applyOverview, countInvalid, recoveredToken); err != nil {
		return false, nil, err
	}
	result := map[string]any{
		"account_id":   accountID,
		"valid":        valid,
		"platform":     platformName,
		"email":        core.Str(accountCopy["email"]),
		"failure_code": failureCode,
	}
	if logger != nil {
		label := "失效"
		switch {
		case valid:
			label = "有效"
		case failureCode == "token_revoked":
			label = "凭证失效（需重新登录）"
		case failureCode == "credential_invalid":
			label = "认证失败（需重新登录或检查代理）"
		case failureCode == "account_deactivated" || core.Str(overview["validity_status"]) == "deactivated":
			label = "账号已停用/封禁"
		}
		logger.Log(fmt.Sprintf("%s: %s", core.Str(accountCopy["email"]), label))
	}
	return valid, result, nil
}

// refreshAccountAfterCodexOAuth mirrors _refresh_account_after_codex_oauth.
func refreshAccountAfterCodexOAuth(accountID int, logger *TaskLogger, params map[string]any, scopeID string, eventLabel string) map[string]any {
	if logger == nil {
		logger = NewTaskLogger("")
	}
	if logger.IsCancelRequested() {
		return map[string]any{"ok": false, "cancelled": true}
	}
	if params == nil {
		params = map[string]any{}
	}
	proxyMode := normalizeProxyMode(core.Str(params["platform_proxy_mode"]), proxyModeDirect)
	manualProxy := strings.TrimSpace(core.Str(params["platform_proxy_value"]))
	policy := providers.LoadWorkerProxyPolicy()
	attempts := 1
	if proxyMode == proxyModeProxyService {
		attempts = policy.ReplaceMaxAttempts
		if attempts < 1 {
			attempts = 1
		}
	}
	logFn := taskLoggerLogFn(logger)
	logFn(fmt.Sprintf("%s 完成，正在刷新账号状态与额度", eventLabel), "info")
	for proxyAttempt := 1; proxyAttempt <= attempts; proxyAttempt++ {
		lease, leaseErr := func() (*workerProxyLease, error) {
			if proxyMode != proxyModeProxyService {
				return nil, nil
			}
			return acquireWorkerProxyLease(scopeID, func(msg string) { logFn(msg, "info") }, logger.IsCancelRequested, policy)
		}()
		if leaseErr != nil {
			retryable := isRetryableNetworkError(leaseErr)
			if proxyMode == proxyModeProxyService && proxyAttempt < attempts && retryable {
				logFn(fmt.Sprintf("%s 后账号刷新代理异常，换 IP 重试 (%d/%d): %v", eventLabel, proxyAttempt+1, attempts, leaseErr), "warning")
				continue
			}
			logFn(fmt.Sprintf("%s 已成功，但额度刷新失败: %v", eventLabel, leaseErr), "warning")
			return map[string]any{"ok": false, "error": leaseErr.Error()}
		}
		accountProxy := ""
		if proxyMode == proxyModeManual {
			accountProxy = manualProxy
		} else if proxyMode == proxyModeFront {
			accountProxy = providers.FrontProxyURL()
			if strings.TrimSpace(accountProxy) == "" {
				logFn(fmt.Sprintf("%s 已成功，但额度刷新失败: 前置代理模式需要先在系统设置配置前置代理", eventLabel), "warning")
				return map[string]any{"ok": false, "error": "前置代理模式需要先在系统设置配置前置代理"}
			}
		} else if lease != nil {
			accountProxy = lease.URL()
		}
		valid, result, err := runSingleAccountCheck(accountID, nil, accountProxy, true, proxyMode != proxyModeDirect, 20, false)
		if err != nil {
			if lease != nil && isRetryableNetworkError(err) {
				lease.ReportFailure()
			}
			if lease != nil {
				lease.Release()
			}
			if proxyMode == proxyModeProxyService && proxyAttempt < attempts && isRetryableNetworkError(err) {
				logFn(fmt.Sprintf("%s 后账号刷新代理异常，换 IP 重试 (%d/%d): %v", eventLabel, proxyAttempt+1, attempts, err), "warning")
				continue
			}
			logFn(fmt.Sprintf("%s 已成功，但额度刷新失败: %v", eventLabel, err), "warning")
			return map[string]any{"ok": false, "error": err.Error()}
		}
		if lease != nil {
			lease.ReportSuccess()
			lease.Release()
		}
		validText := "失效"
		if valid {
			validText = "有效"
		}
		logFn(fmt.Sprintf("%s 后账号刷新完成: %s", eventLabel, validText), "info")
		out := map[string]any{"ok": true, "valid": valid}
		for k, v := range result {
			out[k] = v
		}
		out["valid"] = valid
		return out
	}
	return map[string]any{"ok": false, "error": "额度刷新未执行"}
}

// refreshAccountAfterRelogin mirrors _refresh_account_after_relogin.
func refreshAccountAfterRelogin(accountID int, logger *TaskLogger, params map[string]any, scopeID string) map[string]any {
	return refreshAccountAfterCodexOAuth(accountID, logger, params, scopeID, "重新登录")
}

// executeReloginForAccount mirrors _execute_relogin_for_account.
func executeReloginForAccount(
	platform string,
	accountID int,
	email string,
	params map[string]any,
	logger *TaskLogger,
	scopeID string,
	actionID string,
) map[string]any {
	if actionID == "" {
		actionID = "relogin"
	}
	if logger.IsCancelRequested() {
		return map[string]any{"account_id": accountID, "email": email, "cancelled": true}
	}
	actionLabel := "重新登录"
	switch actionID {
	case "enable_2fa":
		actionLabel = "开启 2FA"
	case "reset_password":
		actionLabel = "重置密码"
	}
	logFn := taskLoggerLogFn(logger)
	failWith := func(err error, prefix string) map[string]any {
		errorText := persistReloginActionFailure(platform, accountID, err, actionID)
		logger.RecordError(errorText)
		logFn(reloginFailureLogMessage(email, prefix, errorText, nil), "error")
		return map[string]any{"account_id": accountID, "email": email, "ok": false, "error": errorText}
	}
	logFn(fmt.Sprintf("%s: 开始%s", email, actionLabel), "info")
	policy := providers.LoadWorkerProxyPolicy()
	result, err := executeRuntimeActionWithWorkerProxy(platform, accountID, actionID, params, scopeID, logFn, logger.IsCancelRequested, policy)
	if err != nil {
		return failWith(err, actionLabel+"异常")
	}
	if logger.IsCancelRequested() || result.Error == "任务已取消" {
		return map[string]any{"account_id": accountID, "email": email, "cancelled": true}
	}
	if !result.OK {
		errorText := strings.TrimSpace(result.Error)
		if errorText == "" {
			errorText = "重新登录失败"
		}
		data := result.dataMap()
		if core.Str(data["failure_code"]) == "" {
			errorText = persistReloginActionFailure(platform, accountID, errors.New(errorText), actionID)
		}
		logger.RecordError(errorText)
		logFn(reloginFailureLogMessage(email, actionLabel+"失败", errorText, data), "error")
		return map[string]any{
			"account_id": accountID, "email": email, "ok": false, "error": errorText,
			"data": safeReloginResultData(data),
		}
	}
	accountRefresh := refreshAccountAfterRelogin(accountID, logger, params, scopeID)
	logger.RecordSuccess()
	logFn(fmt.Sprintf("%s: %s完成", email, actionLabel), "info")
	return map[string]any{
		"account_id": accountID, "email": email, "ok": true,
		"data": safeReloginResultData(result.dataMap()), "account_refresh": accountRefresh,
	}
}

type checkAccountRow struct {
	ID       int
	Platform string
	Email    string
}

func executeConfiguredAccountCheckTask(payload map[string]any, logger *TaskLogger) {
	settings := getAccountCheckSettings()
	platform := core.Str(payload["platform"])
	limitValue := anyInt(payload["limit"], 0)
	if limitValue == 0 {
		limitValue = settings.BatchLimit
	}
	if limitValue < 1 {
		limitValue = 1
	}
	limit := limitValue
	automatic := pythonTruthy(payload["automatic"])
	concurrency := anyInt(payload["concurrency"], 0)
	if concurrency == 0 {
		concurrency = settings.Concurrency
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > 20 {
		concurrency = 20
	}
	requestTimeout := anyInt(payload["request_timeout_seconds"], 0)
	if requestTimeout == 0 {
		requestTimeout = settings.RequestTimeoutSeconds
	}
	if requestTimeout < 5 {
		requestTimeout = 5
	}
	if requestTimeout > 300 {
		requestTimeout = 300
	}
	accountIDs := positiveIntList(payload["account_ids"])
	reloginInvalid := pythonTruthy(payload["relogin_invalid"])
	reloginAll := pythonTruthy(payload["relogin_all"])

	// Build the account query mirroring the Python SQLModel query.
	conds := []string{}
	args := []any{}
	hasAccountIDsKey := false
	if _, exists := payload["account_ids"]; exists {
		hasAccountIDsKey = true
	}
	if len(accountIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(accountIDs)), ",")
		conds = append(conds, "accounts.id IN ("+placeholders+")")
		for _, id := range accountIDs {
			args = append(args, id)
		}
	} else if hasAccountIDsKey {
		conds = append(conds, "accounts.id = -1")
	}
	if platform != "" {
		conds = append(conds, "accounts.platform = ?")
		args = append(args, platform)
	}
	join := ""
	order := "accounts.created_at DESC, accounts.id DESC"
	if automatic {
		join = " JOIN account_status ON account_status.account_id = accounts.id"
		conds = append(conds, "COALESCE(account_status.invalid_check_count, 0) < ?")
		args = append(args, settings.InvalidCheckLimit)
		order = "account_status.checked_at ASC, accounts.id ASC"
	}
	query := "SELECT accounts.id, accounts.platform, accounts.email FROM accounts" + join
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY " + order
	if !hasAccountIDsKey {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, _ := core.QueryAll(query, args...)
	accountsList := make([]checkAccountRow, 0, len(rows))
	for _, row := range rows {
		accountsList = append(accountsList, checkAccountRow{
			ID: anyInt(row["id"], 0), Platform: core.Str(row["platform"]), Email: core.Str(row["email"]),
		})
	}
	total := len(accountsList)
	logger.SetProgress(0, total)
	if total == 0 {
		logger.SetResultData(map[string]any{"valid": 0, "invalid": 0, "error": 0})
		logger.Finish(StatusSucceeded, "")
		return
	}

	proxyMode := normalizeProxyMode(firstNonEmptyStr(core.Str(payload["platform_proxy_mode"]), settings.ProxyMode), proxyModeDirect)
	manualProxy := firstNonEmptyStr(
		strings.TrimSpace(core.Str(payload["platform_proxy_value"])),
		strings.TrimSpace(core.Str(payload["proxy"])),
		strings.TrimSpace(settings.ProxyURL),
	)
	if proxyMode == proxyModeManual && manualProxy == "" {
		logger.Finish(StatusFailed, "手动代理模式需要填写代理 URL")
		return
	}
	reloginParams := map[string]any{}
	if raw, ok := payload["relogin_params"].(map[string]any); ok {
		for k, v := range raw {
			reloginParams[k] = v
		}
	}
	if reloginInvalid || reloginAll {
		if core.Str(reloginParams["browser_mode"]) == "" {
			reloginParams["browser_mode"] = "headless"
		}
		if core.Str(reloginParams["keep_browser_open"]) == "" {
			reloginParams["keep_browser_open"] = "false"
		}
		if _, exists := reloginParams["platform_proxy_mode"]; !exists {
			reloginParams["platform_proxy_mode"] = proxyMode
		}
		if manualProxy != "" {
			if _, exists := reloginParams["platform_proxy_value"]; !exists {
				reloginParams["platform_proxy_value"] = manualProxy
			}
		}
	}
	taskID := logger.TaskID
	proxyPolicy := providers.LoadWorkerProxyPolicy()
	reloginNote := ""
	if reloginAll {
		reloginNote = "，全部密码+2FA重登刷新"
	} else if reloginInvalid {
		reloginNote = "，失效后重登"
	}
	logFn := taskLoggerLogFn(logger)
	logFn(fmt.Sprintf("账号有效性检测: %d 个，并发 %d，请求超时 %ds，代理 %s%s",
		total, concurrency, requestTimeout, proxyMode, reloginNote), "info")

	checkOne := func(acc checkAccountRow) map[string]any {
		email := acc.Email
		if logger.IsCancelRequested() {
			return map[string]any{"cancelled": true, "email": email}
		}
		attempts := 1
		if proxyMode == proxyModeProxyService {
			attempts = proxyPolicy.ReplaceMaxAttempts
			if attempts < 1 {
				attempts = 1
			}
		}
		for attempt := 1; attempt <= attempts; attempt++ {
			var lease *workerProxyLease
			proxy := ""
			if proxyMode == proxyModeManual {
				proxy = manualProxy
			} else if proxyMode == proxyModeFront {
				proxy = providers.FrontProxyURL()
				if strings.TrimSpace(proxy) == "" {
					return map[string]any{"ok": false, "email": email, "error": "前置代理模式需要先在系统设置配置前置代理"}
				}
			} else if proxyMode == proxyModeProxyService {
				acquired, err := acquireWorkerProxyLease(taskID, func(msg string) { logFn(msg, "info") }, logger.IsCancelRequested, proxyPolicy)
				if err != nil {
					retryable := isRetryableNetworkError(err)
					if attempt < attempts && retryable {
						continue
					}
					return map[string]any{"ok": false, "email": email, "error": err.Error()}
				}
				lease = acquired
				proxy = lease.URL()
			}
			checkState := func() (accountStateSnapshot, error) {
				valid, result, err := runSingleAccountCheck(int(acc.ID), nil, proxy, true, proxyMode != proxyModeDirect, requestTimeout, automatic)
				if err != nil {
					return accountStateSnapshot{}, err
				}
				data := map[string]any{}
				for k, v := range result {
					data[k] = v
				}
				return accountStateSnapshot{OK: true, Valid: boolPointer(valid), Data: data}, nil
			}
			reloginAccount := func() (accountReloginResult, error) {
				reloginPlatform := platform
				if reloginPlatform == "" {
					reloginPlatform = acc.Platform
				}
				result := executeReloginForAccount(reloginPlatform, int(acc.ID), email, reloginParams, logger, taskID, "relogin")
				var refreshed *accountStateSnapshot
				if accountRefresh, ok := result["account_refresh"].(map[string]any); ok {
					refreshOK := true
					if rawOK, exists := accountRefresh["ok"]; exists {
						refreshOK = pythonTruthy(rawOK)
					}
					var validPtr *bool
					if rawValid, exists := accountRefresh["valid"]; exists {
						if b, isBool := rawValid.(bool); isBool {
							validPtr = boolPointer(b)
						}
					}
					refreshed = &accountStateSnapshot{
						OK: refreshOK, Valid: validPtr, Data: accountRefresh,
						Error: core.Str(accountRefresh["error"]),
					}
				}
				data := map[string]any{}
				if d, ok := result["data"].(map[string]any); ok {
					for k, v := range d {
						data[k] = v
					}
				}
				return accountReloginResult{
					OK: pythonTruthy(result["ok"]), Data: data, Error: core.Str(result["error"]), Refreshed: refreshed,
				}, nil
			}
			recovery, err := checkAndRecoverAccount(checkState, reloginAccount, reloginInvalid, reloginAll, logFn, email+": ")
			if err != nil {
				if lease != nil && isRetryableNetworkError(err) {
					lease.ReportFailure()
				}
				if lease != nil {
					lease.Release()
				}
				if proxyMode == proxyModeProxyService && attempt < attempts && isRetryableNetworkError(err) {
					continue
				}
				return map[string]any{"ok": false, "email": email, "error": err.Error()}
			}
			if lease != nil {
				lease.ReportSuccess()
				lease.Release()
			}
			if recovery.ReloginAttempted {
				if logger.IsCancelRequested() || recovery.ReloginError == "任务已取消" {
					return map[string]any{"cancelled": true, "email": email}
				}
				finalValid := recovery.ReloginOK
				if recovery.Final.Valid != nil {
					finalValid = *recovery.Final.Valid
				}
				out := map[string]any{}
				for k, v := range recovery.Initial.Data {
					out[k] = v
				}
				out["ok"] = true
				out["valid"] = finalValid
				out["relogin_attempted"] = true
				out["relogin_ok"] = recovery.ReloginOK
				out["relogin_error"] = recovery.ReloginError
				return out
			}
			finalValid := recovery.Final.Valid != nil && *recovery.Final.Valid
			out := map[string]any{}
			for k, v := range recovery.Final.Data {
				out[k] = v
			}
			out["ok"] = true
			out["valid"] = finalValid
			return out
		}
		return map[string]any{"ok": false, "email": email, "error": "账号检测未执行"}
	}

	results := map[string]any{
		"valid": 0, "invalid": 0, "error": 0, "relogin_success": 0, "relogin_failed": 0,
	}
	completed := 0
	cancelled := false

	workerCount := concurrency
	if total < workerCount {
		workerCount = total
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
				outcomes <- checkOne(acc)
			}
		}()
	}
	allDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(allDone)
	}()
	pollTicker := time.NewTicker(500 * time.Millisecond)
	defer pollTicker.Stop()
loop:
	for {
		select {
		case outcome := <-outcomes:
			if pythonTruthy(outcome["cancelled"]) {
				cancelled = true
				stopScheduling.Store(true)
				break loop
			}
			processCheckOutcome(outcome, logger, results, &completed, total)
			if logger.IsCancelRequested() {
				cancelled = true
				stopScheduling.Store(true)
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
				// Drain any remaining buffered outcomes.
				for {
					select {
					case outcome := <-outcomes:
						if pythonTruthy(outcome["cancelled"]) {
							cancelled = true
							stopScheduling.Store(true)
							break loop
						}
						processCheckOutcome(outcome, logger, results, &completed, total)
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
					if pythonTruthy(outcome["cancelled"]) {
						cancelled = true
						stopScheduling.Store(true)
						break loop
					}
					processCheckOutcome(outcome, logger, results, &completed, total)
				default:
					break loop
				}
			}
		}
	}
	// Python cancels pending futures and waits for started ones before returning.
	<-allDone
	clearWorkerProxyScope(taskID)
	logger.SetResultData(results)
	if cancelled {
		logger.Finish(StatusCancelled, "任务已取消")
	} else {
		logger.Finish(StatusSucceeded, "")
	}
}

func processCheckOutcome(outcome map[string]any, logger *TaskLogger, results map[string]any, completed *int, total int) {
	email := core.Str(outcome["email"])
	logFn := taskLoggerLogFn(logger)
	if !pythonTruthy(outcome["ok"]) {
		results["error"] = anyInt(results["error"], 0) + 1
		errorText := core.Str(outcome["error"])
		if errorText == "" {
			errorText = "unknown"
		}
		logger.RecordError(errorText)
		logFn(fmt.Sprintf("%s: 检测异常: %s", email, errorText), "error")
	} else if pythonTruthy(outcome["valid"]) {
		results["valid"] = anyInt(results["valid"], 0) + 1
		if pythonTruthy(outcome["relogin_attempted"]) {
			results["relogin_success"] = anyInt(results["relogin_success"], 0) + 1
			logFn(fmt.Sprintf("%s: 失效后重登成功，当前有效", email), "info")
		} else {
			logFn(fmt.Sprintf("%s: 有效", email), "info")
		}
	} else {
		results["invalid"] = anyInt(results["invalid"], 0) + 1
		if pythonTruthy(outcome["relogin_attempted"]) {
			if pythonTruthy(outcome["relogin_ok"]) {
				results["relogin_success"] = anyInt(results["relogin_success"], 0) + 1
				logFn(fmt.Sprintf("%s: 失效后重登完成，但刷新后仍为失效", email), "warning")
			} else {
				results["relogin_failed"] = anyInt(results["relogin_failed"], 0) + 1
				errorText := core.Str(outcome["relogin_error"])
				if errorText == "" {
					errorText = "重新登录失败"
				}
				logFn(reloginFailureLogMessage(email, "失效后重登失败", errorText, nil), "error")
			}
		} else {
			logFn(fmt.Sprintf("%s: 失效", email), "warning")
		}
	}
	*completed = *completed + 1
	logger.SetProgress(*completed, total)
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// executeAccountCheckAllTask is the legacy unconfigured check-all worker.
func executeAccountCheckAllTask(payload map[string]any, logger *TaskLogger) {
	platform := core.Str(payload["platform"])
	limit := anyInt(payload["limit"], 50)
	if limit == 0 {
		limit = 50
	}
	if limit < 1 {
		limit = 1
	}
	accountIDs := positiveIntList(payload["account_ids"])
	hasAccountIDsKey := false
	if _, exists := payload["account_ids"]; exists {
		hasAccountIDsKey = true
	}
	conds := []string{}
	args := []any{}
	if len(accountIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(accountIDs)), ",")
		conds = append(conds, "id IN ("+placeholders+")")
		for _, id := range accountIDs {
			args = append(args, id)
		}
	} else if hasAccountIDsKey {
		conds = append(conds, "id = -1")
	}
	if platform != "" {
		conds = append(conds, "platform = ?")
		args = append(args, platform)
	}
	query := "SELECT id, platform, email FROM accounts"
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at DESC, id DESC"
	if !hasAccountIDsKey && len(accountIDs) == 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, _ := core.QueryAll(query, args...)
	accountsList := make([]checkAccountRow, 0, len(rows))
	for _, row := range rows {
		accountsList = append(accountsList, checkAccountRow{ID: anyInt(row["id"], 0), Platform: core.Str(row["platform"]), Email: core.Str(row["email"])})
	}
	total := len(accountsList)
	logger.SetProgress(0, total)
	if total == 0 {
		logger.SetResultData(map[string]any{"valid": 0, "invalid": 0, "error": 0})
		logger.Finish(StatusSucceeded, "")
		return
	}
	results := map[string]any{"valid": 0, "invalid": 0, "error": 0}
	completed := 0
	taskID := logger.TaskID
	proxyMode := normalizeProxyMode(core.Str(payload["platform_proxy_mode"]), proxyModeProxyService)
	manualProxy := firstNonEmptyStr(core.Str(payload["platform_proxy_value"]), core.Str(payload["proxy"]))
	proxyPolicy := providers.LoadWorkerProxyPolicy()
	logFn := taskLoggerLogFn(logger)
	for _, model := range accountsList {
		if logger.IsCancelRequested() {
			clearWorkerProxyScope(taskID)
			logger.Finish(StatusCancelled, "任务已取消")
			return
		}
		func() {
			attempts := 1
			if proxyMode == proxyModeProxyService {
				attempts = proxyPolicy.ReplaceMaxAttempts
				if attempts < 1 {
					attempts = 1
				}
			}
			valid := false
			for proxyAttempt := 1; proxyAttempt <= attempts; proxyAttempt++ {
				var lease *workerProxyLease
				accountProxy := ""
				if proxyMode == proxyModeManual {
					accountProxy = manualProxy
				} else if proxyMode == proxyModeFront {
					accountProxy = providers.FrontProxyURL()
					if strings.TrimSpace(accountProxy) == "" {
						results["error"] = anyInt(results["error"], 0) + 1
						logger.RecordError("前置代理模式需要先在系统设置配置前置代理")
						logFn(fmt.Sprintf("%s: 检测异常 前置代理未配置", model.Email), "error")
						return
					}
				} else if proxyMode == proxyModeProxyService {
					acquired, err := acquireWorkerProxyLease(taskID, func(msg string) { logFn(msg, "info") }, logger.IsCancelRequested, proxyPolicy)
					if err != nil {
						if proxyAttempt < attempts && isRetryableNetworkError(err) {
							logFn(fmt.Sprintf("%s: 检测代理异常，换 IP 重试 (%d/%d): %v", model.Email, proxyAttempt+1, attempts, err), "warning")
							continue
						}
						results["error"] = anyInt(results["error"], 0) + 1
						logger.RecordError(err.Error())
						logFn(fmt.Sprintf("%s: 检测异常 %v", model.Email, err), "error")
						return
					}
					lease = acquired
					accountProxy = lease.URL()
				}
				proxyText := "直连"
				if accountProxy != "" {
					proxyText = maskProxyURL(accountProxy)
				}
				logFn(fmt.Sprintf("%s: 账号检测代理 %s（%s）", model.Email, proxyText, proxyMode), "info")
				v, _, err := runSingleAccountCheck(model.ID, logger, accountProxy, true, proxyMode != proxyModeDirect, 20, false)
				if err != nil {
					if lease != nil && isRetryableNetworkError(err) {
						lease.ReportFailure()
					}
					if lease != nil {
						lease.Release()
					}
					if proxyMode == proxyModeProxyService && proxyAttempt < attempts && isRetryableNetworkError(err) {
						logFn(fmt.Sprintf("%s: 检测代理异常，换 IP 重试 (%d/%d): %v", model.Email, proxyAttempt+1, attempts, err), "warning")
						continue
					}
					results["error"] = anyInt(results["error"], 0) + 1
					logger.RecordError(err.Error())
					logFn(fmt.Sprintf("%s: 检测异常 %v", model.Email, err), "error")
					return
				}
				if lease != nil {
					lease.ReportSuccess()
					lease.Release()
				}
				valid = v
				break
			}
			if valid {
				results["valid"] = anyInt(results["valid"], 0) + 1
			} else {
				results["invalid"] = anyInt(results["invalid"], 0) + 1
			}
		}()
		completed++
		logger.SetProgress(completed, total)
	}
	logger.SetResultData(results)
	logger.Finish(StatusSucceeded, "")
	clearWorkerProxyScope(taskID)
}
