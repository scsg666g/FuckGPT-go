package platforms

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
)

var chatGPTEmailSelectors = []string{
	"input#login-email", `input[type="email"]`, `input[name="email"]`, `input[name="username"]`,
	`input[autocomplete="username"]`, `input[autocomplete*="username"]`, `input[inputmode="email"]`,
	`input[id*="email"]`,
}
var chatGPTPasswordSelectors = []string{
	`input[type="password"]`, `input[name="password"]`, `input[autocomplete="new-password"]`,
}
var chatGPTEmailSubmitSelectors = []string{
	`button[type="submit"]`, `button[data-testid="continue-button"]`,
}
var chatGPTOTPSelectors = []string{
	`input[inputmode="numeric"]`, `input[autocomplete="one-time-code"]`, `input[type="tel"]`,
	`input[type="number"]`, `input[name*="code" i]`, `input[id*="code" i]`,
}
var chatGPTContinueTexts = []string{
	"Continue", "continue", "Next", "next", "Verify", "verify", "Log in", "Sign in",
	"続ける", "続行", "確認", "認証", "次へ", "Finish creating account", "Create account",
}

func chatGPTBrowserHeaded(ctx *registerContext) bool {
	visible := ctx.extraTruthy("browser_visible")
	switch ctx.ExecutorType {
	case "headless":
		return false
	case "headed":
		return true
	case "browser_protocol":
		return visible || ctx.extraTruthy("browser_protocol_headed")
	case "browser":
		return visible || ctx.extraTruthy("browser_headed")
	}
	return false
}

func chatgptRegisterBrowser(ctx *registerContext) (map[string]any, error) {
	if ctx.cancelled() {
		return nil, fmt.Errorf("任务已取消")
	}
	if strings.TrimSpace(ctx.Email) == "" {
		return nil, fmt.Errorf("ChatGPT 浏览器模式需要邮箱地址")
	}
	headed := chatGPTBrowserHeaded(ctx)
	if headed {
		if ctx.ExecutorType == "browser_protocol" {
			ctx.log("Browser Protocol 已启用可视浏览器窗口")
		} else {
			ctx.log("浏览器模式已启用可视浏览器窗口")
		}
	}
	headless := !headed
	userDataDir := ctx.extraString("chrome_user_data_dir", "")
	cdpURL := ctx.extraString("chrome_cdp_url", "")
	var result map[string]any
	err := withBrowserProfile(ctx.Proxy, headless, userDataDir, cdpURL, browserProfileForContext(ctx, chatGPTProtocolUA), func(bctx context.Context) error {
		page := &browserPage{ctx: bctx, humanBaseline: ctx.humanPace()}
		res, err := chatGPTBrowserProtocolFlow(page, ctx)
		if err == nil {
			result = res
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func chatGPTAuthScopedURLFromToken(path, token string) string {
	target := urlJoin(openAIAuth, strings.TrimSpace(path))
	if token == "" || strings.Contains(target, "auth_page=") {
		return target
	}
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	return target + sep + "auth_page=" + url.QueryEscape(token)
}

func chatGPTBrowserProtocolFlow(page *browserPage, ctx *registerContext) (map[string]any, error) {
	email := strings.TrimSpace(ctx.Email)
	password := ctx.Password
	browserActionDelay(ctx, humanDelayNavigate)
	ctx.log("Browser Protocol: 打开首页并预热浏览器环境")
	if err := page.navigate(chatGPTApp+"/", 45*time.Second); err != nil {
		ctx.log(fmt.Sprintf("Browser Protocol 首页导航状态: %s", truncateText(err.Error(), 120)))
	}
	page.humanWarmUp(func() bool { return ctx.cancelled() })
	// Let the real site issue oai-did instead of pre-seeding five cookie
	// domains, which is a strong automation signal. Fall back to one cookie
	// only if the page did not set it.
	deviceID := strings.TrimSpace(page.cookieValueForURL("oai-did", chatGPTApp+"/"))
	if deviceID == "" {
		deviceID = uuidV4()
		page.setCookie("oai-did", deviceID, ".chatgpt.com", "/", true)
	}
	browserActionDelay(ctx, humanDelayRead)
	ctx.log("Browser Protocol: 使用页面内 Fetch 初始化授权会话")
	csrfToken := ""
	csrf := page.fetch(chatGPTApp+"/api/auth/csrf", "GET", map[string]string{
		"accept": "application/json",
	}, "", "follow", 30000)
	csrfToken = strings.TrimSpace(strVal(mapVal(csrf.Data)["csrfToken"]))
	if csrfToken == "" {
		csrfToken = strings.TrimSpace(strVal(jsonObjectFromString(csrf.Text)["csrfToken"]))
	}
	if csrfToken == "" {
		browserActionDelay(ctx, humanDelayRetry)
		csrf = page.fetch(chatGPTApp+"/api/auth/csrf", "GET", map[string]string{
			"accept": "application/json",
		}, "", "follow", 30000)
		csrfToken = strings.TrimSpace(strVal(mapVal(csrf.Data)["csrfToken"]))
		if csrfToken == "" {
			csrfToken = strings.TrimSpace(strVal(jsonObjectFromString(csrf.Text)["csrfToken"]))
		}
	}
	if csrfToken == "" {
		return nil, fmt.Errorf("Browser Protocol 获取 CSRF token 失败: %s", firstNonEmptyStr(truncateText(csrf.Text, 200), "空响应"))
	}
	query := url.Values{}
	query.Set("prompt", "login")
	query.Set("ext-oai-did", deviceID)
	query.Set("auth_session_logging_id", uuidV4())
	query.Set("screen_hint", "login_or_signup")
	query.Set("login_hint", email)
	form := url.Values{}
	form.Set("callbackUrl", chatGPTApp+"/")
	form.Set("csrfToken", csrfToken)
	form.Set("json", "true")
	page.humanIdleGesture(func() bool { return ctx.cancelled() })
	browserActionDelay(ctx, humanDelaySubmit)
	signin := page.fetch(chatGPTApp+"/api/auth/signin/openai?"+query.Encode(), "POST", map[string]string{
		"accept":       "application/json",
		"content-type": "application/x-www-form-urlencoded",
	}, form.Encode(), "follow", 30000)
	authorizeURL := strings.TrimSpace(strVal(mapVal(signin.Data)["url"]))
	if authorizeURL == "" {
		authorizeURL = strings.TrimSpace(signin.Headers["location"])
	}
	if !signin.OK || authorizeURL == "" {
		return nil, fmt.Errorf("Browser Protocol 提交邮箱失败: %s", firstNonEmptyStr(truncateText(signin.Text, 200), "未返回授权地址"))
	}
	if err := chatGPTBrowserAuthorize(page, authorizeURL, ctx); err != nil {
		return nil, err
	}
	finalURL := page.location()
	token := authPageTokenFromURL(finalURL)
	if token == "" {
		return nil, fmt.Errorf("Browser Protocol 授权页缺少 auth_page")
	}
	passwordURL := chatGPTAuthScopedURLFromToken("/create-account/password", token)
	browserActionDelay(ctx, humanDelayNavigate)
	ctx.log("Browser Protocol: 打开密码注册 Origin")
	if err := page.navigate(passwordURL, 45*time.Second); err != nil {
		return nil, fmt.Errorf("Browser Protocol 打开密码页失败: %v", err)
	}
	if !strings.Contains(strings.ToLower(page.location()), "auth.openai.com") {
		return nil, fmt.Errorf("Browser Protocol 未进入 OpenAI Auth Origin")
	}
	page.humanWarmUp(func() bool { return ctx.cancelled() })
	ctx.log("Browser Protocol: 页面内 Fetch 提交注册密码")
	browserActionDelay(ctx, humanDelayRead)
	page.humanIdleGesture(func() bool { return ctx.cancelled() })
	browserActionDelay(ctx, humanDelaySubmit)
	passwordHeaders, err := browserSentinelHeadersForRegister(page, "username_password_create", deviceID, ctx)
	if err != nil {
		return nil, err
	}
	pwRes := fetchJSON(page, openAIAPIEndpoints["register"], "POST", map[string]any{
		"username": email, "password": password,
	}, passwordHeaders)
	otpPageURL := finalURL
	var validation map[string]any
	if !pwRes.OK || !isEmptyValue(mapVal(pwRes.Data)["error"]) {
		errText := chatGPTBrowserResponseError(pwRes)
		lowered := strings.ToLower(errText)
		if strings.Contains(lowered, "already") || strings.Contains(lowered, "exists") || strings.Contains(lowered, "user_exists") ||
			strings.Contains(lowered, "invalid_auth_step") {
			return nil, fmt.Errorf("检测到已有账号或邮箱已提交过注册: Browser Protocol 设置密码失败: %s", errText)
		}
		return nil, fmt.Errorf("Browser Protocol 设置密码失败: %s", errText)
	}
	passwordContinue := strings.TrimSpace(strVal(mapVal(pwRes.Data)["continue_url"]))
	if passwordContinue == "" {
		return nil, fmt.Errorf("Browser Protocol 设置密码成功但缺少 OTP 跳转地址")
	}
	if ctx.cancelled() {
		return nil, fmt.Errorf("任务已取消")
	}
	ctx.log("ChatGPT 登录密码设置成功，验证码已触发")
	ctx.log("Browser Protocol: 跟随 OTP 发送导航")
	browserActionDelay(ctx, humanDelayNavigate)
	otpPageURL = urlJoin(openAIAuth, passwordContinue)
	if err := page.navigate(otpPageURL, 45*time.Second); err != nil {
		ctx.log(fmt.Sprintf("Browser Protocol OTP 页导航状态: %s", truncateText(err.Error(), 120)))
	}
	ctx.log("Browser Protocol: 等待邮箱验证码")
	validation, err = browserWaitAndValidateOTP(page, otpPageURL, deviceID, ctx)
	if err != nil {
		return nil, err
	}
	otpContinue := strings.TrimSpace(strVal(validation["continue_url"]))
	if otpContinue == "" {
		otpContinue = "/about-you"
	}
	lowerContinue := strings.ToLower(otpContinue)
	if strings.Contains(lowerContinue, "chatgpt.com") || strings.Contains(lowerContinue, "/api/auth/callback") {
		return nil, fmt.Errorf("检测到已有账号（OTP 校验后直接进入已有认证回调，未创建新账号资料），已归档并跳过该邮箱")
	}
	browserActionDelay(ctx, humanDelayNavigate)
	if err := page.navigate(urlJoin(openAIAuth, otpContinue), 45*time.Second); err != nil {
		ctx.log(fmt.Sprintf("Browser Protocol about-you 导航状态: %s", truncateText(err.Error(), 120)))
	}
	page.humanWarmUp(func() bool { return ctx.cancelled() })
	afterOTPURL := strings.ToLower(page.location())
	if strings.Contains(afterOTPURL, "chatgpt.com") || strings.Contains(afterOTPURL, "/api/auth/callback") {
		return nil, fmt.Errorf("检测到已有账号（OTP 校验后资料页跳转到 OAuth 回调，未创建新账号资料），已归档并跳过该邮箱")
	}
	name, birthdate := chatGPTRandomProfile()
	var created map[string]any
	lastError := ""
	for attempt := 1; attempt <= 3; attempt++ {
		if ctx.cancelled() {
			return nil, fmt.Errorf("任务已取消")
		}
		browserActionDelay(ctx, humanDelaySubmit)
		page.humanIdleGesture(func() bool { return ctx.cancelled() })
		ctx.log(fmt.Sprintf("Browser Protocol: 页面内 Fetch 创建账号资料 (%d/3)", attempt))
		createHeaders, sentinelErr := browserSentinelHeadersForRegister(page, "oauth_create_account", deviceID, ctx)
		if sentinelErr != nil {
			return nil, sentinelErr
		}
		createRes := fetchJSON(page, openAIAPIEndpoints["create_account"], "POST", map[string]any{
			"name": name, "birthdate": birthdate,
		}, createHeaders)
		createData := mapVal(createRes.Data)
		if createRes.OK && isEmptyValue(createData["error"]) {
			created = createData
			break
		}
		lastError = chatGPTBrowserResponseError(createRes)
		if !strings.Contains(lastError, "registration_disallowed") || attempt >= 3 {
			break
		}
		browserActionDelay(ctx, humanDelayRetry)
	}
	if created == nil {
		lowerErr := strings.ToLower(lastError)
		if strings.Contains(lowerErr, "invalid_auth_step") || strings.Contains(lowerErr, "already") ||
			strings.Contains(lowerErr, "exists") || strings.Contains(lowerErr, "user_exists") {
			return nil, fmt.Errorf("检测到已有账号: Browser Protocol 创建账号资料失败: %s", lastError)
		}
		return nil, fmt.Errorf("Browser Protocol 创建账号资料失败: %s", lastError)
	}
	callbackURL := strings.TrimSpace(strVal(created["continue_url"]))
	if callbackURL == "" {
		return nil, fmt.Errorf("Browser Protocol 创建账号成功但缺少 OAuth callback")
	}
	if ctx.cancelled() {
		return nil, fmt.Errorf("任务已取消")
	}
	ctx.log("Browser Protocol: 跟随 OAuth callback")
	browserActionDelay(ctx, humanDelayNavigate)
	if err := page.navigate(urlJoin(openAIAuth, callbackURL), 45*time.Second); err != nil {
		ctx.log(fmt.Sprintf("Browser Protocol OAuth callback 导航状态: %s", truncateText(err.Error(), 120)))
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(strings.ToLower(page.location()), "chatgpt.com") {
			break
		}
		humanShortPause(180, 420, func() bool { return ctx.cancelled() })
	}
	// Give cookies a moment to settle.
	humanShortPause(700, 1400, func() bool { return ctx.cancelled() })
	browserActionDelay(ctx, humanDelayRead)
	sessionRes := page.fetch(chatGPTApp+"/api/auth/session", "GET", map[string]string{"accept": "application/json"}, "", "follow", 30000)
	sessionData := mapVal(sessionRes.Data)
	accessToken := strings.TrimSpace(strVal(sessionData["accessToken"]))
	if accessToken == "" {
		parsed := jsonObjectFromString(sessionRes.Text)
		accessToken = strings.TrimSpace(strVal(parsed["accessToken"]))
		sessionData = parsed
	}
	if accessToken == "" {
		return nil, fmt.Errorf("注册完成但获取 ChatGPT session 失败: %s", firstNonEmptyStr(truncateText(sessionRes.Text, 200), "未返回 accessToken"))
	}
	account := mapVal(sessionData["account"])
	claims := decodeJWTPayload(accessToken)
	authClaims := mapVal(claims["https://api.openai.com/auth"])
	accountID := firstNonEmptyStr(authClaims["chatgpt_account_id"], account["id"])
	workspaceID := firstNonEmptyStr(authClaims["organization_id"], accountID)
	cookies := map[string]any{}
	for k, v := range page.cookieMap() {
		cookies[k] = v
	}
	authMode := "password"
	ctx.log("Browser Protocol 注册完成并已获取 session")
	result := map[string]any{
		"email":                  email,
		"password":               password,
		"account_id":             accountID,
		"access_token":           accessToken,
		"session_token":          strVal(sessionData["sessionToken"]),
		"refresh_token":          "",
		"id_token":               "",
		"workspace_id":           workspaceID,
		"cookies":                cookies,
		"profile":                account,
		"expires_at":             sessionData["expires"],
		"registration_auth_mode": authMode,
		"browser_protocol":       true,
	}
	return result, nil
}

func browserSentinelHeadersForRegister(page *browserPage, flow, deviceID string, ctx *registerContext) (map[string]string, error) {
	headers := map[string]string{"accept": "application/json", "content-type": "application/json"}
	var sentinel map[string]string
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		if ctx.cancelled() {
			return headers, fmt.Errorf("任务已取消")
		}
		var err error
		sentinel, err = browserSentinelHeaders(page, flow, ctx.log)
		if err == nil {
			break
		}
		lastErr = err
		ctx.log(fmt.Sprintf("Browser Sentinel token 生成失败 (%d/2): %s", attempt, truncateText(err.Error(), 160)))
		if attempt < 2 {
			page.humanIdleGesture(func() bool { return ctx.cancelled() })
			browserActionDelay(ctx, humanDelayRetry)
		}
	}
	if sentinel == nil {
		// Pure-Go Sentinel inside a browser registration is a strong mismatch:
		// the browser SDK was present on the page but did not produce a token.
		// Only allow it when explicitly requested for debugging.
		if !browserAllowGoSentinel() {
			return headers, fmt.Errorf("浏览器 Sentinel token 生成失败（已禁用纯 Go 静默降级，可设置 BROWSER_ALLOW_GO_SENTINEL=1 显式允许）: %s", truncateText(lastErrText(lastErr), 200))
		}
		ctx.log(fmt.Sprintf("Browser Sentinel token 仍失败，按 BROWSER_ALLOW_GO_SENTINEL=1 显式降级纯 Go Sentinel: %s", truncateText(lastErrText(lastErr), 160)))
		if dev := strings.TrimSpace(page.cookieValueForURL("oai-did", page.location())); dev != "" {
			deviceID = dev
		}
		if deviceID == "" {
			deviceID = uuidV4()
		}
		worker := newChatGPTProtocolRegister(ctx.Proxy, nil, ctx.log, ctx.CancelCheck)
		var err error
		sentinel, err = worker.sentinel.buildHeaders(deviceID, flow)
		if err != nil {
			return headers, fmt.Errorf("浏览器注册 Sentinel token 生成失败: %s", truncateText(err.Error(), 200))
		}
	}
	for k, v := range sentinel {
		headers[k] = v
	}
	return headers, nil
}

func lastErrText(err error) string {
	if err == nil {
		return "unknown error"
	}
	return err.Error()
}

func browserResendOTP(page *browserPage, ctx *registerContext) error {
	if ctx.cancelled() {
		return fmt.Errorf("任务已取消")
	}
	lastError := "重新发送邮箱验证码失败"
	type attempt struct {
		path string
		body string
	}
	for _, item := range []attempt{
		{"/api/accounts/email-otp/resend", ""},
		{"/api/accounts/passwordless/send-otp", "{}"},
	} {
		if ctx.cancelled() {
			return fmt.Errorf("任务已取消")
		}
		page.humanIdleGesture(func() bool { return ctx.cancelled() })
		browserActionDelay(ctx, humanDelaySubmit)
		res := page.fetch(openAIAuth+item.path, "POST", map[string]string{
			"accept": "application/json", "content-type": "application/json",
		}, item.body, "follow", 30000)
		data := mapVal(res.Data)
		successTrue := true
		if value, ok := data["success"].(bool); ok && !value {
			successTrue = false
		}
		if (res.Status == 200 || res.Status == 201 || res.Status == 204) && isEmptyValue(data["error"]) && successTrue {
			ctx.log("邮箱验证码已重新发送")
			return nil
		}
		lastError = chatGPTBrowserResponseError(res)
		if res.Status == 400 || res.Status == 404 || res.Status == 405 || res.Status == 409 {
			continue
		}
		return fmt.Errorf("重新发送邮箱验证码失败: %s", lastError)
	}
	return fmt.Errorf("重新发送邮箱验证码失败: %s", lastError)
}

func browserWaitAndValidateOTP(page *browserPage, otpPageURL, deviceID string, ctx *registerContext) (map[string]any, error) {
	lastError := ""
	for attempt := 1; attempt <= 3; attempt++ {
		if ctx.cancelled() {
			return nil, fmt.Errorf("任务已取消")
		}
		code, err := ctx.OTP()
		if err != nil {
			return nil, err
		}
		code = strings.TrimSpace(code)
		if code == "" {
			return nil, fmt.Errorf("Browser Protocol 未收到邮箱验证码")
		}
		if ctx.cancelled() {
			return nil, fmt.Errorf("任务已取消")
		}
		if otpPageURL != "" && strings.TrimSpace(page.location()) != otpPageURL {
			browserActionDelay(ctx, humanDelayNavigate)
			if navErr := page.navigate(otpPageURL, 30*time.Second); navErr != nil {
				ctx.log(fmt.Sprintf("Browser Protocol OTP 页同步导航状态: %s", truncateText(navErr.Error(), 120)))
			}
			page.humanWarmUp(func() bool { return ctx.cancelled() })
		}
		page.humanIdleGesture(func() bool { return ctx.cancelled() })
		browserActionDelay(ctx, humanDelaySubmit)
		otpHeaders, sentinelErr := browserSentinelHeadersForRegister(page, "email_otp_validate", deviceID, ctx)
		if sentinelErr != nil {
			return nil, sentinelErr
		}
		otpRes := fetchJSON(page, openAIAPIEndpoints["validate_otp"], "POST", map[string]any{"code": code}, otpHeaders)
		if otpRes.OK && isEmptyValue(mapVal(otpRes.Data)["error"]) {
			return mapVal(otpRes.Data), nil
		}
		lastError = chatGPTBrowserResponseError(otpRes)
		lowered := strings.ToLower(lastError)
		retryable := strings.Contains(lowered, "wrong_email_otp_code") ||
			strings.Contains(lowered, "invalid code") ||
			strings.Contains(lowered, "incorrect code") ||
			strings.Contains(lowered, "expired") ||
			strings.Contains(lowered, "invalid_otp")
		if !retryable || attempt >= 3 {
			return nil, fmt.Errorf("Browser Protocol OTP 校验失败: %s", lastError)
		}
		ctx.log(fmt.Sprintf("邮箱验证码无效或已过期，重新发送后重试 (%d/3): %s", attempt, truncateText(lastError, 160)))
		if ctx.RefreshBeforeIDs != nil {
			ctx.RefreshBeforeIDs()
		}
		if retryErr := browserResendOTP(page, ctx); retryErr != nil {
			return nil, retryErr
		}
		browserActionDelay(ctx, humanDelayRetry)
	}
	return nil, fmt.Errorf("Browser Protocol OTP 校验失败: %s", lastError)
}

func chatGPTBrowserResponseError(res browserFetchResult) string {
	if errVal, ok := res.Data["error"]; ok {
		if em, ok := errVal.(map[string]any); ok {
			code := strings.TrimSpace(strVal(em["code"]))
			message := strings.TrimSpace(strVal(em["message"]))
			if code != "" && message != "" && !strings.Contains(message, code) {
				return code + ": " + message
			}
			return firstNonEmptyStr(message, code, "未知错误")
		}
		if es, ok := errVal.(string); ok && strings.TrimSpace(es) != "" {
			return strings.TrimSpace(es)
		}
	}
	if snippet := strings.TrimSpace(res.Text); snippet != "" {
		return truncateText(snippet, 300)
	}
	return fmt.Sprintf("HTTP %d", res.Status)
}

func fetchJSON(page *browserPage, rawurl, method string, payload any, headers map[string]string) browserFetchResult {
	body := ""
	if payload != nil {
		body = marshalCompact(payload)
	}
	return page.fetch(rawurl, method, headers, body, "follow", 45000)
}

func chatGPTBrowserAuthorize(page *browserPage, authorizeURL string, ctx *registerContext) error {
	lastState := "failed"
	navigated := false
	for attempt := 1; attempt <= 3; attempt++ {
		if ctx.cancelled() {
			return fmt.Errorf("任务已取消")
		}
		navigated = false
		browserActionDelay(ctx, humanDelayNavigate)
		err := page.navigate(authorizeURL, 30*time.Second)
		current := page.location()
		if err == nil || (current != "" && strings.Contains(current, "/oauth/authorize")) {
			navigated = true
		}
		if !navigated {
			ctx.log(fmt.Sprintf("Authorize 访问超时/失败 (%d/3): %s", attempt, truncateText(fmt.Sprint(err), 140)))
			if attempt < 3 {
				browserActionDelay(ctx, humanDelayRetry)
				continue
			}
			break
		}
		// Wait until the flow reaches an actionable auth page.
		deadline := time.Now().Add(30 * time.Second)
		finalURL := ""
		for time.Now().Before(deadline) {
			current = page.location()
			if current != "" && !strings.Contains(current, "/oauth/authorize") {
				lowered := strings.ToLower(current)
				parsed, _ := url.Parse(current)
				path := ""
				if parsed != nil {
					path = strings.ToLower(parsed.Path)
				}
				if strings.Contains(lowered, "auth_page=") || strings.HasPrefix(path, "/create-account/password") || strings.HasPrefix(path, "/about-you") {
					lastState = "ready"
					finalURL = current
					break
				}
			}
			humanShortPause(150, 400, func() bool { return ctx.cancelled() })
		}
		if lastState == "ready" {
			ctx.log(fmt.Sprintf("Authorize -> %s", truncateText(finalURL, 120)))
			return nil
		}
		current = page.location()
		title := strings.ToLower(page.title())
		if strings.Contains(title, "just a moment") || strings.Contains(title, "attention required") || strings.Contains(title, "checking your browser") {
			lastState = "challenge"
		} else if current != "" && !strings.Contains(current, "/oauth/authorize") {
			lastState = "intermediate"
		} else {
			lastState = "authorize_page"
		}
		if lastState == "authorize_page" {
			ctx.log(fmt.Sprintf("Authorize -> %s", truncateText(current, 120)))
			return nil
		}
		ctx.log(fmt.Sprintf("Authorize 停留在 %s 状态 (%d/3)，重新加载授权页...", lastState, attempt))
		browserActionDelay(ctx, humanDelayRetry)
	}
	if !navigated {
		return fmt.Errorf("OpenAI 授权页访问失败（授权会话未建立，未提交密码/验证码）")
	}
	if lastState == "intermediate" {
		return fmt.Errorf("OpenAI 授权页未返回 auth_page 会话（未提交密码/验证码）")
	}
	return fmt.Errorf("OpenAI 授权页 Cloudflare 验证超时（授权会话未建立，未提交密码/验证码）")
}

// ---------------------------------------------------------------------------
// Browser fallback for existing-account relogin
// ---------------------------------------------------------------------------

func chatGPTBrowserLoginExisting(opts reloginRunOptions) (map[string]any, error) {
	logFn := opts.LogFn
	if logFn == nil {
		logFn = func(string) {}
	}
	email := strings.TrimSpace(opts.Email)
	if email == "" {
		return nil, fmt.Errorf("本地账号缺少邮箱")
	}
	if strings.TrimSpace(opts.Password) == "" && opts.OTPCallback == nil {
		return nil, fmt.Errorf("既没有可用密码，也没有绑定可收验证码的邮箱")
	}
	userDataDir := strings.TrimSpace(firstNonEmptyStr(opts.UserDataDir, envOr("CHROME_USER_DATA_DIR", "")))
	cdpURL := strings.TrimSpace(firstNonEmptyStr(opts.CDPURL, envOr("CHROME_CDP_URL", "")))
	humanPace := newHumanBaseline()
	pause := func(kind humanDelayKind) {
		humanActionSleep(kind, humanPace, opts.CancelCheck)
	}
	profile := browserProfileForSeed(chatGPTProtocolUA, "", browserProfileSeed(opts.Proxy, email, "chatgpt-relogin", userDataDir))
	var result map[string]any
	err := withBrowserProfile(opts.Proxy, opts.Headless, userDataDir, cdpURL, profile, func(bctx context.Context) error {
		page := &browserPage{ctx: bctx, humanBaseline: humanPace}
		pause(humanDelayNavigate)
		if err := page.navigate(openAIAuth+"/log-in", 45*time.Second); err != nil {
			return fmt.Errorf("浏览器登录打开登录页失败: %v", err)
		}
		page.humanWarmUp(opts.CancelCheck)
		logFn("启动浏览器上下文重新登录状态机")
		passwordSubmitted := false
		otpSubmitted := false
		totpSubmitted := false
		otpRequested := false
		deadline := time.Now().Add(4 * time.Minute)
		for time.Now().Before(deadline) {
			if opts.CancelCheck != nil && opts.CancelCheck() {
				return fmt.Errorf("任务已取消")
			}
			currentURL := page.location()
			loweredURL := strings.ToLower(currentURL)
			if strings.Contains(loweredURL, "chatgpt.com") && !strings.Contains(loweredURL, "/api/auth/") && !strings.Contains(loweredURL, "auth.openai.com") {
				pause(humanDelayRead)
				break
			}
			if strings.Contains(loweredURL, "chatgpt.com/api/auth/callback") {
				pause(humanDelayRead)
				break
			}
			bodyText := strings.ToLower(page.bodyText())
			if strings.Contains(bodyText, "deleted or disabled") || strings.Contains(bodyText, "account_deactivated") ||
				strings.Contains(bodyText, "account deactivated") || strings.Contains(bodyText, "账号已停用") {
				return fmt.Errorf("account_deactivated: 账号已停用/封禁")
			}
			if strings.Contains(bodyText, "just a moment") || strings.Contains(strings.ToLower(page.title()), "just a moment") {
				pause(humanDelayPoll)
				continue
			}
			if strings.Contains(loweredURL, "/create-account/") || strings.Contains(loweredURL, "/about-you") || strings.Contains(loweredURL, "/signup") {
				return fmt.Errorf("重新登录进入新账号注册流程（检测到已有账号与本地登录信息不一致）")
			}
			// Email step
			hasEmail := page.waitFor(`Boolean(document.querySelector('input#login-email,input[type="email"],input[name="email"],input[name="username"]'))`, 400*time.Millisecond)
			if hasEmail && !strings.Contains(loweredURL, "/log-in/password") {
				if page.fillFirst(chatGPTEmailSelectors, email) {
					humanShortPause(120, 320, opts.CancelCheck)
					if !page.clickFirst(chatGPTEmailSubmitSelectors) {
						if !page.clickText(chatGPTContinueTexts) {
							page.pressEnterOn(`input[type="email"], input#login-email, input[name="email"], input[name="username"]`)
						}
					}
					pause(humanDelaySubmit)
					continue
				}
			}
			// TOTP MFA step (only if totp secret available)
			isMFA := strings.Contains(loweredURL, "/mfa-challenge") || strings.Contains(loweredURL, "/mfa")
			if isMFA && !totpSubmitted && normalizeTOTPSecret(opts.TOTPSecret) != "" {
				code, err := totpCode(opts.TOTPSecret, 0, 6, 30)
				if err != nil {
					return fmt.Errorf("2FA/TOTP 生成失败: %v", err)
				}
				logFn("提交 TOTP 验证码...")
				if page.fillOTP(chatGPTOTPSelectors, code) {
					page.clickFirst(chatGPTEmailSubmitSelectors)
					page.clickText(chatGPTContinueTexts)
					totpSubmitted = true
					pause(humanDelaySubmit)
					continue
				}
			}
			// Password step
			hasPassword := page.waitFor(`Boolean(document.querySelector('input[type="password"], input[name="password"]'))`, 400*time.Millisecond)
			if hasPassword && !passwordSubmitted {
				if strings.TrimSpace(opts.Password) == "" {
					// Try passwordless / email code button
					if page.clickText([]string{"Continue with email code", "Use email code", "Email code", "一次性验证码", "验证码"}) {
						pause(humanDelayRead)
					} else {
						return fmt.Errorf("登录页面需要账号密码")
					}
					continue
				}
				logFn("提交账号密码...")
				if !page.fillFirst(chatGPTPasswordSelectors, opts.Password) {
					return fmt.Errorf("未找到密码输入框")
				}
				humanShortPause(120, 320, opts.CancelCheck)
				if !page.clickFirst(chatGPTEmailSubmitSelectors) {
					if !page.clickText(chatGPTContinueTexts) {
						page.pressEnterOn(`input[type="password"]`)
					}
				}
				passwordSubmitted = true
				pause(humanDelaySubmit)
				continue
			}
			// Email OTP step
			hasOTP := page.waitFor(`Boolean(document.querySelector('input[inputmode="numeric"], input[autocomplete="one-time-code"], input[type="tel"], input[name*="code" i], input[id*="code" i]'))`, 400*time.Millisecond)
			if hasOTP && !otpSubmitted {
				if opts.OTPCallback == nil {
					return fmt.Errorf("登录需要邮箱验证码，但当前账号未绑定可收码邮箱")
				}
				if !otpRequested {
					// When sent by us, user pressed continue; just wait for email.
					otpRequested = true
				}
				logFn("等待登录邮箱验证码...")
				code, err := opts.OTPCallback()
				if err != nil {
					return err
				}
				code = strings.TrimSpace(code)
				if code == "" {
					return fmt.Errorf("未获取到登录邮箱验证码")
				}
				if page.fillOTP(chatGPTOTPSelectors, code) {
					humanShortPause(120, 320, opts.CancelCheck)
					if !page.clickFirst(chatGPTEmailSubmitSelectors) {
						page.clickText(chatGPTContinueTexts)
					}
					otpSubmitted = true
					pause(humanDelaySubmit)
					continue
				}
				return fmt.Errorf("未找到验证码输入框")
			}
			// Generic continue button
			page.clickText(chatGPTContinueTexts)
			pause(humanDelayPoll)
		}
		currentURL := strings.ToLower(page.location())
		if !strings.Contains(currentURL, "chatgpt.com") {
			// Try obtaining session directly anyway.
			pause(humanDelayRead)
			res := page.fetch(chatGPTApp+"/api/auth/session", "GET", map[string]string{"accept": "application/json"}, "", "follow", 30000)
			data := mapVal(res.Data)
			if strings.TrimSpace(strVal(data["accessToken"])) == "" {
				return fmt.Errorf("浏览器登录超时: 登录流程未进入 ChatGPT（当前 %s）", truncateText(page.location(), 120))
			}
			loginRes, rerr := chatGPTBuildBrowserLoginResult(page, email, opts.Password, data, passwordSubmitted, otpSubmitted, totpSubmitted)
			if rerr != nil {
				return rerr
			}
			applyBrowserPostLogin2FA(loginRes, opts, page)
			result = loginRes
			return nil
		}
		pause(humanDelayRead)
		sessionRes := page.fetch(chatGPTApp+"/api/auth/session", "GET", map[string]string{"accept": "application/json"}, "", "follow", 30000)
		data := mapVal(sessionRes.Data)
		if strings.TrimSpace(strVal(data["accessToken"])) == "" {
			parsed := jsonObjectFromString(sessionRes.Text)
			if strings.TrimSpace(strVal(parsed["accessToken"])) != "" {
				data = parsed
			}
		}
		if strings.TrimSpace(strVal(data["accessToken"])) == "" {
			return fmt.Errorf("登录完成但未获取到可保存的会话令牌")
		}
		res, err := chatGPTBuildBrowserLoginResult(page, email, opts.Password, data, passwordSubmitted, otpSubmitted, totpSubmitted)
		if err != nil {
			return err
		}
		applyBrowserPostLogin2FA(res, opts, page)
		result = res
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func chatGPTBuildBrowserLoginResult(page *browserPage, email, password string, sessionData map[string]any, passwordUsed, otpUsed, totpUsed bool) (map[string]any, error) {
	accessToken := strings.TrimSpace(strVal(sessionData["accessToken"]))
	if accessToken == "" {
		return nil, fmt.Errorf("登录完成但未获取到可保存的会话令牌")
	}
	account := mapVal(sessionData["account"])
	claims := decodeJWTPayload(accessToken)
	authClaims := mapVal(claims["https://api.openai.com/auth"])
	accountID := firstNonEmptyStr(authClaims["chatgpt_account_id"], account["id"])
	workspaceID := firstNonEmptyStr(authClaims["organization_id"], accountID)
	cookies := map[string]any{}
	for k, v := range page.cookieMap() {
		cookies[k] = v
	}
	authMode := "email_otp"
	switch {
	case passwordUsed && totpUsed:
		authMode = "password_totp"
	case passwordUsed:
		authMode = "password"
	}
	return map[string]any{
		"email":                  email,
		"password":               password,
		"account_id":             accountID,
		"access_token":           accessToken,
		"session_token":          strVal(sessionData["sessionToken"]),
		"refresh_token":          "",
		"id_token":               "",
		"workspace_id":           workspaceID,
		"cookies":                cookies,
		"profile":                account,
		"expires_at":             sessionData["expires"],
		"registration_auth_mode": authMode,
	}, nil
}

// Used by relogin browser fallback; declared here to keep relogin props local.
func (o *reloginRunOptions) userDataDirValue() string {
	return strings.TrimSpace(envOr("CHROME_USER_DATA_DIR", ""))
}

// applyBrowserPostLogin2FA mirrors ChatGPTBrowserRegister._resolve_totp_after_auth.
func applyBrowserPostLogin2FA(res map[string]any, opts reloginRunOptions, page *browserPage) {
	secret := normalizeTOTPSecret(opts.TOTPSecret)
	if secret != "" {
		res["totp_enabled"] = true
		res["mfa_enabled"] = true
		res["totp_setup_status"] = "already_enabled"
		res["totp_setup_error"] = ""
		return
	}
	if !opts.Enable2FA {
		return
	}
	accessToken := strings.TrimSpace(strVal(res["access_token"]))
	if accessToken == "" {
		res["totp_enabled"] = false
		res["mfa_enabled"] = false
		res["totp_setup_status"] = "failed"
		res["totp_setup_error"] = "缺少 access_token，无法开启 2FA"
		return
	}
	deviceID := strings.TrimSpace(page.cookieValueForURL("oai-did", chatGPTApp+"/"))
	if deviceID == "" {
		deviceID = uuidV4()
	}
	if opts.LogFn != nil {
		opts.LogFn("正在开启账号 TOTP 2FA...")
	}
	worker := newChatGPTProtocolRegister(opts.Proxy, nil, opts.LogFn, opts.CancelCheck)
	totpResult, err := setupTOTPForWorker(worker, accessToken, deviceID, opts.TOTPPending)
	if err != nil {
		res["totp_enabled"] = false
		res["mfa_enabled"] = false
		res["totp_setup_status"] = "failed"
		res["totp_setup_error"] = truncateText(err.Error(), 500)
		if te, ok := err.(*totpSetupError); ok && te.pending != nil && len(te.pending) > 0 {
			res["totp_pending_enrollment"] = marshalCompact(te.pending)
		}
		return
	}
	res["totp_secret"] = strVal(totpResult["totp_secret"])
	res["totp_enabled"] = true
	res["mfa_enabled"] = true
	res["totp_setup_status"] = "succeeded"
	res["totp_setup_error"] = ""
}
