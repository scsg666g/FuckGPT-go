package platforms

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

const (
	kiroOIDCEndpoint      = "https://oidc.us-east-1.amazonaws.com"
	kiroBuilderIDStartURL = "https://view.awsapps.com/start"
	kiroDefaultProfileARN = "arn:aws:codewhisperer:us-east-1:699475941385:profile/EHGA3GRVQMUK"
	kiroQuotaNote         = "Kiro 可通过 Web Portal 查询订阅、试用与 credits 用量，但依赖 sessionToken 浏览器会话；若缺少会话则只能返回 token 刷新校验结果。"
)

func kiroCacheDir() string {
	home := strings.TrimSpace(os.Getenv("USERPROFILE"))
	if home == "" {
		home = strings.TrimSpace(os.Getenv("HOME"))
	}
	if home == "" {
		home = homeDir()
	}
	return filepath.Join(home, ".aws", "sso", "cache")
}

func kiroInstallPaths() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{filepath.Join(localAppDataDir(), "Programs", "Kiro", "Kiro.exe")}
	case "darwin":
		return []string{"/Applications/Kiro.app", filepath.Join(homeDir(), "Applications", "Kiro.app")}
	default:
		return []string{"/usr/bin/kiro", filepath.Join(homeDir(), ".local", "bin", "kiro")}
	}
}

func kiroProcessPatterns() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Applications/Kiro.app/Contents/MacOS/Kiro",
			filepath.Join(homeDir(), "Applications", "Kiro.app", "Contents", "MacOS", "Kiro"),
		}
	case "windows":
		return []string{"Kiro.exe"}
	default:
		return []string{"kiro"}
	}
}

func calculateClientIDHash(startURL string) string {
	input := fmt.Sprintf(`{"startUrl":"%s"}`, startURL)
	sum := sha1.Sum([]byte(input))
	return hex.EncodeToString(sum[:])
}

type kiroSwitchOptions struct {
	Provider   string
	AuthMethod string
	Region     string
	StartURL   string
}

func refreshKiroToken(refreshToken, clientID, clientSecret string) (bool, map[string]any) {
	if refreshToken == "" || clientID == "" || clientSecret == "" {
		return false, map[string]any{"error": "缺少 refreshToken / clientId / clientSecret"}
	}
	client := newHTTPClient("", 15*time.Second, false)
	client.ua = "aws-sdk-rust/1.3.9 os/macOS lang/rust"
	resp, err := client.postJSON(kiroOIDCEndpoint+"/token", map[string]any{
		"grantType":    "refresh_token",
		"clientId":     clientID,
		"clientSecret": clientSecret,
		"refreshToken": refreshToken,
	}, map[string]string{
		"content-type": "application/json",
		"user-agent":   "aws-sdk-rust/1.3.9 os/macOS lang/rust",
	}, true)
	if err != nil {
		return false, map[string]any{"error": err.Error()}
	}
	if resp.StatusCode == 200 {
		data := resp.jsonMap()
		refresh := firstNonEmptyStr(data["refreshToken"], refreshToken)
		expiresIn := core.ToInt(data["expiresIn"], 3600)
		return true, map[string]any{
			"accessToken":  strVal(data["accessToken"]),
			"refreshToken": refresh,
			"expiresIn":    expiresIn,
		}
	}
	return false, map[string]any{"error": fmt.Sprintf("HTTP %d: %s", resp.StatusCode, truncateText(resp.Text, 200))}
}

func kiroPortalHeaders(accessToken string) map[string]string {
	return map[string]string{
		"Accept":           "application/cbor",
		"Content-Type":     "application/cbor",
		"smithy-protocol":  "rpc-v2-cbor",
		"Origin":           "https://app.kiro.dev",
		"Referer":          "https://app.kiro.dev/account/usage",
		"x-amz-user-agent": "aws-sdk-js/1.0.0 ua/2.1 os/macOS lang/js md/browser#Google-Chrome_146 m/N,M,E",
		"Authorization":    "Bearer " + accessToken,
	}
}

func serializeKiroPortalValue(value any) any {
	switch v := value.(type) {
	case time.Time:
		return v.UTC().Format(time.RFC3339)
	case map[string]any:
		out := map[string]any{}
		for k, item := range v {
			out[k] = serializeKiroPortalValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = serializeKiroPortalValue(item)
		}
		return out
	case int64:
		return float64(v)
	case int:
		return v
	}
	return value
}

var kiroUserIDMetaRe = regexp.MustCompile(`<meta name="user-id" content="([^"]+)"`)

func fetchKiroPortalUserID(accessToken, sessionToken string) string {
	if accessToken == "" || sessionToken == "" {
		return ""
	}
	client := newHTTPClient("", 20*time.Second, false)
	client.ua = "Mozilla/5.0"
	client.jar.set("AccessToken", accessToken, "app.kiro.dev", "/")
	client.jar.set("SessionToken", sessionToken, "app.kiro.dev", "/")
	client.jar.set("Idp", "BuilderId", "app.kiro.dev", "/")
	resp, err := client.getTimeout("https://app.kiro.dev/account/usage", map[string]string{
		"user-agent": "Mozilla/5.0",
	}, true, 20*time.Second)
	if err != nil {
		return ""
	}
	if resp.StatusCode != 200 {
		return ""
	}
	if userID := strings.TrimSpace(client.jar.value("UserId")); userID != "" {
		return userID
	}
	if m := kiroUserIDMetaRe.FindStringSubmatch(resp.Text); len(m) > 1 {
		return m[1]
	}
	return ""
}

func callKiroPortalOperation(operation string, body map[string]any, accessToken, sessionToken, userID string) map[string]any {
	if accessToken == "" || sessionToken == "" || userID == "" {
		return nil
	}
	encoded, err := cborMarshal(body)
	if err != nil {
		return nil
	}
	headers := kiroPortalHeaders(accessToken)
	headers["Cookie"] = fmt.Sprintf("AccessToken=%s; SessionToken=%s; Idp=BuilderId; UserId=%s", accessToken, sessionToken, userID)
	client := newHTTPClient("", 20*time.Second, false)
	client.ua = "Mozilla/5.0"
	resp, err := client.postRaw("https://app.kiro.dev/service/KiroWebPortalService/operation/"+operation, encoded, "application/cbor", headers, true)
	if err != nil {
		return nil
	}
	if resp.StatusCode == 200 {
		decoded, derr := cborUnmarshal(resp.Body)
		if derr != nil {
			return nil
		}
		if m, ok := decoded.(map[string]any); ok {
			serialized, _ := serializeKiroPortalValue(m).(map[string]any)
			return serialized
		}
		if s, ok := decoded.(string); ok {
			return jsonObjectFromString(s)
		}
		return map[string]any{}
	}
	return nil
}

func getKiroPortalState(accessToken, sessionToken, profileARN string) map[string]any {
	if accessToken == "" || sessionToken == "" {
		return nil
	}
	actualProfileARN := profileARN
	if actualProfileARN == "" {
		actualProfileARN = kiroDefaultProfileARN
	}
	userID := fetchKiroPortalUserID(accessToken, sessionToken)
	if userID == "" {
		return map[string]any{
			"available":   false,
			"error":       "无法从 Kiro Web Portal 会话中解析 UserId",
			"profile_arn": actualProfileARN,
		}
	}
	userInfo := callKiroPortalOperation("GetUserInfo", map[string]any{
		"origin": "KIRO_IDE", "profileArn": actualProfileARN,
	}, accessToken, sessionToken, userID)
	if userInfo == nil {
		userInfo = map[string]any{}
	}
	usageLimits := callKiroPortalOperation("GetUserUsageAndLimits", map[string]any{
		"origin": "KIRO_IDE", "isEmailRequired": true, "profileArn": actualProfileARN,
	}, accessToken, sessionToken, userID)
	if usageLimits == nil {
		usageLimits = map[string]any{}
	}
	subscriptionPlans := callKiroPortalOperation("GetAvailableSubscriptionPlans", map[string]any{
		"profileArn": actualProfileARN,
	}, accessToken, sessionToken, userID)
	if subscriptionPlans == nil {
		subscriptionPlans = map[string]any{}
	}
	available := len(userInfo) > 0 || len(usageLimits) > 0 || len(subscriptionPlans) > 0
	return map[string]any{
		"available":                    available,
		"user_id":                      userID,
		"profile_arn":                  actualProfileARN,
		"user_info":                    userInfo,
		"usage_limits":                 usageLimits,
		"available_subscription_plans": subscriptionPlans,
	}
}

func summarizeKiroUsage(portalState map[string]any) map[string]any {
	if portalState == nil {
		return nil
	}
	usageLimits := mapVal(portalState["usage_limits"])
	userInfo := mapVal(portalState["user_info"])
	subscriptionInfo := mapVal(usageLimits["subscriptionInfo"])
	breakdowns := []any{}
	for _, rawItem := range listVal(usageLimits["usageBreakdownList"]) {
		item := mapVal(rawItem)
		if len(item) == 0 {
			continue
		}
		freeTrialInfo := mapVal(item["freeTrialInfo"])
		currentUsage := item["currentUsage"]
		usageLimit := item["usageLimit"]
		trialUsageLimit := freeTrialInfo["usageLimit"]
		var remaining any
		if cu, ok := numericValue(currentUsage); ok {
			if ul, ok2 := numericValue(usageLimit); ok2 {
				remaining = ul - cu
			}
		}
		var trialRemaining any
		if tcu, ok := numericValue(freeTrialInfo["currentUsage"]); ok {
			if tul, ok2 := numericValue(trialUsageLimit); ok2 {
				trialRemaining = tul - tcu
			}
		}
		breakdowns = append(breakdowns, map[string]any{
			"resource_type":         item["resourceType"],
			"display_name":          item["displayName"],
			"display_name_plural":   item["displayNamePlural"],
			"unit":                  item["unit"],
			"current_usage":         currentUsage,
			"usage_limit":           usageLimit,
			"remaining_usage":       remaining,
			"current_overages":      item["currentOverages"],
			"overage_cap":           item["overageCap"],
			"overage_rate":          item["overageRate"],
			"next_reset_at":         item["nextDateReset"],
			"trial_status":          freeTrialInfo["freeTrialStatus"],
			"trial_expiry":          freeTrialInfo["freeTrialExpiry"],
			"trial_current_usage":   freeTrialInfo["currentUsage"],
			"trial_usage_limit":     trialUsageLimit,
			"trial_remaining_usage": trialRemaining,
		})
	}
	plans := []any{}
	plansContainer := mapVal(portalState["available_subscription_plans"])
	for _, rawPlan := range listVal(plansContainer["subscriptionPlans"]) {
		item := mapVal(rawPlan)
		if len(item) == 0 {
			continue
		}
		description := mapVal(item["description"])
		pricing := mapVal(item["pricing"])
		features := description["features"]
		if features == nil {
			features = []any{}
		}
		plans = append(plans, map[string]any{
			"name":              item["name"],
			"title":             description["title"],
			"billing_interval":  description["billingInterval"],
			"features":          features,
			"amount":            pricing["amount"],
			"currency":          pricing["currency"],
			"subscription_type": item["qSubscriptionType"],
		})
	}
	overageConfig := mapVal(usageLimits["overageConfiguration"])
	return map[string]any{
		"user_email":         userInfo["email"],
		"user_status":        userInfo["status"],
		"user_id":            portalState["user_id"],
		"plan_title":         subscriptionInfo["subscriptionTitle"],
		"subscription_type":  subscriptionInfo["type"],
		"upgrade_capability": subscriptionInfo["upgradeCapability"],
		"overage_capability": subscriptionInfo["overageCapability"],
		"overage_enabled":    overageConfig["overageEnabled"],
		"next_reset_at":      usageLimits["nextDateReset"],
		"days_until_reset":   usageLimits["daysUntilReset"],
		"breakdowns":         breakdowns,
		"plans":              plans,
	}
}

func switchKiroAccount(accessToken, refreshToken, clientID, clientSecret string, opts kiroSwitchOptions) (bool, string) {
	if opts.Provider == "" {
		opts.Provider = "BuilderId"
	}
	if opts.AuthMethod == "" {
		opts.AuthMethod = "IdC"
	}
	if opts.Region == "" {
		opts.Region = "us-east-1"
	}
	cacheDir := kiroCacheDir()
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return false, fmt.Sprintf("切换失败: %v", err)
	}
	expiresAt := time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05.000Z")
	var tokenData map[string]any
	clientIDHash := ""
	if opts.AuthMethod == "IdC" {
		actualStartURL := opts.StartURL
		if actualStartURL == "" {
			actualStartURL = kiroBuilderIDStartURL
		}
		clientIDHash = calculateClientIDHash(actualStartURL)
		tokenData = map[string]any{
			"accessToken":  accessToken,
			"refreshToken": refreshToken,
			"expiresAt":    expiresAt,
			"authMethod":   "IdC",
			"provider":     opts.Provider,
			"clientIdHash": clientIDHash,
			"region":       opts.Region,
		}
	} else {
		tokenData = map[string]any{
			"accessToken":  accessToken,
			"refreshToken": refreshToken,
			"profileArn":   kiroDefaultProfileARN,
			"expiresAt":    expiresAt,
			"authMethod":   "social",
			"provider":     opts.Provider,
		}
	}
	tokenPath := filepath.Join(cacheDir, "kiro-auth-token.json")
	pretty, _ := json.MarshalIndent(tokenData, "", "  ")
	if err := atomicWriteFile(tokenPath, string(pretty)); err != nil {
		return false, fmt.Sprintf("切换失败: %v", err)
	}
	if opts.AuthMethod == "IdC" && clientID != "" && clientSecret != "" {
		clientExpires := time.Now().UTC().AddDate(0, 0, 90).Format("2006-01-02T15:04:05.000Z")
		clientReg := map[string]any{
			"clientId": clientID, "clientSecret": clientSecret, "expiresAt": clientExpires,
		}
		clientPretty, _ := json.MarshalIndent(clientReg, "", "  ")
		if err := atomicWriteFile(filepath.Join(cacheDir, clientIDHash+".json"), string(clientPretty)); err != nil {
			return false, fmt.Sprintf("切换失败: %v", err)
		}
	}
	return true, "切换成功，Kiro IDE 将自动使用新账号"
}

func restartKiroIDE() (bool, string) {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("osascript", "-e", `quit app "Kiro"`).Run()
		time.Sleep(2 * time.Second)
		if _, err := os.Stat("/Applications/Kiro.app"); err == nil {
			_ = exec.Command("open", "-a", "Kiro").Start()
			return true, "Kiro IDE 已重启"
		}
		return true, "已关闭 Kiro IDE（未找到应用路径，请手动启动）"
	case "windows":
		killCmd := exec.Command("taskkill", "/IM", "Kiro.exe", "/F")
		configureHiddenProcess(killCmd)
		_ = killCmd.Run()
		time.Sleep(1500 * time.Millisecond)
		exe := filepath.Join(localAppDataDir(), "Programs", "Kiro", "Kiro.exe")
		if _, err := os.Stat(exe); err == nil {
			cmd := exec.Command(exe)
			if err := cmd.Start(); err != nil {
				return false, fmt.Sprintf("重启失败: %v", err)
			}
			_ = cmd.Process.Release()
			return true, "Kiro IDE 已重启"
		}
		return true, "已关闭 Kiro IDE（未找到应用路径，请手动启动）"
	default:
		_ = exec.Command("pkill", "-f", "kiro").Run()
		time.Sleep(1500 * time.Millisecond)
		for _, path := range []string{"/usr/bin/kiro", filepath.Join(homeDir(), ".local", "bin", "kiro")} {
			if _, err := os.Stat(path); err == nil {
				cmd := exec.Command(path)
				if err := cmd.Start(); err != nil {
					return false, fmt.Sprintf("重启失败: %v", err)
				}
				return true, "Kiro IDE 已重启"
			}
		}
		cmd := exec.Command("kiro")
		if err := cmd.Start(); err != nil {
			return true, "已关闭 Kiro IDE（未找到应用路径，请手动启动）"
		}
		return true, "Kiro IDE 已重启"
	}
}

func kiroTokenPath() string {
	return filepath.Join(kiroCacheDir(), "kiro-auth-token.json")
}

func readCurrentKiroAccount() map[string]any {
	raw, err := os.ReadFile(kiroTokenPath())
	if err != nil {
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil
	}
	return data
}

func getKiroDesktopState() map[string]any {
	tokenPath := kiroTokenPath()
	current := readCurrentKiroAccount()
	if current == nil {
		current = map[string]any{}
	}
	present := strings.TrimSpace(strVal(current["accessToken"])) != "" || strings.TrimSpace(strVal(current["refreshToken"])) != ""
	state := buildDesktopAppState(
		"kiro", "Kiro",
		kiroProcessPatterns(),
		kiroInstallPaths(),
		[]string{"kiro"},
		[]string{kiroCacheDir(), tokenPath},
		present,
		map[string]any{"token_path": tokenPath},
	)
	state["available"] = true
	return state
}

func kiroLocalMatchesTarget(current map[string]any, accessToken, refreshToken string) bool {
	currentRefresh := strVal(current["refreshToken"])
	if currentRefresh != "" && refreshToken != "" {
		return currentRefresh == refreshToken
	}
	currentAccess := strVal(current["accessToken"])
	if currentAccess != "" && accessToken != "" {
		return currentAccess == accessToken
	}
	return false
}

func kiroCheckValid(account map[string]any, ctx *checkContext) (bool, map[string]any) {
	extra := accountExtra(account)
	overview := map[string]any{"checked_at": utcnowISO()}
	refreshToken := strings.TrimSpace(firstNonEmptyStr(extra["refreshToken"], extra["refresh_token"]))
	accessToken := strings.TrimSpace(firstNonEmptyStr(extra["accessToken"], extra["access_token"], accountToken(account)))
	if refreshToken == "" {
		valid := accessToken != ""
		overview["valid"] = valid
		overview["check_source"] = "credential"
		if valid {
			overview["subscription_status"] = ""
		} else {
			overview["last_error"] = "账号缺少 accessToken/refreshToken"
			overview["check_error"] = "账号缺少 accessToken/refreshToken"
		}
		return valid, overview
	}
	clientID := strings.TrimSpace(firstNonEmptyStr(extra["clientId"], extra["client_id"]))
	clientSecret := strings.TrimSpace(firstNonEmptyStr(extra["clientSecret"], extra["client_secret"]))
	ok, result := refreshKiroToken(refreshToken, clientID, clientSecret)
	overview["valid"] = ok
	overview["check_source"] = "oidc/token"
	if !ok {
		errText := firstNonEmptyStr(result["error"], "刷新失败")
		overview["last_error"] = errText
		overview["check_error"] = errText
	}
	return ok, overview
}

func kiroExecuteAction(actionID string, account map[string]any, ctx *actionContext) (map[string]any, error) {
	extra := accountExtra(account)
	accessToken := firstNonEmptyStr(extra["accessToken"], extra["access_token"], accountToken(account))
	refreshToken := firstNonEmptyStr(extra["refreshToken"], extra["refresh_token"])
	clientID := firstNonEmptyStr(extra["clientId"], extra["client_id"])
	clientSecret := firstNonEmptyStr(extra["clientSecret"], extra["client_secret"])
	sessionToken := firstNonEmptyStr(extra["sessionToken"], extra["session_token"])
	profileARN := firstNonEmptyStr(extra["profileArn"], extra["profile_arn"])
	oauthProvider := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(extra["oauthProvider"], extra["oauth_provider"])))
	switch actionID {
	case "switch_account":
		refreshResult := map[string]any{"ok": false, "message": "当前账号未提供 refreshToken/clientId/clientSecret，跳过远端刷新校验"}
		if refreshToken != "" && clientID != "" && clientSecret != "" {
			ok, result := refreshKiroToken(refreshToken, clientID, clientSecret)
			if ok {
				accessToken = strVal(result["accessToken"])
				newRefresh := firstNonEmptyStr(result["refreshToken"], refreshToken)
				refreshToken = newRefresh
				refreshResult = map[string]any{
					"ok": true, "expiresIn": result["expiresIn"],
					"refreshTokenUpdated": refreshToken != strVal(extra["refreshToken"]),
				}
			} else {
				refreshResult = map[string]any{"ok": false, "message": firstNonEmptyStr(result["error"], "刷新失败")}
			}
		}
		opts := kiroSwitchOptions{}
		if oauthProvider == "google" || oauthProvider == "github" {
			opts.AuthMethod = "social"
			if oauthProvider == "google" {
				opts.Provider = "Google"
			} else {
				opts.Provider = "GitHub"
			}
		}
		ok, msg := switchKiroAccount(accessToken, refreshToken, clientID, clientSecret, opts)
		if !ok {
			return map[string]any{"ok": false, "error": msg}, nil
		}
		current := readCurrentKiroAccount()
		if current == nil {
			current = map[string]any{}
		}
		portalState := getKiroPortalState(accessToken, sessionToken, profileARN)
		if portalState == nil {
			portalState = map[string]any{}
		}
		usageSummary := summarizeKiroUsage(portalState)
		restartOK, restartMsg := restartKiroIDE()
		message := msg
		if restartOK {
			message = msg + "。" + restartMsg
		}
		var usageSummaryValue any
		if usageSummary != nil {
			usageSummaryValue = usageSummary
		}
		return map[string]any{"ok": true, "data": map[string]any{
			"message":                      message,
			"access_token":                 accessToken,
			"accessToken":                  accessToken,
			"refreshToken":                 refreshToken,
			"remote_validation":            refreshResult,
			"portal_user":                  defaultMap(portalState["user_info"]),
			"usage_limits":                 defaultMap(portalState["usage_limits"]),
			"available_subscription_plans": defaultMap(portalState["available_subscription_plans"]),
			"usage_summary":                usageSummaryValue,
			"portal_session": map[string]any{
				"has_session_token": sessionToken != "",
				"user_id":           portalState["user_id"],
				"profile_arn":       firstNonEmptyStr(portalState["profile_arn"], profileARN),
				"available":         core.Truthy(portalState["available"]),
				"error":             firstNonEmptyStr(portalState["error"]),
			},
			"local_app_account": map[string]any{
				"provider":           current["provider"],
				"authMethod":         current["authMethod"],
				"accessTokenPreview": kiroMaskSecret(strVal(current["accessToken"])),
				"matches_target":     kiroLocalMatchesTarget(current, accessToken, refreshToken),
			},
			"desktop_app_state": getKiroDesktopState(),
			"restart":           map[string]any{"ok": restartOK, "message": restartMsg},
			"quota_note":        kiroQuotaNote,
		}}, nil
	case "refresh_token":
		ok, result := refreshKiroToken(refreshToken, clientID, clientSecret)
		if ok {
			newAccess := strVal(result["accessToken"])
			newRefresh := firstNonEmptyStr(result["refreshToken"], refreshToken)
			return map[string]any{"ok": true, "data": map[string]any{
				"access_token": newAccess, "accessToken": newAccess, "refreshToken": newRefresh,
			}}, nil
		}
		return map[string]any{"ok": false, "error": firstNonEmptyStr(result["error"], "刷新失败")}, nil
	case "get_account_state", "query_state":
		current := readCurrentKiroAccount()
		if current == nil {
			current = map[string]any{}
		}
		refreshState := map[string]any{"ok": false, "message": "当前账号未提供 refreshToken/clientId/clientSecret，无法执行远端刷新校验"}
		if refreshToken != "" && clientID != "" && clientSecret != "" {
			ok, result := refreshKiroToken(refreshToken, clientID, clientSecret)
			if ok {
				accessToken = strVal(result["accessToken"])
				refreshState = map[string]any{"ok": true, "expiresIn": result["expiresIn"]}
			} else {
				refreshState = map[string]any{"ok": false, "message": firstNonEmptyStr(result["error"], "刷新失败")}
			}
		}
		portalState := getKiroPortalState(accessToken, sessionToken, profileARN)
		if portalState == nil {
			portalState = map[string]any{}
		}
		usageSummary := summarizeKiroUsage(portalState)
		var usageSummaryValue any
		if usageSummary != nil {
			usageSummaryValue = usageSummary
		}
		return map[string]any{"ok": true, "data": map[string]any{
			"access_token":                 accessToken,
			"accessToken":                  accessToken,
			"remote_validation":            refreshState,
			"portal_user":                  defaultMap(portalState["user_info"]),
			"usage_limits":                 defaultMap(portalState["usage_limits"]),
			"available_subscription_plans": defaultMap(portalState["available_subscription_plans"]),
			"usage_summary":                usageSummaryValue,
			"portal_session": map[string]any{
				"has_session_token": sessionToken != "",
				"user_id":           portalState["user_id"],
				"profile_arn":       firstNonEmptyStr(portalState["profile_arn"], profileARN),
				"available":         core.Truthy(portalState["available"]),
				"error":             firstNonEmptyStr(portalState["error"]),
			},
			"local_app_account": map[string]any{
				"provider":           current["provider"],
				"authMethod":         current["authMethod"],
				"accessTokenPreview": kiroMaskSecret(strVal(current["accessToken"])),
				"matches_target":     kiroLocalMatchesTarget(current, accessToken, refreshToken),
			},
			"desktop_app_state": getKiroDesktopState(),
			"quota_note":        kiroQuotaNote,
		}}, nil
	}
	return map[string]any{
		"ok": false, "data": map[string]any{"error_type": "not_supported"},
		"error": fmt.Sprintf("未知操作: %s", actionID),
	}, nil
}

func defaultMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func kiroMaskSecret(value string) string {
	if value == "" {
		return ""
	}
	if len(value) <= 12 {
		return value
	}
	return value[:6] + "..." + value[len(value)-4:]
}

var _ = base64.StdEncoding
