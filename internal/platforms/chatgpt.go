package platforms

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

const (
	openAIAuth           = "https://auth.openai.com"
	chatGPTApp           = "https://chatgpt.com"
	platformLoginEntry   = "https://platform.openai.com/login"
	oauthClientIDDefault = "app_X8zY6vW2pQ9tR3dE7nK1jL5gH"
	oauthTokenURL        = "https://auth.openai.com/oauth/token"
	oauthRedirectURI     = "https://chatgpt.com/api/auth/callback/openai"
	oauthScopeDefault    = "openid email profile offline_access model.request model.read organization.read organization.write"
	codexClientID        = "app_EMoamEEZ73f0CkXaXp7hrann"
	codexRedirectURI     = "http://localhost:1455/auth/callback"
	codexScope           = "openid email profile offline_access"
	sentinelBase         = "https://sentinel.openai.com"
	sentinelSDKVersion   = "20260219f9f6"
	sentinelFrameVersion = "20260219f9f6"
	whamUsageURL         = "https://chatgpt.com/backend-api/wham/usage"
	whamUsageUA          = "codex_cli_rs/0.76.0 (Debian 13.0.0; x86_64) WindowsTerminal"
	chatGPTUserAgent     = chatGPTProtocolUA
)

func sentinelSDKURL() string {
	return sentinelBase + "/sentinel/" + sentinelSDKVersion + "/sdk.js"
}

func sentinelReqURL() string {
	return sentinelBase + "/backend-api/sentinel/req"
}

func sentinelFrameURL() string {
	return sentinelBase + "/backend-api/sentinel/frame.html?sv=" + sentinelFrameVersion
}

var openAIAPIEndpoints = map[string]string{
	"sentinel":         sentinelReqURL(),
	"signup":           openAIAuth + "/api/accounts/authorize/continue",
	"register":         openAIAuth + "/api/accounts/user/register",
	"send_otp":         openAIAuth + "/api/accounts/email-otp/send",
	"validate_otp":     openAIAuth + "/api/accounts/email-otp/validate",
	"create_account":   openAIAuth + "/api/accounts/create_account",
	"select_workspace": openAIAuth + "/api/accounts/workspace/select",
}

type httpStatusError struct {
	StatusCode int
	Body       string
	URL        string
	Message    string
}

func (e *httpStatusError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	body := strings.TrimSpace(e.Body)
	if body != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, body)
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

func statusErrorFromResponse(resp *httpResponse) *httpStatusError {
	if resp == nil {
		return &httpStatusError{StatusCode: 0}
	}
	msg := ""
	payload := resp.jsonMap()
	if len(payload) > 0 {
		if errVal, ok := payload["error"]; ok {
			if em, ok := errVal.(map[string]any); ok {
				code := strings.TrimSpace(strVal(em["code"]))
				message := strings.TrimSpace(strVal(em["message"]))
				if code != "" && message != "" && !strings.Contains(message, code) {
					msg = code + ": " + message
				} else if message != "" || code != "" {
					msg = firstNonEmptyStr(message, code)
				}
			} else if es, ok := errVal.(string); ok && es != "" {
				msg = es
			}
		}
	}
	return &httpStatusError{StatusCode: resp.StatusCode, Body: resp.Text, URL: resp.URL, Message: msg}
}

// ---------------------------------------------------------------------------
// Account accessors
// ---------------------------------------------------------------------------

func accExtraStr(account map[string]any, keys ...string) string {
	extra := accountExtra(account)
	for _, k := range keys {
		if v := strings.TrimSpace(strVal(extra[k])); v != "" {
			return v
		}
	}
	for _, k := range keys {
		if v := strings.TrimSpace(strVal(account[k])); v != "" {
			return v
		}
	}
	return ""
}

func chatgptAccessToken(account map[string]any) string {
	return firstNonEmptyStr(accExtraStr(account, "access_token", "accessToken"), accountToken(account))
}

func accountToken(account map[string]any) string {
	if account == nil {
		return ""
	}
	return strings.TrimSpace(strVal(account["token"]))
}

func chatgptAccountID(account map[string]any) string {
	extra := accountExtra(account)
	for _, v := range []any{
		extra["chatgpt_account_id"], extra["chatgptAccountId"], extra["account_id"], extra["accountId"],
		account["user_id"], account["account_id"],
	} {
		if s := strings.TrimSpace(strVal(v)); s != "" {
			return s
		}
	}
	idToken := firstNonEmptyStr(extra["id_token"], extra["idToken"], account["id_token"])
	if strings.HasPrefix(strings.TrimSpace(idToken), "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(idToken), &obj); err == nil {
			for _, key := range []string{"chatgpt_account_id", "chatgptAccountId", "account_id"} {
				if s := strings.TrimSpace(strVal(obj[key])); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func chatgptRegion(account map[string]any) string {
	extra := accountExtra(account)
	return firstNonEmptyStr(account["region"], extra["region"])
}

// ---------------------------------------------------------------------------
// Plan normalization + check summary helpers (platforms/chatgpt/plugin.py)
// ---------------------------------------------------------------------------

func normalizePlan(value any) string {
	raw := strings.ToLower(strings.TrimSpace(strVal(value)))
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "team") || strings.Contains(raw, "enterprise") || strings.Contains(raw, "business") {
		return "team"
	}
	if strings.Contains(raw, "plus") || strings.Contains(raw, "pro") || strings.Contains(raw, "premium") || strings.Contains(raw, "paid") {
		return "plus"
	}
	switch raw {
	case "free", "basic", "starter", "hobby":
		return "free"
	}
	return raw
}

func normalizeUsagePlan(value any) string {
	normalized := normalizePlan(value)
	switch normalized {
	case "plus", "team", "free":
		return normalized
	}
	return "free"
}

func planState(plan string) string {
	normalized := normalizePlan(plan)
	switch normalized {
	case "plus", "team":
		return "subscribed"
	case "free":
		return "free"
	}
	if strings.Contains(normalized, "trial") {
		return "trial"
	}
	switch normalized {
	case "expired", "invalid", "banned", "deactivated":
		return "expired"
	}
	return "unknown"
}

func securityFromProfile(profile, base map[string]any) map[string]any {
	if profile == nil {
		profile = map[string]any{}
	}
	if base == nil {
		base = map[string]any{}
	}
	phoneKeys := []string{"phone_bound", "phone_number_masked", "phone_number", "phoneNumber"}
	phoneObserved := false
	for _, k := range phoneKeys {
		if _, ok := base[k]; ok {
			phoneObserved = true
		}
		if _, ok := profile[k]; ok {
			phoneObserved = true
		}
	}
	phoneValue := firstNonEmptyStr(
		base["phone_number_masked"], base["phone_number"], base["phoneNumber"],
		profile["phone_number_masked"], profile["phone_number"], profile["phoneNumber"],
	)
	phoneMasked := maskPhoneNumber(phoneValue)
	var explicitPhone *bool
	for _, payload := range []map[string]any{base, profile} {
		if raw, ok := payload["phone_bound"]; ok {
			if b, observed := optionalBool(raw); observed {
				explicitPhone = &b
			} else {
				explicitPhone = nil
			}
			break
		}
	}
	phoneBound := phoneMasked != ""
	if explicitPhone != nil {
		phoneBound = *explicitPhone
	}
	_, baseAmr := base["amr"]
	_, profileAmr := profile["amr"]
	amrObserved := baseAmr || profileAmr
	amr := normalizedStringList(base["amr"])
	if len(amr) == 0 {
		amr = normalizedStringList(profile["amr"])
	}
	var explicitMFA *bool
	mfaObserved := false
	for _, payload := range []map[string]any{base, profile} {
		for _, key := range []string{"mfa_enabled", "has_mfa", "mfa"} {
			raw, ok := payload[key]
			if !ok {
				continue
			}
			mfaObserved = true
			if b, observed := optionalBool(raw); observed {
				explicitMFA = &b
				break
			}
			explicitMFA = nil
		}
		if explicitMFA != nil {
			break
		}
	}
	mfaEnabled := false
	if explicitMFA != nil {
		mfaEnabled = *explicitMFA
	} else {
		for _, item := range amr {
			if strings.Contains(strings.ToLower(item), "mfa") {
				mfaEnabled = true
			}
		}
	}
	security := map[string]any{}
	if phoneObserved {
		security["phone_bound"] = phoneBound
		security["phone_number_masked"] = phoneMasked
	}
	if mfaObserved || amrObserved {
		security["mfa_enabled"] = mfaEnabled
		security["amr"] = toAnySlice(amr)
	}
	return security
}

func authFailureOverview(err error, statusCode int) map[string]any {
	code := ""
	message := ""
	if se, ok := err.(*httpStatusError); ok && se != nil {
		body := se.Body
		payload := jsonObjectFromString(body)
		if errVal, ok := payload["error"]; ok {
			if em, ok := errVal.(map[string]any); ok {
				code = strings.TrimSpace(firstNonEmptyStr(em["code"], em["type"]))
				message = strings.TrimSpace(strVal(em["message"]))
			} else {
				code = strings.TrimSpace(firstNonEmptyStr(payload["code"], payload["error_code"], payload["error"]))
				message = strings.TrimSpace(firstNonEmptyStr(payload["message"], payload["detail"]))
			}
		} else {
			code = strings.TrimSpace(firstNonEmptyStr(payload["code"], payload["error_code"], payload["error"]))
			message = strings.TrimSpace(firstNonEmptyStr(payload["message"], payload["detail"]))
		}
		if message == "" {
			message = truncateText(body, 300)
		}
	}
	lowered := strings.ToLower(code + " " + message + " " + err.Error())
	for _, marker := range []string{"account_deactivated", "deleted or disabled", "account deactivated", "账号已停用", "账号已禁用"} {
		if strings.Contains(lowered, marker) {
			return map[string]any{
				"valid":           false,
				"validity_status": "deactivated",
				"check_error":     "账号已停用/封禁（account_deactivated）",
				"last_error":      "账号已停用/封禁（account_deactivated）",
				"check_source":    "authentication",
				"failure_code":    "account_deactivated",
			}
		}
	}
	if strings.Contains(lowered, "token_revoked") || strings.Contains(lowered, "invalidated oauth token") {
		return map[string]any{
			"valid":        false,
			"check_error":  "登录凭证已失效，需要重新登录（token_revoked）",
			"last_error":   "登录凭证已失效，需要重新登录（token_revoked）",
			"check_source": "authentication",
			"failure_code": "token_revoked",
		}
	}
	return map[string]any{
		"valid":        false,
		"check_error":  fmt.Sprintf("认证失败（HTTP %d），需要重新登录或检查代理", statusCode),
		"last_error":   fmt.Sprintf("认证失败（HTTP %d），需要重新登录或检查代理", statusCode),
		"check_source": "authentication",
		"failure_code": "credential_invalid",
	}
}

func truncateText(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	return text[:limit]
}

// buildAccountStateSummary mirrors plugin._build_account_state_summary.
func buildAccountStateSummary(valid *bool, status any, source string, profile map[string]any, usage map[string]any, base map[string]any) map[string]any {
	if base == nil {
		base = map[string]any{}
	}
	if profile == nil {
		profile = map[string]any{}
	}
	if usage == nil {
		usage = map[string]any{}
	}
	usagePlan := usage["plan_type"]
	plan := ""
	if strings.TrimSpace(strVal(usagePlan)) != "" {
		plan = normalizeUsagePlan(usagePlan)
	} else {
		plan = normalizePlan(status)
	}
	pstate := planState(plan)
	chips := []any{}
	switch plan {
	case "plus":
		chips = append(chips, "Plus")
	case "team":
		chips = append(chips, "Team")
	case "free":
		chips = append(chips, "Free")
	}
	security := securityFromProfile(profile, base)
	if core.Truthy(security["phone_bound"]) {
		chips = append(chips, "已绑手机")
	}
	checkSource := ""
	if strings.TrimSpace(strVal(usagePlan)) != "" {
		checkSource = "backend-api/wham/usage"
	} else {
		checkSource = strings.TrimSpace(firstNonEmptyStr(source, base["check_source"], base["subscription_source"]))
	}
	summary := map[string]any{
		"checked_at":          firstNonEmptyStr(base["checked_at"], utcnowISO()),
		"check_source":        checkSource,
		"subscription_source": checkSource,
		"plan":                plan,
		"plan_name":           plan,
		"plan_state":          pstate,
		"chips":               chips,
		"chatgpt_usage":       usage,
	}
	for k, v := range security {
		summary[k] = v
	}
	if strings.EqualFold(strings.TrimSpace(strVal(status)), "deactivated") {
		summary["validity_status"] = "deactivated"
	}
	if valid != nil {
		summary["valid"] = *valid
	} else {
		errVal := firstNonEmptyStr(base["last_error"], base["subscription_error"], base["profile_error"])
		if errVal != "" {
			summary["last_error"] = errVal
		}
	}
	_, hasRemoteEmail := base["remote_email"]
	_, profileEmail := profile["email"]
	if hasRemoteEmail || profileEmail {
		summary["remote_email"] = strings.TrimSpace(firstNonEmptyStr(base["remote_email"], profile["email"]))
	}
	// Preserve useful metadata for account graph persistence.
	if len(profile) > 0 {
		summary["profile"] = profile
	}
	if strings.TrimSpace(strVal(usagePlan)) != "" {
		summary["subscription_status"] = normalizeUsagePlan(usagePlan)
	} else if s := strings.TrimSpace(strVal(status)); s != "" {
		summary["subscription_status"] = s
	}
	return summary
}

// handleCheckError mirrors check_valid's error policy.
func chatgptCheckErrorOverview(err error, raiseErrors bool) (bool, map[string]any) {
	overview := map[string]any{"valid": false, "checked_at": utcnowISO()}
	msg := "账号检测失败"
	if err != nil {
		msg = err.Error()
	}
	overview["last_error"] = msg
	if raiseErrors {
		overview["_error"] = msg
	}
	return false, overview
}

func chatgptCheckValid(account map[string]any, ctx *checkContext) (bool, map[string]any) {
	extra := accountExtra(account)
	timeout := ctx.Timeout
	if timeout <= 0 {
		timeout = 20
	}
	primaryToken := strings.TrimSpace(firstNonEmptyStr(extra["access_token"], extra["accessToken"], accountToken(account)))
	backupToken := strings.TrimSpace(firstNonEmptyStr(extra["access_token_previous"], extra["access_token_backup"]))
	tokenCandidates := []string{}
	for _, t := range []string{primaryToken, backupToken} {
		if t == "" {
			continue
		}
		dup := false
		for _, existing := range tokenCandidates {
			if existing == t {
				dup = true
			}
		}
		if !dup {
			tokenCandidates = append(tokenCandidates, t)
		}
	}
	if len(tokenCandidates) == 0 {
		tokenCandidates = []string{""}
	}
	type proxyCandidate struct {
		proxy        string
		shouldReport bool
	}
	proxies := []proxyCandidate{}
	if ctx.Proxy != "" {
		proxies = append(proxies, proxyCandidate{proxy: ctx.Proxy})
	} else if !ctx.DisablePool {
		if pooled, err := getNextProxy(); err == nil && strings.TrimSpace(pooled) != "" {
			proxies = append(proxies, proxyCandidate{proxy: providers.ChainProxyURL(pooled), shouldReport: true})
		}
	}
	if !ctx.StrictProxy || len(proxies) == 0 {
		proxies = append(proxies, proxyCandidate{})
	}
	region := chatgptRegion(account)
	_ = region

	var lastError error
	var lastAuthOverview map[string]any
	accountID := chatgptAccountID(account)
	idToken := accExtraStr(account, "id_token", "idToken")
	for tokenIndex, token := range tokenCandidates {
		lastAuthOverview = nil
		for _, pc := range proxies {
			details, err := fetchSubscriptionStatusDetails(token, accountID, idToken, extra, pc.proxy, timeout)
			if err == nil {
				if pc.shouldReport && pc.proxy != "" {
					proxyPoolReport(pc.proxy, true)
				}
				status := details["status"]
				statusText := strVal(status)
				valid := statusText != "" && statusText != "expired" && statusText != "invalid" &&
					statusText != "banned" && statusText != "deactivated"
				me := mapVal(details["me"])
				usage := mapVal(details["usage"])
				overview := buildAccountStateSummary(&valid, status, strVal(details["source"]), me, usage, map[string]any{})
				overview["valid"] = valid
				if tokenIndex > 0 {
					overview["_recovered_access_token"] = token
				}
				return valid, overview
			}
			lastError = err
			if pc.shouldReport && pc.proxy != "" {
				proxyPoolReport(pc.proxy, false)
			}
			statusCode := 0
			if se, ok := err.(*httpStatusError); ok && se != nil {
				statusCode = se.StatusCode
			}
			if statusCode == 401 {
				lastAuthOverview = authFailureOverview(err, statusCode)
				break
			}
			if statusCode == 403 {
				// HTTP 403 from chatgpt.com is frequently a Cloudflare/WAF
				// rejection of the proxy exit IP, not proof that the account
				// token is invalid. Only treat it as a definitive auth failure
				// when the response body carries an auth-failure marker;
				// otherwise keep it as a retryable proxy/network error so the
				// account isn't falsely marked 失效 after a successful login.
				candidate := authFailureOverview(err, statusCode)
				if core.Str(candidate["failure_code"]) != "credential_invalid" {
					lastAuthOverview = candidate
					break
				}
				lastError = fmt.Errorf("HTTP 403（代理出口可能被 Cloudflare/WAF 拦截，账户凭证未确认失效）: %s", truncateText(err.Error(), 200))
				continue
			}
		}
		if lastAuthOverview != nil && tokenIndex >= len(tokenCandidates)-1 {
			lastAuthOverview["checked_at"] = utcnowISO()
			return false, lastAuthOverview
		}
	}
	if lastAuthOverview != nil {
		lastAuthOverview["checked_at"] = utcnowISO()
		return false, lastAuthOverview
	}
	if lastError != nil {
		if ctx.StrictProxy || ctx.RaiseErrors {
			return chatgptCheckErrorOverview(lastError, ctx.RaiseErrors)
		}
		overview := map[string]any{
			"valid":        false,
			"checked_at":   utcnowISO(),
			"last_error":   lastError.Error(),
			"check_error":  lastError.Error(),
			"check_source": "authentication",
		}
		return false, overview
	}
	return false, map[string]any{"valid": false, "checked_at": utcnowISO()}
}

func proxyPoolReport(proxyURL string, success bool) {
	if strings.TrimSpace(proxyURL) == "" {
		return
	}
	col := "fail_count"
	if success {
		col = "success_count"
	}
	_, _ = core.DB().Exec("UPDATE proxies SET "+col+" = "+col+" + 1, last_checked = ? WHERE url = ?", core.NowDB(), proxyURL)
	if !success {
		_, _ = core.DB().Exec("UPDATE proxies SET is_active = 0 WHERE url = ? AND fail_count >= 5 AND success_count = 0", proxyURL)
	}
}

// ---------------------------------------------------------------------------
// Subscription status (platforms/chatgpt/subscription.py)
// ---------------------------------------------------------------------------

func whamUsage(accessToken, accountID, proxy string, timeout int) (map[string]any, error) {
	client := newHTTPClient(proxy, time.Duration(timeout)*time.Second, false)
	client.ua = whamUsageUA
	headers := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"User-Agent":    whamUsageUA,
	}
	if strings.TrimSpace(accountID) != "" {
		headers["Chatgpt-Account-Id"] = accountID
	}
	resp, err := client.getTimeout(whamUsageURL, headers, true, time.Duration(timeout)*time.Second)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, statusErrorFromResponse(resp)
	}
	data := resp.jsonMap()
	if len(data) == 0 {
		return nil, fmt.Errorf("wham/usage response format is invalid")
	}
	return data, nil
}

func statusFromMe(data map[string]any) string {
	status := normalizePlan(data["plan_type"])
	if status != "free" && status != "" {
		return status
	}
	if orgs := mapVal(data["orgs"]); orgs != nil {
		for _, raw := range listVal(orgs["data"]) {
			org := mapVal(raw)
			settings := mapVal(org["settings"])
			status = normalizePlan(settings["workspace_plan_type"])
			if status != "free" && status != "" {
				return status
			}
		}
	}
	if status == "" {
		return "free"
	}
	return "free"
}

func statusFromUsage(usage map[string]any) (string, bool) {
	if usage == nil {
		return "", false
	}
	planType := strings.TrimSpace(strVal(usage["plan_type"]))
	if planType == "" {
		return "", false
	}
	return normalizePlan(planType), true
}

func statusFromDetails(me, usage map[string]any) string {
	if status, ok := statusFromUsage(usage); ok {
		return status
	}
	if me != nil {
		return statusFromMe(me)
	}
	return "free"
}

func fetchSubscriptionStatusDetails(accessToken, accountID, idToken string, extra map[string]any, proxy string, timeout int) (map[string]any, error) {
	if strings.TrimSpace(accessToken) == "" {
		return nil, fmt.Errorf("account access_token is empty")
	}
	if timeout <= 0 {
		timeout = 20
	}
	client := newHTTPClient(proxy, time.Duration(timeout)*time.Second, false)
	client.ua = chatGPTUserAgent
	resolvedAccountID := strings.TrimSpace(accountID)
	if resolvedAccountID == "" {
		for _, v := range []any{
			extra["chatgpt_account_id"], extra["chatgptAccountId"], extra["account_id"], extra["accountId"],
		} {
			if s := strings.TrimSpace(strVal(v)); s != "" {
				resolvedAccountID = s
				break
			}
		}
	}
	if resolvedAccountID == "" && idToken != "" {
		claims := decodeJWTPayload(idToken)
		if authClaims, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			if s := strings.TrimSpace(strVal(authClaims["chatgpt_account_id"])); s != "" {
				resolvedAccountID = s
			}
		}
	}
	meResp, meErr := client.getTimeout("https://chatgpt.com/backend-api/me", map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Content-Type":  "application/json",
	}, true, time.Duration(timeout)*time.Second)
	if meErr == nil && meResp.StatusCode >= 400 {
		meErr = statusErrorFromResponse(meResp)
	}
	if meErr == nil && meResp != nil {
		me := meResp.jsonMap()
		if len(me) > 0 {
			var usage map[string]any
			usageData, usageErr := whamUsage(accessToken, resolvedAccountID, proxy, timeout)
			if usageErr == nil {
				usage = usageData
			}
			source := "backend-api/me"
			if _, ok := statusFromUsage(usage); ok {
				source = "backend-api/wham/usage"
			}
			return map[string]any{
				"status": statusFromDetails(me, usage),
				"source": source,
				"me":     me,
				"usage":  usage,
			}, nil
		}
	}
	usage, usageErr := whamUsage(accessToken, resolvedAccountID, proxy, timeout)
	if usageErr != nil {
		if meErr != nil {
			// Prefer reporting the auth failure from /me when available.
			if se, ok := meErr.(*httpStatusError); ok && (se.StatusCode == 401 || se.StatusCode == 403) {
				return nil, meErr
			}
		}
		return nil, usageErr
	}
	return map[string]any{
		"status": statusFromDetails(nil, usage),
		"source": "backend-api/wham/usage",
		"me":     nil,
		"usage":  usage,
	}, nil
}

// ---------------------------------------------------------------------------
// Codex desktop switch (platforms/chatgpt/switch.py)
// ---------------------------------------------------------------------------

func codexSupportDir() string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(homeDir(), "Library", "Application Support", "Codex")
	case "windows":
		return filepath.Join(appDataDir(), "Codex")
	default:
		return filepath.Join(xdgConfigHome(), "Codex")
	}
}

func codexCookiesPath() string { return filepath.Join(codexSupportDir(), "Cookies") }

func codexInstallPaths() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Applications/Codex.app", filepath.Join(homeDir(), "Applications", "Codex.app")}
	case "windows":
		return []string{
			filepath.Join(localAppDataDir(), "Programs", "Codex", "Codex.exe"),
			filepath.Join(localAppDataDir(), "Codex", "Codex.exe"),
		}
	default:
		return []string{"/usr/bin/codex", filepath.Join(homeDir(), ".local", "bin", "codex")}
	}
}

func codexProcessPatterns() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Applications/Codex.app/Contents/MacOS/Codex",
			filepath.Join(homeDir(), "Applications", "Codex.app", "Contents", "MacOS", "Codex"),
		}
	case "windows":
		return []string{"Codex.exe"}
	default:
		return []string{"codex"}
	}
}

func switchMaskSecret(value string) string {
	if value == "" {
		return ""
	}
	if len(value) <= 12 {
		return value
	}
	return value[:6] + "..." + value[len(value)-4:]
}

func chromiumUTC(t time.Time) int64 {
	epoch := time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC)
	return t.UTC().Sub(epoch).Microseconds()
}

func cookieTargets(name string) [][2]any {
	if name == "__Secure-next-auth.session-token" {
		return [][2]any{{".chatgpt.com", 1}, {"chatgpt.com", 1}, {".chat.openai.com", 1}, {"chat.openai.com", 1}}
	}
	return [][2]any{{".chatgpt.com", 0}, {"chatgpt.com", 0}}
}

func parseCookieHeader(cookies string) map[string]string {
	parsed := map[string]string{}
	for _, part := range strings.Split(cookies, ";") {
		part = strings.TrimSpace(part)
		if part == "" || !strings.Contains(part, "=") {
			continue
		}
		idx := strings.Index(part, "=")
		name := strings.TrimSpace(part[:idx])
		if name == "" {
			continue
		}
		parsed[name] = strings.TrimSpace(part[idx+1:])
	}
	return parsed
}

func extractSessionToken(sessionToken, cookies string) string {
	token := strings.TrimSpace(sessionToken)
	if token != "" {
		return token
	}
	cookieMap := parseCookieHeader(cookies)
	if direct := cookieMap["__Secure-next-auth.session-token"]; direct != "" {
		return direct
	}
	var chunks []string
	for i := 0; ; i++ {
		value := cookieMap[fmt.Sprintf("__Secure-next-auth.session-token.%d", i)]
		if value == "" {
			break
		}
		chunks = append(chunks, value)
	}
	return strings.Join(chunks, "")
}

func closeCodexApp() (bool, string) {
	var err error
	switch runtime.GOOS {
	case "darwin":
		err = exec.Command("osascript", "-e", `quit app "Codex"`).Run()
	case "windows":
		cmd := exec.Command("taskkill", "/IM", "Codex.exe", "/F")
		configureHiddenProcess(cmd)
		_ = cmd.Run()
	default:
		_ = exec.Command("pkill", "-f", "codex").Run()
	}
	time.Sleep(1500 * time.Millisecond)
	if err != nil {
		return false, fmt.Sprintf("关闭 Codex 失败: %v", err)
	}
	return true, "已尝试关闭 Codex"
}

func restartCodexApp() (bool, string) {
	switch runtime.GOOS {
	case "darwin":
		if _, err := os.Stat("/Applications/Codex.app"); err == nil {
			_ = exec.Command("open", "-a", "Codex").Start()
			return true, "Codex 已重启"
		}
		return true, "未找到 /Applications/Codex.app，请手动启动 Codex"
	case "windows":
		for _, exe := range []string{
			filepath.Join(localAppDataDir(), "Programs", "Codex", "Codex.exe"),
			filepath.Join(localAppDataDir(), "Codex", "Codex.exe"),
		} {
			if _, err := os.Stat(exe); err == nil {
				cmd := exec.Command(exe)
				if err := cmd.Start(); err != nil {
					return false, fmt.Sprintf("启动 Codex 失败: %v", err)
				}
				_ = cmd.Process.Release()
				return true, "Codex 已重启"
			}
		}
		return true, "未找到 Codex.exe，请手动启动 Codex"
	default:
		for _, binary := range []string{"/usr/bin/codex", filepath.Join(homeDir(), ".local", "bin", "codex")} {
			if _, err := os.Stat(binary); err == nil {
				if err := exec.Command(binary).Start(); err != nil {
					return false, fmt.Sprintf("启动 Codex 失败: %v", err)
				}
				return true, "Codex 已重启"
			}
		}
		if err := exec.Command("codex").Start(); err != nil {
			return false, fmt.Sprintf("启动 Codex 失败: %v", err)
		}
		return true, "Codex 已重启"
	}
}

func switchCodexAccount(sessionToken, cookies string) (bool, map[string]any) {
	resolved := extractSessionToken(sessionToken, cookies)
	if resolved == "" {
		return false, map[string]any{"error": "缺少 __Secure-next-auth.session-token，无法切换本地 Codex 桌面端账号"}
	}
	cookiesPath := codexCookiesPath()
	if _, err := os.Stat(cookiesPath); err != nil {
		return false, map[string]any{"error": fmt.Sprintf("未找到 Codex Cookies 数据库: %s", cookiesPath)}
	}
	cookieMap := parseCookieHeader(cookies)
	cookieMap["__Secure-next-auth.session-token"] = resolved
	now := time.Now().UTC()
	creationUTC := chromiumUTC(now)
	expiresUTC := chromiumUTC(now.Add(30 * 24 * time.Hour))
	db, err := sql.Open("sqlite", cookiesPath)
	if err != nil {
		return false, map[string]any{"error": fmt.Sprintf("写入 Codex Cookies 失败: %v", err)}
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, _ = db.Exec("PRAGMA busy_timeout=10000")
	tx, err := db.Begin()
	if err != nil {
		return false, map[string]any{"error": fmt.Sprintf("写入 Codex Cookies 失败: %v", err)}
	}
	defer tx.Rollback()
	names := make([]string, 0, len(cookieMap))
	for name := range cookieMap {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := cookieMap[name]
		if value == "" {
			continue
		}
		for _, target := range cookieTargets(name) {
			hostKey := target[0].(string)
			httpOnly := target[1].(int)
			if _, err := tx.Exec("DELETE FROM cookies WHERE host_key = ? AND name = ? AND path = '/'", hostKey, name); err != nil {
				return false, map[string]any{"error": fmt.Sprintf("写入 Codex Cookies 失败: %v", err)}
			}
			_, err := tx.Exec(`INSERT INTO cookies (
				creation_utc, host_key, top_frame_site_key, name, value, encrypted_value,
				path, expires_utc, is_secure, is_httponly, last_access_utc, has_expires,
				is_persistent, priority, samesite, source_scheme, source_port,
				last_update_utc, source_type, has_cross_site_ancestor
			) VALUES (?, ?, '', ?, ?, ?, '/', ?, 1, ?, ?, 1, 1, 1, 0, 2, 443, ?, 1, 1)`,
				creationUTC, hostKey, name, value, []byte{}, expiresUTC, httpOnly, creationUTC, creationUTC)
			if err != nil {
				return false, map[string]any{"error": fmt.Sprintf("写入 Codex Cookies 失败: %v", err)}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, map[string]any{"error": fmt.Sprintf("写入 Codex Cookies 失败: %v", err)}
	}
	sortedNames := make([]any, len(names))
	for i, n := range names {
		sortedNames[i] = n
	}
	return true, map[string]any{
		"message":               "已写入 Codex 本地 Cookies，准备重启桌面端",
		"cookies_path":          cookiesPath,
		"cookie_names":          sortedNames,
		"session_token_preview": switchMaskSecret(resolved),
	}
}

func readCurrentCodexAccount() map[string]any {
	cookiesPath := codexCookiesPath()
	if _, err := os.Stat(cookiesPath); err != nil {
		return map[string]any{"available": false, "cookies_path": cookiesPath}
	}
	db, err := sql.Open("sqlite", cookiesPath)
	if err != nil {
		return map[string]any{"available": true, "cookies_path": cookiesPath, "error": err.Error()}
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	rows, err := db.Query("SELECT host_key, name, value FROM cookies WHERE name IN ('__Secure-next-auth.session-token', 'oai-did') ORDER BY host_key, name")
	if err != nil {
		return map[string]any{"available": true, "cookies_path": cookiesPath, "error": err.Error()}
	}
	defer rows.Close()
	sessionToken := ""
	cookiesFound := []any{}
	for rows.Next() {
		var hostKey, name, value string
		if err := rows.Scan(&hostKey, &name, &value); err != nil {
			continue
		}
		if name == "__Secure-next-auth.session-token" && value != "" && sessionToken == "" {
			sessionToken = value
		}
		cookiesFound = append(cookiesFound, map[string]any{
			"host": hostKey, "name": name, "value_preview": switchMaskSecret(value),
		})
	}
	return map[string]any{
		"available":             true,
		"cookies_path":          cookiesPath,
		"session_token_present": sessionToken != "",
		"session_token_preview": switchMaskSecret(sessionToken),
		"cookies":               cookiesFound,
	}
}

func getCodexDesktopState() map[string]any {
	cookiesPath := codexCookiesPath()
	current := readCurrentCodexAccount()
	state := buildDesktopAppState(
		"codex", "Codex",
		codexProcessPatterns(),
		codexInstallPaths(),
		[]string{"codex"},
		[]string{codexSupportDir(), cookiesPath},
		core.Truthy(current["session_token_present"]),
		map[string]any{"cookies_path": cookiesPath},
	)
	state["available"] = true
	return state
}

func fetchProfileHTTP(accessToken, proxy string) (bool, map[string]any) {
	if strings.TrimSpace(accessToken) == "" {
		return false, map[string]any{}
	}
	client := newHTTPClient(proxy, 20*time.Second, false)
	client.ua = chatGPTUserAgent
	resp, err := client.getTimeout("https://chatgpt.com/backend-api/me", map[string]string{
		"authorization": "Bearer " + accessToken,
		"accept":        "application/json",
		"user-agent":    client.ua,
	}, true, 20*time.Second)
	if err != nil {
		return false, map[string]any{"error": err.Error()}
	}
	if resp.StatusCode == 200 {
		return true, resp.jsonMap()
	}
	return false, map[string]any{"status_code": resp.StatusCode, "body": truncateText(resp.Text, 400)}
}

func fetchChatGPTAccountState(accessToken, sessionToken, cookies, chatgptAccountID, idToken, proxy string) map[string]any {
	state := map[string]any{
		"platform":              "chatgpt",
		"desktop_app":           "Codex",
		"session_token_present": extractSessionToken(sessionToken, cookies) != "",
		"quota_note":            "ChatGPT 未公开稳定的剩余额度接口，当前返回订阅状态和账号 profile 信息。",
	}
	resolvedAccess := accessToken
	if resolvedAccess != "" {
		extra := map[string]any{"chatgpt_account_id": chatgptAccountID}
		details, err := fetchSubscriptionStatusDetails(resolvedAccess, chatgptAccountID, idToken, extra, proxy, 20)
		if err == nil {
			status := details["status"]
			statusText := strVal(status)
			state["valid"] = statusText != "" && statusText != "expired" && statusText != "invalid" &&
				statusText != "banned" && statusText != "deactivated"
			state["subscription_status"] = status
			state["subscription_source"] = details["source"]
			if me, ok := details["me"].(map[string]any); ok && len(me) > 0 {
				state["profile"] = me
			}
			if usage, ok := details["usage"].(map[string]any); ok && len(usage) > 0 {
				state["chatgpt_usage"] = usage
			}
			if statusText != "" {
				state["plan"] = statusText
				state["plan_name"] = statusText
			}
		} else {
			state["subscription_error"] = err.Error()
			ok, profile := fetchProfileHTTP(resolvedAccess, proxy)
			if ok {
				state["valid"] = true
				state["profile"] = profile
			} else {
				statusCode := core.ToInt(profile["status_code"], 0)
				if statusCode == 401 {
					state["valid"] = false
				} else if statusCode == 403 {
					// Proxy/WAF rejection: account validity is unknown, not invalid.
					state["valid"] = nil
					state["last_error"] = fmt.Sprintf("HTTP 403（代理出口可能被 Cloudflare/WAF 拦截，账户凭证未确认失效）: %v", profile)
				} else {
					state["valid"] = nil
				}
				state["profile_error"] = profile
				if _, exists := state["last_error"]; !exists {
					state["last_error"] = fmt.Sprint(profile)
				}
			}
		}
	} else {
		state["valid"] = false
		state["profile_error"] = "缺少 access_token，且无法通过 session_token 刷新"
	}
	return state
}

// ChatGPT account overview state summary for query_state action.
func chatgptQueryState(account map[string]any, proxy string) map[string]any {
	sessionToken := accExtraStr(account, "session_token", "sessionToken")
	cookies := accExtraStr(account, "cookies")
	data := fetchChatGPTAccountState(
		chatgptAccessToken(account),
		sessionToken,
		cookies,
		chatgptAccountID(account),
		accExtraStr(account, "id_token", "idToken"),
		proxy,
	)
	var validPtr *bool
	if b, ok := data["valid"].(bool); ok {
		validPtr = &b
	}
	status := firstNonEmptyStr(data["subscription_status"], data["plan"])
	source := firstNonEmptyStr(data["subscription_source"], data["check_source"])
	summary := buildAccountStateSummary(validPtr, status, source, mapVal(data["profile"]), mapVal(data["chatgpt_usage"]), data)
	delete(summary, "profile")
	for k, v := range summary {
		data[k] = v
	}
	if s := strVal(summary["plan"]); s != "" {
		data["subscription_status"] = s
	}
	if s := strVal(summary["check_source"]); s != "" {
		data["subscription_source"] = s
	}
	data["local_app_account"] = readCurrentCodexAccount()
	data["desktop_app_state"] = getCodexDesktopState()
	return data
}
