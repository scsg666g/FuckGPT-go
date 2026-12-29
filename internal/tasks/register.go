package tasks

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/mailboxes"
	"fuckgpt-go/internal/platforms"
	"fuckgpt-go/internal/providers"
)

var mailboxAllocationMu sync.Mutex

func registrationFailureHint(reason string) string {
	text := strings.TrimSpace(reason)
	if text == "" {
		return ""
	}
	lowered := strings.ToLower(text)
	containsAny := func(list ...string) bool {
		for _, item := range list {
			if strings.Contains(lowered, item) || strings.Contains(text, item) {
				return true
			}
		}
		return false
	}
	if strings.Contains(lowered, "account_creation_failed") {
		return "提示：OpenAI 拒绝为该邮箱域名创建账号，通常是一次性/临时邮箱域名被限制；连续失败 2 次后会自动归档为“已废弃”，请更换可用邮箱域名。"
	}
	if strings.Contains(lowered, "registration_disallowed") {
		return "提示：OpenAI 风控临时拒绝创建账号，程序会自动更换 Sentinel 证明重试；多次失败会进入待复核，可尝试更换代理出口或稍后再试。"
	}
	if strings.Contains(lowered, "api 邮箱不可用") || strings.Contains(lowered, "invalid_access") || strings.Contains(text, "已撤销") {
		return "提示：该邮箱已被邮箱服务商撤销/失效，已在启动注册前标记待复核并跳过，请更换邮箱。"
	}
	if strings.Contains(lowered, "获取 chatgpt session 失败") || strings.Contains(lowered, "unable to load site") {
		return "提示：账号资料已创建，但当前代理出口被 ChatGPT 站点限制/拦截，session 未取回；该邮箱已完成注册无法再次用于新注册，已标记待复核，请更换代理出口或手动登录处理。"
	}
	if strings.Contains(text, "授权页") || strings.Contains(text, "未提交密码/验证码") || strings.Contains(lowered, "csrf") {
		if strings.Contains(lowered, "cloudflare") || strings.Contains(text, "超时") || strings.Contains(text, "访问失败") || strings.Contains(lowered, "csrf") {
			return "提示：OpenAI 授权初始化失败（代理/网络临时问题），本次未提交密码/验证码，邮箱未被消耗，可直接重试或更换代理出口。"
		}
		return "提示：OpenAI 授权页未返回 auth_page 会话（临时问题），本次未提交密码/验证码，邮箱未被消耗，可直接重试或更换代理出口。"
	}
	if strings.Contains(lowered, "mfa_challenge") {
		return "提示：该邮箱已存在 ChatGPT 账号并开启了 2FA/MFA，无法用于新账号注册，已归档并跳过，请更换邮箱。"
	}
	if strings.Contains(lowered, "add_phone") || strings.Contains(lowered, "add-phone") {
		return "提示：该邮箱进入手机号验证步骤，无法用于新账号注册，已归档并跳过，请更换邮箱。"
	}
	if strings.Contains(lowered, "invalid_auth_step") {
		return "提示：该邮箱此前已提交过密码/验证码，无法再次发起新注册；已直接标记待复核，请更换邮箱。"
	}
	if strings.Contains(lowered, "invalid_state") || strings.Contains(lowered, "sign-in session is no longer valid") || strings.Contains(lowered, "session is no longer valid") {
		return "提示：注册会话已失效（可能是授权步骤未完成，或该邮箱此前已提交过密码/验证码）；若该邮箱尚未提交密码可重试，否则建议更换邮箱。"
	}
	if strings.Contains(lowered, "user_already_exists") || strings.Contains(lowered, "email already exists") || strings.Contains(lowered, "already registered") {
		return "提示：该邮箱已存在 ChatGPT 账号，请改用登录流程或更换邮箱。"
	}
	if strings.Contains(text, "已用尽") || strings.Contains(text, "没有可用邮箱") || strings.Contains(text, "未获取到可用邮箱") {
		return "提示：邮箱池没有可用邮箱，请添加新邮箱或将待复核邮箱恢复可用。"
	}
	if strings.Contains(text, "验证码") && containsAny("校验失败", "invalid", "incorrect", "wrong", "expired", "过期") {
		return "提示：邮箱验证码无效或已过期，请检查邮箱 API / 取码通道是否返回了最新验证码。"
	}
	if strings.Contains(text, "验证码") && (strings.Contains(text, "超时") || strings.Contains(text, "未收到") || strings.Contains(lowered, "timeout")) {
		return "提示：未在超时时间内获取到邮箱验证码，请检查邮箱 API / 取码通道是否正常。"
	}
	if strings.Contains(lowered, "sentinel") {
		return "提示：Sentinel 校验生成失败，请检查代理网络后重试或更换代理出口。"
	}
	if strings.Contains(text, "代理") && containsAny("失败", "异常", "超时", "timeout", "proxy", "获取") {
		return "提示：代理获取或连接失败，请检查代理服务 / 前置代理配置。"
	}
	return ""
}

func normalizeIdentityProvider(value string) string {
	lowered := strings.ToLower(strings.TrimSpace(value))
	switch lowered {
	case "", "email", "mail", "mailbox":
		return "mailbox"
	case "oauth", "oauth_browser", "oauth_manual", "manual_oauth":
		return "oauth_browser"
	}
	if lowered == "" {
		return "mailbox"
	}
	return lowered
}

func looksMailboxInvalid(text string) bool {
	lowered := strings.ToLower(text)
	return strings.Contains(text, "API 邮箱不可用") || strings.Contains(lowered, "api 邮箱不可用") ||
		strings.Contains(lowered, "invalid_access") || strings.Contains(text, "已撤销") ||
		strings.Contains(lowered, "mailbox_invalid")
}

func looksTransientAuthorization(text string) bool {
	lowered := strings.ToLower(text)
	if strings.Contains(lowered, "mailbox_transient") {
		return true
	}
	if strings.Contains(text, "授权会话未建立") || strings.Contains(text, "未提交密码/验证码") {
		return true
	}
	if strings.Contains(text, "授权页") && (strings.Contains(lowered, "cloudflare") || strings.Contains(text, "超时") || strings.Contains(text, "访问失败")) {
		return !strings.Contains(lowered, "invalid_auth_step")
	}
	return false
}

func looksExistingAccountFailure(text string) bool {
	lowered := strings.ToLower(text)
	if strings.Contains(lowered, "preserve_mailbox") {
		return true
	}
	if strings.Contains(text, "已有账号") || strings.Contains(text, "检测到已有账号") ||
		strings.Contains(text, "重新登录进入新账号") || strings.Contains(text, "仅用于新账号注册") {
		return true
	}
	if strings.Contains(text, "账号已开启 2FA/MFA") && strings.Contains(text, "TOTP") {
		return true
	}
	if strings.Contains(lowered, "mfa_challenge") || strings.Contains(lowered, "add_phone") ||
		strings.Contains(lowered, "add-phone") {
		return true
	}
	return false
}

func mailboxCodeTimeoutReason(errText string) string {
	if errText == "" {
		return ""
	}
	if strings.Contains(errText, "验证码超时") || strings.Contains(errText, "等待验证码超时") ||
		strings.Contains(errText, "MailboxCodeTimeout") || strings.Contains(errText, "code deadline") ||
		(strings.Contains(errText, "等待") && strings.Contains(errText, "超时")) {
		return errText
	}
	return ""
}

func nextMailboxRetryDelay(providerName string) *float64 {
	if providerName == "" {
		return nil
	}
	rows, err := core.QueryAll("SELECT status, metadata_json FROM mailbox_resources WHERE provider_name=?", providerName)
	if err != nil {
		return nil
	}
	now := time.Now().UTC()
	delays := []float64{}
	for _, row := range rows {
		status := core.Str(row["status"])
		if status == mailboxes.ResourceAllocated {
			delays = append(delays, 1.0)
		} else if status == mailboxes.ResourceAvailable {
			metadata := core.ParseJSONObject(core.Str(row["metadata_json"]))
			remaining := 0.0
			if until, ok := core.ParseTime(core.Str(metadata["cooldown_until"])); ok && until.After(now) {
				remaining = until.Sub(now).Seconds()
			}
			if remaining < 0 {
				remaining = 0
			}
			delays = append(delays, remaining)
		}
	}
	if len(delays) == 0 {
		return nil
	}
	minimum := delays[0]
	for _, value := range delays[1:] {
		if value < minimum {
			minimum = value
		}
	}
	return &minimum
}

// apiMailboxPoolAvailability returns total/selectable counts for the API
// mailbox pool file + mailbox_resources state without modifying anything.
func apiMailboxPoolAvailability(provider string) (total int, available int, errText string) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "api_mailbox"
	}
	if provider != "api_mailbox" {
		return 0, 0, ""
	}
	info := DefaultAutoRegister.apiMailboxSnapshot(provider)
	return anyInt(info["total"], 0), anyInt(info["available"], 0), core.Str(info["error"])
}

func activeMailboxAllocations(provider string) int {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "api_mailbox"
	}
	rows, err := core.QueryAll("SELECT COUNT(*) AS n FROM mailbox_resources WHERE provider_name=? AND status=?", provider, mailboxes.ResourceAllocated)
	if err != nil || len(rows) == 0 {
		return 0
	}
	return anyInt(rows[0]["n"], 0)
}

func mailboxPoolExhaustedError(text string) bool {
	lowered := strings.ToLower(text)
	return strings.Contains(lowered, "邮箱池已用尽") || strings.Contains(lowered, "邮箱池没有可用") ||
		strings.Contains(lowered, "没有可用邮箱") || strings.Contains(lowered, "未获取到可用邮箱") ||
		strings.Contains(lowered, "当前可分配 0")
}

// optional mailbox prefetch hooks (implemented by providers supporting prefetch).
type prefetchConfigurable interface {
	ConfigurePrefetch(totalNeeded, buyConcurrency, queueMax int)
}

type prefetchShutdownable interface {
	ShutdownPrefetch()
}

func intValuePtr(v int) *int { return &v }

func releaseAllocationWithOptions(allocationID, outcome, reason string, retryLimit, cooldown *int, countFailure *bool) {
	if allocationID == "" {
		return
	}
	opts := mailboxes.NewReleaseOptions(outcome, reason, retryLimit, cooldown)
	if countFailure != nil {
		opts.CountFailure = *countFailure
	}
	_, _ = mailboxes.Release(allocationID, opts)
}

type registerAccountData struct {
	Email        string
	Password     string
	UserID       string
	Region       string
	Token        string
	Status       string
	TrialEndTime int64
	Extra        map[string]any
}

type regWorkerResult struct {
	cancelled bool
	item      map[string]any
	errText   string
}

func boolStr(value bool, whenTrue, whenFalse string) string {
	if value {
		return whenTrue
	}
	return whenFalse
}

func pyObjectTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		return typed != ""
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

func executeRegisterTask(payload map[string]any, logger *TaskLogger) {
	if payload == nil {
		payload = map[string]any{}
	}
	retrySettings := getMailboxRetrySettings()
	retryLimit := retrySettings.RetryLimit
	count := anyInt(payload["count"], 1)
	if count < 1 {
		count = 1
	}
	concurrency := registrationConcurrency(payload["concurrency"], count)
	reviewMailboxTimeout := core.ConfigGet("review_mailbox_on_code_timeout", "") == "true"
	platformName := "chatgpt"
	email := ""
	if v, ok := payload["email"]; ok && v != nil {
		email = core.Str(v)
	}
	password := ""
	if v, ok := payload["password"]; ok && v != nil {
		password = core.Str(v)
	}
	extra := map[string]any{}
	if raw, ok := payload["extra"].(map[string]any); ok {
		for k, v := range raw {
			extra[k] = v
		}
	}
	extra["registration_mail_code_timeout_seconds"] = core.ConfigGet("registration_mail_code_timeout_seconds", "")
	taskID := logger.TaskID
	platformProxy, platformProxyMode := registrationPlatformProxy(payload, defaultProxyGetter)
	if platformProxyMode == proxyModeFront && strings.TrimSpace(providers.FrontProxyURL()) == "" {
		msg := "已选择前置代理，但系统设置中未配置前置代理"
		logger.Log(msg, Level("error"))
		logger.Finish(StatusFailed, msg)
		return
	}
	proxyPolicy := providers.LoadWorkerProxyPolicy()
	mailboxProxy := ""
	extra["mailbox_proxy"] = ""
	payload["extra"] = extra

	logger.SetProgress(0, count)

	if platforms.GetPlatform(platformName) == nil {
		logger.Log("致命错误: 未知平台: "+platformName, Level("error"))
		logger.Finish(StatusFailed, "未知平台: "+platformName)
		return
	}

	sharedMailbox, identityProvider, fixedMailboxAddressID, fixedMailboxAccount, initErr := initializeRegistrationMailbox(extra, payload, logger, mailboxProxy, count, concurrency)
	if initErr != nil {
		logger.Log("邮箱初始化失败: "+initErr.Error(), Level("error"))
		logger.Finish(StatusFailed, "邮箱初始化失败: "+initErr.Error())
		return
	}
	if fixedMailboxAddressID != "" && strings.TrimSpace(fixedMailboxAccount.Email) != "" {
		email = strings.TrimSpace(fixedMailboxAccount.Email)
	}
	// Pre-flight mailbox pool check for API mailbox registration: fail fast on
	// an empty pool (instead of spinning proxies for tens of minutes) and warn
	// early when the requested batch size exceeds the remaining mailboxes.
	if identityProvider == "mailbox" && fixedMailboxAddressID == "" && strings.TrimSpace(email) == "" {
		poolProvider := strings.TrimSpace(core.Str(extra["mail_provider"]))
		if poolProvider == "" {
			poolProvider = "api_mailbox"
		}
		if poolProvider == "api_mailbox" {
			totalMails, availableMails, poolErr := apiMailboxPoolAvailability(poolProvider)
			if poolErr != "" {
				logger.Log("邮箱池状态检查失败: "+poolErr, Level("warning"))
			} else if availableMails <= 0 {
				msg := fmt.Sprintf("API 邮箱池已用尽（池条目 %d，当前可分配 0）；请添加新邮箱或将待复核邮箱恢复可用", totalMails)
				logger.RecordError(msg)
				logger.Log("注册失败: "+msg+"；提示：邮箱池没有可用邮箱，请添加新邮箱或将待复核邮箱恢复可用。", Level("error"))
				logger.Finish(StatusFailed, msg)
				return
			} else if availableMails < count {
				logger.Log(fmt.Sprintf("邮箱池可用 %d 个，目标 %d 个，缺少 %d 个；当前可用邮箱用完后会提前结束并提示补充邮箱",
					availableMails, count, count-availableMails), Level("warning"))
			}
		}
	}

	autoSingleAttempt := truthyToken(core.Str(extra["_auto_register_single_attempt"]))
	maxFailedWorkers := retryLimit
	if maxFailedWorkers < 1 {
		maxFailedWorkers = 1
	}
	if autoSingleAttempt {
		maxFailedWorkers = 1
	}
	if strings.TrimSpace(email) != "" || strings.TrimSpace(core.Str(extra["api_mailbox_selected_email"])) != "" {
		// Fixed/preferred-email task: one failure must not spawn replacement
		// workers that retry the same now-archived address and burn proxies.
		maxFailedWorkers = 1
	}
	// Manual tasks with a pool select exactly `count` mailboxes: one mailbox per
	// worker slot, no replacement workers and no switching to another mailbox
	// after a normal failure. Existing-account mailboxes are archived and skipped
	// so a stale/reused pool address can never be recorded as a new registration.
	strictEmailSlots := !autoSingleAttempt &&
		identityProvider == "mailbox" &&
		fixedMailboxAddressID == "" &&
		strings.TrimSpace(email) == "" &&
		strings.TrimSpace(core.Str(extra["api_mailbox_selected_email"])) == ""
	if strictEmailSlots {
		logger.Log(fmt.Sprintf("邮箱严格绑定模式: 目标 %d 个邮箱，每个邮箱仅注册 1 次；检测到已注册过 ChatGPT 的邮箱会自动归档并切换到下一个邮箱，其他失败不会切换其他邮箱重试", count))
	}
	autoReleaseRetryLimit := retryLimit
	autoFailureCooldown := 0
	if autoSingleAttempt {
		autoReleaseRetryLimit = boundedIntValue(extra["_auto_register_release_retry_limit"], retryLimit, 1, 100)
		autoFailureCooldown = boundedIntValue(extra["_auto_register_failure_cooldown_seconds"], retrySettings.CooldownSeconds, 0, 86400)
	}

	replacementMailboxAvailable := func() bool {
		if fixedMailboxAddressID != "" {
			return false
		}
		if identityProvider != "mailbox" {
			return true
		}
		providerNames := []string{}
		currentProvider := strings.TrimSpace(core.Str(extra["mail_provider"]))
		if currentProvider != "" {
			providerNames = append(providerNames, currentProvider)
		}
		for _, item := range providers.ListEnabledSettings("mailbox") {
			key := strings.TrimSpace(item.ProviderKey)
			if key == "" {
				continue
			}
			exists := false
			for _, existing := range providerNames {
				if existing == key {
					exists = true
					break
				}
			}
			if !exists {
				providerNames = append(providerNames, key)
			}
		}
		if len(providerNames) == 0 {
			return false
		}
		if peekable, ok := sharedMailbox.(providers.PeekableMailbox); ok {
			if peeked, err := peekable.PeekEmail(); err == nil && strings.TrimSpace(peeked) != "" {
				return true
			}
		}
		for _, name := range providerNames {
			if name == "api_mailbox" {
				_, availableMails, poolErr := apiMailboxPoolAvailability(name)
				if poolErr == "" && availableMails > 0 {
					return true
				}
				continue
			}
			if nextMailboxRetryDelay(name) != nil {
				return true
			}
		}
		return false
	}

	doOne := func(index int) (out regWorkerResult) {
		if logger.IsCancelRequested() {
			return regWorkerResult{cancelled: true}
		}
		subtaskID := fmt.Sprintf("worker_%d", index+1)
		wl := logger.WithSubtask(subtaskID, fmt.Sprintf("Worker %d", index+1))
		var platformProxyLocal = platformProxy
		var proxyLease *workerProxyLease
		allocationID := ""
		allocationSucceeded := false
		savedAccountID := 0
		failureReason := ""
		existingAccountFailure := false
		var workerTrafficEvents []map[string]any
		flushWorkerTraffic := func(targetAccountID int) {
			if len(workerTrafficEvents) == 0 {
				return
			}
			pending := workerTrafficEvents
			workerTrafficEvents = nil
			items := make([]any, len(pending))
			for i, ev := range pending {
				items[i] = ev
			}
			accounts.RecordTrafficEvents(items, targetAccountID, taskID)
		}

		workerError := func(err error) regWorkerResult {
			if err == nil {
				err = errors.New("注册失败")
			}
			text := err.Error()
			failureReason = text
			existingAccountFailure = false
			if wl.IsCancelRequested() || text == "任务已取消" {
				return regWorkerResult{cancelled: true}
			}
			if proxyLease != nil && isRetryableNetworkError(err) {
				proxyLease.ReportFailure()
			}
			hint := registrationFailureHint(text)
			wl.RecordError(text)
			msg := "注册失败: " + text
			if hint != "" {
				msg += "；" + hint
			}
			wl.Log(msg, Level("error"))
			return regWorkerResult{errText: text}
		}

		defer func() {
			if rec := recover(); rec != nil {
				text := fmt.Sprint(rec)
				failureReason = text
				if wl.IsCancelRequested() || text == "任务已取消" {
					out = regWorkerResult{cancelled: true}
				} else {
					wl.RecordError(text)
					wl.Log("注册失败: "+text, Level("error"))
					out = regWorkerResult{errText: text}
				}
			}
			// finally block equivalent
			if allocationID != "" && !allocationSucceeded {
				cancelled := wl.IsCancelRequested() || failureReason == "任务已取消"
				if existingAccountFailure && !cancelled {
					reason := failureReason
					if reason == "" {
						reason = "检测到已有账号但登录认证未完成"
					}
					mailboxes.MarkExistingAccount(allocationID, reason)
				} else if autoSingleAttempt && !cancelled {
					reason := failureReason
					if reason == "" {
						reason = "注册未成功"
					}
					releaseAllocationWithOptions(allocationID, mailboxes.AllocationFailed, reason,
						intValuePtr(autoReleaseRetryLimit), intValuePtr(autoFailureCooldown), nil)
				} else {
					outcome := mailboxes.AllocationFailed
					reason := failureReason
					if cancelled {
						outcome = mailboxes.AllocationCancelled
						if reason == "" {
							reason = "任务已取消"
						}
					} else if reason == "" {
						reason = "注册未成功"
					}
					releaseAllocationWithOptions(allocationID, outcome, reason, nil, nil, newBoolPtr(false))
				}
			}
			if savedAccountID != 0 {
				clearAccountRegistrationTask(savedAccountID)
			}
			if proxyLease != nil {
				proxyLease.Release()
				proxyLease = nil
			}
			flushWorkerTraffic(0)
			wl.ClearSubtask()
		}()

		if index < count {
			wl.Log(fmt.Sprintf("开始注册第 %d/%d 个账号", index+1, count))
		} else {
			wl.Log(fmt.Sprintf("补发第 %d 个注册任务（目标成功 %d 个）", index+1-count, count))
		}

		providerName := strings.TrimSpace(core.Str(extra["mail_provider"]))
		configuredProxyAttempts := 1
		if platformProxyMode == proxyModeProxyService {
			configuredProxyAttempts = proxyPolicy.ReplaceMaxAttempts
			if configuredProxyAttempts < 1 {
				configuredProxyAttempts = 1
			}
		}
		attempts := configuredProxyAttempts
		if autoSingleAttempt {
			if attempts > 3 {
				attempts = 3
			}
		}
		maxMailboxRounds := retryLimit * 50
		if maxMailboxRounds < 50 {
			maxMailboxRounds = 50
		}
		fixedEmailSelected := strings.TrimSpace(email) != "" ||
			strings.TrimSpace(core.Str(extra["api_mailbox_selected_email"])) != ""
		if autoSingleAttempt || fixedEmailSelected {
			// A single selected/preferred email must not spin on proxy
			// preflights after it becomes archived/pending_review.
			maxMailboxRounds = 1
		}
		mailboxRound := 0
		mailboxFailures := map[string]int{}
		exhaustedMailboxes := map[string]bool{}
		transientFailures := 0
		maxTransientRetries := retryLimit
		if maxTransientRetries > 2 {
			maxTransientRetries = 2
		}
		if maxTransientRetries < 1 {
			maxTransientRetries = 1
		}
		var account *registerAccountData
		var strictMailboxAccount providers.MailboxAccount
		strictMailboxSelected := false
		postCodexOAuth := map[string]any{}
		autoCodexOAuthEnabled := truthyToken(core.Str(extra["auto_codex_oauth_after_register"]))
		poolWaitReason := ""
		poolWaitSince := time.Time{}
		poolWaitRounds := 0
		mailboxTransientRounds := 0

		for account == nil {
			mailboxRound++
			if mailboxRound > maxMailboxRounds {
				reason := failureReason
				if reason == "" {
					reason = "邮箱重试次数已达上限"
				}
				return workerError(errors.New(reason))
			}
			if wl.IsCancelRequested() {
				return regWorkerResult{cancelled: true}
			}
			// Pool exhaustion is checked BEFORE acquiring/preflighting a new
			// proxy. Previously every retry burned a proxy preflight and then
			// waited again, generating thousands of preflights while empty.
			if poolWaitReason != "" {
				providerForPool := strings.TrimSpace(providerName)
				if providerForPool == "" {
					providerForPool = "api_mailbox"
				}
				totalMails, availableMails, _ := apiMailboxPoolAvailability(providerForPool)
				activeAllocs := activeMailboxAllocations(providerForPool)
				delay := nextMailboxRetryDelay(providerName)
				if availableMails > 0 {
					poolWaitReason = ""
					poolWaitSince = time.Time{}
					poolWaitRounds = 0
				} else if delay != nil && (activeAllocs > 0 || *delay > 0.05) && time.Since(poolWaitSince) < 4*time.Minute {
					if poolWaitSince.IsZero() {
						poolWaitSince = time.Now()
					}
					waitSeconds := *delay
					if waitSeconds < 1.0 {
						waitSeconds = 1.0
					}
					if waitSeconds > 5.0 {
						waitSeconds = 5.0
					}
					poolWaitRounds++
					if poolWaitRounds == 1 || poolWaitRounds%5 == 0 {
						wl.Log(fmt.Sprintf("邮箱池暂无可用邮箱（池条目 %d，可分配 0，占用/冷却中 %d），等待 %.1f 秒后重试（上次失败原因: %s）",
							totalMails, activeAllocs, waitSeconds, truncateRunes(poolWaitReason, 160)), Level("warning"))
					}
					if sleepCancelable(waitSeconds, wl.IsCancelRequested) {
						return regWorkerResult{cancelled: true}
					}
					continue
				} else {
					reason := firstNonEmptyStr(poolWaitReason, "API 邮箱池已用尽")
					if !strings.Contains(reason, "邮箱池") {
						reason = "API 邮箱池已用尽: " + reason
					}
					return workerError(errors.New(reason))
				}
			}
			roundFailure := ""
			roundExisting := false
			roundIdentityEmail := ""
			transientMailbox := false
			roundInvalidAuthStep := false
			roundMailboxInvalid := false
			roundAccountCreationFailed := false
			roundCountFailure := true
			releasedAllocation := ""
			roundCodeTimeoutReason := ""
			proxyAttempt := 1
			for proxyAttempt <= attempts {
				if wl.IsCancelRequested() {
					return regWorkerResult{cancelled: true}
				}
				if platformProxyMode == proxyModeProxyService {
					acquired, err := acquireWorkerProxyLease(taskID, func(msg string) { wl.Log(msg) }, wl.IsCancelRequested, proxyPolicy)
					if err != nil {
						if wl.IsCancelRequested() || err.Error() == "任务已取消" {
							return regWorkerResult{cancelled: true}
						}
						return workerError(err)
					}
					proxyLease = acquired
					platformProxyLocal = acquired.URL()
				}
				roundCodeTimeoutReason = ""
				roundSuffix := fmt.Sprintf("%d.%d", mailboxRound, proxyAttempt)
				workerExtra := map[string]any{}
				for k, v := range extra {
					workerExtra[k] = v
				}
				workerExtra["_registration_round"] = roundSuffix

				wl.Log(fmt.Sprintf("ChatGPT/Codex 代理: %s（%s）",
					func() string {
						if platformProxyLocal == "" {
							return "直连"
						}
						return maskProxyURL(platformProxyLocal)
					}(), platformProxyMode))

				// ---- identity resolution + platform registration ----
				var roundAllocationID string
				attemptRegister := func(registerProxy string) (*registerAccountData, error) {
					var mailAcct providers.MailboxAccount
					var otpCb func(keyword string, timeout int, codePattern string) (string, error)
					var linkCb func(keyword string, timeout int) (string, error)
					var refreshBeforeIDs func()
					var identityMeta map[string]any
					var identityMetaFields map[string]any
					requestedEmail := email
					if identityProvider == "mailbox" {
						if sharedMailbox == nil && fixedMailboxAddressID == "" {
							return nil, errors.New("邮箱 provider 未初始化")
						}
						var allocation *mailboxes.Allocation
						var beforeIDs map[string]bool
						var beforeMu sync.RWMutex
						if fixedMailboxAddressID != "" {
							mailAcct = fixedMailboxAccount
						} else if strictEmailSlots && strictMailboxSelected {
							// Keep the same mailbox for same-slot proxy/network
							// retries instead of asking the pool for another one.
							mailAcct = strictMailboxAccount
						} else {
							mailboxAllocationMu.Lock()
							acct, getErr := sharedMailbox.GetEmail()
							if getErr != nil {
								mailboxAllocationMu.Unlock()
								return nil, getErr
							}
							mailAcct = acct
							if strictEmailSlots {
								strictMailboxAccount = acct
								strictMailboxSelected = true
							}
							mailboxAllocationMu.Unlock()
						}
						if fixedMailboxAddressID == "" && requestedEmail == "" && strings.TrimSpace(mailAcct.Email) == "" {
							providerLabel := providerName
							if providerLabel == "" {
								providerLabel = "Mailbox"
							}
							return nil, fmt.Errorf("%s 未返回可用邮箱，请检查 mailbox provider 配置或服务状态", providerLabel)
						}
						mailboxAllocationMu.Lock()
						alloc, allocErr := mailboxes.Allocate(mailAcct, providerName, platformName,
							registrationAttemptID(taskID, subtaskID, roundSuffix), taskID, subtaskID)
						mailboxAllocationMu.Unlock()
						if allocErr != nil {
							return nil, allocErr
						}
						allocation = alloc
						roundAllocationID = allocation.ID
						allocationID = allocation.ID
						if requestedEmail != "" && mailAcct.Email != "" && requestedEmail != mailAcct.Email {
							// Nothing was registered yet; release the allocation before failing.
							reason := fmt.Sprintf("传入邮箱 %s 与当前邮箱 provider 返回的 %s 不一致", requestedEmail, mailAcct.Email)
							releaseAllocationWithOptions(allocation.ID, mailboxes.AllocationFailed, reason, intValuePtr(1), intValuePtr(0), nil)
							allocationID = ""
							roundAllocationID = ""
							return nil, errors.New(reason)
						}
						ids, idsErr := sharedMailbox.GetCurrentIDs(mailAcct)
						if idsErr != nil {
							msg := idsErr.Error()
							switch {
							case looksMailboxInvalid(msg):
								releaseAllocationWithOptions(allocation.ID, mailboxes.AllocationFailed, msg, intValuePtr(1), intValuePtr(0), nil)
							case looksTransientAuthorization(msg):
								releaseAllocationWithOptions(allocation.ID, mailboxes.AllocationFailed, msg, nil, intValuePtr(0), newBoolPtr(false))
							default:
								releaseAllocationWithOptions(allocation.ID, mailboxes.AllocationFailed, msg, nil, nil, nil)
							}
							allocationID = ""
							roundAllocationID = ""
							return nil, idsErr
						}
						beforeIDs = ids
						roundIdentityEmail = mailAcct.Email
						identityMetaFields = map[string]any{
							"mailbox_allocation_id":   allocation.ID,
							"mailbox_resource_id":     allocation.ResourceID,
							"registration_attempt_id": allocation.AttemptID,
						}
						identityMeta = map[string]any{
							"identity_provider":     "mailbox",
							"email":                 mailAcct.Email,
							"mailbox_account":       map[string]any{"email": mailAcct.Email, "account_id": mailAcct.AccountID, "extra": mailAcct.Extra},
							"before_ids":            map[string]any{},
							"metadata":              identityMetaFields,
							"mailbox_allocation_id": allocation.ID,
						}
						_ = beforeIDs
						otpCb = func(keyword string, timeout int, codePattern string) (string, error) {
							beforeMu.RLock()
							baseline := beforeIDs
							beforeMu.RUnlock()
							code, err := sharedMailbox.WaitForCode(mailAcct, keyword, timeout, baseline, codePattern)
							if err != nil {
								if errors.Is(err, providers.ErrMailboxCodeTimeout) || mailboxCodeTimeoutReason(err.Error()) != "" {
									text := strings.TrimSpace(err.Error())
									if text == "" || text == providers.ErrMailboxCodeTimeout.Error() {
										text = "等待验证码超时"
									}
									roundCodeTimeoutReason = text
									return "", errors.New(text)
								}
								return "", err
							}
							return code, nil
						}
						linkCb = func(keyword string, timeout int) (string, error) {
							ids, err := sharedMailbox.GetCurrentIDs(mailAcct)
							if err != nil {
								ids = map[string]bool{}
							}
							return sharedMailbox.WaitForLink(mailAcct, keyword, timeout, ids)
						}
						refreshBeforeIDs = func() {
							ids, err := sharedMailbox.GetCurrentIDs(mailAcct)
							if err == nil {
								beforeMu.Lock()
								beforeIDs = ids
								beforeMu.Unlock()
							}
						}
					} else {
						identityMeta = map[string]any{"identity_provider": identityProvider, "email": requestedEmail}
					}

					requestExtra := map[string]any{}
					for k, v := range workerExtra {
						requestExtra[k] = v
					}
					requestExtra["mailbox_proxy"] = ""
					requestExtra["_task_id"] = taskID
					requestExtra["_subtask_id"] = subtaskID
					requestExtra["_registration_attempt_id"] = registrationAttemptID(taskID, subtaskID, roundSuffix)
					requestExtra["mail_provider"] = providerName
					requestExtra["registration_mail_code_timeout_seconds"] = core.ConfigGet("registration_mail_code_timeout_seconds", "")
					if identityMetaFields != nil {
						requestExtra["identity_metadata"] = identityMetaFields
					}
					if identityMeta != nil && requestExtra["identity"] == nil {
						requestExtra["identity"] = identityMeta
					}
					reqEmail := requestedEmail
					if fixedMailboxAddressID != "" && mailAcct.Email != "" {
						reqEmail = mailAcct.Email
					}
					passwordProvided := password != ""
					var mailboxPtr *providers.MailboxAccount
					if identityProvider == "mailbox" {
						copied := mailAcct
						mailboxPtr = &copied
					}
					req := &platforms.RegisterRequest{
						Platform:         platformName,
						ExecutorType:     firstNonEmptyStr(core.Str(payload["executor_type"]), "browser"),
						CaptchaSolver:    firstNonEmptyStr(core.Str(payload["captcha_solver"]), "auto"),
						Proxy:            registerProxy,
						Extra:            requestExtra,
						Email:            reqEmail,
						Password:         password,
						PasswordProvided: passwordProvided,
						IdentityProvider: identityProvider,
						MailboxAccount:   mailboxPtr,
						OTPCallback:      otpCb,
						LinkCallback:     linkCb,
						RefreshBeforeIDs: refreshBeforeIDs,
						Log:              func(msg string) { wl.Log(msg) },
						CancelCheck:      wl.IsCancelRequested,
					}
					res, regErr := platforms.RegisterAccount(req)
					if regErr != nil {
						return nil, regErr
					}
					if res == nil {
						return nil, errors.New("注册流程未返回账号")
					}
					data := &registerAccountData{
						Email: res.Email, Password: res.Password, UserID: res.UserID, Region: res.Region,
						Token: res.Token, Status: res.Status, TrialEndTime: res.TrialEndTime,
						Extra: map[string]any{},
					}
					for k, v := range res.Extra {
						data.Extra[k] = v
					}
					if data.Email == "" {
						data.Email = firstNonEmptyStr(mailAcct.Email, requestedEmail)
					}
					if data.Password == "" && !core.Truthy(data.Extra["password_not_set"]) {
						data.Password = password
					}
					if data.Token != "" {
						if core.Str(data.Extra["access_token"]) == "" {
							data.Extra["access_token"] = data.Token
						}
					}
					if data.Region != "" && core.Str(data.Extra["region"]) == "" {
						data.Extra["region"] = data.Region
					}
					if data.TrialEndTime > 0 {
						if _, exists := data.Extra["trial_end_time"]; !exists {
							data.Extra["trial_end_time"] = data.TrialEndTime
						}
					}
					if identityMeta != nil && data.Extra["identity"] == nil {
						data.Extra["identity"] = identityMeta
					}
					return data, nil
				}

				// Traffic metering mirrors application/tasks.py: measure each
				// registration attempt through a local StageTrafficMeter and
				// attribute the measured bytes to the saved account afterwards.
				registerEgress, registerViaFront := providers.ClassifyProxyRoute(platformProxyLocal, platformProxyMode)
				registerStarted := time.Now()
				registerProxyLocal := platformProxyLocal
				var registerMeter *providers.StageTrafficMeter
				if meter, meterErr := providers.NewStageTrafficMeter(platformProxyLocal, fmt.Sprintf("register:%s:%s", subtaskID, roundSuffix)); meterErr == nil && meter != nil {
					registerMeter = meter
					registerProxyLocal = meter.LocalURL()
				}
				var regAccount *registerAccountData
				var regErr error
				func() {
					defer func() {
						if registerMeter != nil {
							snapshot := registerMeter.Snapshot()
							registerMeter.Close()
							registerMeter = nil
							registerOK := regErr == nil && regAccount != nil
							registerErrText := ""
							if regErr != nil {
								registerErrText = regErr.Error()
							} else if regAccount == nil {
								registerErrText = "注册流程未返回账号"
							}
							ev := map[string]any{
								"task_id": taskID, "stage": "register", "egress_mode": registerEgress,
								"via_front_proxy": registerViaFront,
								"bytes_upload":    snapshot["upload_bytes"],
								"bytes_download":  snapshot["download_bytes"],
								"connections":     snapshot["connections"],
								"success":         registerOK, "error": registerErrText,
								"duration_ms": int(time.Since(registerStarted).Milliseconds()),
								"detail": map[string]any{
									"subtask_id": subtaskID, "mailbox_round": mailboxRound, "proxy_attempt": proxyAttempt,
								},
							}
							if core.ToInt(ev["bytes_upload"], 0)+core.ToInt(ev["bytes_download"], 0) > 0 || core.ToInt(ev["connections"], 0) > 0 {
								workerTrafficEvents = append(workerTrafficEvents, ev)
							}
						}
					}()
					regAccount, regErr = attemptRegister(registerProxyLocal)
				}()
				if regErr == nil {
					account = regAccount
					roundFailure = ""
					roundExisting = false
					existingAccountFailure = false
					break
				}
				roundFailure = regErr.Error()
				roundExisting = looksExistingAccountFailure(roundFailure)
				transientMailbox = looksTransientAuthorization(roundFailure)
				roundMailboxInvalid = looksMailboxInvalid(roundFailure)
				roundAccountCreationFailed = strings.Contains(strings.ToLower(roundFailure), "account_creation_failed")
				roundInvalidAuthStep = strings.Contains(strings.ToLower(roundFailure), "invalid_auth_step") || strings.Contains(strings.ToLower(roundFailure), "获取 chatgpt session 失败")
				retryableNetwork := platformProxyMode == proxyModeProxyService && proxyAttempt < attempts &&
					(isRetryableNetworkError(regErr) || transientMailbox)
				retryableRelease := retryableNetwork || (transientMailbox && !strictEmailSlots)
				roundCountFailure = !retryableRelease
				roundCancelled := wl.IsCancelRequested() || strings.Contains(roundFailure, "任务已取消")
				if roundCancelled {
					roundCountFailure = false
				}
				if roundAllocationID != "" {
					releasedAllocation = roundAllocationID
					allocationID = ""
					codeTimeoutReason := ""
					if reviewMailboxTimeout {
						codeTimeoutReason = roundCodeTimeoutReason
						if codeTimeoutReason == "" {
							codeTimeoutReason = mailboxCodeTimeoutReason(roundFailure)
						}
					}
					switch {
					case roundCancelled:
						// Cancellation is not a mailbox failure: return the mailbox
						// directly to the available pool without counting a failure.
						wl.Log("任务已取消，当前邮箱释放回可用池（不计失败次数）", Level("info"))
						releaseAllocationWithOptions(roundAllocationID, mailboxes.AllocationCancelled, "任务已取消", intValuePtr(1), intValuePtr(0), newBoolPtr(false))
					case roundExisting:
						mailboxes.MarkExistingAccount(roundAllocationID, firstNonEmptyStr(roundFailure, "检测到已有账号但登录认证未完成"))
					case codeTimeoutReason != "":
						releaseAllocationWithOptions(roundAllocationID, mailboxes.AllocationCodeTimeout, codeTimeoutReason, intValuePtr(1), intValuePtr(0), nil)
						roundInvalidAuthStep = true
					case retryableRelease:
						reason := roundFailure
						if reason == "" {
							if retryableNetwork {
								reason = "代理网络异常"
							} else {
								reason = "授权页临时验证失败"
							}
						}
						releaseAllocationWithOptions(roundAllocationID, mailboxes.AllocationFailed, reason, nil, intValuePtr(0), newBoolPtr(false))
					case roundInvalidAuthStep || roundMailboxInvalid:
						releaseAllocationWithOptions(roundAllocationID, mailboxes.AllocationFailed,
							firstNonEmptyStr(roundFailure, "invalid_auth_step"), intValuePtr(1), intValuePtr(0), nil)
					case roundAccountCreationFailed:
						rl := 2
						cd := 0
						if autoSingleAttempt {
							rl = autoReleaseRetryLimit
							cd = autoFailureCooldown
						}
						releaseAllocationWithOptions(roundAllocationID, mailboxes.AllocationFailed,
							firstNonEmptyStr(roundFailure, "account_creation_failed"), intValuePtr(rl), intValuePtr(cd), nil)
					case autoSingleAttempt:
						releaseAllocationWithOptions(roundAllocationID, mailboxes.AllocationFailed,
							firstNonEmptyStr(roundFailure, "注册未成功"), intValuePtr(autoReleaseRetryLimit), intValuePtr(autoFailureCooldown), nil)
					default:
						releaseAllocationWithOptions(roundAllocationID, mailboxes.AllocationFailed,
							firstNonEmptyStr(roundFailure, "注册未成功"), nil, nil, nil)
					}
					roundAllocationID = ""
				}
				if !retryableNetwork {
					break
				}
				if proxyLease != nil {
					proxyLease.ReportFailure()
					proxyLease.Release()
					proxyLease = nil
				}
				retryReason := "代理网络异常"
				if transientMailbox && !isRetryableNetworkError(regErr) {
					retryReason = "授权页临时验证失败"
				}
				wl.Log(fmt.Sprintf("%s，关闭当前注册实例并换 IP 重试 (%d/%d): %s",
					retryReason, proxyAttempt+1, attempts, roundFailure), Level("warning"))
				proxyAttempt++
			}
			if account != nil {
				break
			}
			failureReason = roundFailure
			existingAccountFailure = roundExisting
			mailboxKey := ""
			if roundIdentityEmail != "" {
				mailboxKey = strings.ToLower(strings.TrimSpace(roundIdentityEmail))
			}
			if mailboxKey == "" {
				mailboxKey = releasedAllocation
			}
			if proxyLease != nil {
				proxyLease.Release()
				proxyLease = nil
			}
			if releasedAllocation != "" && !roundExisting && mailboxKey != "" && roundCountFailure {
				if exhaustedMailboxes[mailboxKey] {
					return workerError(errors.New(firstNonEmptyStr(failureReason, "邮箱重试次数已达上限")))
				}
				failures := mailboxFailures[mailboxKey] + 1
				mailboxFailures[mailboxKey] = failures
				mailboxLabel := firstNonEmptyStr(roundIdentityEmail, releasedAllocation)
				failureHint := registrationFailureHint(failureReason)
				reasonText := firstNonEmptyStr(failureReason, "未知错误")
				if failures >= retryLimit {
					exhaustedMailboxes[mailboxKey] = true
					msg := fmt.Sprintf("邮箱 %s 连续失败达到重试上限 %d，已进入待复核（原因: %s）", mailboxLabel, retryLimit, reasonText)
					if failureHint != "" {
						msg += "；" + failureHint
					}
					wl.Log(msg, Level("warning"))
				}
				suffix := "，冷却结束或切换下一个邮箱后继续"
				switch {
				case roundInvalidAuthStep:
					suffix = "，已进入待复核并切换下一个邮箱后继续"
				case roundMailboxInvalid:
					suffix = "，失效邮箱已归档并切换下一个邮箱后继续"
				case roundAccountCreationFailed:
					suffix = "，连续失败 2 次后自动归档并切换下一个邮箱后继续"
				}
				if strictEmailSlots {
					suffix = "，严格邮箱模式下不再切换其他邮箱重试"
				}
				msg := fmt.Sprintf("邮箱 %s 本次失败（原因: %s）", mailboxLabel, reasonText)
				if failureHint != "" {
					msg += "；" + failureHint
				}
				msg += suffix
				wl.Log(msg, Level("warning"))
			}
			if releasedAllocation != "" && roundExisting {
				mailboxLabel := firstNonEmptyStr(roundIdentityEmail, releasedAllocation)
				reasonText := firstNonEmptyStr(roundFailure, "检测到已有账号")
				hint := registrationFailureHint(reasonText)
				msg := fmt.Sprintf("邮箱 %s 无法用于新注册，已归档并切换下一个邮箱（原因: %s）", mailboxLabel, reasonText)
				if hint != "" {
					msg += "；" + hint
				}
				wl.Log(msg, Level("warning"))
			}
			if strictEmailSlots {
				if roundExisting {
					// MarkExistingAccount archived this mailbox; clear the strict-slot cache
					// so the next loop picks a fresh mailbox from the pool.
					strictMailboxSelected = false
					strictMailboxAccount = providers.MailboxAccount{}
					continue
				}
				reason := strings.TrimSpace(failureReason)
				if reason == "" {
					reason = "注册未成功"
				}
				return workerError(errors.New(reason))
			}
			if releasedAllocation == "" && !roundExisting {
				reasonText := firstNonEmptyStr(failureReason, "未知错误")
				if mailboxPoolExhaustedError(reasonText) {
					poolWaitReason = reasonText
					poolWaitSince = time.Now()
					poolWaitRounds = 0
					continue
				}
				delay := nextMailboxRetryDelay(providerName)
				if delay == nil {
					// Transient baseline/network failures release the allocation
					// without leaving a cooldown resource behind. Don't fail the
					// whole worker (two early failures stop batch scheduling);
					// retry a few times with a short pause instead.
					if mailboxTransientRounds < 4 && (strings.Contains(reasonText, "基线失败") ||
						strings.Contains(strings.ToLower(reasonText), "mailbox_transient") ||
						strings.Contains(strings.ToLower(reasonText), "context deadline exceeded") ||
						strings.Contains(strings.ToLower(reasonText), "timeout")) {
						mailboxTransientRounds++
						wl.Log(fmt.Sprintf("邮箱接口临时失败，%.1f 秒后换邮箱重试 (%d/4): %s", 1.5, mailboxTransientRounds, truncateRunes(reasonText, 160)), Level("warning"))
						if sleepCancelable(1.5, wl.IsCancelRequested) {
							return regWorkerResult{cancelled: true}
						}
						continue
					}
					return workerError(errors.New(firstNonEmptyStr(failureReason, "没有可用邮箱")))
				}
				waitSeconds := *delay
				if waitSeconds < 0.2 {
					waitSeconds = 0.2
				}
				waitSeconds += 0.05
				if waitSeconds > 300 {
					waitSeconds = 300
				}
				failureHint := registrationFailureHint(failureReason)
				msg := fmt.Sprintf("邮箱池冷却/占用中，等待 %.1f 秒后换下一个邮箱（上次失败原因: %s）", waitSeconds, reasonText)
				if failureHint != "" {
					msg += "；" + failureHint
				}
				wl.Log(msg, Level("warning"))
				if sleepCancelable(waitSeconds, wl.IsCancelRequested) {
					return regWorkerResult{cancelled: true}
				}
				continue
			}
			if releasedAllocation != "" {
				poolWaitReason = ""
				poolWaitSince = time.Time{}
				poolWaitRounds = 0
				mailboxTransientRounds = 0
			}
			if transientMailbox {
				transientFailures++
				mailboxLabel := firstNonEmptyStr(roundIdentityEmail, releasedAllocation)
				failureHint := registrationFailureHint(failureReason)
				reasonText := firstNonEmptyStr(failureReason, "未知错误")
				msg := fmt.Sprintf("邮箱 %s 临时授权验证失败，未提交密码/验证码，邮箱保持可用并重试（原因: %s）",
					mailboxLabel, reasonText)
				if failureHint != "" {
					msg += "；" + failureHint
				}
				wl.Log(msg, Level("warning"))
				if transientFailures >= maxTransientRetries {
					return workerError(errors.New(firstNonEmptyStr(failureReason, "授权验证连续失败")))
				}
				continue
			}
		}
		if account == nil {
			return workerError(errors.New("注册流程未返回账号"))
		}
		if wl.IsCancelRequested() {
			return regWorkerResult{cancelled: true}
		}

		// ---- save account + mark allocation succeeded in one transaction ----
		if account.Extra == nil {
			account.Extra = map[string]any{}
		}
		if taskID != "" {
			securityRaw := map[string]any{}
			if existing, ok := account.Extra["security_raw"].(map[string]any); ok {
				for k, v := range existing {
					securityRaw[k] = v
				}
			}
			securityRaw["registration_task_id"] = taskID
			account.Extra["security_raw"] = securityRaw
		}
		account.Extra["account_source"] = "registration"
		account.Extra["registration_executor"] = core.Str(payload["executor_type"])
		tx, txErr := core.DB().Begin()
		if txErr != nil {
			return workerError(txErr)
		}
		savedID, saveErr := accounts.SaveAccountTx(tx, platformName, account.Email, account.Password, account.UserID, account.Extra)
		if saveErr != nil {
			_ = tx.Rollback()
			return workerError(saveErr)
		}
		if allocationID != "" {
			if err := mailboxes.SucceedTx(tx, allocationID, savedID, account.Email, platformName); err != nil {
				_ = tx.Rollback()
				return workerError(err)
			}
		}
		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			return workerError(err)
		}
		savedAccountID = savedID
		flushWorkerTraffic(savedAccountID)
		if allocationID != "" {
			allocationSucceeded = true
		}
		if proxyLease != nil {
			proxyLease.ReportSuccess()
			proxyLease.Release()
			proxyLease = nil
		}

		// ---- post-registration 2FA ----
		autoEnable2FA := truthyToken(core.Str(extra["enable_2fa_after_register"]))
		hasTOTP := strings.TrimSpace(core.Str(account.Extra["totp_secret"])) != "" || pyObjectTruthy(account.Extra["totp_enabled"])
		if autoEnable2FA && !hasTOTP {
			postRegistrationEnable2FA(platformName, account, savedAccountID, wl,
				core.Str(extra["enable_2fa_proxy_mode"]), platformProxyLocal, platformProxyMode, taskID)
		}

		// ---- post-registration codex oauth ----
		if existing, ok := account.Extra["post_codex_oauth"].(map[string]any); ok {
			for k, v := range existing {
				postCodexOAuth[k] = v
			}
		}
		if autoCodexOAuthEnabled && len(postCodexOAuth) == 0 {
			if wl.IsCancelRequested() {
				return regWorkerResult{cancelled: true}
			}
			wl.Log(fmt.Sprintf("%s 注册后执行 Codex OAuth 授权", account.Email))
			browserMode := strings.ToLower(strings.TrimSpace(core.Str(extra["codex_oauth_browser_mode"])))
			keepBrowserOpen := strings.ToLower(strings.TrimSpace(core.Str(extra["codex_oauth_keep_browser_open"])))
			browserVisible := truthyToken(core.Str(extra["browser_visible"]))
			if browserMode == "" {
				if core.Str(payload["executor_type"]) == "headed" || browserVisible {
					browserMode = "headed"
				} else {
					browserMode = "headless"
				}
			}
			oauthMode := core.Str(extra["codex_oauth_mode"])
			if oauthMode == "" {
				oauthMode = "browser"
			}
			accMap := buildActionAccountMap(savedAccountID, account)
			res, execErr := platforms.ExecuteAction(platformName, "codex_oauth_authorize", accMap, map[string]any{
				"browser_mode":      browserMode,
				"keep_browser_open": keepBrowserOpen,
				"oauth_mode":        oauthMode,
			}, &platforms.ActionOptions{
				Proxy:         platformProxyLocal,
				ProxyMode:     platformProxyMode,
				TrafficTaskID: taskID,
				Log:           func(msg string) { wl.Log(msg) },
				CancelCheck:   wl.IsCancelRequested,
			})
			if execErr != nil {
				postCodexOAuth = map[string]any{"ok": false, "error": execErr.Error()}
			} else if wl.IsCancelRequested() {
				return regWorkerResult{cancelled: true}
			} else if pythonTruthy(res["ok"]) {
				if data, ok := res["data"].(map[string]any); ok {
					for k, v := range data {
						account.Extra[k] = v
					}
				}
				merged := map[string]any{}
				for k, v := range account.Extra {
					merged[k] = v
				}
				if _, err := accounts.SaveAccount(platformName, account.Email, account.Password, account.UserID, merged); err != nil {
					return workerError(err)
				}
				postCodexOAuth = map[string]any{"ok": true}
			} else {
				errText := core.Str(res["error"])
				if errText == "" {
					errText = core.Str(res["data"])
				}
				if errText == "" {
					errText = "unknown"
				}
				postCodexOAuth = map[string]any{"ok": false, "error": errText}
			}
		}
		if len(postCodexOAuth) > 0 {
			if pythonTruthy(postCodexOAuth["ok"]) {
				wl.Log(fmt.Sprintf("%s 的 Codex OAuth 授权已完成", account.Email))
				refreshProxyMode := proxyModeDirect
				if platformProxyLocal != "" {
					refreshProxyMode = proxyModeManual
				}
				refreshAccountAfterCodexOAuth(savedAccountID, wl, map[string]any{
					"platform_proxy_mode":  refreshProxyMode,
					"platform_proxy_value": platformProxyLocal,
				}, taskID, "Codex OAuth")
				logCodexAutoPushEnqueue(savedAccountID, wl, "chatgpt", "")
			} else {
				errText := core.Str(postCodexOAuth["error"])
				if errText == "" {
					errText = "unknown"
				}
				wl.Log(fmt.Sprintf("%s 注册成功，但 Codex OAuth 授权失败: %s", account.Email, errText), Level("warning"))
			}
		}
		wl.RecordSuccess()
		if pyObjectTruthy(account.Extra["existing_account"]) {
			wl.Log(fmt.Sprintf("已有账号登录成功: %s", account.Email))
		} else {
			wl.Log(fmt.Sprintf("注册成功: %s", account.Email))
		}
		item := map[string]any{"account_id": savedAccountID, "email": account.Email}
		if autoCodexOAuthEnabled || len(postCodexOAuth) > 0 {
			if len(postCodexOAuth) > 0 {
				item["codex_oauth"] = postCodexOAuth
			} else {
				item["codex_oauth"] = map[string]any{"ok": false, "skipped": true}
			}
		}
		return regWorkerResult{item: item}
	}

	success := 0
	errorsList := []string{}
	registeredAccounts := []map[string]any{}
	failedWorkers := 0
	type doneMsg struct {
		index int
		res   regWorkerResult
	}
	resultsCh := make(chan doneMsg, concurrency+2)
	pending := map[int]bool{}
	var startedWG sync.WaitGroup
	var stopScheduling bool
	nextIndex := 0
	canDispatch := func() bool {
		if strictEmailSlots {
			// Launch exactly `count` workers (one mailbox each), never a
			// replacement worker after a failure.
			return nextIndex < count && len(pending) < concurrency && !logger.IsCancelRequested()
		}
		return success+len(pending) < count && len(pending) < concurrency && failedWorkers < maxFailedWorkers && !logger.IsCancelRequested()
	}
	launch := func(idx int) {
		pending[idx] = true
		startedWG.Add(1)
		go func() {
			defer startedWG.Done()
			res := doOne(idx)
			resultsCh <- doneMsg{index: idx, res: res}
		}()
	}
	fillWorkers := func(checkMailbox bool) {
		for canDispatch() {
			if stopScheduling {
				return
			}
			if checkMailbox && !strictEmailSlots && failedWorkers > 0 && !replacementMailboxAvailable() {
				return
			}
			idx := nextIndex
			nextIndex++
			launch(idx)
		}
	}
	cancelledPool := false
	fillWorkers(false)
	for len(pending) > 0 {
		if logger.IsCancelRequested() {
			cancelledPool = true
			logger.Finish(StatusCancelled, "任务已取消")
			break
		}
		select {
		case msg := <-resultsCh:
			if !pending[msg.index] {
				continue
			}
			delete(pending, msg.index)
			if msg.res.cancelled {
				// Wait for the outer cancellation check to finish the task.
			} else if msg.res.item != nil {
				success++
				registeredAccounts = append(registeredAccounts, msg.res.item)
			} else {
				failedWorkers++
				errorsList = append(errorsList, msg.res.errText)
			}
			logger.SetProgress(success, count)
			if logger.IsCancelRequested() {
				cancelledPool = true
				logger.Finish(StatusCancelled, "任务已取消")
				break
			}
			fillWorkers(true)
		case <-time.After(1 * time.Second):
		}
		if cancelledPool {
			break
		}
	}
	if cancelledPool {
		startedWG.Wait()
		if sharedMailbox != nil {
			func() {
				defer func() { _ = recover() }()
				providers.ShutdownMailboxPrefetch(sharedMailbox)
			}()
		}
		clearWorkerProxyScope(taskID)
		return
	}
	// Stop new dispatch and wait for every started worker before releasing slots.
	stopScheduling = true
	startedWG.Wait()
	if sharedMailbox != nil {
		if err := func() (err error) {
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("%v", rec)
				}
			}()
			providers.ShutdownMailboxPrefetch(sharedMailbox)
			return nil
		}(); err != nil {
			logger.Log("邮箱预取停止失败: "+err.Error(), Level("warning"))
		}
	}
	clearWorkerProxyScope(taskID)

	accountIDsResult := make([]int, 0, len(registeredAccounts))
	for _, item := range registeredAccounts {
		accountIDsResult = append(accountIDsResult, anyInt(item["account_id"], 0))
	}
	resultData := map[string]any{
		"success": success, "fail": len(errorsList), "account_ids": accountIDsResult, "accounts": registeredAccounts,
	}
	logger.SetResultData(resultData)
	logger.Log(fmt.Sprintf("完成: 成功 %d 个, 失败 %d 个", success, len(errorsList)), EventType("summary"))
	if logger.IsCancelRequested() {
		logger.Finish(StatusCancelled, "任务已取消")
		return
	}
	if success < count {
		errText := ""
		if len(errorsList) > 0 {
			errText = errorsList[0]
		} else {
			errText = fmt.Sprintf("未达到目标注册数量: 成功 %d/%d 个", success, count)
		}
		hint := registrationFailureHint(errText)
		msg := fmt.Sprintf("未达到目标注册数量: 成功 %d/%d 个", success, count)
		if len(errorsList) > 0 {
			msg += "；最后失败原因: " + errorsList[0]
		}
		if hint != "" {
			msg += "；" + hint
		}
		logger.Log(msg, Level("warning"))
		finalErr := errText
		if hint != "" {
			finalErr += "；" + hint
		}
		logger.Finish(StatusFailed, finalErr)
		return
	}
	logger.Finish(StatusSucceeded, "")
}

func newBoolPtr(v bool) *bool { return &v }

func registrationAttemptID(taskID, subtaskID, roundSuffix string) string {
	if taskID != "" && subtaskID != "" && roundSuffix != "" {
		return taskID + ":" + subtaskID + ":" + roundSuffix
	}
	if taskID != "" && subtaskID != "" {
		return taskID + ":" + subtaskID
	}
	return ""
}

func initializeRegistrationMailbox(
	extra map[string]any,
	payload map[string]any,
	logger *TaskLogger,
	mailboxProxy string,
	count int,
	concurrency int,
) (providers.Mailbox, string, string, providers.MailboxAccount, error) {
	identityProvider := normalizeIdentityProvider(core.Str(extra["identity_provider"]))
	if identityProvider != "mailbox" {
		return nil, identityProvider, "", providers.MailboxAccount{}, nil
	}
	fixedID := strings.TrimSpace(core.Str(extra["mailbox_address_id"]))
	if fixedID != "" {
		store := mailboxes.NewStore()
		mailbox, mailboxAccount, ctx, err := store.ResolveMailboxForAddress(fixedID, mailboxProxy, extra)
		if err != nil {
			return nil, identityProvider, fixedID, providers.MailboxAccount{}, err
		}
		provider := ""
		if accountCtx, ok := ctx["account"].(map[string]any); ok {
			provider = strings.TrimSpace(core.Str(accountCtx["provider"]))
		}
		if provider != "" {
			extra["mail_provider"] = provider
			payload["extra"] = extra
		}
		if cancellable, ok := mailbox.(providers.CancellableMailbox); ok {
			cancellable.SetCancelChecker(logger.IsCancelRequested)
		}
		fixedEmail := strings.TrimSpace(mailboxAccount.Email)
		if fixedEmail != "" {
			payload["email"] = fixedEmail
		}
		logger.Log(fmt.Sprintf("使用选中邮箱注册: %s", firstNonEmptyStr(fixedEmail, fixedID)))
		return mailbox, identityProvider, fixedID, mailboxAccount, nil
	}
	if strings.TrimSpace(core.Str(extra["mail_provider"])) == "" {
		extra["mail_provider"] = providers.DefaultProviderKey("mailbox", true)
	}
	provider := strings.TrimSpace(core.Str(extra["mail_provider"]))
	mailbox, err := providers.CreateMailbox(provider, extra, mailboxProxy)
	if err != nil {
		return nil, identityProvider, "", providers.MailboxAccount{}, err
	}
	if cancellable, ok := mailbox.(providers.CancellableMailbox); ok {
		cancellable.SetCancelChecker(logger.IsCancelRequested)
	}
	if provider == "hotmail007" && count > 1 {
		buyConcurrency := boundedIntValue(extra["hotmail007_buy_concurrency"], concurrency, 1, concurrency)
		queueMax := boundedIntValue(extra["hotmail007_prefetch_queue_max"], concurrency*2, 1, count)
		providers.ConfigureMailboxPrefetch(mailbox, count, buyConcurrency, queueMax)
	}
	return mailbox, identityProvider, "", providers.MailboxAccount{}, nil
}

func buildActionAccountMap(savedAccountID int, account *registerAccountData) map[string]any {
	accMap := accounts.BuildPlatformAccount(savedAccountID)
	if accMap == nil {
		accMap = map[string]any{
			"id": savedAccountID, "platform": "chatgpt", "email": account.Email,
			"password": account.Password, "user_id": account.UserID,
		}
	} else {
		copied := map[string]any{}
		for k, v := range accMap {
			copied[k] = v
		}
		accMap = copied
	}
	extraCopy := map[string]any{}
	for k, v := range account.Extra {
		extraCopy[k] = v
	}
	accMap["extra"] = extraCopy
	accMap["id"] = savedAccountID
	if account.Email != "" {
		accMap["email"] = account.Email
	}
	if account.Password != "" {
		accMap["password"] = account.Password
	}
	if account.UserID != "" {
		accMap["user_id"] = account.UserID
	}
	return accMap
}

func patchAccountSecurityFailure(accountID int, errorText string) {
	if accountID <= 0 {
		return
	}
	_ = accounts.PatchAccountGraph(accountID, map[string]any{
		"summary_updates": map[string]any{
			"security_raw": map[string]any{
				"totp_setup_status": "failed",
				"totp_setup_error":  truncateRunes(errorText, 500),
			},
		},
	})
}

func postRegistrationEnable2FA(
	platformName string,
	account *registerAccountData,
	savedAccountID int,
	logger *TaskLogger,
	proxyMode string,
	registrationProxy string,
	registrationProxyMode string,
	taskID string,
) {
	if logger.IsCancelRequested() {
		return
	}
	handleException := func(message string) {
		logger.Log(fmt.Sprintf("%s 注册成功，但自动开启 2FA 异常: %s", account.Email, truncateRunes(message, 240)), Level("warning"))
		patchAccountSecurityFailure(savedAccountID, message)
	}
	resolvedProxy, resolvedMode, err := resolvePostRegistration2FAProxy(proxyMode, registrationProxy)
	if err != nil {
		handleException(err.Error())
		return
	}
	proxyText := "直连"
	switch resolvedMode {
	case "direct":
		proxyText = "直连"
	case "front_proxy":
		proxyText = "前置代理 -> " + maskProxyURL(resolvedProxy)
	default:
		if resolvedProxy != "" {
			proxyText = "跟随注册代理 -> " + maskProxyURL(resolvedProxy)
		} else {
			proxyText = "跟随注册代理（直连）"
		}
	}
	logger.Log(fmt.Sprintf("%s 2FA 使用代理: %s（%s）", account.Email, proxyText, resolvedMode))
	logger.Log(fmt.Sprintf("%s 注册后执行密码验证并开启 2FA...", account.Email))
	accMap := buildActionAccountMap(savedAccountID, account)
	// Traffic metering for post-registration 2FA (stage two_fa_auto), mirroring tasks.py.
	egressMode, viaFrontProxy := providers.Classify2FAEgress(resolvedMode, resolvedProxy, registrationProxyMode)
	twoFAMeter, meterErr := providers.NewStageTrafficMeter(resolvedProxy, fmt.Sprintf("two_fa_auto:%d", savedAccountID))
	runtimeProxy := resolvedProxy
	proxyResolved := false
	if meterErr == nil && twoFAMeter != nil {
		runtimeProxy = twoFAMeter.LocalURL()
		proxyResolved = true
	}
	twoFAStarted := time.Now()
	finishTwoFATraffic := func(success bool, errText string) {
		if twoFAMeter == nil {
			return
		}
		meter := twoFAMeter
		twoFAMeter = nil
		snapshot := meter.Snapshot()
		meter.Close()
		accounts.RecordTrafficEvent(savedAccountID, "two_fa_auto", egressMode, viaFrontProxy, snapshot, success, errText,
			int(time.Since(twoFAStarted).Milliseconds()), map[string]any{
				"resolved_mode": resolvedMode, "proxy_mode": proxyMode,
			}, taskID)
	}
	res, execErr := platforms.ExecuteAction(platformName, "enable_2fa", accMap, map[string]any{
		"browser_mode":      "headless",
		"keep_browser_open": "false",
		"login_mode":        "protocol",
	}, &platforms.ActionOptions{
		Proxy:            runtimeProxy,
		ProxyResolved:    proxyResolved,
		ProxyMode:        resolvedMode,
		SkipTrafficMeter: true,
		TrafficTaskID:    taskID,
		Log:              func(msg string) { logger.Log(msg) },
		CancelCheck:      logger.IsCancelRequested,
	})
	twoFASuccess := execErr == nil && res != nil && pythonTruthy(res["ok"])
	twoFAErrText := ""
	if execErr != nil {
		twoFAErrText = execErr.Error()
	} else if !twoFASuccess && res != nil {
		twoFAErrText = firstNonEmptyStr(core.Str(res["error"]), core.Str(res["data"]), "开启 2FA 失败")
	}
	finishTwoFATraffic(twoFASuccess, twoFAErrText)
	if execErr != nil {
		handleException(execErr.Error())
		return
	}
	if logger.IsCancelRequested() {
		return
	}
	if pythonTruthy(res["ok"]) {
		if data, ok := res["data"].(map[string]any); ok {
			now := utcNowISO()
			mergedExtra := map[string]any{}
			for k, v := range account.Extra {
				mergedExtra[k] = v
			}
			for k, v := range data {
				mergedExtra[k] = v
			}
			mergedExtra["totp_setup_status"] = "succeeded"
			mergedExtra["totp_setup_error"] = ""
			mergedExtra["totp_enabled"] = true
			mergedExtra["mfa_enabled"] = true
			securityRaw := map[string]any{}
			if existing, ok := mergedExtra["security_raw"].(map[string]any); ok {
				for k, v := range existing {
					securityRaw[k] = v
				}
			}
			authMode := core.Str(data["registration_auth_mode"])
			if authMode == "" {
				authMode = "password"
			}
			securityRaw["totp_setup_status"] = "succeeded"
			securityRaw["totp_setup_error"] = ""
			securityRaw["totp_enabled_at"] = now
			securityRaw["last_login_at"] = now
			securityRaw["last_login_status"] = "succeeded"
			securityRaw["last_login_auth_mode"] = authMode
			securityRaw["last_login_failure_code"] = ""
			mergedExtra["security_raw"] = securityRaw
			if token := core.Str(data["access_token"]); token != "" {
				mergedExtra["access_token"] = token
			}
			account.Extra = mergedExtra
			if _, saveErr := accounts.SaveAccount(platformName, account.Email, account.Password, account.UserID, mergedExtra); saveErr != nil {
				handleException(saveErr.Error())
				return
			}
			logger.Log(fmt.Sprintf("%s 2FA 已开启并完成密码登录校验", account.Email))
			return
		}
	}
	errorText := "开启 2FA 返回格式无效"
	if res != nil {
		if text := core.Str(res["error"]); text != "" {
			errorText = text
		} else if text := core.Str(res["data"]); text != "" {
			errorText = text
		} else {
			errorText = "开启 2FA 失败"
		}
	}
	logger.Log(fmt.Sprintf("%s 注册成功，但自动开启 2FA 失败: %s", account.Email, truncateRunes(errorText, 240)), Level("warning"))
	patchAccountSecurityFailure(savedAccountID, errorText)
	_ = taskID
}
