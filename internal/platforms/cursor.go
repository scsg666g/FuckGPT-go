package platforms

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

const (
	cursorAuthURL              = "https://authenticator.cursor.sh"
	cursorAppURL               = "https://cursor.com"
	cursorActionSubmitEmail    = "d0b05a2a36fbe69091c2f49016138171d5c1e4cd"
	cursorActionSubmitPassword = "fef846a39073c935bea71b63308b177b113269b7"
	cursorActionMagicCode      = "f9e8ae3d58a7cd11cccbcdbf210e6f2a6a2550dd"
	cursorUA                   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
	cursorTurnstileSitekey     = "0x4AAAAAAAMNIvC45A4Wjjln"
	cursorRouterStateTree      = "%5B%22%22%2C%7B%22children%22%3A%5B%22(main)%22%2C%7B%22children%22%3A%5B%22(root)%22%2C%7B%22children%22%3A%5B%22(sign-in)%22%2C%7B%22children%22%3A%5B%22__PAGE__%22%2C%7B%7D%5D%7D%5D%7D%5D%7D%5D%7D%5D"
	cursorQuotaNote            = "Cursor 可查询 usage，但部分账号只返回已用量；maxRequestUsage/maxTokenUsage 可能为空，无法保证总能计算剩余额度。"
)

var cursorProtocolCaptchaOrder = []string{"2captcha", "capsolver", "auto"}

func cursorMaskSecret(value string) string {
	if value == "" {
		return ""
	}
	if len(value) <= 12 {
		return value
	}
	return value[:6] + "..." + value[len(value)-4:]
}

// pythonQuote mirrors urllib.parse.quote(s, safe="/").
func pythonQuote(text, safe string) string {
	var sb strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '-' || c == '~' || strings.IndexByte(safe, c) >= 0 {
			sb.WriteByte(c)
		} else {
			sb.WriteString(fmt.Sprintf("%%%02X", c))
		}
	}
	return sb.String()
}

func cursorBoundary() string {
	return "----WebKitFormBoundary" + randomCharset(16, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
}

type multipartField struct {
	Name  string
	Value string
}

func cursorMultipart(fields []multipartField, boundary string) []byte {
	var buf bytes.Buffer
	for _, field := range fields {
		buf.WriteString("--" + boundary + "\r\n")
		buf.WriteString(fmt.Sprintf("Content-Disposition: form-data; name=\"%s\"\r\n\r\n", field.Name))
		buf.WriteString(field.Value + "\r\n")
	}
	buf.WriteString("--" + boundary + "--\r\n")
	return buf.Bytes()
}

type cursorRegister struct {
	proxy  string
	logFn  func(string)
	client *httpClient
}

func newCursorRegister(proxy string, logFn func(string)) *cursorRegister {
	if logFn == nil {
		logFn = func(string) {}
	}
	client := newHTTPClient(proxy, 60*time.Second, false)
	client.ua = cursorUA
	return &cursorRegister{proxy: strings.TrimSpace(proxy), logFn: logFn, client: client}
}

func (c *cursorRegister) baseHeaders(nextAction, referer, boundary string) map[string]string {
	ct := "application/x-www-form-urlencoded"
	if boundary != "" {
		ct = "multipart/form-data; boundary=" + boundary
	}
	return map[string]string{
		"user-agent":             cursorUA,
		"accept":                 "text/x-component",
		"content-type":           ct,
		"origin":                 cursorAuthURL,
		"referer":                referer,
		"next-action":            nextAction,
		"next-router-state-tree": cursorRouterStateTree,
	}
}

func (c *cursorRegister) step1GetSession() (string, string, error) {
	nonce := uuidV4()
	state := fmt.Sprintf(`{"returnTo": "https://cursor.com/dashboard", "nonce": "%s"}`, nonce)
	stateEncoded := pythonQuote(pythonQuote(state, "/"), "/")
	rawurl := cursorAuthURL + "/?state=" + stateEncoded
	if _, err := c.client.get(rawurl, map[string]string{"user-agent": cursorUA, "accept": "text/html"}, true); err != nil {
		return "", "", err
	}
	stateCookieName := ""
	for _, ck := range c.client.jar.list() {
		if strings.Contains(ck.Name, "state-") {
			stateCookieName = ck.Name
			break
		}
	}
	return stateEncoded, stateCookieName, nil
}

func (c *cursorRegister) step2SubmitEmail(email, stateEncoded string) error {
	bd := cursorBoundary()
	referer := cursorAuthURL + "/sign-up?state=" + stateEncoded
	body := cursorMultipart([]multipartField{{"1_state", stateEncoded}, {"email", email}}, bd)
	_, err := c.client.postRaw(cursorAuthURL+"/sign-up", body, "", c.baseHeaders(cursorActionSubmitEmail, referer, bd), false)
	return err
}

func (c *cursorRegister) step3SubmitPassword(password, email, stateEncoded string, captchaSolver providers.CaptchaSolver) error {
	captchaToken := ""
	if captchaSolver != nil {
		c.logFn("获取 Turnstile token...")
		token, err := captchaSolver.SolveTurnstile(cursorAuthURL, cursorTurnstileSitekey)
		if err != nil {
			return err
		}
		captchaToken = strings.TrimSpace(token)
	}
	bd := cursorBoundary()
	referer := cursorAuthURL + "/sign-up?state=" + stateEncoded
	body := cursorMultipart([]multipartField{
		{"1_state", stateEncoded}, {"email", email}, {"password", password}, {"captchaToken", captchaToken},
	}, bd)
	_, err := c.client.postRaw(cursorAuthURL+"/sign-up", body, "", c.baseHeaders(cursorActionSubmitPassword, referer, bd), false)
	return err
}

var cursorCallbackCodeRe = regexp.MustCompile(`code=([\w-]+)`)

func (c *cursorRegister) step4SubmitOtp(otp, email, stateEncoded string) (string, error) {
	bd := cursorBoundary()
	referer := cursorAuthURL + "/sign-up?state=" + stateEncoded
	body := cursorMultipart([]multipartField{
		{"1_state", stateEncoded}, {"email", email}, {"otp", otp},
	}, bd)
	resp, err := c.client.postRaw(cursorAuthURL+"/sign-up", body, "", c.baseHeaders(cursorActionMagicCode, referer, bd), false)
	if err != nil {
		return "", err
	}
	loc := resp.header("location")
	if m := cursorCallbackCodeRe.FindStringSubmatch(loc); len(m) > 1 {
		return m[1], nil
	}
	return "", nil
}

func (c *cursorRegister) sessionTokenFromJar() string {
	for _, ck := range c.client.jar.list() {
		if ck.Name == "WorkosCursorSessionToken" {
			if decoded, err := url.QueryUnescape(ck.Value); err == nil {
				return decoded
			}
			return ck.Value
		}
	}
	return ""
}

func (c *cursorRegister) step5GetToken(authCode, stateEncoded string) (string, error) {
	rawurl := cursorAppURL + "/api/auth/callback?code=" + authCode + "&state=" + stateEncoded
	if _, err := c.client.get(rawurl, map[string]string{"user-agent": cursorUA, "accept": "text/html"}, false); err != nil {
		return "", err
	}
	if token := c.sessionTokenFromJar(); token != "" {
		return token, nil
	}
	if _, err := c.client.get(rawurl, map[string]string{"user-agent": cursorUA}, true); err != nil {
		return "", err
	}
	return c.sessionTokenFromJar(), nil
}

func cursorProtocolRegister(ctx *registerContext) (map[string]any, error) {
	email := strings.TrimSpace(ctx.Email)
	password := ctx.Password
	if password == "" {
		password = generateCursorPassword()
	}
	client := newCursorRegister(ctx.Proxy, ctx.log)
	ctx.log(fmt.Sprintf("邮箱: %s", email))
	ctx.log("Step1: 获取 session...")
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	stateEncoded, _, err := client.step1GetSession()
	if err != nil {
		return nil, err
	}
	if err := ctx.raiseIfCancelled(); err != nil {
		return nil, err
	}
	ctx.log("Step2: 提交邮箱...")
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	if err := client.step2SubmitEmail(email, stateEncoded); err != nil {
		return nil, err
	}
	if err := ctx.raiseIfCancelled(); err != nil {
		return nil, err
	}
	ctx.log("Step3: 提交密码 + Turnstile...")
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	captcha, err := makeCaptchaSolver(ctx.CaptchaSolver, ctx.ExecutorType, ctx.Extra, cursorProtocolCaptchaOrder)
	if err != nil {
		return nil, err
	}
	if err := client.step3SubmitPassword(password, email, stateEncoded, captcha); err != nil {
		return nil, err
	}
	if err := ctx.raiseIfCancelled(); err != nil {
		return nil, err
	}
	ctx.log("等待 OTP 邮件...")
	otp, err := ctx.OTP()
	if err != nil {
		return nil, err
	}
	otp = strings.TrimSpace(otp)
	if otp == "" {
		return nil, fmt.Errorf("未获取到验证码")
	}
	ctx.log(fmt.Sprintf("验证码: %s", otp))
	ctx.log("Step4: 提交 OTP...")
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	authCode, err := client.step4SubmitOtp(otp, email, stateEncoded)
	if err != nil {
		return nil, err
	}
	ctx.log("Step5: 获取 Token...")
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	token, err := client.step5GetToken(authCode, stateEncoded)
	if err != nil {
		return nil, err
	}
	return map[string]any{"email": email, "password": password, "token": token}, nil
}

// ---------------------------------------------------------------------------
// Cursor check_valid
// ---------------------------------------------------------------------------

func cursorAccountToken(account map[string]any) string {
	return firstNonEmptyStr(accExtraStr(account, "session_token", "sessionToken", "legacy_token"), accountToken(account))
}

func cursorHeaders(token string) map[string]string {
	return map[string]string{
		"Cookie":     "WorkosCursorSessionToken=" + token,
		"user-agent": cursorUA,
	}
}

func cursorCheckValid(account map[string]any, ctx *checkContext) (bool, map[string]any) {
	token := cursorAccountToken(account)
	overview := map[string]any{"checked_at": utcnowISO(), "valid": false}
	if token == "" {
		overview["last_error"] = "账号缺少 token"
		overview["check_error"] = "账号缺少 token"
		if ctx != nil && (ctx.RaiseErrors || ctx.StrictProxy) {
			overview["_error"] = "账号缺少 token"
		}
		return false, overview
	}
	proxy := ""
	if ctx != nil {
		proxy = ctx.Proxy
	}
	client := newHTTPClient(proxy, 15*time.Second, false)
	client.ua = cursorUA
	timeout := 15 * time.Second
	if ctx != nil && ctx.Timeout > 0 {
		timeout = time.Duration(ctx.Timeout) * time.Second
	}
	resp, err := client.getTimeout(cursorAppURL+"/api/auth/me", cursorHeaders(token), true, timeout)
	if err != nil {
		overview["last_error"] = err.Error()
		overview["check_error"] = err.Error()
		if ctx != nil && (ctx.RaiseErrors || ctx.StrictProxy) {
			overview["_error"] = err.Error()
		}
		return false, overview
	}
	if resp.StatusCode == 200 {
		info := resp.jsonMap()
		overview["valid"] = true
		overview["check_source"] = "api/auth/me"
		if len(info) > 0 {
			overview["remote_user"] = info
			if email := strings.TrimSpace(strVal(info["email"])); email != "" {
				overview["remote_email"] = email
			}
		}
		return true, overview
	}
	overview["valid"] = false
	overview["check_source"] = "api/auth/me"
	msg := fmt.Sprintf("认证失败（HTTP %d）", resp.StatusCode)
	overview["last_error"] = msg
	overview["check_error"] = msg
	return false, overview
}

// ---------------------------------------------------------------------------
// Cursor switch / desktop state / HTTP APIs
// ---------------------------------------------------------------------------

func cursorConfigDir() string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(homeDir(), "Library", "Application Support", "Cursor", "User")
	case "windows":
		return filepath.Join(appDataDir(), "Cursor", "User")
	default:
		return filepath.Join(xdgConfigHome(), "Cursor", "User")
	}
}

func cursorStoragePath() string {
	return filepath.Join(cursorConfigDir(), "globalStorage", "storage.json")
}

func cursorInstallPaths() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Applications/Cursor.app", filepath.Join(homeDir(), "Applications", "Cursor.app")}
	case "windows":
		return []string{filepath.Join(localAppDataDir(), "Programs", "Cursor", "Cursor.exe")}
	default:
		return []string{"/usr/bin/cursor", filepath.Join(homeDir(), ".local", "bin", "cursor")}
	}
}

func cursorProcessPatterns() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Applications/Cursor.app/Contents/MacOS/Cursor",
			filepath.Join(homeDir(), "Applications", "Cursor.app", "Contents", "MacOS", "Cursor"),
		}
	case "windows":
		return []string{"Cursor.exe"}
	default:
		return []string{"cursor"}
	}
}

func atomicWriteFile(filepathTarget, content string) error {
	dir := filepath.Dir(filepathTarget)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filepathTarget); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func switchCursorAccount(token string) (bool, string) {
	storagePath := cursorStoragePath()
	storageData := map[string]any{}
	if raw, err := os.ReadFile(storagePath); err == nil && len(raw) > 0 {
		var parsed map[string]any
		if jerr := json.Unmarshal(raw, &parsed); jerr == nil && parsed != nil {
			storageData = parsed
		}
	}
	storageData["workos.sessionToken"] = token
	pretty, _ := json.MarshalIndent(storageData, "", "  ")
	if err := atomicWriteFile(storagePath, string(pretty)); err != nil {
		return false, fmt.Sprintf("切换失败: %v", err)
	}
	return true, "切换成功，请重启 Cursor IDE 使新账号生效"
}

func restartCursorIDE() (bool, string) {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("osascript", "-e", `quit app "Cursor"`).Run()
		time.Sleep(2 * time.Second)
		if _, err := os.Stat("/Applications/Cursor.app"); err == nil {
			_ = exec.Command("open", "-a", "Cursor").Start()
			return true, "Cursor IDE 已重启"
		}
		return true, "已关闭 Cursor IDE（未找到应用路径，请手动启动）"
	case "windows":
		cmd := exec.Command("taskkill", "/IM", "Cursor.exe", "/F")
		configureHiddenProcess(cmd)
		_ = cmd.Run()
		time.Sleep(1500 * time.Millisecond)
		exe := filepath.Join(localAppDataDir(), "Programs", "Cursor", "Cursor.exe")
		if _, err := os.Stat(exe); err == nil {
			start := exec.Command(exe)
			if err := start.Start(); err != nil {
				return false, fmt.Sprintf("重启失败: %v", err)
			}
			_ = start.Process.Release()
			return true, "Cursor IDE 已重启"
		}
		return true, "已关闭 Cursor IDE（未找到应用路径，请手动启动）"
	default:
		_ = exec.Command("pkill", "-f", "cursor").Run()
		time.Sleep(1500 * time.Millisecond)
		for _, path := range []string{"/usr/bin/cursor", filepath.Join(homeDir(), ".local", "bin", "cursor")} {
			if _, err := os.Stat(path); err == nil {
				start := exec.Command(path)
				if err := start.Start(); err != nil {
					return false, fmt.Sprintf("重启失败: %v", err)
				}
				return true, "Cursor IDE 已重启"
			}
		}
		start := exec.Command("cursor")
		if err := start.Start(); err != nil {
			return true, "已关闭 Cursor IDE（未找到应用路径，请手动启动）"
		}
		return true, "Cursor IDE 已重启"
	}
}

func readCurrentCursorAccount() map[string]any {
	raw, err := os.ReadFile(cursorStoragePath())
	if err != nil {
		return nil
	}
	var storage map[string]any
	if err := json.Unmarshal(raw, &storage); err != nil {
		return nil
	}
	if token := strings.TrimSpace(strVal(storage["workos.sessionToken"])); token != "" {
		return map[string]any{"token": token}
	}
	return nil
}

func getCursorDesktopState() map[string]any {
	current := readCurrentCursorAccount()
	storagePath := cursorStoragePath()
	state := buildDesktopAppState(
		"cursor", "Cursor",
		cursorProcessPatterns(),
		cursorInstallPaths(),
		[]string{"cursor"},
		[]string{cursorConfigDir(), storagePath},
		current != nil,
		map[string]any{"storage_path": storagePath},
	)
	state["available"] = true
	return state
}

func cursorHTTPGet(token, path string, extraHeaders map[string]string, timeout time.Duration) (map[string]any, int, error) {
	client := newHTTPClient("", timeout, false)
	client.ua = cursorUA
	headers := cursorHeaders(token)
	for k, v := range extraHeaders {
		headers[k] = v
	}
	resp, err := client.getTimeout(cursorAppURL+path, headers, true, timeout)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != 200 {
		return nil, resp.StatusCode, fmt.Errorf("HTTP %d %s", resp.StatusCode, truncateText(resp.Text, 200))
	}
	return resp.jsonMap(), resp.StatusCode, nil
}

func getCursorUserInfo(token string) map[string]any {
	data, _, err := cursorHTTPGet(token, "/api/auth/me", nil, 15*time.Second)
	if err != nil {
		return nil
	}
	return data
}

func getCursorBillingInfo(token string) map[string]any {
	data, _, err := cursorHTTPGet(token, "/api/auth/stripe", map[string]string{
		"accept": "application/json", "content-type": "application/json",
	}, 15*time.Second)
	if err != nil {
		return nil
	}
	return data
}

func hasCursorValidPaymentMethod(token string) any {
	data, _, err := cursorHTTPGet(token, "/api/auth/has_valid_payment_method", map[string]string{
		"accept": "application/json",
	}, 15*time.Second)
	if err != nil {
		return nil
	}
	return core.Truthy(data["hasValidPaymentMethod"])
}

func getCursorUsage(token, userID string) map[string]any {
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	data, _, err := cursorHTTPGet(token, "/api/usage?user="+url.QueryEscape(userID), map[string]string{
		"accept": "application/json",
	}, 15*time.Second)
	if err != nil {
		return nil
	}
	return data
}

func isNumericValue(v any) bool {
	switch v.(type) {
	case float64, float32, int, int64, json.Number:
		return true
	}
	return false
}

func numericValue(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

func summarizeCursorUsage(usageData map[string]any) map[string]any {
	if len(usageData) == 0 {
		return nil
	}
	models := map[string]any{}
	hasAnyLimit := false
	for _, modelName := range sortedKeys(usageData) {
		if modelName == "startOfMonth" {
			continue
		}
		value, ok := usageData[modelName].(map[string]any)
		if !ok || value == nil {
			continue
		}
		maxTokenUsage := value["maxTokenUsage"]
		maxRequestUsage := value["maxRequestUsage"]
		modelSummary := map[string]any{
			"num_requests":       value["numRequests"],
			"num_requests_total": value["numRequestsTotal"],
			"num_tokens":         value["numTokens"],
			"max_request_usage":  maxRequestUsage,
			"max_token_usage":    maxTokenUsage,
			"remaining_requests": nil,
			"remaining_tokens":   nil,
		}
		if maxReq, ok := numericValue(maxRequestUsage); ok {
			if numReq, ok2 := numericValue(value["numRequests"]); ok2 {
				if maxReq == float64(int64(maxReq)) && numReq == float64(int64(numReq)) {
					modelSummary["remaining_requests"] = int64(maxReq) - int64(numReq)
				} else {
					modelSummary["remaining_requests"] = maxReq - numReq
				}
			}
		}
		if maxTok, ok := numericValue(maxTokenUsage); ok {
			if numTok, ok2 := numericValue(value["numTokens"]); ok2 {
				if maxTok == float64(int64(maxTok)) && numTok == float64(int64(numTok)) {
					modelSummary["remaining_tokens"] = int64(maxTok) - int64(numTok)
				} else {
					modelSummary["remaining_tokens"] = maxTok - numTok
				}
			}
		}
		if maxTokenUsage != nil || maxRequestUsage != nil {
			hasAnyLimit = true
		}
		models[modelName] = modelSummary
	}
	return map[string]any{
		"start_of_month": usageData["startOfMonth"],
		"models":         models,
		"has_any_limit":  hasAnyLimit,
	}
}

func generateCursorCheckoutLink(token, tier string, allowTrial, allowAutomaticPayment, yearly bool) string {
	if tier == "" {
		tier = "pro"
	}
	client := newHTTPClient("", 20*time.Second, false)
	client.ua = cursorUA
	headers := cursorHeaders(token)
	headers["accept"] = "application/json"
	headers["content-type"] = "application/json"
	headers["origin"] = cursorAppURL
	headers["referer"] = cursorAppURL + "/dashboard"
	payload := map[string]any{
		"tier": tier, "allowTrial": allowTrial,
		"allowAutomaticPayment": allowAutomaticPayment, "yearly": yearly,
	}
	resp, err := client.postJSON(cursorAppURL+"/api/checkout", payload, headers, true)
	if err != nil || resp.StatusCode != 200 {
		return ""
	}
	var payloadValue any
	if err := json.Unmarshal(resp.Body, &payloadValue); err == nil {
		if s, ok := payloadValue.(string); ok && strings.HasPrefix(s, "https://") {
			return s
		}
	}
	if s := strings.TrimSpace(resp.Text); strings.HasPrefix(s, "https://") {
		return s
	}
	return ""
}

// ---------------------------------------------------------------------------
// Cursor actions
// ---------------------------------------------------------------------------

func cursorExecuteAction(actionID string, account map[string]any, ctx *actionContext) (map[string]any, error) {
	token := cursorAccountToken(account)
	switch actionID {
	case "switch_account":
		if token == "" {
			return map[string]any{"ok": false, "error": "账号缺少 token"}, nil
		}
		ok, msg := switchCursorAccount(token)
		if !ok {
			return map[string]any{"ok": false, "error": msg}, nil
		}
		userInfo := getCursorUserInfo(token)
		if userInfo == nil {
			userInfo = map[string]any{}
		}
		billingInfo := getCursorBillingInfo(token)
		if billingInfo == nil {
			billingInfo = map[string]any{}
		}
		hasPayment := hasCursorValidPaymentMethod(token)
		usageInfo := getCursorUsage(token, strVal(userInfo["sub"]))
		if usageInfo == nil {
			usageInfo = map[string]any{}
		}
		usageSummary := summarizeCursorUsage(usageInfo)
		current := readCurrentCursorAccount()
		if current == nil {
			current = map[string]any{}
		}
		matchesTarget := false
		if curToken := strVal(current["token"]); curToken != "" {
			matchesTarget = curToken == token
		}
		restartOK, restartMsg := restartCursorIDE()
		message := msg
		if restartOK {
			message = msg + "。" + restartMsg
		}
		var usageSummaryValue any
		if usageSummary != nil {
			usageSummaryValue = usageSummary
		}
		return map[string]any{"ok": true, "data": map[string]any{
			"message":                  message,
			"valid":                    len(userInfo) > 0,
			"remote_user":              userInfo,
			"billing_info":             billingInfo,
			"has_valid_payment_method": hasPayment,
			"usage_info":               usageInfo,
			"usage_summary":            usageSummaryValue,
			"local_app_account": map[string]any{
				"token_preview":  cursorMaskSecret(strVal(current["token"])),
				"matches_target": matchesTarget,
			},
			"desktop_app_state": getCursorDesktopState(),
			"restart":           map[string]any{"ok": restartOK, "message": restartMsg},
			"quota_note":        cursorQuotaNote,
		}}, nil
	case "get_user_info", "get_account_state", "query_state":
		if token == "" {
			return map[string]any{"ok": false, "error": "账号缺少 token"}, nil
		}
		userInfo := getCursorUserInfo(token)
		if userInfo == nil {
			return map[string]any{"ok": false, "error": "获取用户信息失败"}, nil
		}
		billingInfo := getCursorBillingInfo(token)
		if billingInfo == nil {
			billingInfo = map[string]any{}
		}
		hasPayment := hasCursorValidPaymentMethod(token)
		usageInfo := getCursorUsage(token, strVal(userInfo["sub"]))
		if usageInfo == nil {
			usageInfo = map[string]any{}
		}
		usageSummary := summarizeCursorUsage(usageInfo)
		current := readCurrentCursorAccount()
		if current == nil {
			current = map[string]any{}
		}
		matchesTarget := false
		if curToken := strVal(current["token"]); curToken != "" {
			matchesTarget = curToken == token
		}
		var usageSummaryValue any
		if usageSummary != nil {
			usageSummaryValue = usageSummary
		}
		membership := firstNonEmptyStr(billingInfo["membershipType"], billingInfo["individualMembershipType"])
		var trialEligible any
		if v, ok := billingInfo["trialEligible"]; ok {
			trialEligible = v
		}
		return map[string]any{"ok": true, "data": map[string]any{
			"valid":                    true,
			"remote_user":              userInfo,
			"billing_info":             billingInfo,
			"has_valid_payment_method": hasPayment,
			"trial_eligible":           trialEligible,
			"trial_length_days":        billingInfo["trialLengthDays"],
			"membership_type":          membership,
			"usage_info":               usageInfo,
			"usage_summary":            usageSummaryValue,
			"local_app_account": map[string]any{
				"token_preview":  cursorMaskSecret(strVal(current["token"])),
				"matches_target": matchesTarget,
			},
			"desktop_app_state": getCursorDesktopState(),
			"quota_note":        cursorQuotaNote,
		}}, nil
	case "generate_trial_link", "generate_link":
		if token == "" {
			return map[string]any{"ok": false, "error": "账号缺少 token"}, nil
		}
		billingInfo := getCursorBillingInfo(token)
		if billingInfo == nil {
			billingInfo = map[string]any{}
		}
		checkoutURL := generateCursorCheckoutLink(token, "pro", true, false, false)
		if checkoutURL == "" {
			return map[string]any{"ok": false, "error": "生成 7 天 Pro 链接失败"}, nil
		}
		var trialEligible any
		if v, ok := billingInfo["trialEligible"]; ok {
			trialEligible = v
		}
		return map[string]any{"ok": true, "data": map[string]any{
			"url":               checkoutURL,
			"message":           "7 天 Cursor Pro 试用链接已生成",
			"billing_info":      billingInfo,
			"trial_eligible":    trialEligible,
			"trial_length_days": billingInfo["trialLengthDays"],
		}}, nil
	}
	return map[string]any{
		"ok": false, "data": map[string]any{"error_type": "not_supported"},
		"error": fmt.Sprintf("未知操作: %s", actionID),
	}, nil
}

// ---------------------------------------------------------------------------
// Cursor browser registration / oauth (chromedp best-effort)
// ---------------------------------------------------------------------------

func cursorInjectTurnstileJS(token string) string {
	safe := strings.ReplaceAll(strings.ReplaceAll(token, `\`, `\\`), `'`, `\'`)
	return fmt.Sprintf(`(function() {
        const token = '%s';
        if (window.turnstile) {
            const orig = window.turnstile;
            window.turnstile = new Proxy(orig, {
                get(target, prop) {
                    if (prop === 'getResponse') return () => token;
                    if (prop === 'isExpired') return () => false;
                    return Reflect.get(target, prop);
                }
            });
        }
        const fns = [window._turnstileTokenCallback, window.turnstileCallback, window.onTurnstileSuccess, window.cfTurnstileCallback];
        fns.forEach(fn => { if (typeof fn === 'function') { try { fn(token); } catch(e) {} } });
        const names = ['captcha', 'cf-turnstile-response'];
        const form = document.querySelector('form') || document.body;
        names.forEach(name => {
            let f = document.querySelector('input[name="' + name + '"], textarea[name="' + name + '"]');
            if (!f) { f = document.createElement('input'); f.type = 'hidden'; f.name = name; form.appendChild(f); }
            f.value = token;
            f.dispatchEvent(new Event('input', {bubbles: true}));
            f.dispatchEvent(new Event('change', {bubbles: true}));
        });
        try {
            document.querySelectorAll('iframe').forEach(iframe => {
                if (iframe.src && iframe.src.includes('cloudflare.com')) {
                    iframe.contentWindow.postMessage(JSON.stringify({source: 'cloudflare-challenge', token: token}), '*');
                }
            });
        } catch(e) {}
        return true;
    })()`, safe)
}

func cursorBrowserContinue(page *browserPage) bool {
	selectors := []string{
		`button[data-action-button-primary="true"]`,
		`button[type="submit"]:not([aria-hidden="true"])`,
		`button[type="submit"]`,
	}
	if page.clickFirst(selectors) {
		return true
	}
	if page.clickText([]string{"Continue", "Next", "Sign up"}) {
		return true
	}
	return page.clickText([]string{"Continue"})
}

func cursorFillWorkOSOtp(page *browserPage, code string) bool {
	// Prefer trusted per-character input; fall back to JS only for unusual
	// multi-box layouts where the visible boxes are not focusable.
	if page.fillOTP([]string{`input[name="otp"]`, `input[name="code"]`, `input[autocomplete="one-time-code"]`, `input[inputmode="numeric"]`, `input[maxlength="1"]`}, code) {
		return true
	}
	// WorkOS 6-box OTP: fill the first visible box with the full code or per-box digits.
	codeJSON, _ := json.Marshal(code)
	expr := fmt.Sprintf(`(() => {
  const code = %s;
  const boxes = Array.from(document.querySelectorAll('input[name="otp"], input[name="code"], input[autocomplete="one-time-code"], input[inputmode="numeric"], input[maxlength="1"]'))
    .filter(el => { const r = el.getBoundingClientRect(); const s = getComputedStyle(el); return r.width > 0 && r.height > 0 && s.display !== 'none' && s.visibility !== 'hidden'; });
  const setVal = (el, v) => {
    const proto = Object.getPrototypeOf(el);
    const desc = Object.getOwnPropertyDescriptor(proto, 'value');
    if (desc && desc.set) { desc.set.call(el, v); } else { el.value = v; }
    el.dispatchEvent(new Event('input', {bubbles: true}));
    el.dispatchEvent(new Event('change', {bubbles: true}));
  };
  if (boxes.length === 0) return false;
  if (boxes.length >= 4 && boxes[0].maxLength === 1) {
    const digits = String(code).replace(/\D/g, '');
    for (let i = 0; i < boxes.length && i < digits.length; i++) { boxes[i].focus(); setVal(boxes[i], digits[i]); }
    return true;
  }
  boxes[0].focus(); setVal(boxes[0], code);
  return true;
})()`, string(codeJSON))
	var ok bool
	if err := page.evalValue(expr, &ok); err != nil {
		return false
	}
	return ok
}

func cursorBrowserRegister(ctx *registerContext) (map[string]any, error) {
	if ctx.cancelled() {
		return nil, fmt.Errorf("任务已取消")
	}
	email := strings.TrimSpace(ctx.Email)
	if email == "" {
		return nil, fmt.Errorf("Cursor 浏览器模式需要邮箱地址")
	}
	captcha, err := makeCaptchaSolver(ctx.CaptchaSolver, ctx.ExecutorType, ctx.Extra, cursorProtocolCaptchaOrder)
	if err != nil {
		return nil, err
	}
	headed := ctx.ExecutorType == "headed" || ctx.ExecutorType == "browser" && ctx.extraTruthy("browser_visible")
	headless := !headed
	userDataDir := ctx.extraString("chrome_user_data_dir", "")
	cdpURL := ctx.extraString("chrome_cdp_url", "")
	password := ctx.Password
	if password == "" {
		password = generateCursorPassword()
	}
	cancelCheck := func() bool { return ctx.cancelled() }
	delay := func(kind humanDelayKind) { browserActionDelay(ctx, kind) }
	short := func(minMS, maxMS int) { humanShortPause(minMS, maxMS, cancelCheck) }
	var result map[string]any
	err = withBrowserProfile(ctx.Proxy, headless, userDataDir, cdpURL, browserProfileForContext(ctx, cursorUA), func(bctx context.Context) error {
		page := &browserPage{ctx: bctx, humanBaseline: ctx.humanPace()}
		nonce := uuidV4()
		state := pythonQuote(fmt.Sprintf(`{"returnTo": "/dashboard", "nonce": "%s"}`, nonce), "")
		redirect := pythonQuote("https://cursor.com/api/auth/callback", "")
		signupURL := cursorAuthURL + "/sign-up?client_id=client_01GS6W3C96KW4WRS6Z93JCE2RJ&redirect_uri=" + redirect + "&state=" + state
		ctx.log("打开 Cursor 注册页")
		delay(humanDelayNavigate)
		if err := page.navigate(signupURL, 45*time.Second); err != nil {
			return fmt.Errorf("Cursor 注册页打开失败: %v", err)
		}
		page.humanWarmUp(cancelCheck)
		delay(humanDelayRead)
		ctx.log("等待注册表单...")
		formReady := page.waitFor(`Boolean(document.querySelector('input[name="firstName"], input[name="first_name"], input[name="email"]'))`, 60*time.Second)
		if !formReady {
			return fmt.Errorf("Cursor 注册页未加载表单: %s", page.location())
		}
		firstName := strings.ToUpper(randomCharset(1, "abcdefghijklmnopqrstuvwxyz")) + randomCharset(4, "abcdefghijklmnopqrstuvwxyz")
		lastName := strings.ToUpper(randomCharset(1, "abcdefghijklmnopqrstuvwxyz")) + randomCharset(4, "abcdefghijklmnopqrstuvwxyz")
		page.fillFirst([]string{`input[name="firstName"]`, `input[name="first_name"]`}, firstName)
		page.fillFirst([]string{`input[name="lastName"]`, `input[name="last_name"]`}, lastName)
		ctx.log(fmt.Sprintf("填写邮箱: %s", email))
		if !page.fillFirst([]string{`input[name="email"]`}, email) {
			return fmt.Errorf("未找到邮箱输入框")
		}
		delay(humanDelaySubmit)
		ctx.log("点击 Continue")
		if !cursorBrowserContinue(page) {
			page.pressEnterOn(`input[name="email"]`)
		}
		// Turnstile check
		short(1700, 3200)
		needsTurnstile := page.waitFor(`Boolean(document.querySelector('.cf-turnstile, [data-sitekey], iframe[src*="challenges.cloudflare.com"]'))`, 3*time.Second)
		if needsTurnstile {
			ctx.log("检测到 Turnstile，尝试解决...")
			token := ""
			if captcha != nil {
				if tk, err := captcha.SolveTurnstile(cursorAuthURL, cursorTurnstileSitekey); err == nil {
					token = strings.TrimSpace(tk)
				} else {
					ctx.log(fmt.Sprintf("⚠️ Captcha Solver 失败: %v", err))
				}
			}
			if token != "" {
				ctx.log(fmt.Sprintf("注入 Turnstile token (%s...)", truncateText(token, 40)))
				_ = page.evalValue(cursorInjectTurnstileJS(token), nil)
				delay(humanDelayRead)
				cursorBrowserContinue(page)
				short(1700, 3200)
			} else {
				// Wait for manual/invisible Turnstile (bounded).
				page.waitFor(`!document.querySelector('.cf-turnstile:not(:empty), iframe[src*="challenges.cloudflare.com"]')`, 20*time.Second)
			}
		}
		// Password page
		if page.waitFor(`Boolean(document.querySelector('input[type="password"]'))`, 8*time.Second) {
			ctx.log("检测到密码设置页，填写密码...")
			page.fillFirst(chatGPTPasswordSelectors, password)
			delay(humanDelaySubmit)
			cursorBrowserContinue(page)
			delay(humanDelayRead)
			// Another Turnstile after password
			if page.waitFor(`Boolean(iframe[src*="challenges.cloudflare.com"])`, 2*time.Second) && captcha != nil {
				if tk, err := captcha.SolveTurnstile(cursorAuthURL, cursorTurnstileSitekey); err == nil && strings.TrimSpace(tk) != "" {
					_ = page.evalValue(cursorInjectTurnstileJS(strings.TrimSpace(tk)), nil)
					delay(humanDelayRead)
					cursorBrowserContinue(page)
				}
			}
		}
		ctx.log("等待验证码输入框...")
		otpReady := page.waitFor(`Boolean(document.querySelector('input[name="otp"], input[name="code"], input[autocomplete="one-time-code"], input[inputmode="numeric"], input[maxlength="1"]'))`, 60*time.Second)
		if !otpReady {
			return fmt.Errorf("未出现验证码输入框 (url=%s)", page.location())
		}
		ctx.log("等待邮箱验证码")
		code, err := ctx.OTP()
		if err != nil {
			return err
		}
		code = strings.TrimSpace(code)
		if code == "" {
			return fmt.Errorf("未获取到验证码")
		}
		ctx.log(fmt.Sprintf("验证码: %s", code))
		cursorFillWorkOSOtp(page, code)
		delay(humanDelayOTP)
		if strings.Contains(page.location(), "email-verification") {
			page.pressEnterOn(`input[name="otp"], input[name="code"], input[autocomplete="one-time-code"], input[inputmode="numeric"]`)
		}
		ctx.log("等待 WorkosCursorSessionToken")
		deadline := time.Now().Add(60 * time.Second)
		token := ""
		for time.Now().Before(deadline) {
			if ctx.cancelled() {
				return fmt.Errorf("任务已取消")
			}
			token = page.cookieValue("WorkosCursorSessionToken")
			if token != "" {
				if decoded, err := url.QueryUnescape(token); err == nil {
					token = decoded
				}
				break
			}
			short(650, 1450)
		}
		if token == "" {
			return fmt.Errorf("未获取到 WorkosCursorSessionToken")
		}
		userInfo := getCursorUserInfo(token)
		resolvedEmail := email
		if e := strings.TrimSpace(strVal(userInfo["email"])); e != "" {
			resolvedEmail = e
		}
		ctx.log(fmt.Sprintf("注册成功: %s", resolvedEmail))
		result = map[string]any{"email": resolvedEmail, "password": "", "token": token}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func cursorOAuthBrowserRegister(ctx *registerContext) (map[string]any, error) {
	timeout := ctx.extraInt("browser_oauth_timeout", ctx.extraInt("manual_oauth_timeout", 300))
	if timeout <= 0 {
		timeout = 300
	}
	headless := ctx.ExecutorType == "headless"
	userDataDir := ctx.extraString("chrome_user_data_dir", "")
	cdpURL := ctx.extraString("chrome_cdp_url", "")
	oauthProvider := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(ctx.Extra["oauth_provider"], ctx.Extra["oauth_provider_name"])))
	cancelCheck := func() bool { return ctx.cancelled() }
	delay := func(kind humanDelayKind) { browserActionDelay(ctx, kind) }
	short := func(minMS, maxMS int) { humanShortPause(minMS, maxMS, cancelCheck) }
	var result map[string]any
	err := withBrowserProfile(ctx.Proxy, headless, userDataDir, cdpURL, browserProfileForContext(ctx, cursorUA), func(bctx context.Context) error {
		page := &browserPage{ctx: bctx, humanBaseline: ctx.humanPace()}
		delay(humanDelayNavigate)
		if err := page.navigate(cursorAuthURL+"/sign-up", 45*time.Second); err != nil {
			return err
		}
		page.humanWarmUp(cancelCheck)
		delay(humanDelayRead)
		if oauthProvider != "" {
			labels := map[string][]string{
				"google":    {"Continue with Google", "Google", "Sign in with Google"},
				"github":    {"Continue with GitHub", "GitHub", "Sign in with GitHub"},
				"microsoft": {"Continue with Microsoft", "Microsoft", "Sign in with Microsoft"},
				"apple":     {"Continue with Apple", "Apple", "Sign in with Apple"},
			}
			texts := labels[oauthProvider]
			if len(texts) == 0 {
				texts = []string{oauthProvider}
			}
			if !page.clickText(texts) {
				_ = page.navigate(cursorAuthURL+"/", 30*time.Second)
				delay(humanDelayRead)
				page.clickText(texts)
			}
		}
		if userDataDir == "" && cdpURL == "" {
			ctx.log(fmt.Sprintf("请在浏览器中完成登录，最长等待 %d 秒", timeout))
			if strings.TrimSpace(ctx.Email) != "" {
				ctx.log(fmt.Sprintf("请确认最终登录账号邮箱为: %s", ctx.Email))
			}
		}
		deadline := time.Now().Add(time.Duration(timeout) * time.Second)
		token := ""
		for time.Now().Before(deadline) {
			if ctx.cancelled() {
				return fmt.Errorf("任务已取消")
			}
			token = page.cookieValue("WorkosCursorSessionToken")
			if token != "" {
				if decoded, err := url.QueryUnescape(token); err == nil {
					token = decoded
				}
				break
			}
			short(650, 1450)
		}
		if token == "" {
			return fmt.Errorf("Cursor 浏览器登录未在 %d 秒内拿到 Session Token", timeout)
		}
		userInfo := getCursorUserInfo(token)
		if userInfo == nil {
			userInfo = map[string]any{}
		}
		resolvedEmail := strings.TrimSpace(strVal(userInfo["email"]))
		if resolvedEmail == "" {
			resolvedEmail = strings.TrimSpace(ctx.Email)
		}
		result = map[string]any{"email": resolvedEmail, "token": token, "user_info": userInfo}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
