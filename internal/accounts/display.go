package accounts

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

func formatValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		if s == "" {
			return ""
		}
		return s
	}
	if b, ok := v.(bool); ok {
		if b {
			return "是"
		}
		return "否"
	}
	return pyString(v)
}

func formatResetAt(v any) string {
	ts, err := strconv.ParseInt(strings.TrimSpace(text(v)), 10, 64)
	if err != nil {
		// tolerate numeric values
		switch val := v.(type) {
		case float64:
			ts = int64(val)
		case int:
			ts = int64(val)
		case int64:
			ts = val
		default:
			ts = 0
		}
	}
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).In(time.Local).Format("01/02 15:04")
}

func formatMaybeTimestamp(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok && s == "" {
		return ""
	}
	switch val := v.(type) {
	case int, int64, float64:
		return formatResetAt(val)
	case string:
		if isAllDigits(strings.TrimSpace(val)) {
			return formatResetAt(val)
		}
		return text(val)
	}
	return text(v)
}

func formatG(f float64) string {
	if math.Trunc(f) == f {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func metric(key, label string, value any, sub string, percent *float64, tone string) map[string]any {
	textVal := formatValue(value)
	if textVal == "" {
		return nil
	}
	payload := map[string]any{
		"key": key, "label": label, "value": textVal, "tone": tone,
	}
	if sub != "" {
		payload["sub"] = sub
	}
	if percent != nil {
		rounded := math.Round(*percent*100) / 100
		if rounded < 0 {
			rounded = 0
		}
		if rounded > 100 {
			rounded = 100
		}
		payload["percent"] = rounded
	}
	return payload
}

func appendMetric(items []any, m map[string]any) []any {
	if m != nil {
		return append(items, m)
	}
	return items
}

func quotaMetric(key, label string, limit map[string]any) map[string]any {
	if limit == nil {
		return nil
	}
	window := safeDict(limit["primary_window"])
	usedRaw := window["used_percent"]
	var used float64
	if pyTruthy(usedRaw) {
		parsed, err := strconv.ParseFloat(strings.TrimSpace(pyString(usedRaw)), 64)
		if err != nil {
			// remaining_percent stays nil
			resetLabel := formatResetAt(window["reset_at"])
			sub := ""
			if resetLabel != "" {
				sub = resetLabel + " 重置"
			}
			allowed := pyTruthy(limit["allowed"])
			tone := "danger"
			val := "受限"
			if allowed {
				tone = "good"
				val = "可用"
			}
			return metric(key, label, val, sub, nil, tone)
		}
		used = parsed
	}
	remaining := 100 - used
	if remaining < 0 {
		remaining = 0
	}
	if remaining > 100 {
		remaining = 100
	}
	resetLabel := formatResetAt(window["reset_at"])
	sub := ""
	if resetLabel != "" {
		sub = resetLabel + " 重置"
	}
	tone := "good"
	if pyTruthy(limit["limit_reached"]) || remaining <= 0 {
		tone = "danger"
	} else if remaining <= 20 {
		tone = "warning"
	}
	pct := remaining
	return metric(key, label, "剩余 "+formatG(remaining)+"%", sub, &pct, tone)
}

func buildChatGPTMetrics(overview map[string]any) ([]any, []any) {
	primary := []any{}
	secondary := []any{}
	usage := safeDict(overview["chatgpt_usage"])
	if len(usage) == 0 {
		usage = safeDict(overview["wham_usage"])
	}
	if len(usage) == 0 {
		return primary, secondary
	}
	primary = appendMetric(primary, quotaMetric("chatgpt_weekly_limit", "周限额", safeDict(usage["rate_limit"])))
	primary = appendMetric(primary, quotaMetric("chatgpt_code_review_weekly_limit", "代码审查周限额", safeDict(usage["code_review_rate_limit"])))
	credits := safeDict(usage["credits"])
	if len(credits) > 0 {
		if pyTruthy(credits["unlimited"]) {
			secondary = appendMetric(secondary, metric("chatgpt_credits", "Credits", "无限", "", nil, "good"))
		} else if !isNilOrEmpty(credits["balance"]) {
			secondary = appendMetric(secondary, metric("chatgpt_credits", "Credits", credits["balance"], "", nil, "muted"))
		}
		if !isNilOrEmpty(credits["approx_local_messages"]) {
			secondary = appendMetric(secondary, metric("chatgpt_local_messages", "本地消息", credits["approx_local_messages"], "", nil, "muted"))
		}
		if !isNilOrEmpty(credits["approx_cloud_messages"]) {
			secondary = appendMetric(secondary, metric("chatgpt_cloud_messages", "云端消息", credits["approx_cloud_messages"], "", nil, "muted"))
		}
	}
	return primary, secondary
}

func buildGenericUsageMetrics(overview map[string]any) ([]any, []any, []any) {
	primary := []any{}
	secondary := []any{}
	sections := []any{}
	primary = appendMetric(primary, metric("remaining_credits", "剩余额度", overview["remaining_credits"], "", nil, "good"))
	primary = appendMetric(primary, metric("usage_total", "已用额度", overview["usage_total"], "", nil, "muted"))
	secondary = appendMetric(secondary, metric("plan_credits", "总额度", overview["plan_credits"], "", nil, "muted"))
	secondary = appendMetric(secondary, metric("reset_days", "重置倒计时", overview["days_until_reset"], "天", nil, "muted"))
	secondary = appendMetric(secondary, metric("next_reset_at", "下次重置", formatMaybeTimestamp(overview["next_reset_at"]), "", nil, "muted"))

	if usageModels := safeList(overview["usage_models"]); len(usageModels) > 0 {
		items := []any{}
		for _, raw := range usageModels {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			title := text(item["model"])
			if title == "" {
				title = "model"
			}
			metrics := []any{}
			metrics = appendMetric(metrics, metric("num_requests", "请求数", item["num_requests"], "", nil, "muted"))
			metrics = appendMetric(metrics, metric("remaining_requests", "剩余请求", item["remaining_requests"], "", nil, "good"))
			metrics = appendMetric(metrics, metric("num_tokens", "Token", item["num_tokens"], "", nil, "muted"))
			metrics = appendMetric(metrics, metric("remaining_tokens", "剩余 Token", item["remaining_tokens"], "", nil, "good"))
			items = append(items, map[string]any{"title": title, "metrics": metrics})
		}
		sections = append(sections, map[string]any{"key": "usage_models", "title": "模型用量", "items": items})
	}
	if usageBreakdowns := safeList(overview["usage_breakdowns"]); len(usageBreakdowns) > 0 {
		items := []any{}
		for _, raw := range usageBreakdowns {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			title := text(item["display_name"])
			if title == "" {
				title = "usage"
			}
			metrics := []any{}
			metrics = appendMetric(metrics, metric("current_usage", "已用", item["current_usage"], "", nil, "muted"))
			metrics = appendMetric(metrics, metric("usage_limit", "上限", item["usage_limit"], "", nil, "muted"))
			metrics = appendMetric(metrics, metric("remaining_usage", "剩余", item["remaining_usage"], "", nil, "good"))
			metrics = appendMetric(metrics, metric("trial_status", "试用状态", item["trial_status"], "", nil, "muted"))
			metrics = appendMetric(metrics, metric("trial_expiry", "试用到期", item["trial_expiry"], "", nil, "muted"))
			metrics = appendMetric(metrics, metric("trial_remaining_usage", "试用剩余", item["trial_remaining_usage"], "", nil, "good"))
			items = append(items, map[string]any{"title": title, "metrics": metrics})
		}
		sections = append(sections, map[string]any{"key": "usage_breakdowns", "title": "额度明细", "items": items})
	}
	return primary, secondary, sections
}

func displayCheckedAt(v any) string {
	if v == nil {
		return ""
	}
	if t, ok := v.(time.Time); ok {
		return serializeISO(t)
	}
	return text(v)
}

func buildAccountDisplaySummary(platform, email, lifecycleStatus, validityStatus, planState, planName, displayStatus string, overview map[string]any, providerResources []any) map[string]any {
	if overview == nil {
		overview = map[string]any{}
	}
	checkedAtValue := displayCheckedAt(overview["checked_at"])
	primary := []any{}
	secondary := []any{}
	sections := []any{}

	effectivePlanName := firstText(planName, overview["plan_name"], overview["plan"])
	if effectivePlanName != "" {
		secondary = appendMetric(secondary, metric("plan_name", "套餐", effectivePlanName, "", nil, "muted"))
	}
	if planState != "" && planState != "unknown" {
		secondary = appendMetric(secondary, metric("plan_state", "套餐状态", planState, "", nil, "muted"))
	}
	if _, hasPhone := overview["phone_bound"]; hasPhone {
		phoneValue := text(overview["phone_number_masked"])
		if phoneValue == "" {
			if pyTruthy(overview["phone_bound"]) {
				phoneValue = "已绑定"
			} else {
				phoneValue = "未绑定"
			}
		}
		tone := "muted"
		if pyTruthy(overview["phone_bound"]) {
			tone = "good"
		}
		secondary = appendMetric(secondary, metric("phone_bound", "绑定手机", phoneValue, "", nil, tone))
	}
	if checkedAtValue != "" {
		secondary = appendMetric(secondary, metric("checked_at", "最近检测", checkedAtValue, "", nil, "muted"))
	}
	chatgptPrimary, chatgptSecondary := buildChatGPTMetrics(overview)
	primary = append(primary, chatgptPrimary...)
	secondary = append(secondary, chatgptSecondary...)
	genericPrimary, genericSecondary, genericSections := buildGenericUsageMetrics(overview)
	primary = append(primary, genericPrimary...)
	secondary = append(secondary, genericSecondary...)
	sections = append(sections, genericSections...)

	warnings := []any{}
	checkErrorText := firstText(overview["check_error"], overview["last_error"])
	isCredentialMarker := func(t string) bool {
		for _, marker := range []string{"token_revoked", "凭证", "认证失败", "需要重新登录"} {
			if strings.Contains(t, marker) {
				return true
			}
		}
		return false
	}
	if validityStatus == "deactivated" || lifecycleStatus == "deactivated" {
		warnings = append(warnings, map[string]any{"key": "deactivated", "tone": "danger", "message": "账号已被 OpenAI 停用/封号"})
	} else if validityStatus == "invalid" || lifecycleStatus == "invalid" {
		if isCredentialMarker(checkErrorText) {
			warnings = append(warnings, map[string]any{"key": "credential_invalid", "tone": "warning", "message": "登录凭证已失效，需要重新登录（账号本身不一定失效）"})
		} else {
			warnings = append(warnings, map[string]any{"key": "invalid", "tone": "danger", "message": "账号当前检测为失效"})
		}
	}
	if validityStatus == "unknown" {
		warnings = append(warnings, map[string]any{"key": "unknown_validity", "tone": "warning", "message": "尚未完成有效性检测"})
	}
	if pyTruthy(overview["quota_note"]) {
		warnings = append(warnings, map[string]any{"key": "quota_note", "tone": "warning", "message": text(overview["quota_note"])})
	}
	if pyTruthy(overview["check_error"]) && !isCredentialMarker(checkErrorText) {
		warnings = append(warnings, map[string]any{"key": "check_error", "tone": "danger", "message": text(overview["check_error"])})
	}
	badges := []any{}
	for _, chip := range safeList(overview["chips"]) {
		label := text(chip)
		if label != "" {
			badges = append(badges, map[string]any{"label": label, "tone": "muted"})
		}
	}
	for _, raw := range providerResources {
		resource := safeDict(raw)
		if text(resource["resource_type"]) == "mailbox" && (pyTruthy(resource["handle"]) || pyTruthy(resource["display_name"])) {
			badges = append(badges, map[string]any{"label": "邮箱验证", "tone": "muted"})
			break
		}
	}
	if planName == "" {
		planName = ""
	}
	return map[string]any{
		"identity": map[string]any{
			"email":        email,
			"remote_email": text(overview["remote_email"]),
			"platform":     platform,
		},
		"status": map[string]any{
			"display":    displayStatus,
			"lifecycle":  lifecycleStatus,
			"validity":   validityStatus,
			"plan_state": planState,
			"plan_name":  effectivePlanName,
			"checked_at": checkedAtValue,
		},
		"primary_metrics":   primary,
		"secondary_metrics": secondary,
		"badges":            badges,
		"warnings":          warnings,
		"sections":          sections,
	}
}

func buildAccountViewDisplay(status, subscription, security, usage, codex, verification map[string]any, lastError string) map[string]any {
	if status == nil {
		status = map[string]any{}
	}
	if subscription == nil {
		subscription = map[string]any{}
	}
	if security == nil {
		security = map[string]any{}
	}
	if usage == nil {
		usage = map[string]any{}
	}
	if codex == nil {
		codex = map[string]any{}
	}
	if verification == nil {
		verification = map[string]any{}
	}
	badges := []any{}
	seen := map[string]bool{}
	addBadge := func(label any, tone string) {
		t := text(label)
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		badges = append(badges, map[string]any{"label": t, "tone": tone})
	}
	plan := text(subscription["plan"])
	planState := text(subscription["state"])
	if plan != "" {
		tone := "muted"
		if planState == "subscribed" || planState == "trial" {
			tone = "good"
		}
		addBadge(pyTitle(plan), tone)
	}
	if pyTruthy(security["phone_bound"]) {
		addBadge("已绑手机", "good")
	}
	if pyTruthy(security["totp_enabled"]) || pyTruthy(security["mfa_enabled"]) {
		addBadge("2FA 已开启", "good")
	}
	if pyTruthy(codex["authorized"]) {
		addBadge("Codex 已授权", "good")
	}
	if _, ok := verification["mailbox"].(map[string]any); ok {
		addBadge("邮箱验证", "muted")
	}
	primary := []any{}
	secondary := []any{}
	if plan != "" {
		secondary = appendMetric(secondary, metric("plan", "套餐", plan, "", nil, "muted"))
	}
	if pyTruthy(security["phone_bound"]) {
		phoneVal := security["phone_number_masked"]
		if !pyTruthy(phoneVal) {
			phoneVal = "已绑定"
		}
		secondary = appendMetric(secondary, metric("phone_bound", "绑定手机", phoneVal, "", nil, "good"))
	}
	rawUsage := safeDict(usage["raw"])
	rateLimit := safeDict(rawUsage["rate_limit"])
	if len(rateLimit) > 0 {
		primary = appendMetric(primary, quotaMetric("weekly_limit", "周限额", rateLimit))
	}
	codeReview := safeDict(rawUsage["code_review_rate_limit"])
	if len(codeReview) > 0 {
		primary = appendMetric(primary, quotaMetric("code_review_weekly_limit", "代码审查周限额", codeReview))
	}
	usedPercent := toFloatOrNil(usage["used_percent"])
	hasWeekly := false
	for _, item := range primary {
		if text(safeDict(item)["key"]) == "weekly_limit" {
			hasWeekly = true
			break
		}
	}
	if usedPercent != nil && !hasWeekly {
		remaining := 100.0 - *usedPercent
		if remaining < 0 {
			remaining = 0
		}
		if remaining > 100 {
			remaining = 100
		}
		resetLabel := formatResetAt(usage["reset_at"])
		sub := ""
		if resetLabel != "" {
			sub = resetLabel + " 重置"
		}
		tone := "good"
		if pyTruthy(usage["limit_reached"]) || remaining <= 0 {
			tone = "danger"
		} else if remaining <= 20 {
			tone = "warning"
		}
		primary = appendMetric(primary, metric("usage_limit", "额度", "剩余 "+formatG(remaining)+"%", sub, &remaining, tone))
	}
	credits := safeDict(usage["credits"])
	if pyTruthy(credits["unlimited"]) {
		secondary = appendMetric(secondary, metric("credits", "Credits", "无限", "", nil, "good"))
	} else if !isNilOrEmpty(credits["balance"]) {
		secondary = appendMetric(secondary, metric("credits", "Credits", credits["balance"], "", nil, "muted"))
	}
	warnings := []any{}
	lifecycle := text(status["lifecycle"])
	validity := text(status["validity"])
	if validity == "deactivated" || lifecycle == "deactivated" {
		warnings = append(warnings, map[string]any{"key": "deactivated", "tone": "danger", "message": "账号已被 OpenAI 停用/封号"})
	} else if validity == "invalid" || lifecycle == "invalid" {
		warnings = append(warnings, map[string]any{"key": "invalid", "tone": "danger", "message": "账号当前检测为失效"})
	} else if validity == "unknown" {
		warnings = append(warnings, map[string]any{"key": "unknown_validity", "tone": "warning", "message": "尚未完成有效性检测"})
	}
	if pyTruthy(usage["limit_reached"]) {
		warnings = append(warnings, map[string]any{"key": "limit_reached", "tone": "danger", "message": "账号额度已用尽"})
	}
	trialEnd := int64(timestampOf(subscription["trial_end_time"]))
	if planState == "trial" && trialEnd > 0 {
		secondsLeft := trialEnd - time.Now().Unix()
		if secondsLeft <= 0 {
			warnings = append(warnings, map[string]any{"key": "trial_expired", "tone": "danger", "message": "试用已到期"})
		} else if secondsLeft <= 48*3600 {
			hoursLeft := (secondsLeft + 3599) / 3600
			if hoursLeft < 1 {
				hoursLeft = 1
			}
			warnings = append(warnings, map[string]any{"key": "trial_expiring", "tone": "warning", "message": fmt.Sprintf("试用将在 %d 小时内到期", hoursLeft)})
		}
	}
	if text(lastError) != "" {
		warnings = append(warnings, map[string]any{"key": "check_error", "tone": "danger", "message": text(lastError)})
	}
	return map[string]any{
		"badges": badges,
		"metrics": map[string]any{
			"primary":   primary,
			"secondary": secondary,
		},
		"warnings": warnings,
		"sections": []any{},
	}
}
