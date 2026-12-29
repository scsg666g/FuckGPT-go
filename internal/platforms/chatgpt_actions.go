package platforms

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

var reloginCredentialKeys = []string{
	"access_token", "refresh_token", "id_token", "session_token", "cookies", "workspace_id", "account_id",
}

var reloginCredentialKeySet = map[string]bool{
	"access_token": true, "refresh_token": true, "id_token": true, "session_token": true,
	"cookies": true, "workspace_id": true, "account_id": true,
}

func chatgptExecuteAction(actionID string, account map[string]any, ctx *actionContext) (map[string]any, error) {
	extra := accountExtra(account)
	proxy := ctx.Proxy
	resolvedAction := actionID
	switch actionID {
	case "switch_account":
		resolvedAction = "switch_desktop"
	case "get_account_state":
		resolvedAction = "query_state"
	}
	switch resolvedAction {
	case "query_state":
		data := chatgptQueryState(account, proxy)
		return map[string]any{"ok": true, "data": data}, nil
	case "switch_desktop":
		return chatgptSwitchDesktop(account, proxy, ctx)
	case "relogin", "enable_2fa":
		return chatgptReloginAction(resolvedAction, account, extra, proxy, ctx)
	case "reset_password":
		return chatgptResetPasswordAction(account, extra, proxy, ctx)
	case "codex_oauth_authorize":
		return chatgptCodexOAuthAction(account, extra, proxy, ctx)
	case "upload_cpa":
		tokenData := generateCPATokenJSON(account)
		ok, msg := uploadTokenToCPA(tokenData, strVal(ctx.Params["api_url"]), strVal(ctx.Params["api_key"]))
		return map[string]any{"ok": ok, "data": msg}, nil
	case "upload_tm":
		ok, msg := uploadAccountToTeamManager(account, strVal(ctx.Params["api_url"]), strVal(ctx.Params["api_key"]))
		return map[string]any{"ok": ok, "data": msg}, nil
	}
	return map[string]any{
		"ok": false, "data": map[string]any{"error_type": "not_supported"},
		"error": fmt.Sprintf("Unknown action: %s", actionID),
	}, nil
}

func chatgptSwitchDesktop(account map[string]any, proxy string, ctx *actionContext) (map[string]any, error) {
	extra := accountExtra(account)
	sessionTokenInput := firstNonEmptyStr(extra["session_token"], extra["sessionToken"])
	cookies := strVal(extra["cookies"])
	sessionToken := extractSessionToken(sessionTokenInput, cookies)
	if sessionToken == "" {
		return map[string]any{"ok": false, "error": "Switch to Codex desktop requires session_token"}, nil
	}
	closeOK, closeMsg := closeCodexApp()
	switchOK, switchData := switchCodexAccount(sessionToken, cookies)
	if !switchOK {
		return map[string]any{"ok": false, "error": firstNonEmptyStr(switchData["error"], "Switch failed")}, nil
	}
	remoteState := fetchChatGPTAccountState(
		chatgptAccessToken(account),
		sessionToken,
		cookies,
		chatgptAccountID(account),
		firstNonEmptyStr(extra["id_token"], extra["idToken"]),
		proxy,
	)
	localState := readCurrentCodexAccount()
	restartOK, restartMsg := restartCodexApp()
	parts := []string{firstNonEmptyStr(switchData["message"], "Codex credentials written")}
	if closeMsg != "" {
		parts = append(parts, closeMsg)
	}
	if restartMsg != "" {
		parts = append(parts, restartMsg)
	}
	data := map[string]any{
		"message":           strings.Join(parts, "."),
		"close":             map[string]any{"ok": closeOK, "message": closeMsg},
		"restart":           map[string]any{"ok": restartOK, "message": restartMsg},
		"local_app_account": localState,
		"desktop_app_state": getCodexDesktopState(),
		"remote_state":      remoteState,
		"switch_details":    switchData,
	}
	if at := strVal(remoteState["access_token"]); at != "" {
		data["access_token"] = at
	}
	if rt := strVal(remoteState["refresh_token"]); rt != "" {
		data["refresh_token"] = rt
	}
	return map[string]any{"ok": true, "data": data}, nil
}

func resolveRegistrationAuthMode(extra map[string]any) string {
	if extra == nil {
		return ""
	}
	if direct := strings.ToLower(strings.TrimSpace(strVal(extra["registration_auth_mode"]))); direct != "" {
		return direct
	}
	overview := mapVal(extra["account_overview"])
	if structured := strings.ToLower(strings.TrimSpace(strVal(overview["registration_auth_mode"]))); structured != "" {
		return structured
	}
	profile := mapVal(extra["profile"])
	if len(profile) == 0 {
		profile = mapVal(overview["profile"])
	}
	amrList := normalizedStringList(profile["amr"])
	if len(amrList) == 0 {
		amrList = normalizedStringList(overview["amr"])
	}
	for _, item := range amrList {
		if strings.Contains(strings.ToLower(item), "otp_email") {
			return "email_otp"
		}
	}
	return ""
}

// performChatGPTRelogin mirrors platforms/chatgpt/relogin.py.
type reloginRunOptions struct {
	Email             string
	Password          string
	ExpectedAccountID string
	Proxy             string
	Headless          bool
	OTPCallback       func() (string, error)
	KeepBrowserOpen   bool
	CancelCheck       func() bool
	LogFn             func(string)
	TOTPSecret        string
	TOTPPending       map[string]any
	Enable2FA         bool
	LoginMode         string
	OnCredentials     func(map[string]any)
	UserDataDir       string
	CDPURL            string
}

func performChatGPTRelogin(opts reloginRunOptions) (map[string]any, error) {
	logFn := opts.LogFn
	if logFn == nil {
		logFn = func(string) {}
	}
	if strings.TrimSpace(opts.Email) == "" {
		return nil, &chatGPTReloginError{Failure: reloginFailure{Code: "email_missing", Reason: "本地账号缺少邮箱"}}
	}
	if strings.TrimSpace(opts.Password) == "" && opts.OTPCallback == nil {
		return nil, &chatGPTReloginError{Failure: reloginFailure{Code: "credentials_missing", Reason: "既没有可用密码，也没有绑定可收验证码的邮箱"}}
	}
	mode := strings.ToLower(strings.TrimSpace(opts.LoginMode))
	if mode != "auto" && mode != "protocol" && mode != "browser" {
		mode = "auto"
	}
	var protocolFailure *chatGPTReloginError
	canProtocolLogin := strings.TrimSpace(opts.Password) != "" || opts.OTPCallback != nil
	if mode == "protocol" && !canProtocolLogin {
		return nil, &chatGPTReloginError{Failure: reloginFailure{Code: "credentials_missing", Reason: "协议登录缺少密码和可收码邮箱"}}
	}
	// Passwordless accounts (created via email OTP signup) can still use the
	// protocol login: loginExisting switches to passwordless/send-otp and
	// consumes the email OTP callback. Previously they fell through to the
	// slow browser login state machine, which timed out during post-register
	// 2FA enablement.
	if (mode == "auto" || mode == "protocol") && canProtocolLogin {
		result, err := ChatGPTLoginExisting(ProtocolLoginOptions{
			Email:         strings.TrimSpace(opts.Email),
			Password:      opts.Password,
			TOTPSecret:    opts.TOTPSecret,
			TOTPPending:   opts.TOTPPending,
			Enable2FA:     opts.Enable2FA,
			Proxy:         opts.Proxy,
			Log:           logFn,
			CancelCheck:   opts.CancelCheck,
			OTPCallback:   opts.OTPCallback,
			OnCredentials: opts.OnCredentials,
		})
		if err == nil {
			validated, verr := validateReloginResult(result, strings.TrimSpace(opts.Email), strings.TrimSpace(opts.ExpectedAccountID))
			if verr == nil {
				return validated, nil
			}
			err = verr
		}
		failure := classifyReloginFailure(err)
		protocolFailure = &chatGPTReloginError{Failure: failure}
		if mode == "protocol" || failure.Code == "account_deactivated" || failure.Code == "credentials_invalid" || failure.Code == "totp_missing" {
			return nil, protocolFailure
		}
		logFn(fmt.Sprintf("协议登录未完成，回退浏览器登录: %s", truncateText(failure.Message(), 240)))
	}
	// Browser fallback.
	browserResult, browserErr := chatGPTBrowserLoginExisting(opts)
	if browserErr == nil {
		validated, verr := validateReloginResult(browserResult, strings.TrimSpace(opts.Email), strings.TrimSpace(opts.ExpectedAccountID))
		if verr != nil {
			browserErr = verr
		} else {
			if opts.OnCredentials != nil {
				copyMap := map[string]any{}
				for k, v := range validated {
					copyMap[k] = v
				}
				opts.OnCredentials(copyMap)
			}
			return validated, nil
		}
	}
	if protocolFailure != nil {
		return nil, protocolFailure
	}
	return nil, &chatGPTReloginError{Failure: classifyReloginFailure(browserErr)}
}

func persistPasswordResetState(account map[string]any, status, errText, password, resetAt string, required bool, extraSecurity map[string]any) {
	accountID := accountID(account)
	if accountID <= 0 {
		return
	}
	securityUpdate := map[string]any{
		"password_reset_status":   status,
		"password_reset_error":    truncateText(errText, 500),
		"password_reset_required": required,
		"password_reset_at":       resetAt,
	}
	for k, v := range extraSecurity {
		securityUpdate[k] = v
	}
	patch := map[string]any{
		"summary_updates": map[string]any{"security_raw": securityUpdate},
	}
	if password != "" {
		_, _ = accounts.SaveAccount(
			firstNonEmptyStr(account["platform"], "chatgpt"),
			accountEmail(account), password, accountUserID(account), accountExtra(account),
		)
	}
	_ = accounts.PatchAccountGraph(accountID, patch)
}

func persistTotpPendingFailure(account map[string]any, pendingRaw any, errText string) {
	accountID := accountID(account)
	if accountID <= 0 {
		return
	}
	pendingText := ""
	switch p := pendingRaw.(type) {
	case map[string]any:
		if len(p) > 0 {
			pendingText = marshalCompact(p)
		}
	case string:
		pendingText = strings.TrimSpace(p)
	}
	patch := map[string]any{
		"summary_updates": map[string]any{
			"security_raw": map[string]any{
				"totp_setup_status": "failed",
				"totp_setup_error":  truncateText(errText, 500),
			},
		},
	}
	if pendingText != "" {
		patch["credential_updates"] = map[string]any{"totp_pending_enrollment": pendingText}
	}
	_ = accounts.PatchAccountGraph(accountID, patch)
}

func generateResetPassword() string {
	chars := []rune(randomCharset(12, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"))
	chars = append(chars, 'A', 'a', '2', '#')
	shuffleRunes(chars)
	return string(chars)
}

func buildAccountOTPCallback(account map[string]any, proxy string, timeout int) (func() (string, error), error) {
	extra := accountExtra(account)
	identity := mapVal(extra["identity"])
	mailboxSnap := mapVal(identity["mailbox"])
	providerName := strings.TrimSpace(firstNonEmptyStr(
		mailboxSnap["provider"], extra["mail_provider"], extra["mailbox_provider"], extra["provider"],
	))
	if providerName == "" {
		// Account graph stores mailbox provider bindings under provider_accounts;
		// fall back to them so actions like reset_password / relogin can rebuild
		// the mailbox OTP callback even when mail_provider wasn't saved in extra.
		for _, raw := range listVal(extra["provider_accounts"]) {
			pa := mapVal(raw)
			if len(pa) == 0 {
				continue
			}
			if pn := strings.TrimSpace(firstNonEmptyStr(pa["provider_name"], pa["provider"])); pn != "" {
				providerName = pn
				break
			}
		}
	}
	email := strings.TrimSpace(firstNonEmptyStr(mailboxSnap["email"], accountEmail(account)))
	resourceID := strings.TrimSpace(strVal(mailboxSnap["account_id"]))
	if providerName == "" {
		return nil, fmt.Errorf("未配置邮箱 provider")
	}
	factory := providers.MailboxFactoryByName(providerName)
	if factory == nil {
		return nil, fmt.Errorf("邮箱 provider 未注册: %s", providerName)
	}
	mailboxExtra := map[string]any{}
	for k, v := range extra {
		mailboxExtra[k] = v
	}
	var providerAccount map[string]any
	for _, raw := range listVal(extra["provider_accounts"]) {
		pa := mapVal(raw)
		if len(pa) == 0 {
			continue
		}
		if strings.TrimSpace(firstNonEmptyStr(pa["provider_name"], pa["provider"])) == providerName {
			providerAccount = pa
			break
		}
	}
	if providerAccount == nil {
		if pa := mapVal(identity["provider_account"]); len(pa) > 0 {
			providerAccount = pa
		}
	}
	if providerAccount != nil {
		creds := mapVal(providerAccount["credentials"])
		for k, v := range creds {
			mailboxExtra[k] = v
		}
		if strings.TrimSpace(strVal(providerAccount["login_identifier"])) != "" && email == "" {
			email = strings.TrimSpace(strVal(providerAccount["login_identifier"]))
		}
	}
	mailbox, err := factory(mailboxExtra, proxy)
	if err != nil {
		return nil, err
	}
	ma := providers.MailboxAccount{Email: email, AccountID: resourceID, Extra: map[string]any{}}
	if providerAccount != nil {
		ma.Extra["provider_account"] = providerAccount
	}
	if pr := mapVal(identity["provider_resource"]); len(pr) > 0 {
		ma.Extra["provider_resource"] = pr
	} else {
		for _, raw := range listVal(extra["provider_resources"]) {
			pr := mapVal(raw)
			if len(pr) > 0 {
				ma.Extra["provider_resource"] = pr
				break
			}
		}
	}
	beforeIDs, err := mailbox.GetCurrentIDs(ma)
	if err != nil {
		beforeIDs = map[string]bool{}
	}
	if timeout <= 0 {
		timeout = 180
	}
	return func() (string, error) {
		return mailbox.WaitForCode(ma, "", timeout, beforeIDs, "")
	}, nil
}

func actionOTPCallback(account map[string]any, proxy string, ctx *actionContext, timeout int) (func() (string, error), error) {
	if ctx != nil && ctx.HasOTPCallback && ctx.OTPCallback != nil {
		cb := ctx.OTPCallback
		return func() (string, error) {
			return cb("", timeout, "")
		}, nil
	}
	return buildAccountOTPCallback(account, proxy, timeout)
}

func chatgptResetPasswordAction(account map[string]any, extra map[string]any, proxy string, ctx *actionContext) (map[string]any, error) {
	if strings.TrimSpace(accountEmail(account)) == "" {
		return map[string]any{
			"ok": false, "error": "本地账号缺少邮箱，无法重置密码",
			"data": map[string]any{"failure_code": "reset_missing_email", "password_reset_status": "failed"},
		}, nil
	}
	email := accountEmail(account)
	resetAt := utcnowISO()
	totpSecret := strings.TrimSpace(firstNonEmptyStr(extra["totp_secret"], extra["totpSecret"]))
	otpCallback, otpErr := actionOTPCallback(account, proxy, ctx, 180)
	if otpErr != nil || otpCallback == nil {
		errText := "账号未绑定可收码邮箱，无法完成重置密码邮箱验证"
		if otpErr != nil {
			ctx.log(fmt.Sprintf("未绑定可用验证邮箱，无法重置密码: %s", otpErr.Error()))
		}
		persistPasswordResetState(account, "failed", errText, "", resetAt, true, nil)
		return map[string]any{
			"ok": false, "error": errText,
			"data": map[string]any{
				"failure_code": "reset_mailbox_missing", "password_reset_status": "failed",
				"password_reset_error": truncateText(errText, 500), "password_reset_at": resetAt,
				"password_reset_required": true,
			},
		}, nil
	}
	newPassword := generateResetPassword()
	resetError := ""
	if strings.ToLower(strings.TrimSpace(strVal(ctx.Params["password_reset_mode"]))) == "add" {
		resetError = "invalid_auth_step: forced add-password mode"
	} else {
		worker := newChatGPTProtocolRegister(proxy, otpCallback, ctx.Log, ctx.CancelCheck)
		worker.email = strings.TrimSpace(email)
		_, err := worker.runWithOptionalBrowser(func() (map[string]any, error) {
			return worker.resetPasswordExisting(email, newPassword, totpSecret, otpCallback)
		})
		if err != nil {
			resetError = err.Error()
			if resetError == "" {
				resetError = "重置密码失败"
			}
		}
	}
	if resetError != "" {
		lowered := strings.ToLower(resetError)
		if strings.Contains(lowered, "invalid_auth_step") || strings.Contains(lowered, "invalid_state") || strings.Contains(lowered, "password_reset_required") {
			ctx.log("重置密码路径不可用，改用补设密码流程...")
			worker := newChatGPTProtocolRegister(proxy, otpCallback, ctx.Log, ctx.CancelCheck)
			worker.email = strings.TrimSpace(email)
			_, addErr := worker.runWithOptionalBrowser(func() (map[string]any, error) {
				return worker.addPasswordExisting(email, newPassword, totpSecret, otpCallback)
			})
			if addErr == nil {
				resetError = ""
			} else {
				resetError = fmt.Sprintf("重置失败: %s；补设失败: %s", truncateText(resetError, 180), truncateText(addErr.Error(), 180))
			}
		}
		if resetError != "" {
			persistPasswordResetState(account, "failed", resetError, "", resetAt, true, nil)
			ctx.log(fmt.Sprintf("重置密码失败: %s", truncateText(resetError, 240)))
			return map[string]any{
				"ok": false, "error": "重置密码失败: " + truncateText(resetError, 300),
				"data": map[string]any{
					"failure_code": "password_reset_failed", "password_reset_status": "failed",
					"password_reset_error": truncateText(resetError, 500), "password_reset_at": resetAt,
					"password_reset_required": true,
				},
			}, nil
		}
	}
	account["password"] = newPassword
	persistPasswordResetState(account, "verify_pending", "", newPassword, resetAt, false, nil)
	ctx.log("新密码已重置并保存，正在验证密码+TOTP刷新...")
	loginResult, loginErr := performChatGPTRelogin(reloginRunOptions{
		Email:             email,
		Password:          newPassword,
		ExpectedAccountID: chatgptAccountID(account),
		Proxy:             proxy,
		Headless:          true,
		OTPCallback:       nil,
		KeepBrowserOpen:   false,
		CancelCheck:       ctx.CancelCheck,
		LogFn:             ctx.Log,
		TOTPSecret:        totpSecret,
		Enable2FA:         false,
		LoginMode:         "protocol",
	})
	if err := raiseIfCancelled(ctx.CancelCheck); err != nil {
		return nil, err
	}
	if loginErr != nil {
		errText := loginErr.Error()
		if errText == "" {
			errText = "新密码+TOTP 验证失败"
		}
		persistPasswordResetState(account, "verify_failed", errText, newPassword, resetAt, false, map[string]any{
			"last_login_at": resetAt, "last_login_status": "failed", "last_login_error": truncateText(errText, 500),
		})
		ctx.log(fmt.Sprintf("密码已重置并保存，但验证失败: %s", truncateText(errText, 240)))
		return map[string]any{
			"ok": false, "error": "密码已重置并保存，但新密码+2FA 验证失败: " + truncateText(errText, 280),
			"data": map[string]any{
				"failure_code": "password_reset_verify_failed", "password_reset_status": "verify_failed",
				"password_reset_error": truncateText(errText, 500), "password_reset_at": resetAt,
				"password_reset_required": false,
			},
		}, nil
	}
	now := utcnowISO()
	authMode := firstNonEmptyStr(loginResult["registration_auth_mode"], "password_totp")
	mergedExtra := map[string]any{}
	for k, v := range extra {
		mergedExtra[k] = v
	}
	for k, v := range loginResult {
		mergedExtra[k] = v
	}
	mergedExtra["totp_setup_status"] = firstNonEmptyStr(extra["totp_setup_status"], "succeeded")
	mfaEnabled := totpSecret != "" || coreTruthy(extra["mfa_enabled"])
	mergedExtra["mfa_enabled"] = mfaEnabled
	mergedExtra["totp_enabled"] = totpSecret != "" || coreTruthy(extra["totp_enabled"])
	existingSecurity := mapVal(extra["security_raw"])
	securityRaw := map[string]any{}
	for k, v := range existingSecurity {
		securityRaw[k] = v
	}
	securityRaw["password_reset_status"] = "succeeded"
	securityRaw["password_reset_error"] = ""
	securityRaw["password_reset_required"] = false
	securityRaw["password_reset_at"] = resetAt
	securityRaw["last_login_at"] = now
	securityRaw["last_login_status"] = "succeeded"
	securityRaw["last_login_auth_mode"] = authMode
	securityRaw["last_login_failure_code"] = ""
	securityRaw["last_login_error"] = ""
	warning := strings.TrimSpace(strVal(existingSecurity["email_verification_warning"]))
	if warning == "" {
		warning = "该邮箱可能后续无法接码；请仅使用已保存的密码 + TOTP 2FA 刷新账号"
	}
	securityRaw["email_verification_warning"] = warning
	mergedExtra["security_raw"] = securityRaw
	_, _ = accounts.SaveAccount(
		firstNonEmptyStr(account["platform"], "chatgpt"), email, newPassword, accountUserID(account), mergedExtra,
	)
	ctx.log("密码重置成功，已保存新密码并通过密码+2FA刷新验证")
	return map[string]any{
		"ok": true,
		"data": map[string]any{
			"message":                    "密码已重置并保存，已用新密码+2FA 验证刷新",
			"password_reset_status":      "succeeded",
			"password_reset_required":    false,
			"password_reset_at":          resetAt,
			"registration_auth_mode":     authMode,
			"totp_enabled":               totpSecret != "",
			"mfa_enabled":                totpSecret != "",
			"checked_at":                 now,
			"email":                      email,
			"account_id":                 firstNonEmptyStr(loginResult["account_id"], chatgptAccountID(account)),
			"profile":                    mapVal(loginResult["profile"]),
			"access_token":               strVal(loginResult["access_token"]),
			"session_token":              strVal(loginResult["session_token"]),
			"cookies":                    loginResult["cookies"],
			"email_verification_warning": warning,
		},
	}, nil
}

func parseTotpPending(raw any) map[string]any {
	switch v := raw.(type) {
	case map[string]any:
		if len(v) > 0 {
			return v
		}
	case string:
		if strings.TrimSpace(v) != "" {
			var parsed map[string]any
			if err := json.Unmarshal([]byte(v), &parsed); err == nil && len(parsed) > 0 {
				return parsed
			}
		}
	}
	return nil
}

func chatgptReloginAction(actionID string, account map[string]any, extra map[string]any, proxy string, ctx *actionContext) (map[string]any, error) {
	if strings.TrimSpace(accountEmail(account)) == "" {
		failure := classifyReloginFailure(fmt.Errorf("本地账号缺少邮箱"))
		return map[string]any{
			"ok": false, "error": failure.Message(),
			"data": map[string]any{"failure_code": failure.Code, "failed_at": utcnowISO()},
		}, nil
	}
	email := accountEmail(account)
	totpSecret := strings.TrimSpace(firstNonEmptyStr(extra["totp_secret"], extra["totpSecret"]))
	if actionID == "enable_2fa" && totpSecret != "" {
		return map[string]any{
			"ok": true,
			"data": map[string]any{
				"message": "账号已开启 2FA，无需重复设置", "totp_enabled": true, "mfa_enabled": true,
				"already_enabled": true, "checked_at": utcnowISO(),
			},
		}, nil
	}
	totpPending := parseTotpPending(extra["totp_pending_enrollment"])
	otpCallback, otpErr := actionOTPCallback(account, proxy, ctx, 180)
	if otpErr != nil {
		ctx.log(fmt.Sprintf("未绑定可用验证邮箱，重新登录将仅尝试密码: %s", otpErr.Error()))
		otpCallback = nil
	}
	browserMode := strings.ToLower(strings.TrimSpace(strVal(ctx.Params["browser_mode"])))
	if browserMode == "" {
		browserMode = "headless"
	}
	headless := browserMode != "headed" && browserMode != "false" && browserMode != "0" && browserMode != "no" &&
		browserMode != "前台" && browserMode != "可见浏览器"
	keepBrowserOpen := core.Truthy(ctx.Params["keep_browser_open"])
	expectedAccountID := chatgptAccountID(account)
	var checkpoint func(map[string]any)
	if accountID(account) > 0 {
		checkpoint = func(partial map[string]any) {
			if partial == nil {
				return
			}
			token := strings.TrimSpace(strVal(partial["access_token"]))
			if token == "" {
				return
			}
			profile := mapVal(partial["profile"])
			expectedEmail := strings.ToLower(strings.TrimSpace(email))
			remoteEmail := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(profile["email"], partial["email"])))
			if remoteEmail != "" && expectedEmail != "" && remoteEmail != expectedEmail {
				ctx.log("登录凭证检查点跳过: 远端邮箱与本地账号不一致")
				return
			}
			remoteID := strings.TrimSpace(strVal(partial["account_id"]))
			if remoteID != "" && expectedAccountID != "" && remoteID != strings.TrimSpace(expectedAccountID) {
				ctx.log("登录凭证检查点跳过: 远端账号 ID 与本地账号不一致")
				return
			}
			credentialUpdates := map[string]any{}
			for _, key := range reloginCredentialKeys {
				value, ok := partial[key]
				if !ok || value == nil {
					continue
				}
				if key == "cookies" {
					switch value.(type) {
					case map[string]any, []any:
						credentialUpdates[key] = cookiesToExtraValue(value)
						continue
					}
				}
				if s := strVal(value); s != "" {
					if _, isStr := value.(string); isStr {
						credentialUpdates[key] = value
					} else {
						credentialUpdates[key] = s
					}
				}
			}
			if len(credentialUpdates) == 0 {
				return
			}
			authMode := firstNonEmptyStr(partial["registration_auth_mode"], "password_totp")
			now := utcnowISO()
			replace := []any{}
			for _, k := range reloginCredentialKeys {
				replace = append(replace, k)
			}
			patch := map[string]any{
				"summary_updates": map[string]any{
					"checked_at":             now,
					"valid":                  true,
					"last_error":             "",
					"profile":                profile,
					"remote_email":           strings.TrimSpace(firstNonEmptyStr(profile["email"], partial["email"], email)),
					"registration_auth_mode": authMode,
					"security_raw": map[string]any{
						"last_login_at": now, "last_login_status": "succeeded",
						"last_login_auth_mode": authMode, "last_login_failure_code": "",
					},
				},
				"credential_updates":      credentialUpdates,
				"replace_credential_keys": replace,
			}
			if err := accounts.PatchAccountGraph(accountID(account), patch); err != nil {
				ctx.log(fmt.Sprintf("登录凭证检查点保存失败: %s", truncateText(err.Error(), 160)))
				return
			}
			ctx.log("登录凭证检查点已原子保存")
		}
	}
	result, err := performChatGPTRelogin(reloginRunOptions{
		Email:             email,
		Password:          accountPassword(account),
		ExpectedAccountID: expectedAccountID,
		Proxy:             proxy,
		Headless:          headless,
		OTPCallback:       otpCallback,
		KeepBrowserOpen:   keepBrowserOpen,
		CancelCheck:       ctx.CancelCheck,
		LogFn:             ctx.Log,
		TOTPSecret:        totpSecret,
		TOTPPending:       totpPending,
		Enable2FA:         actionID == "enable_2fa",
		LoginMode:         firstNonEmptyStr(ctx.Params["login_mode"], "auto"),
		OnCredentials:     checkpoint,
		UserDataDir:       configStr(extra, "chrome_user_data_dir"),
		CDPURL:            configStr(extra, "chrome_cdp_url"),
	})
	if cerr := raiseIfCancelled(ctx.CancelCheck); cerr != nil {
		return nil, cerr
	}
	if err != nil {
		var rerr *chatGPTReloginError
		if errors.As(err, &rerr) {
			ctx.log(rerr.Failure.Message())
			return map[string]any{
				"ok": false, "error": rerr.Failure.Message(),
				"data": map[string]any{"failure_code": rerr.Failure.Code, "failed_at": utcnowISO()},
			}, nil
		}
		failure := classifyReloginFailure(err)
		ctx.log(failure.Message())
		return map[string]any{
			"ok": false, "error": failure.Message(),
			"data": map[string]any{"failure_code": failure.Code, "failed_at": utcnowISO()},
		}, nil
	}
	if actionID == "enable_2fa" && strVal(result["totp_setup_status"]) == "failed" {
		errMsg := firstNonEmptyStr(result["totp_setup_error"], "开启 2FA 失败")
		persistTotpPendingFailure(account, result["totp_pending_enrollment"], errMsg)
		ctx.log(fmt.Sprintf("开启 2FA 失败: %s", truncateText(errMsg, 200)))
		return map[string]any{
			"ok": false, "error": "开启 2FA 失败: " + truncateText(errMsg, 300),
			"data": map[string]any{
				"failure_code": "totp_setup_failed", "failed_at": utcnowISO(),
				"totp_enabled": false, "mfa_enabled": false,
			},
		}, nil
	}
	if actionID == "enable_2fa" {
		result["message"] = "账号 2FA 已开启，密钥已保存"
		result["totp_enabled"] = true
		result["mfa_enabled"] = true
	}
	return map[string]any{"ok": true, "data": result}, nil
}

func chatgptCodexOAuthAction(account map[string]any, extra map[string]any, proxy string, ctx *actionContext) (map[string]any, error) {
	if strings.TrimSpace(accountEmail(account)) == "" {
		return map[string]any{"ok": false, "error": "Codex OAuth 授权需要账号邮箱"}, nil
	}
	registrationAuthMode := resolveRegistrationAuthMode(extra)
	oauthMode := normalizeCodexOAuthMode(firstNonEmptyStr(
		ctx.Params["oauth_mode"], ctx.Params["executor_type"], extra["codex_oauth_mode"], "browser",
	))
	sessionToken := accExtraStr(account, "session_token", "sessionToken")
	cookies := accExtraStr(account, "cookies")
	reusableSession := hasCodexOAuthReusableSession(sessionToken, cookies)
	password := accountPassword(account)
	if password == "" && registrationAuthMode != "email_otp" && !((oauthMode == "protocol" || oauthMode == "browser_protocol") && reusableSession) {
		return map[string]any{"ok": false, "error": "Codex OAuth 授权需要账号密码或可复用会话"}, nil
	}
	browserMode := strings.ToLower(strings.TrimSpace(strVal(ctx.Params["browser_mode"])))
	if browserMode == "" {
		browserMode = strings.ToLower(strings.TrimSpace(firstNonEmptyStr(extra["codex_oauth_browser_mode"], "headed")))
	}
	headless := browserMode == "headless" || browserMode == "true" || browserMode == "1" || browserMode == "yes" ||
		browserMode == "后台" || browserMode == "后台浏览器"
	keepBrowserOpen := core.Truthy(firstNonEmptyStr(ctx.Params["keep_browser_open"], extra["codex_oauth_keep_browser_open"]))
	otpCallback, otpErr := actionOTPCallback(account, proxy, ctx, 180)
	if otpErr != nil {
		ctx.log(fmt.Sprintf("未绑定可用验证邮箱，Codex OAuth 如触发验证码将失败: %s", otpErr.Error()))
		otpCallback = nil
	}
	phoneCallback := buildCodexPhoneCallback(proxy, ctx.Log)
	ctx.log(fmt.Sprintf("Codex OAuth 授权模式: %s", oauthMode))
	result, err := performCodexOAuthLoginWithMode(codexOAuthOptions{
		Email:                accountEmail(account),
		Password:             password,
		OAuthMode:            oauthMode,
		RegistrationAuthMode: registrationAuthMode,
		Proxy:                proxy,
		Headless:             headless,
		LogFn:                ctx.Log,
		OTPCallback:          otpCallback,
		PhoneCallback:        phoneCallback,
		KeepBrowserOpen:      keepBrowserOpen,
		SessionToken:         sessionToken,
		Cookies:              extra["cookies"],
	})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	return map[string]any{"ok": true, "data": result}, nil
}

// ---------------------------------------------------------------------------
// Codex OAuth phone callback (SMS provider)
// ---------------------------------------------------------------------------

type codexPhoneCallback interface {
	call() (string, error)
	markSendSucceeded()
	markSendFailed(reason string)
	markCodeFailed(reason string)
	reportSuccess()
	reset()
	phoneMaxAttempts() int
}

type codexSmsPhoneCallback struct {
	provider    providers.SMSProvider
	service     string
	country     string
	logFn       func(string)
	buyMax      int
	buyInterval float64
	otpTimeout  int
	phoneMax    int
	cancelCheck func() bool
	activation  *providers.SmsActivation
	completed   bool
	sent        bool
}

func (c *codexSmsPhoneCallback) log(message string) {
	if c.logFn != nil {
		c.logFn(message)
	}
}

func (c *codexSmsPhoneCallback) raiseIfCancelled() error {
	if c.cancelCheck != nil && c.cancelCheck() {
		c.cleanup()
		return fmt.Errorf("任务已取消")
	}
	return nil
}

func (c *codexSmsPhoneCallback) phoneMaxAttempts() int { return c.phoneMax }

func (c *codexSmsPhoneCallback) call() (string, error) {
	if err := c.raiseIfCancelled(); err != nil {
		return "", err
	}
	if c.activation == nil {
		activation, err := c.buyNumberWithRetry()
		if err != nil {
			return "", err
		}
		c.activation = activation
		return activation.PhoneNumber, nil
	}
	return c.waitForCode()
}

func codexSmsRetryableBuyError(err error) bool {
	message := ""
	if err != nil {
		message = err.Error()
	}
	lowered := strings.ToLower(message)
	return strings.Contains(message, "NO_NUMBERS") || strings.Contains(message, "暂无号码") ||
		strings.Contains(message, "无号码") || strings.Contains(lowered, "no numbers") ||
		strings.Contains(lowered, "no_number") || strings.Contains(lowered, "no number") ||
		strings.Contains(lowered, "out of stock") || strings.Contains(lowered, "no stock") ||
		strings.Contains(message, "暂无库存") || strings.Contains(message, "无库存") ||
		strings.Contains(lowered, "connection") || strings.Contains(lowered, "timeout") ||
		strings.Contains(lowered, "proxy") || strings.Contains(lowered, "network") ||
		strings.Contains(lowered, "temporarily")
}

func (c *codexSmsPhoneCallback) buyNumberWithRetry() (*providers.SmsActivation, error) {
	var lastErr error
	for attempt := 1; attempt <= c.buyMax; attempt++ {
		if err := c.raiseIfCancelled(); err != nil {
			return nil, err
		}
		activation, err := c.provider.GetNumber(c.service, c.country, nil)
		if err == nil {
			c.log(fmt.Sprintf("Codex OAuth 接码买号成功: activation=%s", activation.ActivationID))
			return &activation, nil
		}
		lastErr = err
		if !codexSmsRetryableBuyError(err) {
			return nil, err
		}
		if attempt >= c.buyMax {
			break
		}
		if attempt <= 3 || attempt%25 == 0 {
			c.log(fmt.Sprintf("Codex OAuth 接码暂无号码，%gs 后重试 (%d/%d): %v", c.buyInterval, attempt, c.buyMax, err))
		}
		if c.buyInterval > 0 {
			if sleepInterruptible(c.buyInterval, c.cancelCheck) {
				return nil, fmt.Errorf("任务已取消")
			}
		}
	}
	return nil, fmt.Errorf("Codex OAuth 接码买号重试耗尽: %v", lastErr)
}

func (c *codexSmsPhoneCallback) waitForCode() (string, error) {
	deadline := time.Now().Add(time.Duration(c.otpTimeout) * time.Second)
	interval := 3.0
	lastStatus := ""
	for time.Now().Before(deadline) {
		if err := c.raiseIfCancelled(); err != nil {
			return "", err
		}
		status, err := c.provider.GetStatus(c.activation.ActivationID)
		if err != nil {
			if !codexSmsRetryableBuyError(err) {
				return "", err
			}
			lastStatus = fmt.Sprintf("瞬时网络/代理异常: %v", err)
			remaining := time.Until(deadline)
			if remaining <= 0 {
				break
			}
			delay := interval
			if delay < 1 {
				delay = 1
			}
			if time.Duration(delay*float64(time.Second)) > remaining {
				delay = remaining.Seconds()
			}
			if sleepInterruptible(delay, c.cancelCheck) {
				return "", fmt.Errorf("任务已取消")
			}
			continue
		}
		lastStatus = firstNonEmptyStr(status.Raw, status.Status)
		if status.Code != "" {
			return status.Code, nil
		}
		if status.Status == "cancelled" {
			return "", fmt.Errorf("短信激活已取消: %s", c.activation.ActivationID)
		}
		if sleepInterruptible(interval, c.cancelCheck) {
			return "", fmt.Errorf("任务已取消")
		}
	}
	return "", fmt.Errorf("等待短信验证码超时 (%ds)，最后状态: %s", c.otpTimeout, firstNonEmptyStr(lastStatus, "none"))
}

func (c *codexSmsPhoneCallback) markSendSucceeded() {
	if c.activation == nil || c.sent {
		return
	}
	if _, err := c.provider.SetStatus(c.activation.ActivationID, "1"); err != nil {
		message := err.Error()
		if !strings.Contains(message, "BAD_STATUS") && !strings.Contains(message, "状态码无效") && !codexSmsRetryableBuyError(err) {
			c.log(fmt.Sprintf("Codex OAuth 接码状态回写未完成，继续轮询验证码: %s", message))
		}
	}
	c.sent = true
}

func (c *codexSmsPhoneCallback) markSendFailed(reason string) {
	c.log(fmt.Sprintf("Codex OAuth 手机号提交失败: %s", reason))
	c.cleanup()
}

func (c *codexSmsPhoneCallback) markCodeFailed(reason string) {
	c.log(fmt.Sprintf("Codex OAuth 短信验证码失败: %s", reason))
	if c.activation != nil {
		_, _ = c.provider.SetStatus(c.activation.ActivationID, "3")
	}
}

func (c *codexSmsPhoneCallback) reportSuccess() {
	if c.activation == nil {
		return
	}
	if _, err := c.provider.SetStatus(c.activation.ActivationID, "6"); err != nil {
		c.log(fmt.Sprintf("Codex OAuth 已成功，接码完成状态回写失败（忽略）: %s", err.Error()))
	}
	c.completed = true
}

func (c *codexSmsPhoneCallback) cleanup() {
	if c.activation == nil || c.completed {
		return
	}
	_, _ = c.provider.SetStatus(c.activation.ActivationID, "8")
	c.activation = nil
	c.sent = false
}

func (c *codexSmsPhoneCallback) reset() {
	c.activation = nil
	c.sent = false
	c.completed = false
}

func buildCodexPhoneCallback(proxy string, logFn func(string)) codexPhoneCallback {
	if logFn == nil {
		logFn = func(string) {}
	}
	providerKey := providers.DefaultProviderKey("sms", true)
	if strings.TrimSpace(providerKey) == "" {
		logFn("Codex OAuth 未配置默认接码服务，add_phone 将尝试跳过")
		return nil
	}
	definition, _ := providers.GetDefinition("sms", providerKey)
	extra := providers.ResolveRuntimeSettings("sms", providerKey, nil)
	delete(extra, "proxy")
	delete(extra, "sms_proxy")
	driver := providerKey
	if definition != nil && strings.TrimSpace(definition.DriverType) != "" {
		driver = definition.DriverType
	}
	client, err := providers.CreateSMSProvider(driver, extra)
	if err != nil || client == nil {
		logFn(fmt.Sprintf("Codex OAuth 初始化接码服务失败，add_phone 将尝试跳过: %v", err))
		return nil
	}
	configErr := client.ConfigurationError()
	service := strings.TrimSpace(firstNonEmptyStr(
		extra["default_service"], extra["service"], extra[providerKey+"_service"],
	))
	country := strings.TrimSpace(firstNonEmptyStr(
		extra["default_country"], extra["country"], extra[providerKey+"_country"],
	))
	if configErr != "" || service == "" || country == "" {
		reason := firstNonEmptyStr(configErr, "service/country 未配置")
		logFn(fmt.Sprintf("Codex OAuth 默认接码服务配置不完整（%s），add_phone 将尝试跳过", reason))
		return nil
	}
	buyMax := configInt(extra, providerKey+"_buy_max_attempts", 20)
	if buyMax < 1 {
		buyMax = 1
	}
	otpTimeout := configInt(extra, providerKey+"_otp_timeout_seconds", 120)
	if otpTimeout < 1 {
		otpTimeout = 1
	}
	phoneMax := configInt(extra, providerKey+"_phone_max_attempts", 3)
	if phoneMax < 1 {
		phoneMax = 1
	}
	return &codexSmsPhoneCallback{
		provider: client, service: service, country: country, logFn: logFn,
		buyMax: buyMax, buyInterval: 3, otpTimeout: otpTimeout, phoneMax: phoneMax,
	}
}

var _ = errors.New
var _ = core.NowISO
