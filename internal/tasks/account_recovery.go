package tasks

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/platforms"
	"fuckgpt-go/internal/providers"
)

type taskLogFunc func(message string, level string)

func taskLoggerLogFn(logger *TaskLogger) taskLogFunc {
	return func(message, level string) {
		if logger == nil {
			return
		}
		if level == "" {
			level = "info"
		}
		logger.Log(message, Level(level))
	}
}

type runtimeActionResult struct {
	OK    bool
	Data  any
	Error string
}

func (r runtimeActionResult) dataMap() map[string]any {
	if m, ok := r.Data.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// ---- action result sanitization (mirrors infrastructure.platform_runtime) ----

var (
	phoneMaskedRe = regexp.MustCompile(`^\+?\d{1,4}\*{3,}\d{2,4}$`)
	camelSplitRe  = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	multiUndersRe = regexp.MustCompile(`_+`)
)

func normalizedResultKey(key string) string {
	text := strings.ReplaceAll(strings.TrimSpace(key), "-", "_")
	text = camelSplitRe.ReplaceAllString(text, "${1}_${2}")
	text = multiUndersRe.ReplaceAllString(text, "_")
	return strings.ToLower(text)
}

func isPhoneResultKey(key string) bool {
	normalized := normalizedResultKey(key)
	compact := strings.ReplaceAll(normalized, "_", "")
	switch compact {
	case "phonebound", "hasphone", "phoneverified", "mobileverified", "msisdnverified", "telverified":
		return false
	}
	if strings.Contains(compact, "phone") {
		return true
	}
	switch compact {
	case "mobile", "mobilenumber", "mobileno", "msisdn", "tel", "telephone", "telephonenumber":
		return true
	}
	for _, part := range strings.Split(normalized, "_") {
		switch part {
		case "mobile", "msisdn", "tel", "telephone":
			return true
		}
	}
	return false
}

func isSensitiveResultKey(key string) bool {
	normalized := normalizedResultKey(key)
	compact := strings.ReplaceAll(normalized, "_", "")
	if strings.HasPrefix(normalized, "has_") {
		return false
	}
	for _, suffix := range []string{"_present", "_preview", "_masked"} {
		if strings.HasSuffix(normalized, suffix) {
			return false
		}
	}
	for _, suffix := range []string{
		"_token_count", "_token_counts", "_token_used", "_token_usage", "_token_limit",
		"_token_remaining", "_token_total", "_token_type", "_token_status", "_token_expires_at",
	} {
		if strings.HasSuffix(normalized, suffix) {
			return false
		}
	}
	switch normalized {
	case "token", "authorization", "api_key", "client_secret", "password", "secret", "cookie",
		"cookies", "credential", "credentials", "sso", "sso_rw", "wos_session", "totp_pending",
		"totp_pending_enrollment", "new_password":
		return true
	}
	switch compact {
	case "accesstoken", "refreshtoken", "idtoken", "sessiontoken", "authtoken", "apikey", "clientsecret":
		return true
	}
	if strings.HasSuffix(normalized, "_token") || strings.Contains(normalized, "_token_") ||
		strings.Contains(normalized, "cookie") {
		return true
	}
	switch normalized {
	case "new_password", "current_password", "old_password", "confirm_password", "password_hash":
		return true
	}
	return strings.HasSuffix(normalized, "_password") || strings.HasSuffix(normalized, "_secret")
}

func maskSecretValue(value any) string {
	text := core.Str(value)
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= 12 {
		return "***"
	}
	return string(runes[:6]) + "..." + string(runes[len(runes)-4:])
}

func maskPhoneNumber(value any) string {
	text := strings.TrimSpace(core.Str(value))
	if text == "" {
		return ""
	}
	if phoneMaskedRe.MatchString(text) {
		return text
	}
	digits := []rune{}
	for _, c := range text {
		if c >= '0' && c <= '9' {
			digits = append(digits, c)
		}
	}
	if len(digits) <= 8 {
		return "***"
	}
	if strings.HasPrefix(text, "+") {
		return "+" + string(digits[:3]) + "****" + string(digits[len(digits)-4:])
	}
	return string(digits[:4]) + "****" + string(digits[len(digits)-4:])
}

func sanitizeActionResult(value any, key string) any {
	phoneContext := isPhoneResultKey(key)
	switch typed := value.(type) {
	case map[string]any:
		safe := map[string]any{}
		for childKey, item := range typed {
			if isSensitiveResultKey(childKey) {
				continue
			}
			childContext := childKey
			if phoneContext && !isPhoneResultKey(childKey) {
				childContext = key
			}
			safe[childKey] = sanitizeActionResult(item, childContext)
		}
		return safe
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, sanitizeActionResult(item, key))
		}
		return out
	}
	if phoneContext {
		if _, isBool := value.(bool); !isBool {
			return maskPhoneNumber(value)
		}
	}
	return value
}

func safeActionResultData(actionID string, data any) any {
	if actionID == "codex_oauth_authorize" {
		if prepared, ok := data.(map[string]any); ok {
			copied := map[string]any{}
			for k, v := range prepared {
				copied[k] = v
			}
			for _, key := range []string{"codex_access_token", "codex_refresh_token", "codex_id_token"} {
				value, exists := copied[key]
				if !exists {
					continue
				}
				previewKey := key + "_preview"
				if core.Str(copied[previewKey]) == "" {
					copied[previewKey] = maskSecretValue(value)
				}
			}
			data = copied
		}
	}
	return sanitizeActionResult(data, "")
}

// executePlatformRuntimeAction mirrors PlatformRuntime.execute_action for the tasks layer.
func executePlatformRuntimeAction(platform string, accountID int, actionID string, params map[string]any, logFn taskLogFunc, cancelCheck func() bool) runtimeActionResult {
	if cancelCheck != nil && cancelCheck() {
		return runtimeActionResult{OK: false, Error: "任务已取消"}
	}
	proxyMode := normalizeProxyMode(core.Str(params["platform_proxy_mode"]), proxyModeDirect)
	proxyValue := strings.TrimSpace(core.Str(params["platform_proxy_value"]))
	actionProxy := resolveProxyByMode(proxyMode, proxyValue, "", defaultProxyGetter)
	if proxyMode == proxyModeProxyService && actionProxy == "" {
		return runtimeActionResult{OK: false, Error: "代理服务未返回可用代理"}
	}
	if proxyMode == proxyModeFront && actionProxy == "" {
		return runtimeActionResult{OK: false, Error: "前置代理模式需要先在系统设置配置前置代理"}
	}
	if logFn != nil && (strings.TrimSpace(core.Str(params["platform_proxy_mode"])) != "" || actionProxy != "") {
		proxyLogMode := strings.TrimSpace(core.Str(params["_proxy_log_mode"]))
		if proxyLogMode == "" {
			proxyLogMode = proxyMode
		}
		proxyText := "直连"
		if actionProxy != "" {
			proxyText = maskProxyURL(actionProxy)
		}
		logFn(fmt.Sprintf("ChatGPT/Codex 代理: %s（%s）", proxyText, proxyLogMode), "info")
	}
	account := accounts.BuildPlatformAccount(accountID)
	if account == nil || core.Str(account["platform"]) != platform {
		return runtimeActionResult{OK: false, Error: "账号不存在"}
	}
	if cancelCheck != nil && cancelCheck() {
		return runtimeActionResult{OK: false, Error: "任务已取消"}
	}
	actionParams := map[string]any{}
	for k, v := range params {
		if k == "_proxy_log_mode" || k == "_traffic_task_id" {
			continue
		}
		actionParams[k] = v
	}
	proxyLogMode := strings.TrimSpace(core.Str(params["_proxy_log_mode"]))
	if proxyLogMode == "" {
		proxyLogMode = proxyMode
	}
	opts := &platforms.ActionOptions{
		Proxy:         actionProxy,
		ProxyMode:     proxyLogMode,
		TrafficTaskID: core.Str(params["_traffic_task_id"]),
		ProxyResolved: providers.IsChainProxyURL(actionProxy),
		Log: func(msg string) {
			if logFn != nil {
				logFn(msg, "info")
			}
		},
		CancelCheck: cancelCheck,
	}
	raw, err := platforms.ExecuteAction(platform, actionID, account, actionParams, opts)
	if err != nil {
		errorText := err.Error()
		_ = accounts.ApplyActionResult(accountID, platform, actionID, map[string]any{"ok": false, "error": errorText})
		return runtimeActionResult{OK: false, Error: errorText}
	}
	if raw == nil {
		raw = map[string]any{"ok": false, "error": "平台动作返回格式无效"}
	}
	actionOK := pythonTruthy(raw["ok"])
	errorText := core.Str(raw["error"])
	data := raw["data"]
	_ = accounts.ApplyActionResult(accountID, platform, actionID, map[string]any{
		"ok": actionOK, "error": errorText, "data": data,
	})
	return runtimeActionResult{OK: actionOK, Data: safeActionResultData(actionID, data), Error: errorText}
}

// executeRuntimeActionWithWorkerProxy mirrors application.account_recovery.execute_runtime_action_with_worker_proxy.
func executeRuntimeActionWithWorkerProxy(
	platform string,
	accountID int,
	actionID string,
	params map[string]any,
	scopeID string,
	logFn taskLogFunc,
	cancelCheck func() bool,
	policy providers.WorkerProxyPolicy,
) (runtimeActionResult, error) {
	if params == nil {
		params = map[string]any{}
	}
	proxyMode := normalizeProxyMode(core.Str(params["platform_proxy_mode"]), proxyModeDirect)
	attempts := 1
	if proxyMode == proxyModeProxyService {
		attempts = policy.ReplaceMaxAttempts
		if attempts < 1 {
			attempts = 1
		}
	}
	var result runtimeActionResult
	for proxyAttempt := 1; proxyAttempt <= attempts; proxyAttempt++ {
		runtimeParams := map[string]any{}
		for k, v := range params {
			runtimeParams[k] = v
		}
		var lease *workerProxyLease
		if proxyMode == proxyModeProxyService {
			managerLog := func(msg string) {
				if logFn != nil {
					logFn(msg, "info")
				}
			}
			acquired, err := acquireWorkerProxyLease(scopeID, managerLog, cancelCheck, policy)
			if err != nil {
				return runtimeActionResult{}, err
			}
			lease = acquired
			runtimeParams["platform_proxy_mode"] = proxyModeManual
			runtimeParams["platform_proxy_value"] = lease.URL()
			runtimeParams["_proxy_log_mode"] = proxyModeProxyService
		}
		runtimeParams["_traffic_task_id"] = scopeID
		execResult := executePlatformRuntimeAction(platform, accountID, actionID, runtimeParams, logFn, cancelCheck)
		result = execResult
		retryProxy := !execResult.OK && proxyMode == proxyModeProxyService && isRetryableNetworkError(errors.New(execResult.Error))
		if lease != nil {
			if retryProxy {
				lease.ReportFailure()
			} else {
				lease.ReportSuccess()
			}
			lease.Release()
		}
		if retryProxy && proxyAttempt < attempts {
			if logFn != nil {
				logFn(fmt.Sprintf("代理网络异常，换 IP 重试 (%d/%d): %s", proxyAttempt+1, attempts, execResult.Error), "warning")
			}
			continue
		}
		return result, nil
	}
	if result.Error == "" && !result.OK {
		return runtimeActionResult{OK: false, Error: "平台动作未执行"}, nil
	}
	return result, nil
}

// ---- account state snapshots and recovery ----

type accountStateSnapshot struct {
	OK    bool
	Valid *bool
	Data  map[string]any
	Error string
}

type accountReloginResult struct {
	OK        bool
	Data      map[string]any
	Error     string
	Refreshed *accountStateSnapshot
}

type accountRecoveryOutcome struct {
	Initial          accountStateSnapshot
	Final            accountStateSnapshot
	ReloginAttempted bool
	ReloginOK        bool
	RecoveryFailed   bool
	ReloginError     string
	ReloginData      map[string]any
}

func boolPointer(value bool) *bool { return &value }

// checkAndRecoverAccount mirrors application.account_recovery.check_and_recover_account.
func checkAndRecoverAccount(
	checkState func() (accountStateSnapshot, error),
	relogin func() (accountReloginResult, error),
	reloginInvalid bool,
	reloginAll bool,
	logFn taskLogFunc,
	label string,
) (accountRecoveryOutcome, error) {
	emit := func(message, level string) {
		if logFn != nil {
			logFn(message, level)
		}
	}
	var initial accountStateSnapshot
	if reloginAll {
		initial = accountStateSnapshot{OK: true, Valid: nil}
	} else {
		var err error
		initial, err = checkState()
		if err != nil {
			return accountRecoveryOutcome{}, err
		}
	}
	outcome := accountRecoveryOutcome{Initial: initial, Final: initial}
	if reloginAll {
		outcome.ReloginAttempted = true
		emit(label+"开始使用邮箱+密码+2FA 重新登录刷新", "warning")
	} else if !reloginInvalid || !initial.OK || initial.Valid == nil || *initial.Valid {
		return outcome, nil
	} else {
		outcome.ReloginAttempted = true
		emit(label+"检测发现账号登录已失效，开始自动重新登录", "warning")
	}
	reloginResult, reloginErr := relogin()
	if reloginErr != nil {
		reloginResult = accountReloginResult{OK: false, Error: reloginErr.Error()}
	}
	outcome.ReloginOK = reloginResult.OK
	outcome.ReloginError = reloginResult.Error
	outcome.ReloginData = reloginResult.Data
	if outcome.ReloginData == nil {
		outcome.ReloginData = map[string]any{}
	}
	if !reloginResult.OK {
		outcome.RecoveryFailed = true
		errorText := reloginResult.Error
		if errorText == "" {
			errorText = "未知错误"
		}
		emit(fmt.Sprintf("%s自动重新登录失败: %s", label, errorText), "error")
		return outcome, nil
	}
	refreshAlreadyCompleted := reloginResult.Refreshed != nil
	if !refreshAlreadyCompleted {
		emit(label+"自动重新登录成功，重新刷新账号状态与额度", "info")
	}
	var refreshed accountStateSnapshot
	if refreshAlreadyCompleted {
		refreshed = *reloginResult.Refreshed
	} else {
		var checkErr error
		refreshed, checkErr = checkState()
		if checkErr != nil {
			refreshed = accountStateSnapshot{OK: false, Error: checkErr.Error()}
		}
	}
	outcome.Final = refreshed
	if refreshed.OK && refreshed.Valid != nil && !*refreshed.Valid {
		outcome.RecoveryFailed = true
		outcome.ReloginError = "自动重新登录后账号仍为失效状态"
		emit(label+outcome.ReloginError, "error")
	} else if refreshed.OK && !refreshAlreadyCompleted {
		stateLabel := "状态未确定"
		if refreshed.Valid != nil {
			if *refreshed.Valid {
				stateLabel = "有效"
			} else {
				stateLabel = "失效"
			}
		}
		emit(fmt.Sprintf("%s重新登录后刷新完成: %s", label, stateLabel), "info")
	} else if !refreshed.OK && !refreshAlreadyCompleted {
		errorText := refreshed.Error
		if errorText == "" {
			errorText = "未知错误"
		}
		emit(fmt.Sprintf("%s重新登录成功，但刷新账号状态失败: %s", label, errorText), "warning")
	}
	return outcome, nil
}

// relogin failure classification mirroring platforms.chatgpt.relogin.
type reloginFailure struct {
	Code   string
	Reason string
}

func (f reloginFailure) Message() string {
	return fmt.Sprintf("重新登录失败 [%s]: %s", f.Code, f.Reason)
}

func classifyReloginFailure(err error) reloginFailure {
	reason := ""
	if err != nil {
		reason = strings.TrimSpace(err.Error())
	}
	if reason == "" {
		reason = "未知错误"
	}
	lowered := strings.ToLower(reason)
	code := "unexpected"
	switch {
	case reason == "任务已取消" || strings.Contains(lowered, "cancel") || strings.Contains(reason, "取消"):
		code = "cancelled"
	case strings.Contains(lowered, "account_deactivated") || strings.Contains(lowered, "deactivated") ||
		strings.Contains(lowered, "deleted or disabled") || strings.Contains(reason, "削除または無効") ||
		strings.Contains(reason, "账号已停用") || strings.Contains(reason, "账号已禁用"):
		code = "account_deactivated"
	case strings.Contains(lowered, "cloudflare") || strings.Contains(lowered, "just a moment") ||
		strings.Contains(reason, "挑战页") || strings.Contains(reason, "授权页"):
		code = "network_or_proxy"
	case strings.Contains(reason, "密码") || strings.Contains(lowered, "password") || strings.Contains(lowered, "credential"):
		code = "credentials_invalid"
	case strings.Contains(lowered, "2fa") || strings.Contains(lowered, "mfa") || strings.Contains(lowered, "totp"):
		if strings.Contains(reason, "缺少") || strings.Contains(reason, "没有保存") {
			code = "totp_missing"
		} else {
			code = "mfa_failed"
		}
	case strings.Contains(reason, "验证码") || strings.Contains(lowered, "otp") || strings.Contains(reason, "邮箱") || strings.Contains(lowered, "mailbox"):
		if strings.Contains(reason, "未") || strings.Contains(reason, "不可用") {
			code = "otp_unavailable"
		} else {
			code = "otp_failed"
		}
	case strings.Contains(reason, "代理") || strings.Contains(lowered, "proxy") || strings.Contains(lowered, "network") || strings.Contains(reason, "网络"):
		code = "network_or_proxy"
	case strings.Contains(reason, "超时") || strings.Contains(lowered, "timeout") || strings.Contains(lowered, "timed out"):
		code = "timeout"
	case strings.Contains(reason, "账号不一致") || strings.Contains(lowered, "identity"):
		code = "identity_mismatch"
	case strings.Contains(lowered, "session") || strings.Contains(lowered, "token") || strings.Contains(reason, "会话"):
		code = "session_missing"
	}
	return reloginFailure{Code: code, Reason: reason}
}

func persistReloginActionFailure(platform string, accountID int, err error, actionID string) string {
	if actionID == "" {
		actionID = "relogin"
	}
	failure := classifyReloginFailure(err)
	_ = accounts.ApplyActionResult(accountID, platform, actionID, map[string]any{
		"ok": false, "error": failure.Message(),
		"data": map[string]any{"failure_code": failure.Code, "failed_at": utcNowISO()},
	})
	return failure.Message()
}

func safeReloginResultData(data map[string]any) map[string]any {
	if data == nil {
		return map[string]any{}
	}
	allowed := []string{
		"message", "remote_email", "account_id", "registration_auth_mode", "checked_at",
		"last_login_at", "last_login_status", "failure_code", "failed_at", "totp_enabled",
		"mfa_enabled", "already_enabled", "totp_setup_status",
	}
	out := map[string]any{}
	for _, key := range allowed {
		if value, ok := data[key]; ok && value != nil && core.Str(value) != "" {
			out[key] = value
		}
	}
	return out
}

func reloginFailureCode(data map[string]any, errText string) string {
	if data != nil {
		if code := strings.TrimSpace(core.Str(data["failure_code"])); code != "" {
			return code
		}
	}
	lowered := strings.ToLower(errText)
	if strings.Contains(lowered, "account_deactivated") || strings.Contains(lowered, "deleted or disabled") {
		return "account_deactivated"
	}
	return ""
}

func reloginFailureLogMessage(email, prefix, errText string, data map[string]any) string {
	text := strings.TrimSpace(errText)
	if text == "" {
		text = "重新登录失败"
	}
	code := reloginFailureCode(data, text)
	if code == "account_deactivated" {
		return fmt.Sprintf("%s: %s: 账号已封号（account_deactivated），已记录为封号状态。原因: %s", email, prefix, text)
	}
	hints := map[string]string{
		"credentials_invalid": "邮箱或密码错误，请核对密码或使用“重置密码”更新密码",
		"totp_missing":        "账号已开启 2FA 但本地缺少 TOTP 密钥，无法自动登录；请人工验证或重置 2FA",
		"mfa_failed":          "TOTP 验证码校验失败，请检查本机时间是否准确或 TOTP 密钥是否正确",
		"otp_unavailable":     "当前无法获取邮箱验证码；若账号已开启 2FA 请使用密码+2FA 登录，否则请检查邮箱绑定/取码通道",
		"otp_failed":          "邮箱验证码获取或校验失败，请检查邮箱 API/取码通道",
		"network_or_proxy":    "代理或网络异常，请更换代理出口或检查前置代理后重试",
		"timeout":             "登录超时，请检查代理网络后重试",
		"session_missing":     "登录后未能取回会话，请重试或更换代理出口",
		"identity_mismatch":   "远端账号与本地记录不一致，已中止以防串号",
		"cancelled":           "任务已取消",
	}
	if hint := strings.TrimSpace(hints[code]); hint != "" {
		return fmt.Sprintf("%s: %s: %s（提示：%s）", email, prefix, text, hint)
	}
	return fmt.Sprintf("%s: %s: %s", email, prefix, text)
}
