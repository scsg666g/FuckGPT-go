package accounts

import (
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"fuckgpt-go/internal/core"
)

var persistedActionDataKeys = map[string]bool{
	"access_token": true, "refresh_token": true, "session_token": true, "id_token": true,
	"api_key": true, "client_id": true, "client_secret": true, "workspace_id": true,
	"cookies": true, "accessToken": true, "refreshToken": true, "sessionToken": true,
	"idToken": true, "clientId": true, "clientSecret": true, "workspaceId": true,
	"account_id": true, "accountId": true, "org_id": true, "orgId": true,
	"auth_token": true, "authToken": true, "codex_access_token": true,
	"codex_refresh_token": true, "codex_id_token": true, "codex_account_id": true,
	"codex_email": true, "codex_plan_type": true, "codex_expires_at": true,
	"codex_last_refresh": true, "codex_auth_path": true, "totp_secret": true,
	"totp_pending_enrollment": true,
}

var reloginCredentialKeys = []string{"access_token", "refresh_token", "id_token", "session_token", "cookies", "workspace_id", "account_id"}

func strictBoolTrue(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func optionalBool(v any) (bool, bool) {
	switch value := v.(type) {
	case bool:
		return value, true
	case int:
		return value != 0, true
	case int64:
		return value != 0, true
	case float64:
		return value != 0, true
	case json.Number:
		f, err := value.Float64()
		if err != nil {
			return false, false
		}
		return f != 0, true
	case string:
		lower := strings.ToLower(strings.TrimSpace(value))
		switch lower {
		case "1", "true", "yes", "on", "enabled":
			return true, true
		case "0", "false", "no", "off", "disabled":
			return false, true
		}
	}
	return false, false
}

func stringListValue(v any) []string {
	out := []string{}
	switch list := v.(type) {
	case []any:
		for _, item := range list {
			if s := strings.TrimSpace(strOf(item)); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, item := range list {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func normalizeChatGPTUsagePlan(v any) string {
	raw := strings.ToLower(text(v))
	for _, token := range []string{"team", "enterprise", "business"} {
		if strings.Contains(raw, token) {
			return "team"
		}
	}
	for _, token := range []string{"plus", "pro", "premium", "paid"} {
		if strings.Contains(raw, token) {
			return "plus"
		}
	}
	return "free"
}

var jaDeactivationRe = regexp.MustCompile(`アカウント[はが][^。]*(?:削除|無効化|無効)[^。]*。(?:[^。]*(?:help\.openai\.com|ヘルプセンター|へルプセンタ一)[^。]*。)?`)
var enDeactivationRe = regexp.MustCompile(`(?i)(?:your\s+)?account[^.\n]*(?:deleted|disabled|deactivated)[^.\n]*\.(?:[^.\n]*(?:help\.openai\.com|help center)[^.\n]*\.)?`)
var zhDeactivationRe = regexp.MustCompile(`账号[^。]*(?:停用|禁用|封号|删除)[^。]*。?`)

func deactivationReason(errMsg any) string {
	textVal := strOf(errMsg)
	normalized := strings.Join(strings.Fields(textVal), " ")
	if m := jaDeactivationRe.FindString(normalized); m != "" {
		return strings.TrimSpace(m)
	}
	if m := enDeactivationRe.FindString(normalized); m != "" {
		return strings.TrimSpace(m)
	}
	if m := zhDeactivationRe.FindString(normalized); m != "" {
		return strings.TrimSpace(m)
	}
	lowered := strings.ToLower(textVal)
	if strings.Contains(lowered, "deleted or disabled") {
		return "OpenAI 返回账号已被删除或停用"
	}
	if strings.Contains(textVal, "削除") || strings.Contains(textVal, "無効") {
		return "OpenAI 返回账号已被删除或停用（日文错误页）"
	}
	if strings.Contains(lowered, "account_deactivated") {
		return "OpenAI 返回 account_deactivated，账号已被停用/封号"
	}
	return "账号已被 OpenAI 停用/封号"
}

func getWithDefault(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

func pyReprValue(v any) string {
	if v == nil {
		return "None"
	}
	return pyString(v)
}

func buildAccountOverview(platform string, data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	checkedAt := data["checked_at"]
	if !pyTruthy(checkedAt) {
		checkedAt = nowISO()
	}
	chips := []any{}
	overview := map[string]any{
		"platform":   platform,
		"checked_at": checkedAt,
		"chips":      chips,
	}
	appendChip := func(chip any) {
		chips = append(chips, chip)
		overview["chips"] = chips
	}
	if _, hasValid := data["valid"]; hasValid {
		if v, known := optionalBool(data["valid"]); known {
			overview["valid"] = v
			if v {
				appendChip("有效")
			} else {
				appendChip("失效")
			}
		}
	}
	explicitStatus := strings.ToLower(strings.TrimSpace(firstText(data["validity_status"], data["subscription_status"], data["status"])))
	if explicitStatus == "deactivated" {
		overview["validity_status"] = "deactivated"
		found := false
		for _, item := range chips {
			if text(item) == "封号" {
				found = true
			}
		}
		if !found {
			appendChip("封号")
		}
	}
	var lastError any
	if pyTruthy(data["last_error"]) {
		lastError = data["last_error"]
	} else if !isNilOrEmpty(data["check_error"]) {
		lastError = data["check_error"]
	}
	if lastError != nil && !isNilOrEmpty(lastError) {
		overview["last_error"] = pyString(lastError)
	}
	profile := safeDict(data["profile"])
	remoteEmail := firstText(data["remote_email"], profile["email"])
	if remoteEmail == "" {
		if ru, ok := data["remote_user"].(map[string]any); ok {
			remoteEmail = text(ru["email"])
		}
	}
	if remoteEmail == "" {
		if pu, ok := data["portal_user"].(map[string]any); ok {
			remoteEmail = text(pu["email"])
		}
	}
	if remoteEmail != "" {
		overview["remote_email"] = remoteEmail
	}
	chatgptUsage := map[string]any{}
	if m, ok := data["chatgpt_usage"].(map[string]any); ok {
		chatgptUsage = m
	} else if m, ok := data["wham_usage"].(map[string]any); ok {
		chatgptUsage = m
	}
	usagePlanRaw := ""
	if platform == "chatgpt" {
		usagePlanRaw = text(chatgptUsage["plan_type"])
	}
	usagePlan := ""
	if usagePlanRaw != "" {
		usagePlan = normalizeChatGPTUsagePlan(usagePlanRaw)
	}
	checkSource := ""
	if usagePlanRaw != "" {
		checkSource = "backend-api/wham/usage"
	} else {
		checkSource = firstText(data["check_source"], data["subscription_source"])
	}
	if checkSource != "" {
		overview["check_source"] = checkSource
		overview["subscription_source"] = checkSource
	}
	if platform == "chatgpt" {
		overview["chatgpt_usage"] = chatgptUsage
		phoneKeys := []string{"phone_bound", "phone_number_masked", "phone_number", "phoneNumber"}
		phoneObserved := false
		for _, key := range phoneKeys {
			if _, ok := data[key]; ok {
				phoneObserved = true
			}
			if _, ok := profile[key]; ok {
				phoneObserved = true
			}
		}
		phoneValue := firstTruthy(data["phone_number_masked"], data["phone_number"], data["phoneNumber"], profile["phone_number_masked"], profile["phone_number"], profile["phoneNumber"])
		phoneMasked := maskPhone(phoneValue)
		var explicitPhone *bool
		for _, payload := range []map[string]any{data, profile} {
			if v, ok := payload["phone_bound"]; ok {
				if parsed, known := optionalBool(v); known {
					explicitPhone = &parsed
				}
				break
			}
		}
		if phoneObserved {
			phoneBound := phoneMasked != ""
			if explicitPhone != nil {
				phoneBound = *explicitPhone
			}
			overview["phone_bound"] = phoneBound
			overview["phone_number_masked"] = phoneMasked
		}
		_, dataAMR := data["amr"]
		_, profileAMR := profile["amr"]
		amrObserved := dataAMR || profileAMR
		amr := stringListValue(data["amr"])
		if len(amr) == 0 {
			amr = stringListValue(profile["amr"])
		}
		var explicitMfa *bool
		mfaObserved := false
		for _, payload := range []map[string]any{data, profile} {
			for _, key := range []string{"mfa_enabled", "has_mfa", "mfa"} {
				v, ok := payload[key]
				if !ok {
					continue
				}
				mfaObserved = true
				if parsed, known := optionalBool(v); known {
					explicitMfa = &parsed
					break
				}
			}
			if explicitMfa != nil {
				break
			}
		}
		if mfaObserved || amrObserved {
			amrPayload := make([]any, len(amr))
			for i, item := range amr {
				amrPayload[i] = item
			}
			overview["amr"] = amrPayload
			mfa := false
			if explicitMfa != nil {
				mfa = *explicitMfa
			} else {
				for _, item := range amr {
					if strings.Contains(strings.ToLower(item), "mfa") {
						mfa = true
					}
				}
			}
			overview["mfa_enabled"] = mfa
		}
	}
	billingInfo := safeDict(data["billing_info"])
	usageSummary := safeDict(data["usage_summary"])
	subscriptionMap := safeDict(data["subscription"])
	var plan any
	if usagePlan != "" {
		plan = usagePlan
	} else {
		for _, candidate := range []any{data["subscription_status"], data["plan"], data["membership_type"], billingInfo["membershipType"], usageSummary["plan_title"], subscriptionMap["plan"]} {
			if pyTruthy(candidate) {
				plan = candidate
				break
			}
		}
	}
	if pyTruthy(plan) {
		overview["plan"] = plan
		planStr := pyString(plan)
		overview["plan_name"] = planStr
		planLower := strings.ToLower(strings.TrimSpace(planStr))
		containsAny := func(tokens ...string) bool {
			for _, t := range tokens {
				if strings.Contains(planLower, t) {
					return true
				}
			}
			return false
		}
		if platform == "chatgpt" && containsAny("team", "enterprise", "business") {
			appendChip("Team")
		} else if platform == "chatgpt" && containsAny("pro", "plus", "premium", "paid") {
			appendChip("Plus")
		} else if platform == "chatgpt" && (planLower == "free" || planLower == "basic" || planLower == "starter" || planLower == "hobby") {
			appendChip("Free")
		} else {
			appendChip(planStr)
		}
		if containsAny("pro", "plus", "premium", "business", "team", "enterprise", "student") {
			overview["plan_state"] = "subscribed"
		} else if strings.Contains(planLower, "trial") {
			overview["plan_state"] = "trial"
		} else if planLower == "free" || planLower == "basic" || planLower == "starter" || planLower == "hobby" {
			overview["plan_state"] = "free"
		}
	}
	if platform == "chatgpt" && pyTruthy(overview["phone_bound"]) {
		appendChip("已绑手机")
	}
	if v, ok := data["trial_eligible"]; ok {
		overview["trial_eligible"] = v
		if pyTruthy(v) {
			appendChip("可试用")
		} else {
			appendChip("不可试用")
		}
	}
	if pyTruthy(data["trial_length_days"]) {
		overview["trial_length_days"] = data["trial_length_days"]
		appendChip(pyString(data["trial_length_days"]) + "天试用")
	}
	if v, ok := data["has_valid_payment_method"]; ok {
		overview["has_valid_payment_method"] = v
		if pyTruthy(v) {
			appendChip("已绑卡")
		} else {
			appendChip("未绑卡")
		}
	}
	for _, key := range []string{"remaining_credits", "usage_total", "plan_credits", "next_reset_at", "days_until_reset", "prompt_credits_limit", "flow_action_credits_limit", "prompt_remaining_percent", "flow_action_remaining_percent"} {
		if v, ok := data[key]; ok && !isNilOrEmpty(v) {
			overview[key] = v
		}
	}
	if breakdowns, ok := data["usage_breakdowns"].([]any); ok {
		overview["usage_breakdowns"] = breakdowns
		for _, raw := range breakdowns {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			label := firstText(item["display_name"], item["resource_type"])
			if label == "" {
				label = "usage"
			}
			remaining := item["remaining_usage"]
			limit := item["usage_limit"]
			chip := label
			if !isNilOrEmpty(remaining) {
				chip += " 剩" + pyString(remaining)
			}
			if !isNilOrEmpty(limit) {
				chip += " / " + pyString(limit)
			}
			appendChip(chip)
		}
	}
	if platform == "cursor" {
		if modelsMap, ok := usageSummary["models"].(map[string]any); ok {
			usageModels := []any{}
			keys := sortedKeys(modelsMap)
			for _, modelName := range keys {
				info, ok := modelsMap[modelName].(map[string]any)
				if !ok {
					continue
				}
				usageModels = append(usageModels, map[string]any{
					"model": modelName, "num_requests": info["num_requests"],
					"num_requests_total": info["num_requests_total"], "num_tokens": info["num_tokens"],
					"remaining_requests": info["remaining_requests"], "remaining_tokens": info["remaining_tokens"],
				})
				numRequests := getWithDefault(info, "num_requests", 0)
				chip := modelName + " " + pyString(numRequests) + "次"
				if v, exists := info["remaining_requests"]; exists && v != nil {
					chip += " / 剩" + pyReprValue(v)
				}
				appendChip(chip)
			}
			if len(usageModels) > 0 {
				overview["usage_models"] = usageModels
			}
		}
	}
	if platform == "kiro" && len(usageSummary) > 0 {
		if pyTruthy(usageSummary["next_reset_at"]) {
			overview["next_reset_at"] = usageSummary["next_reset_at"]
		}
		if v, ok := usageSummary["days_until_reset"]; ok && v != nil {
			overview["days_until_reset"] = v
			appendChip("重置 " + pyString(v) + " 天")
		}
		kiroBreakdowns := []any{}
		for _, raw := range safeList(usageSummary["breakdowns"]) {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			kiroBreakdowns = append(kiroBreakdowns, map[string]any{
				"display_name": item["display_name"], "current_usage": item["current_usage"],
				"usage_limit": item["usage_limit"], "remaining_usage": item["remaining_usage"],
				"trial_status": item["trial_status"], "trial_expiry": item["trial_expiry"],
				"trial_remaining_usage": item["trial_remaining_usage"],
			})
			label := firstText(item["display_name"], item["resource_type"])
			if label == "" {
				label = "usage"
			}
			chip := label + " " + pyReprValue(getWithDefault(item, "current_usage", 0)) + "/" + pyReprValue(getWithDefault(item, "usage_limit", "-"))
			if pyTruthy(item["trial_status"]) {
				chip += " · " + pyString(item["trial_status"])
			}
			appendChip(chip)
		}
		if len(kiroBreakdowns) > 0 {
			overview["usage_breakdowns"] = kiroBreakdowns
		}
	}
	if local, ok := data["local_app_account"].(map[string]any); ok {
		matches := pyTruthy(local["matches_target"])
		overview["local_matches_target"] = matches
		if matches {
			appendChip("当前")
		}
	}
	if desktop, ok := data["desktop_app_state"].(map[string]any); ok {
		overview["desktop_app_state"] = map[string]any{
			"app_name": desktop["app_name"], "running": pyTruthy(desktop["running"]),
			"ready": pyTruthy(desktop["ready"]), "configured": pyTruthy(desktop["configured"]),
			"installed":    pyTruthy(desktop["installed"]),
			"status_label": getWithDefault(desktop, "status_label", ""),
			"ready_label":  getWithDefault(desktop, "ready_label", ""),
		}
	}
	if pyTruthy(data["quota_note"]) {
		overview["quota_note"] = data["quota_note"]
	}
	filteredChips := []any{}
	for _, chip := range chips {
		if pyTruthy(chip) {
			filteredChips = append(filteredChips, chip)
		}
	}
	overview["chips"] = filteredChips
	if len(overview) > 2 {
		return overview
	}
	return nil
}

func firstTruthy(values ...any) any {
	for _, v := range values {
		if pyTruthy(v) {
			return v
		}
	}
	return nil
}

func applyActionResultInternal(accountID int, platform, actionID string, result map[string]any) error {
	if result == nil {
		result = map[string]any{}
	}
	data := safeDict(result["data"])
	actionOK := pyTruthy(result["ok"])
	credentialUpdates := map[string]any{}
	if actionOK {
		for key, value := range data {
			if persistedActionDataKeys[key] && !isNilOrEmpty(value) {
				credentialUpdates[key] = value
			}
		}
	}
	errorText := func(fallback string) string {
		if s := firstText(result["error"], data["error"]); s != "" {
			return s
		}
		if pyTruthy(result["error"]) {
			return pyString(result["error"])
		}
		if pyTruthy(data["error"]) {
			return pyString(data["error"])
		}
		return fallback
	}
	summaryUpdates := map[string]any{}
	securityRaw := map[string]any{}
	switch {
	case actionID == "get_account_state" || actionID == "query_state":
		if actionOK {
			if overview := buildAccountOverview(platform, data); overview != nil {
				for k, v := range overview {
					summaryUpdates[k] = v
				}
			}
		} else {
			errMsg := errorText("账号状态查询失败")
			if errMsg != "任务已取消" {
				summaryUpdates = map[string]any{"checked_at": nowISO(), "last_error": errMsg}
			}
		}
	case actionID == "enable_2fa":
		eventAt := firstText(data["checked_at"], data["failed_at"])
		if eventAt == "" {
			eventAt = nowISO()
		}
		if actionOK && pyTruthy(data["already_enabled"]) {
			summaryUpdates = map[string]any{
				"checked_at": eventAt, "mfa_enabled": true,
				"security_raw": map[string]any{"totp_setup_status": "succeeded", "totp_setup_error": ""},
			}
		} else if actionOK {
			profile := safeDict(data["profile"])
			authMode := text(data["registration_auth_mode"])
			if authMode == "" {
				authMode = "password_totp"
			}
			summaryUpdates = map[string]any{
				"checked_at": eventAt, "valid": true, "last_error": "", "mfa_enabled": true,
				"remote_email": firstText(data["remote_email"], profile["email"]),
				"profile":      profile, "registration_auth_mode": authMode,
				"security_raw": map[string]any{
					"totp_setup_status": "succeeded", "totp_setup_error": "",
					"totp_enabled_at": eventAt, "last_login_at": eventAt,
					"last_login_status": "succeeded", "last_login_auth_mode": authMode,
					"last_login_failure_code": "", "deactivation_reason": "",
					"deactivation_error": "", "deactivation_detected_at": "",
				},
			}
		} else {
			errMsg := errorText("开启 2FA 失败")
			summaryUpdates = map[string]any{
				"checked_at":   eventAt,
				"security_raw": map[string]any{"totp_setup_status": "failed", "totp_setup_error": errMsg},
			}
		}
	case actionID == "reset_password":
		eventAt := firstText(data["password_reset_at"], data["checked_at"])
		if eventAt == "" {
			eventAt = nowISO()
		}
		resetStatus := text(data["password_reset_status"])
		if resetStatus == "" {
			if actionOK {
				resetStatus = "succeeded"
			} else {
				resetStatus = "failed"
			}
		}
		if actionOK {
			profile := safeDict(data["profile"])
			authMode := text(data["registration_auth_mode"])
			if authMode == "" {
				authMode = "password_totp"
			}
			securityRaw = map[string]any{
				"password_reset_status": "succeeded", "password_reset_error": "",
				"password_reset_required": false, "password_reset_at": eventAt,
				"last_login_at": eventAt, "last_login_status": "succeeded",
				"last_login_auth_mode": authMode, "last_login_failure_code": "",
				"last_login_error": "",
			}
			if pyTruthy(data["email_verification_warning"]) {
				securityRaw["email_verification_warning"] = text(data["email_verification_warning"])
			}
			summaryUpdates = map[string]any{
				"checked_at": eventAt, "valid": true, "last_error": "",
				"remote_email": firstText(data["email"], profile["email"]),
				"profile":      profile, "registration_auth_mode": authMode,
				"security_raw": securityRaw,
			}
			if strictBoolTrue(data["mfa_enabled"]) || strictBoolTrue(data["totp_enabled"]) {
				summaryUpdates["mfa_enabled"] = true
			}
		} else {
			errMsg := errorText("重置密码失败")
			prErr := text(data["password_reset_error"])
			if prErr == "" {
				prErr = errMsg
			}
			summaryUpdates = map[string]any{
				"checked_at": eventAt,
				"security_raw": map[string]any{
					"password_reset_status":   resetStatus,
					"password_reset_error":    truncateRunes(prErr, 500),
					"password_reset_at":       eventAt,
					"password_reset_required": pyTruthy(data["password_reset_required"]),
				},
			}
		}
	case actionID == "relogin":
		eventAt := firstText(data["checked_at"], data["failed_at"])
		if eventAt == "" {
			eventAt = nowISO()
		}
		if actionOK {
			profile := safeDict(data["profile"])
			authMode := text(data["registration_auth_mode"])
			securityRaw = map[string]any{
				"last_login_at": eventAt, "last_login_status": "succeeded",
				"last_login_auth_mode": authMode, "last_login_failure_code": "",
				"deactivation_reason": "", "deactivation_error": "", "deactivation_detected_at": "",
			}
			summaryUpdates = map[string]any{
				"checked_at": eventAt, "valid": true, "last_error": "",
				"remote_email": firstText(data["remote_email"], profile["email"]),
				"profile":      profile, "registration_auth_mode": authMode,
				"security_raw": securityRaw,
			}
			if strictBoolTrue(data["totp_enabled"]) || strictBoolTrue(data["mfa_enabled"]) {
				summaryUpdates["mfa_enabled"] = true
				totpStatus := text(data["totp_setup_status"])
				if totpStatus == "" {
					totpStatus = "succeeded"
				}
				securityRaw["totp_setup_status"] = totpStatus
				securityRaw["totp_setup_error"] = ""
			}
		} else {
			errMsg := errorText("重新登录失败")
			failureCode := strings.TrimSpace(text(data["failure_code"]))
			if failureCode == "" {
				lowered := strings.ToLower(errMsg)
				if strings.Contains(lowered, "account_deactivated") || strings.Contains(lowered, "deleted or disabled") {
					failureCode = "account_deactivated"
				} else {
					failureCode = "unexpected"
				}
			}
			securityRaw = map[string]any{
				"last_login_at": eventAt, "last_login_status": "failed",
				"last_login_error": errMsg, "last_login_failure_code": failureCode,
			}
			summaryUpdates = map[string]any{
				"checked_at": eventAt, "last_error": errMsg, "security_raw": securityRaw,
			}
			if failureCode == "account_deactivated" {
				summaryUpdates["validity_status"] = "deactivated"
				securityRaw["deactivation_reason"] = deactivationReason(errMsg)
				securityRaw["deactivation_error"] = errMsg
				securityRaw["deactivation_detected_at"] = eventAt
			}
		}
	}
	if len(credentialUpdates) == 0 && len(summaryUpdates) == 0 {
		return nil
	}
	tx, err := core.DB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	model := queryOneRow(tx, "SELECT id, platform, user_id FROM accounts WHERE id=?", accountID)
	if model == nil || text(model["platform"]) != platform {
		return nil
	}
	var lifecyclePtr *string
	if strictBoolTrue(summaryUpdates["valid"]) {
		currentGraph := loadAccountGraphs(tx, []int{accountID}, false)[accountID]
		if currentGraph == nil {
			currentGraph = map[string]any{}
		}
		mergedGraph := map[string]any{}
		for k, v := range currentGraph {
			mergedGraph[k] = v
		}
		mergedOverview := safeDict(currentGraph["overview"])
		for k, v := range summaryUpdates {
			mergedOverview[k] = v
		}
		mergedGraph["overview"] = mergedOverview
		lc := recoverLifecycleStatusForValidAccount(mergedGraph)
		lifecyclePtr = &lc
	}
	now := nowDB()
	if _, err := tx.Exec("UPDATE accounts SET updated_at=? WHERE id=?", now, accountID); err != nil {
		return err
	}
	patch := graphPatch{}
	if lifecyclePtr != nil {
		patch.HasLifecycleStatus = true
		patch.LifecycleStatus = *lifecyclePtr
	}
	if len(summaryUpdates) > 0 {
		patch.HasSummaryUpdates = true
		patch.SummaryUpdates = summaryUpdates
	}
	if len(credentialUpdates) > 0 {
		patch.HasCredentialUpdates = true
		patch.CredentialUpdates = credentialUpdates
	}
	if actionID == "relogin" && actionOK {
		patch.ReplaceCredentialKeys = append([]string{}, reloginCredentialKeys...)
	}
	if err := patchAccountGraphTx(tx, accountID, platform, patch); err != nil {
		return err
	}
	if (actionID == "relogin" || actionID == "enable_2fa" || actionID == "reset_password") && actionOK {
		remoteAccountID := strings.TrimSpace(text(data["account_id"]))
		if remoteAccountID != "" {
			if _, err := tx.Exec("UPDATE accounts SET user_id=? WHERE id=?", remoteAccountID, accountID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

var _ = sort.Strings
var _ = strconv.Itoa
