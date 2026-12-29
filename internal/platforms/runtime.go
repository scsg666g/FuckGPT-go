package platforms

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

// ---------------------------------------------------------------------------
// Small conversion helpers (kept local to avoid coupling with other slices).
// ---------------------------------------------------------------------------

func strVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case jsonNumber:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

// jsonNumber is an alias matching encoding/json.Number string formatting.
type jsonNumber string

func mapVal(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func listVal(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}

func firstNonEmptyStr(values ...any) string {
	for _, v := range values {
		if s := strings.TrimSpace(strVal(v)); s != "" {
			return s
		}
	}
	return ""
}

func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return x == ""
	case float64:
		return x == 0
	case int:
		return x == 0
	case bool:
		return !x
	}
	return false
}

// ---------------------------------------------------------------------------
// Action descriptors (mirrors plugin.get_platform_actions).
// ---------------------------------------------------------------------------

type actionParam struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Type    string   `json:"type"`
	Options []string `json:"options"`
}

func paramSelect(key, label string, options ...string) map[string]any {
	if options == nil {
		options = []string{}
	}
	return map[string]any{"key": key, "label": label, "type": "select", "options": options}
}

func paramText(key, label string) map[string]any {
	return map[string]any{"key": key, "label": label, "type": "text", "options": []string{}}
}

func actionDescriptor(id, label string, params []map[string]any, sync bool) map[string]any {
	if params == nil {
		params = []map[string]any{}
	}
	return map[string]any{"id": id, "label": label, "sync": sync, "params": params}
}

func chatgptProxyParams() []map[string]any {
	return []map[string]any{
		paramSelect("platform_proxy_mode", "ChatGPT/Codex 代理", "direct", "manual", "proxy_service", "front_proxy"),
		paramText("platform_proxy_value", "手动代理 URL"),
	}
}

func chatgptActionDescriptors() []map[string]any {
	return []map[string]any{
		actionDescriptor("switch_account", "切换到 Codex 桌面端", []map[string]any{}, false),
		actionDescriptor("relogin", "重新登录（密码+2FA 刷新）", []map[string]any{
			paramSelect("browser_mode", "浏览器模式", "headless", "headed"),
			paramSelect("keep_browser_open", "完成后保留浏览器窗口", "false", "true"),
			paramSelect("login_mode", "登录方式", "auto", "protocol", "browser"),
			chatgptProxyParams()[0], chatgptProxyParams()[1],
		}, false),
		actionDescriptor("enable_2fa", "开启 2FA（TOTP）", []map[string]any{
			paramSelect("browser_mode", "浏览器模式", "headless", "headed"),
			paramSelect("keep_browser_open", "完成后保留浏览器窗口", "false", "true"),
			paramSelect("login_mode", "登录方式", "auto", "protocol", "browser"),
			chatgptProxyParams()[0], chatgptProxyParams()[1],
		}, false),
		actionDescriptor("reset_password", "重置密码（邮箱+2FA）", chatgptProxyParams(), false),
		actionDescriptor("codex_oauth_authorize", "Codex OAuth 授权", []map[string]any{
			paramSelect("oauth_mode", "授权模式", "browser", "browser_protocol", "protocol"),
			paramSelect("browser_mode", "浏览器模式", "headless", "headed"),
			paramSelect("keep_browser_open", "完成后保留浏览器窗口", "false", "true"),
			chatgptProxyParams()[0], chatgptProxyParams()[1],
		}, false),
		actionDescriptor("get_account_state", "查询账号状态/订阅", chatgptProxyParams(), false),
		actionDescriptor("upload_cpa", "上传 CPA", []map[string]any{
			paramText("api_url", "CPA API URL"),
			paramText("api_key", "CPA API Key"),
		}, false),
		actionDescriptor("upload_tm", "上传 Team Manager", []map[string]any{
			paramText("api_url", "TM API URL"),
			paramText("api_key", "TM API Key"),
		}, false),
	}
}

func cursorActionDescriptors() []map[string]any {
	return []map[string]any{
		actionDescriptor("switch_account", "切换到桌面应用", []map[string]any{}, false),
		actionDescriptor("get_account_state", "查询账号状态/额度提示", []map[string]any{}, false),
		actionDescriptor("generate_trial_link", "生成 7 天 Pro 链接", []map[string]any{}, false),
	}
}

func kiroActionDescriptors() []map[string]any {
	return []map[string]any{
		actionDescriptor("switch_account", "切换到桌面应用", []map[string]any{}, false),
		actionDescriptor("refresh_token", "刷新 Token", []map[string]any{}, false),
		actionDescriptor("get_account_state", "查询账号状态/额度提示", []map[string]any{}, false),
	}
}

func actionDescriptorsFor(platform string) []map[string]any {
	switch platform {
	case "chatgpt":
		return chatgptActionDescriptors()
	case "cursor":
		return cursorActionDescriptors()
	case "kiro":
		return kiroActionDescriptors()
	}
	return []map[string]any{}
}

// ---------------------------------------------------------------------------
// Sanitization helpers mirrored from infrastructure/platform_runtime.py
// ---------------------------------------------------------------------------

func maskSecretValue(value any) string {
	text := strVal(value)
	if text == "" {
		return ""
	}
	if len(text) <= 12 {
		return "***"
	}
	return text[:6] + "..." + text[len(text)-4:]
}

var phoneMaskedRe = regexp.MustCompile(`^\+?\d{1,4}\*{3,}\d{2,4}$`)

func maskPhoneNumber(value any) string {
	text := strings.TrimSpace(strVal(value))
	if text == "" {
		return ""
	}
	if phoneMaskedRe.MatchString(text) {
		return text
	}
	var digits strings.Builder
	for _, r := range text {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := digits.String()
	if len(d) <= 8 {
		return "***"
	}
	if strings.HasPrefix(text, "+") {
		return "+" + d[:3] + "****" + d[len(d)-4:]
	}
	return d[:4] + "****" + d[len(d)-4:]
}

func normalizeChatGPTUsagePlan(value any) string {
	raw := strings.ToLower(strings.TrimSpace(strVal(value)))
	if strings.Contains(raw, "team") || strings.Contains(raw, "enterprise") || strings.Contains(raw, "business") {
		return "team"
	}
	if strings.Contains(raw, "plus") || strings.Contains(raw, "pro") || strings.Contains(raw, "premium") || strings.Contains(raw, "paid") {
		return "plus"
	}
	return "free"
}

func normalizedStringList(value any) []string {
	out := []string{}
	switch x := value.(type) {
	case []string:
		for _, item := range x {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
	case []any:
		for _, item := range x {
			if s := strings.TrimSpace(strVal(item)); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func optionalBool(value any) (bool, bool) {
	switch x := value.(type) {
	case bool:
		return x, true
	case int:
		return x != 0, true
	case int64:
		return x != 0, true
	case float64:
		return x != 0, true
	}
	text := strings.ToLower(strings.TrimSpace(strVal(value)))
	switch text {
	case "1", "true", "yes", "on", "enabled":
		return true, true
	case "0", "false", "no", "off", "disabled":
		return false, true
	}
	return false, false
}

var camelBoundaryRe = regexp.MustCompile(`([a-z0-9])([A-Z])`)
var multiUnderscoreRe = regexp.MustCompile(`_+`)

func normalizedResultKey(key any) string {
	text := strings.ReplaceAll(strings.TrimSpace(strVal(key)), "-", "_")
	text = camelBoundaryRe.ReplaceAllString(text, "${1}_${2}")
	return multiUnderscoreRe.ReplaceAllString(strings.ToLower(text), "_")
}

func isPhoneResultKey(key any) bool {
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

var sensitiveTokenSuffixes = []string{
	"_token_count", "_token_counts", "_token_used", "_token_usage", "_token_limit",
	"_token_remaining", "_token_total", "_token_type", "_token_status", "_token_expires_at",
}

func isSensitiveResultKey(key any) bool {
	normalized := normalizedResultKey(key)
	compact := strings.ReplaceAll(normalized, "_", "")
	if strings.HasPrefix(normalized, "has_") ||
		strings.HasSuffix(normalized, "_present") ||
		strings.HasSuffix(normalized, "_preview") ||
		strings.HasSuffix(normalized, "_masked") {
		return false
	}
	for _, suffix := range sensitiveTokenSuffixes {
		if strings.HasSuffix(normalized, suffix) {
			return false
		}
	}
	switch normalized {
	case "token", "authorization", "api_key", "client_secret", "password", "secret",
		"cookie", "cookies", "credential", "credentials", "sso", "sso_rw", "wos_session",
		"totp_pending", "totp_pending_enrollment", "new_password":
		return true
	}
	switch compact {
	case "accesstoken", "refreshtoken", "idtoken", "sessiontoken", "authtoken", "apikey", "clientsecret":
		return true
	}
	return strings.HasSuffix(normalized, "_token") ||
		strings.Contains(normalized, "_token_") ||
		strings.Contains(normalized, "cookie") ||
		normalized == "current_password" || normalized == "old_password" ||
		normalized == "confirm_password" || normalized == "password_hash" ||
		strings.HasSuffix(normalized, "_password") ||
		strings.HasSuffix(normalized, "_secret")
}

func sanitizeActionResult(value any, key string) any {
	phoneContext := isPhoneResultKey(key)
	switch v := value.(type) {
	case map[string]any:
		safe := map[string]any{}
		for childKey, item := range v {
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
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeActionResult(item, key)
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

var codexOAuthSecretResultKeys = []string{"codex_access_token", "codex_refresh_token", "codex_id_token"}

func safeActionResultData(actionID string, data any) any {
	prepared := data
	var m map[string]any
	if orig, ok := data.(map[string]any); ok {
		m = map[string]any{}
		for k, v := range orig {
			m[k] = v
		}
		prepared = m
	}
	if actionID == "codex_oauth_authorize" && m != nil {
		for _, key := range codexOAuthSecretResultKeys {
			val, exists := m[key]
			if !exists {
				continue
			}
			previewKey := key + "_preview"
			if existing := strings.TrimSpace(strVal(m[previewKey])); existing == "" {
				m[previewKey] = maskSecretValue(val)
			}
		}
	}
	return sanitizeActionResult(prepared, "")
}

var japaneseDeactivatedRe = regexp.MustCompile(`アカウント[はが][^。]*(?:削除|無効化|無効)[^。]*。(?:[^。]*(?:help\.openai\.com|ヘルプセンター|へルプセンタ一)[^。]*。)?`)
var englishDeactivatedRe = regexp.MustCompile(`(?i)(?:your\s+)?account[^.\n]*(?:deleted|disabled|deactivated)[^.\n]*\.(?:[^.\n]*(?:help\.openai\.com|help center)[^.\n]*\.)?`)
var chineseDeactivatedRe = regexp.MustCompile(`账号[^。]*(?:停用|禁用|封号|删除)[^。]*。?`)
var whitespaceRe = regexp.MustCompile(`\s+`)

func deactivationReason(errorText string) string {
	text := errorText
	normalized := strings.TrimSpace(whitespaceRe.ReplaceAllString(text, " "))
	lowered := strings.ToLower(text)
	if m := japaneseDeactivatedRe.FindString(normalized); m != "" {
		return strings.TrimSpace(m)
	}
	if m := englishDeactivatedRe.FindString(normalized); m != "" {
		return strings.TrimSpace(m)
	}
	if m := chineseDeactivatedRe.FindString(normalized); m != "" {
		return strings.TrimSpace(m)
	}
	if strings.Contains(lowered, "deleted or disabled") {
		return "OpenAI 返回账号已被删除或停用"
	}
	if strings.Contains(text, "削除") || strings.Contains(text, "無効") {
		return "OpenAI 返回账号已被删除或停用（日文错误页）"
	}
	if strings.Contains(lowered, "account_deactivated") {
		return "OpenAI 返回 account_deactivated，账号已被停用/封号"
	}
	return "账号已被 OpenAI 停用/封号"
}

// buildAccountOverview mirrors platform_runtime._build_account_overview.
func buildAccountOverview(platform string, data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	chips := []any{}
	overview := map[string]any{
		"platform":   platform,
		"checked_at": firstNonEmptyStr(data["checked_at"], utcnowISO()),
		"chips":      chips,
	}
	if v, ok := data["valid"]; ok {
		if b, observed := optionalBool(v); observed {
			overview["valid"] = b
			if b {
				chips = append(chips, "有效")
			} else {
				chips = append(chips, "失效")
			}
		}
	}
	explicitStatus := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(
		data["validity_status"], data["subscription_status"], data["status"],
	)))
	if explicitStatus == "deactivated" {
		overview["validity_status"] = "deactivated"
		hasBanned := false
		for _, c := range chips {
			if c == "封号" {
				hasBanned = true
			}
		}
		if !hasBanned {
			chips = append(chips, "封号")
		}
	}
	lastError := firstNonEmptyStr(data["last_error"], data["check_error"])
	if lastError != "" {
		overview["last_error"] = lastError
	}

	profile := mapVal(data["profile"])
	remoteEmail := strings.TrimSpace(firstNonEmptyStr(data["remote_email"], profile["email"]))
	if remoteEmail == "" {
		if ru, ok := data["remote_user"].(map[string]any); ok {
			remoteEmail = strings.TrimSpace(strVal(ru["email"]))
		}
	}
	if remoteEmail == "" {
		if pu, ok := data["portal_user"].(map[string]any); ok {
			remoteEmail = strings.TrimSpace(strVal(pu["email"]))
		}
	}
	if remoteEmail != "" {
		overview["remote_email"] = remoteEmail
	}

	chatgptUsage := mapVal(data["chatgpt_usage"])
	if len(chatgptUsage) == 0 {
		if wu, ok := data["wham_usage"].(map[string]any); ok {
			chatgptUsage = wu
		}
	}
	usagePlanRaw := ""
	if platform == "chatgpt" {
		usagePlanRaw = strings.TrimSpace(strVal(chatgptUsage["plan_type"]))
	}
	usagePlan := ""
	if usagePlanRaw != "" {
		usagePlan = normalizeChatGPTUsagePlan(usagePlanRaw)
	}
	checkSource := ""
	if usagePlanRaw != "" {
		checkSource = "backend-api/wham/usage"
	} else {
		checkSource = strings.TrimSpace(firstNonEmptyStr(data["check_source"], data["subscription_source"]))
	}
	if checkSource != "" {
		overview["check_source"] = checkSource
		overview["subscription_source"] = checkSource
	}
	if platform == "chatgpt" {
		overview["chatgpt_usage"] = chatgptUsage

		phoneKeys := []string{"phone_bound", "phone_number_masked", "phone_number", "phoneNumber"}
		phoneObserved := false
		for _, k := range phoneKeys {
			if _, ok := data[k]; ok {
				phoneObserved = true
			}
			if _, ok := profile[k]; ok {
				phoneObserved = true
			}
		}
		phoneValue := firstNonEmptyStr(
			data["phone_number_masked"], data["phone_number"], data["phoneNumber"],
			profile["phone_number_masked"], profile["phone_number"], profile["phoneNumber"],
		)
		phoneNumberMasked := maskPhoneNumber(phoneValue)
		var explicitPhone *bool
		for _, payload := range []map[string]any{data, profile} {
			if raw, ok := payload["phone_bound"]; ok {
				if b, observed := optionalBool(raw); observed {
					explicitPhone = &b
				} else {
					explicitPhone = nil
				}
				break
			}
		}
		if phoneObserved {
			phoneBound := phoneNumberMasked != ""
			if explicitPhone != nil {
				phoneBound = *explicitPhone
			}
			overview["phone_bound"] = phoneBound
			overview["phone_number_masked"] = phoneNumberMasked
		}

		_, dataHasAmr := data["amr"]
		_, profileHasAmr := profile["amr"]
		amrObserved := dataHasAmr || profileHasAmr
		amr := normalizedStringList(data["amr"])
		if len(amr) == 0 {
			amr = normalizedStringList(profile["amr"])
		}
		var explicitMFA *bool
		mfaObserved := false
		for _, payload := range []map[string]any{data, profile} {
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
		if mfaObserved || amrObserved {
			overview["amr"] = toAnySlice(amr)
			if explicitMFA != nil {
				overview["mfa_enabled"] = *explicitMFA
			} else {
				hasMFA := false
				for _, item := range amr {
					if strings.Contains(strings.ToLower(item), "mfa") {
						hasMFA = true
					}
				}
				overview["mfa_enabled"] = hasMFA
			}
		}
	}

	billingInfo := mapVal(data["billing_info"])
	usageSummary := mapVal(data["usage_summary"])
	subscription := mapVal(data["subscription"])
	plan := firstNonEmptyStr(
		usagePlan, data["subscription_status"], data["plan"], data["membership_type"],
		billingInfo["membershipType"], usageSummary["plan_title"], subscription["plan"],
	)
	if plan != "" {
		overview["plan"] = plan
		overview["plan_name"] = strVal(plan)
		planLower := strings.ToLower(strings.TrimSpace(strVal(plan)))
		switch {
		case platform == "chatgpt" && (strings.Contains(planLower, "team") || strings.Contains(planLower, "enterprise") || strings.Contains(planLower, "business")):
			chips = append(chips, "Team")
		case platform == "chatgpt" && (strings.Contains(planLower, "pro") || strings.Contains(planLower, "plus") || strings.Contains(planLower, "premium") || strings.Contains(planLower, "paid")):
			chips = append(chips, "Plus")
		case platform == "chatgpt" && (planLower == "free" || planLower == "basic" || planLower == "starter" || planLower == "hobby"):
			chips = append(chips, "Free")
		default:
			chips = append(chips, strVal(plan))
		}
		if strings.Contains(planLower, "pro") || strings.Contains(planLower, "plus") || strings.Contains(planLower, "premium") ||
			strings.Contains(planLower, "business") || strings.Contains(planLower, "team") || strings.Contains(planLower, "enterprise") || strings.Contains(planLower, "student") {
			overview["plan_state"] = "subscribed"
		} else if strings.Contains(planLower, "trial") {
			overview["plan_state"] = "trial"
		} else if planLower == "free" || planLower == "basic" || planLower == "starter" || planLower == "hobby" {
			overview["plan_state"] = "free"
		}
	}

	if platform == "chatgpt" {
		if pb, ok := overview["phone_bound"].(bool); ok && pb {
			chips = append(chips, "已绑手机")
		}
	}
	if raw, ok := data["trial_eligible"]; ok {
		overview["trial_eligible"] = raw
		if core.Truthy(raw) {
			chips = append(chips, "可试用")
		} else {
			chips = append(chips, "不可试用")
		}
	}
	if raw, ok := data["trial_length_days"]; ok && core.ToInt(raw, 0) != 0 {
		overview["trial_length_days"] = raw
		chips = append(chips, fmt.Sprintf("%s天试用", strVal(raw)))
	}
	if raw, ok := data["has_valid_payment_method"]; ok && raw != nil {
		overview["has_valid_payment_method"] = raw
		if core.Truthy(raw) {
			chips = append(chips, "已绑卡")
		} else {
			chips = append(chips, "未绑卡")
		}
	}
	for _, key := range []string{
		"remaining_credits", "usage_total", "plan_credits", "next_reset_at", "days_until_reset",
		"prompt_credits_limit", "flow_action_credits_limit", "prompt_remaining_percent", "flow_action_remaining_percent",
	} {
		if v, ok := data[key]; ok && v != nil && strVal(v) != "" {
			overview[key] = v
		}
	}
	if breakdowns, ok := data["usage_breakdowns"].([]any); ok {
		overview["usage_breakdowns"] = breakdowns
		for _, raw := range breakdowns {
			item := mapVal(raw)
			if len(item) == 0 {
				continue
			}
			label := firstNonEmptyStr(item["display_name"], item["resource_type"], "usage")
			chip := label
			if remaining := item["remaining_usage"]; remaining != nil && strVal(remaining) != "" {
				chip += fmt.Sprintf(" 剩%s", strVal(remaining))
			}
			if limit := item["usage_limit"]; limit != nil && strVal(limit) != "" {
				chip += fmt.Sprintf(" / %s", strVal(limit))
			}
			chips = append(chips, chip)
		}
	}
	if platform == "cursor" {
		if models, ok := usageSummary["models"].(map[string]any); ok {
			usageModels := []any{}
			for _, modelName := range sortedKeys(models) {
				info := mapVal(models[modelName])
				if len(info) == 0 {
					continue
				}
				entry := map[string]any{
					"model": modelName, "num_requests": info["num_requests"],
					"num_requests_total": info["num_requests_total"], "num_tokens": info["num_tokens"],
					"remaining_requests": info["remaining_requests"], "remaining_tokens": info["remaining_tokens"],
				}
				usageModels = append(usageModels, entry)
				chip := fmt.Sprintf("%s %s次", modelName, strVal(firstNonEmptyStr(info["num_requests"], 0)))
				if info["remaining_requests"] != nil && strVal(info["remaining_requests"]) != "" {
					chip += fmt.Sprintf(" / 剩%s", strVal(info["remaining_requests"]))
				}
				chips = append(chips, chip)
			}
			if len(usageModels) > 0 {
				overview["usage_models"] = usageModels
			}
		}
	}
	if platform == "kiro" && len(usageSummary) > 0 {
		if v := usageSummary["next_reset_at"]; v != nil && strVal(v) != "" {
			overview["next_reset_at"] = v
		}
		if v, ok := usageSummary["days_until_reset"]; ok && v != nil {
			overview["days_until_reset"] = v
			chips = append(chips, fmt.Sprintf("重置 %s 天", strVal(v)))
		}
		kiroBreakdowns := []any{}
		for _, raw := range listVal(usageSummary["breakdowns"]) {
			item := mapVal(raw)
			if len(item) == 0 {
				continue
			}
			entry := map[string]any{
				"display_name": item["display_name"], "current_usage": item["current_usage"],
				"usage_limit": item["usage_limit"], "remaining_usage": item["remaining_usage"],
				"trial_status": item["trial_status"], "trial_expiry": item["trial_expiry"],
				"trial_remaining_usage": item["trial_remaining_usage"],
			}
			kiroBreakdowns = append(kiroBreakdowns, entry)
			label := firstNonEmptyStr(item["display_name"], item["resource_type"], "usage")
			limitText := "-"
			if item["usage_limit"] != nil && strVal(item["usage_limit"]) != "" {
				limitText = strVal(item["usage_limit"])
			}
			chip := fmt.Sprintf("%s %s/%s", label, strVal(firstNonEmptyStr(item["current_usage"], 0)), limitText)
			if ts := strVal(item["trial_status"]); ts != "" {
				chip += " · " + ts
			}
			chips = append(chips, chip)
		}
		if len(kiroBreakdowns) > 0 {
			overview["usage_breakdowns"] = kiroBreakdowns
		}
	}
	if local, ok := data["local_app_account"].(map[string]any); ok {
		matches := core.Truthy(local["matches_target"])
		overview["local_matches_target"] = matches
		if matches {
			chips = append(chips, "当前")
		}
	}
	if desktop, ok := data["desktop_app_state"].(map[string]any); ok {
		overview["desktop_app_state"] = map[string]any{
			"app_name":     desktop["app_name"],
			"running":      core.Truthy(desktop["running"]),
			"ready":        core.Truthy(desktop["ready"]),
			"configured":   core.Truthy(desktop["configured"]),
			"installed":    core.Truthy(desktop["installed"]),
			"status_label": strVal(desktop["status_label"]),
			"ready_label":  strVal(desktop["ready_label"]),
		}
	}
	if note := strVal(data["quota_note"]); note != "" {
		overview["quota_note"] = note
	}
	filteredChips := []any{}
	for _, chip := range chips {
		if s := strVal(chip); s != "" {
			filteredChips = append(filteredChips, s)
		}
	}
	overview["chips"] = filteredChips
	if len(overview) <= 2 {
		return nil
	}
	return overview
}

func toAnySlice(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

// ---------------------------------------------------------------------------
// Proxy resolution
// ---------------------------------------------------------------------------

func normalizeProxyMode(value, def string) string {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch mode {
	case "direct", "manual", "proxy_service", "follow_platform", "front_proxy":
		return mode
	case "front", "前置代理":
		return "front_proxy"
	}
	if def == "" {
		return "direct"
	}
	return def
}

func getNextProxy() (string, error) {
	// 1) dynamic proxy providers (enabled ones, ordered)
	settings := providers.ListEnabledSettings("proxy")
	for _, setting := range settings {
		if setting == nil {
			continue
		}
		merged := map[string]any{}
		for k, v := range setting.Config {
			merged[k] = v
		}
		for k, v := range setting.Auth {
			merged[k] = v
		}
		provider, err := providers.CreateProxyProvider(setting.ProviderKey, merged)
		if err != nil || provider == nil {
			continue
		}
		if p, err := provider.GetProxy(); err == nil && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p), nil
		}
	}
	// 2) static proxies table
	rows, err := core.QueryAll("SELECT id, url, region, success_count, fail_count FROM proxies WHERE is_active=1")
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", nil
	}
	type proxyRow struct {
		url     string
		success int
		fail    int
	}
	pool := make([]proxyRow, 0, len(rows))
	for _, row := range rows {
		u := strings.TrimSpace(core.Str(row["url"]))
		if u == "" {
			continue
		}
		pool = append(pool, proxyRow{
			url: u, success: core.ToInt(row["success_count"], 0), fail: core.ToInt(row["fail_count"], 0),
		})
	}
	if len(pool) == 0 {
		return "", nil
	}
	// sort by success ratio descending (stable)
	for i := 1; i < len(pool); i++ {
		for j := i; j > 0; j-- {
			a, b := pool[j-1], pool[j]
			ra := float64(a.success) / float64(max(a.success+a.fail, 1))
			rb := float64(b.success) / float64(max(b.success+b.fail, 1))
			if rb > ra {
				pool[j-1], pool[j] = pool[j], pool[j-1]
			} else {
				break
			}
		}
	}
	proxyPoolMu.Lock()
	idx := proxyPoolIndex % len(pool)
	proxyPoolIndex++
	proxyPoolMu.Unlock()
	return pool[idx].url, nil
}

var proxyPoolMu sync.Mutex
var proxyPoolIndex int

func resolveProxyByMode(params map[string]any) (string, string) {
	mode := normalizeProxyMode(strVal(params["platform_proxy_mode"]), "direct")
	manual := strings.TrimSpace(strVal(params["platform_proxy_value"]))
	switch mode {
	case "manual":
		if manual == "" {
			return "", ""
		}
		return providers.ChainProxyURL(manual), ""
	case "front_proxy":
		front := strings.TrimSpace(providers.FrontProxyURL())
		if front == "" {
			return "", "已选择前置代理，但系统设置中未配置前置代理"
		}
		return providers.ChainProxyURL(front), ""
	case "proxy_service":
		proxy, err := getNextProxy()
		if err != nil {
			return "", fmt.Sprintf("代理获取失败: %v", err)
		}
		if proxy == "" {
			return "", "代理服务未返回可用代理"
		}
		return providers.ChainProxyURL(proxy), ""
	}
	return "", ""
}

var _ = url.URL{}
var _ = time.Now

func coreTruthy(v any) bool { return core.Truthy(v) }
