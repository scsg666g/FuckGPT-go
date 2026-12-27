package platforms

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

var cpaTimezone = time.FixedZone("CST", 8*3600)

func formatCPATimestamp(value any) string {
	if value == nil {
		return ""
	}
	var t time.Time
	switch v := value.(type) {
	case time.Time:
		t = v
	case float64:
		if v <= 0 {
			return ""
		}
		t = time.Unix(int64(v), 0)
	case int:
		if v <= 0 {
			return ""
		}
		t = time.Unix(int64(v), 0)
	case int64:
		if v <= 0 {
			return ""
		}
		t = time.Unix(v, 0)
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return ""
		}
		if parsed, ok := core.ParseTime(text); ok {
			t = parsed
		} else if parsed, err := time.Parse(time.RFC3339, strings.ReplaceAll(text, "Z", "+00:00")); err == nil {
			t = parsed
		} else {
			return text
		}
	default:
		return ""
	}
	if t.IsZero() {
		return ""
	}
	return t.UTC().In(cpaTimezone).Format("2006-01-02T15:04:05+08:00")
}

func extractCredential(account map[string]any, key string) string {
	if account == nil {
		return ""
	}
	if extra := accountExtra(account); extra != nil {
		if v, ok := extra[key]; ok && !isEmptyValue(v) {
			return strVal(v)
		}
	}
	if v, ok := account[key]; ok && !isEmptyValue(v) {
		return strVal(v)
	}
	return ""
}

// generateCPATokenJSON mirrors cpa_upload.generate_token_json.
func generateCPATokenJSON(account map[string]any) map[string]any {
	email := accountEmail(account)
	accessToken := extractCredential(account, "access_token")
	if accessToken == "" {
		accessToken = accountToken(account)
	}
	refreshToken := extractCredential(account, "refresh_token")
	idToken := extractCredential(account, "id_token")
	sessionToken := extractCredential(account, "session_token")
	expiredStr := formatCPATimestamp(firstNonEmptyStr(
		extractCredential(account, "expired"), extractCredential(account, "expires_at"),
	))
	accountID := strings.TrimSpace(firstNonEmptyStr(
		extractCredential(account, "account_id"),
		extractCredential(account, "chatgpt_account_id"),
		accountUserID(account),
	))
	if accountID == "" && idToken != "" {
		claims := decodeJWTPayload(idToken)
		if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			accountID = strings.TrimSpace(strVal(auth["chatgpt_account_id"]))
		}
	}
	if accountID == "" && accessToken != "" {
		claims := decodeJWTPayload(accessToken)
		if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			accountID = strings.TrimSpace(strVal(auth["chatgpt_account_id"]))
		}
	}
	if expiredStr == "" && accessToken != "" {
		claims := decodeJWTPayload(accessToken)
		if exp := core.ToInt64(claims["exp"], 0); exp > 0 {
			expiredStr = time.Unix(exp, 0).In(cpaTimezone).Format("2006-01-02T15:04:05+08:00")
		}
	}
	if accountID == "" && accessToken != "" {
		client := newHTTPClient("", 15*time.Second, true)
		resp, err := client.getTimeout("https://chatgpt.com/backend-api/me", map[string]string{
			"authorization": "Bearer " + accessToken,
			"accept":        "application/json",
		}, true, 15*time.Second)
		if err == nil && resp.StatusCode == 200 {
			me := resp.jsonMap()
			if accountsMap, ok := me["accounts"].(map[string]any); ok {
				for _, k := range sortedKeys(accountsMap) {
					acct := mapVal(accountsMap[k])
					if aid := strings.TrimSpace(strVal(mapVal(acct["account"])["account_id"])); aid != "" {
						accountID = aid
						break
					}
				}
			}
			if accountID == "" {
				accountID = strings.TrimSpace(strVal(me["id"]))
			}
		}
	}
	if accountID == "" && sessionToken != "" {
		client := newHTTPClient("", 15*time.Second, true)
		client.jar.set("__Secure-next-auth.session-token", sessionToken, ".chatgpt.com", "/")
		resp, err := client.getTimeout("https://chatgpt.com/api/auth/session", map[string]string{"accept": "application/json"}, true, 15*time.Second)
		if err == nil && resp.StatusCode == 200 {
			data := resp.jsonMap()
			newAT := strings.TrimSpace(strVal(data["accessToken"]))
			if newAT != "" {
				claims := decodeJWTPayload(newAT)
				if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
					if aid := strings.TrimSpace(strVal(auth["chatgpt_account_id"])); aid != "" {
						accountID = aid
						accessToken = newAT
						if exp := core.ToInt64(claims["exp"], 0); exp > 0 {
							expiredStr = time.Unix(exp, 0).In(cpaTimezone).Format("2006-01-02T15:04:05+08:00")
						}
					}
				}
			}
		}
	}
	lastRefresh := formatCPATimestamp(extractCredential(account, "last_refresh"))
	if lastRefresh == "" && accessToken != "" {
		claims := decodeJWTPayload(accessToken)
		if iat := core.ToInt64(claims["iat"], 0); iat > 0 {
			lastRefresh = formatCPATimestamp(iat)
		}
	}
	if lastRefresh == "" {
		lastRefresh = time.Now().In(cpaTimezone).Format("2006-01-02T15:04:05+08:00")
	}
	return map[string]any{
		"access_token":  accessToken,
		"account_id":    accountID,
		"email":         email,
		"expired":       expiredStr,
		"id_token":      idToken,
		"last_refresh":  lastRefresh,
		"refresh_token": refreshToken,
		"type":          "codex",
	}
}

func uploadTokenToCPA(tokenData map[string]any, apiURL, apiKey string) (bool, string) {
	if strings.TrimSpace(apiURL) == "" {
		apiURL = core.ConfigGet("cpa_api_url", "")
	}
	if strings.TrimSpace(apiKey) == "" {
		apiKey = core.ConfigGet("cpa_api_key", "")
	}
	if strings.TrimSpace(apiURL) == "" {
		return false, "CPA API URL 未配置"
	}
	if strings.TrimSpace(strVal(tokenData["account_id"])) == "" {
		return false, "account_id 为空，无法上传 CPA（JWT 和所有 fallback 均未获取到）"
	}
	uploadURL := strings.TrimRight(apiURL, "/") + "/v0/management/auth-files"
	filename := strVal(tokenData["email"]) + ".json"
	content, _ := json.Marshal(tokenData)
	client := newHTTPClient("", 30*time.Second, true)
	targetURL := uploadURL + "?name=" + url.QueryEscape(filename)
	resp, err := client.postRaw(targetURL, content, "application/json", map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Content-Type":  "application/json",
	}, true)
	if err != nil {
		return false, fmt.Sprintf("上传异常: %v", err)
	}
	if resp.StatusCode == 200 || resp.StatusCode == 201 || resp.StatusCode == 207 {
		return true, "上传成功"
	}
	errorMsg := fmt.Sprintf("上传失败: HTTP %d", resp.StatusCode)
	payload := resp.jsonMap()
	if msg := strings.TrimSpace(strVal(payload["message"])); msg != "" {
		errorMsg = msg
	} else if resp.Text != "" {
		errorMsg = fmt.Sprintf("%s - %s", errorMsg, truncateText(resp.Text, 200))
	}
	return false, errorMsg
}

func uploadAccountToTeamManager(account map[string]any, apiURL, apiKey string) (bool, string) {
	if strings.TrimSpace(apiURL) == "" {
		apiURL = core.ConfigGet("team_manager_url", "")
	}
	if strings.TrimSpace(apiKey) == "" {
		apiKey = core.ConfigGet("team_manager_key", "")
	}
	if strings.TrimSpace(apiURL) == "" {
		return false, "Team Manager API URL 未配置"
	}
	if strings.TrimSpace(apiKey) == "" {
		return false, "Team Manager API Key 未配置"
	}
	email := accountEmail(account)
	accessToken := extractCredential(account, "access_token")
	if accessToken == "" {
		accessToken = accountToken(account)
	}
	if accessToken == "" {
		return false, "账号缺少 access_token"
	}
	clientID := extractCredential(account, "client_id")
	if clientID == "" {
		clientID = oauthClientIDDefault
	}
	targetURL := strings.TrimRight(apiURL, "/") + "/api/accounts/import"
	payload := map[string]any{
		"import_type":   "single",
		"email":         email,
		"access_token":  accessToken,
		"session_token": extractCredential(account, "session_token"),
		"refresh_token": extractCredential(account, "refresh_token"),
		"client_id":     clientID,
	}
	body, _ := json.Marshal(payload)
	client := newHTTPClient("", 30*time.Second, true)
	resp, err := client.postRaw(targetURL, body, "application/json", map[string]string{
		"X-API-Key":    apiKey,
		"Content-Type": "application/json",
	}, true)
	if err != nil {
		return false, fmt.Sprintf("上传异常: %v", err)
	}
	if resp.StatusCode == 200 || resp.StatusCode == 201 {
		return true, "上传成功"
	}
	errorMsg := fmt.Sprintf("上传失败: HTTP %d", resp.StatusCode)
	detail := resp.jsonMap()
	if msg := strings.TrimSpace(strVal(detail["message"])); msg != "" {
		errorMsg = msg
	} else if resp.Text != "" {
		errorMsg = fmt.Sprintf("%s - %s", errorMsg, truncateText(resp.Text, 200))
	}
	return false, errorMsg
}

func testCPAConnection(apiURL, apiToken, proxy string) (bool, string) {
	if strings.TrimSpace(apiURL) == "" {
		return false, "API URL 不能为空"
	}
	if strings.TrimSpace(apiToken) == "" {
		return false, "API Token 不能为空"
	}
	testURL := strings.TrimRight(apiURL, "/") + "/v0/management/auth-files"
	client := newHTTPClient(proxy, 10*time.Second, true)
	resp, err := client.request("OPTIONS", testURL, map[string]string{
		"Authorization": "Bearer " + apiToken,
	}, nil, "", true)
	if err != nil {
		lowered := strings.ToLower(err.Error())
		if strings.Contains(lowered, "connection") || strings.Contains(lowered, "refused") || strings.Contains(lowered, "dial") {
			return false, fmt.Sprintf("无法连接到服务器: %v", err)
		}
		if strings.Contains(lowered, "timeout") || strings.Contains(lowered, "deadline") {
			return false, "连接超时，请检查网络配置"
		}
		return false, fmt.Sprintf("连接测试失败: %v", err)
	}
	switch resp.StatusCode {
	case 200, 204, 405:
		return true, "CPA 连接测试成功"
	case 401, 403:
		return false, "连接成功，但 API Token 无效"
	}
	return false, fmt.Sprintf("服务器返回异常状态码: %d", resp.StatusCode)
}

var _ = bytes.NewReader
