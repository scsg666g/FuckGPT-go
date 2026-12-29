package platforms

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// Browser-assisted parts of the pure protocol flows. Mirrors the Camoufox
// Sentinel runtime used by Python: chatgpt.com CSRF/signin/authorize handshake,
// official Sentinel SDK token generation and session fetch all run inside a
// real Chrome page. When Chrome is unavailable the worker falls back to plain
// HTTP + the pure-Go legacy Sentinel generator.

func (w *chatGPTProtocolRegister) exportBrowserCookies() {
	if w.browserPage == nil {
		return
	}
	for _, ck := range w.browserPage.allCookies() {
		if ck.Name == "" {
			continue
		}
		domain := ck.Domain
		if !ck.HostOnly {
			domain = "." + domain
		}
		if strings.TrimSpace(domain) == "" {
			continue
		}
		w.session.jar.set(ck.Name, ck.Value, domain, firstNonEmptyStr(ck.Path, "/"))
	}
	if v := strings.TrimSpace(w.session.jar.value("oai-did")); v != "" {
		w.deviceID = v
	}
}

func (w *chatGPTProtocolRegister) syncSessionToBrowser() {
	if w.browserPage == nil {
		return
	}
	for _, ck := range w.session.jar.list() {
		if ck.Name == "" || ck.Domain == "" {
			continue
		}
		domain := ck.Domain
		if !ck.HostOnly {
			domain = "." + domain
		}
		path := ck.Path
		if path == "" {
			path = "/"
		}
		w.browserPage.setCookie(ck.Name, ck.Value, domain, path, false)
	}
}

// chatGPTAuthorizeURLReady mirrors _SentinelBrowserRuntime._authorize_url_ready:
// only a URL carrying auth_page= (or a direct password/about-you page) is an
// actionable auth step. A bare /email-verification page is an intermediate
// state; using it for the password step causes "invalid_auth_step".
func (w *chatGPTProtocolRegister) chatGPTAuthorizeURLReady(rawurl string) bool {
	text := strings.TrimSpace(rawurl)
	if text == "" {
		return false
	}
	if strings.Contains(strings.ToLower(text), "auth_page=") {
		return true
	}
	path := ""
	if parsed, err := url.Parse(text); err == nil {
		path = strings.ToLower(parsed.Path)
	}
	return strings.HasPrefix(path, "/create-account/password") || strings.HasPrefix(path, "/about-you")
}

func (w *chatGPTProtocolRegister) isCloudflareChallengePage() bool {
	page := w.browserPage
	if page == nil {
		return false
	}
	current := strings.ToLower(page.location())
	if strings.Contains(current, "/cdn-cgi/challenge-platform") {
		return true
	}
	title := strings.ToLower(page.title())
	if strings.Contains(title, "just a moment") || strings.Contains(title, "attention required") || strings.Contains(title, "checking your browser") {
		return true
	}
	text := strings.ToLower(page.bodyText())
	if len(text) > 500 {
		text = text[:500]
	}
	return strings.Contains(text, "just a moment") || strings.Contains(text, "verify you are human") || strings.Contains(text, "checking your browser")
}

// waitLeaveAuthorize mirrors _SentinelBrowserRuntime._wait_leave_authorize.
func (w *chatGPTProtocolRegister) waitLeaveAuthorize(timeout time.Duration) (string, string) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		current := w.browserPage.location()
		if current != "" && !strings.Contains(current, "/oauth/authorize") && w.chatGPTAuthorizeURLReady(current) {
			return current, "ready"
		}
		humanShortPause(180, 450, w.isCancelled)
	}
	current := w.browserPage.location()
	if w.isCloudflareChallengePage() {
		return current, "challenge"
	}
	if current != "" && !strings.Contains(current, "/oauth/authorize") {
		return current, "intermediate"
	}
	return current, "authorize_page"
}

// browserAuthorizeAndWait mirrors _SentinelBrowserRuntime._authorize_signup.
func (w *chatGPTProtocolRegister) browserAuthorizeAndWait(authorizeURL string) (string, error) {
	page := w.browserPage
	finalURL := ""
	lastState := "failed"
	navigated := false
	for attempt := 1; attempt <= 3; attempt++ {
		if err := w.stepDelay(); err != nil {
			return "", err
		}
		navigated = false
		if err := page.navigate(authorizeURL, 20*time.Second); err != nil {
			w.log(fmt.Sprintf("Authorize 访问超时/失败 (%d/3): %s", attempt, truncateText(err.Error(), 140)))
			current := page.location()
			navigated = current != "" && strings.Contains(current, "/oauth/authorize")
		} else {
			navigated = true
		}
		if navigated {
			finalURL, lastState = w.waitLeaveAuthorize(30 * time.Second)
			if lastState == "ready" {
				w.log(fmt.Sprintf("Authorize -> %s", truncateText(finalURL, 120)))
				w.exportBrowserCookies()
				return finalURL, nil
			}
			if lastState == "authorize_page" {
				// 授权页已正常加载但未跳转；保留原有行为继续后续步骤。
				if finalURL == "" {
					finalURL = strings.TrimSpace(page.location())
				}
				w.log(fmt.Sprintf("Authorize -> %s", truncateText(finalURL, 120)))
				w.exportBrowserCookies()
				return finalURL, nil
			}
			if lastState == "challenge" {
				w.log(fmt.Sprintf("Authorize 仍停留在 Cloudflare 挑战页 (%d/3)，重新加载授权页...", attempt))
			} else {
				w.log(fmt.Sprintf("Authorize 停留在中间页面（缺少 auth_page）(%d/3)，重新加载授权页...", attempt))
			}
		}
	}
	w.log(fmt.Sprintf("Authorize -> %s", truncateText(finalURL, 120)))
	if !navigated {
		return "", fmt.Errorf("OpenAI 授权页访问失败（授权会话未建立，未提交密码/验证码）")
	}
	if lastState == "intermediate" {
		return "", fmt.Errorf("OpenAI 授权页未返回 auth_page 会话（未提交密码/验证码）")
	}
	return "", fmt.Errorf("OpenAI 授权页 Cloudflare 验证超时（授权会话未建立，未提交密码/验证码）")
}

// browserBootstrapChatGPTOrigin opens a tiny same-origin document instead of
// the full chatgpt.com app, then obtains the CSRF token. If Cloudflare blocks
// the lightweight path it falls back to the homepage once.
func (w *chatGPTProtocolRegister) browserBootstrapChatGPTOrigin() (string, error) {
	page := w.browserPage
	w.syncSessionToBrowser()
	humanActionSleep(humanDelayNavigate, w.humanPace(), w.isCancelled)
	if err := page.navigate(chatGPTApp+"/robots.txt", 30*time.Second); err != nil {
		w.log(fmt.Sprintf("协议浏览器轻量入口导航状态: %s", truncateText(err.Error(), 120)))
	}
	page.humanWarmUp(w.isCancelled)
	if cookieDevice := strings.TrimSpace(page.cookieValueForURL("oai-did", chatGPTApp+"/")); cookieDevice != "" {
		w.deviceID = cookieDevice
	} else if strings.TrimSpace(w.deviceID) != "" {
		page.setCookie("oai-did", w.deviceID, ".chatgpt.com", "/", true)
	}
	humanActionSleep(humanDelayRead, w.humanPace(), w.isCancelled)
	fetchCSRF := func() string {
		csrf := page.fetch(chatGPTApp+"/api/auth/csrf", "GET", map[string]string{
			"accept": "application/json",
		}, "", "follow", 30000)
		token := strings.TrimSpace(strVal(mapVal(csrf.Data)["csrfToken"]))
		if token == "" {
			token = strings.TrimSpace(strVal(jsonObjectFromString(csrf.Text)["csrfToken"]))
		}
		return token
	}
	csrfToken := fetchCSRF()
	if csrfToken == "" {
		w.log("轻量入口未获取 CSRF token，回退 ChatGPT 首页初始化会话...")
		humanActionSleep(humanDelayRetry, w.humanPace(), w.isCancelled)
		if err := page.navigate(chatGPTApp+"/", 45*time.Second); err != nil {
			w.log(fmt.Sprintf("协议浏览器首页导航状态: %s", truncateText(err.Error(), 120)))
		}
		page.humanWarmUp(w.isCancelled)
		if cookieDevice := strings.TrimSpace(page.cookieValueForURL("oai-did", chatGPTApp+"/")); cookieDevice != "" {
			w.deviceID = cookieDevice
		} else if strings.TrimSpace(w.deviceID) != "" {
			page.setCookie("oai-did", w.deviceID, ".chatgpt.com", "/", true)
		}
		humanActionSleep(humanDelayRead, w.humanPace(), w.isCancelled)
		csrfToken = fetchCSRF()
	}
	if csrfToken == "" {
		return "", fmt.Errorf("连续 3 次获取 CSRF token 失败（未提交密码/验证码）")
	}
	w.log("已获取 CSRF token")
	return csrfToken, nil
}

func (w *chatGPTProtocolRegister) browserInitializeSignup(email string) (string, error) {
	page := w.browserPage
	w.log("使用浏览器上下文初始化注册授权会话...")
	csrfToken, err := w.browserBootstrapChatGPTOrigin()
	if err != nil {
		return "", err
	}
	w.log(fmt.Sprintf("提交邮箱: %s", email))
	query := url.Values{}
	query.Set("prompt", "login")
	query.Set("ext-oai-did", w.deviceID)
	query.Set("auth_session_logging_id", uuidV4())
	query.Set("screen_hint", "login_or_signup")
	query.Set("login_hint", email)
	form := url.Values{}
	form.Set("callbackUrl", chatGPTApp+"/")
	form.Set("csrfToken", csrfToken)
	form.Set("json", "true")
	page.humanIdleGesture(w.isCancelled)
	humanActionSleep(humanDelaySubmit, w.humanPace(), w.isCancelled)
	signin := page.fetch(chatGPTApp+"/api/auth/signin/openai?"+query.Encode(), "POST", map[string]string{
		"accept":       "application/json",
		"content-type": "application/x-www-form-urlencoded",
	}, form.Encode(), "follow", 30000)
	authorizeURL := strings.TrimSpace(strVal(mapVal(signin.Data)["url"]))
	if authorizeURL == "" {
		authorizeURL = strings.TrimSpace(signin.Headers["location"])
	}
	if authorizeURL == "" {
		return "", fmt.Errorf("提交邮箱失败，未获取 authorize URL（未提交密码/验证码）")
	}
	w.exportBrowserCookies()
	finalURL, err := w.browserAuthorizeAndWait(authorizeURL)
	if err != nil {
		return "", err
	}
	w.authPageURL = finalURL
	return finalURL, nil
}

func (w *chatGPTProtocolRegister) browserBootstrapLoginSession(email string) (string, error) {
	page := w.browserPage
	csrfToken, err := w.browserBootstrapChatGPTOrigin()
	if err != nil {
		return "", fmt.Errorf("登录初始化失败: %w", err)
	}
	query := url.Values{}
	query.Set("prompt", "login")
	query.Set("ext-oai-did", w.deviceID)
	query.Set("auth_session_logging_id", uuidV4())
	query.Set("screen_hint", "login_or_signup")
	form := url.Values{}
	form.Set("callbackUrl", chatGPTApp+"/")
	form.Set("csrfToken", csrfToken)
	form.Set("json", "true")
	page.humanIdleGesture(w.isCancelled)
	humanActionSleep(humanDelaySubmit, w.humanPace(), w.isCancelled)
	resp := page.fetch(chatGPTApp+"/api/auth/signin/openai?"+query.Encode(), "POST", map[string]string{
		"accept":       "application/json",
		"content-type": "application/x-www-form-urlencoded",
	}, form.Encode(), "follow", 30000)
	authorizeURL := strings.TrimSpace(strVal(mapVal(resp.Data)["url"]))
	if authorizeURL == "" {
		authorizeURL = strings.TrimSpace(resp.Headers["location"])
	}
	if authorizeURL == "" {
		return "", fmt.Errorf("登录初始化失败: %s", firstNonEmptyStr(truncateText(resp.Text, 200), "未返回授权地址"))
	}
	authorizeURL = normalizeLoginAuthorizeURL(authorizeURL, w.deviceID)
	w.exportBrowserCookies()
	finalURL, err := w.browserAuthorizeAndWait(authorizeURL)
	if err != nil {
		return "", err
	}
	w.authPageURL = finalURL
	return finalURL, nil
}

// sentinelHeaders returns Sentinel headers using the browser SDK when a
// browser page is attached, otherwise the pure-Go legacy generator. A browser
// Sentinel failure is retried and is not silently downgraded to pure Go.
func (w *chatGPTProtocolRegister) sentinelHeaders(flow string) (map[string]string, error) {
	if w.browserPage == nil {
		return w.sentinel.buildHeaders(w.deviceID, flow)
	}
	if w.browserSentinelDisabled {
		if browserAllowGoSentinel() {
			return w.sentinel.buildHeaders(w.deviceID, flow)
		}
		return nil, fmt.Errorf("浏览器 Sentinel 已被禁用，且未设置 BROWSER_ALLOW_GO_SENTINEL=1")
	}
	w.syncSessionToBrowser()
	current := strings.ToLower(w.browserPage.location())
	if !strings.Contains(current, "auth.openai.com") {
		target := w.authPageURL
		if target == "" || !strings.Contains(target, "auth.openai.com") {
			target = openAIAuth + "/about-you"
		}
		humanActionSleep(humanDelayNavigate, w.humanPace(), w.isCancelled)
		if navErr := w.browserPage.navigate(target, 12*time.Second); navErr != nil {
			w.log(fmt.Sprintf("浏览器 Sentinel 页面不可用: %s", truncateText(navErr.Error(), 120)))
			if browserAllowGoSentinel() {
				w.browserSentinelDisabled = true
				return w.sentinel.buildHeaders(w.deviceID, flow)
			}
			return nil, fmt.Errorf("浏览器 Sentinel 页面不可用（已禁用纯 Go 静默降级）: %s", truncateText(navErr.Error(), 160))
		}
		w.exportBrowserCookies()
	}
	var headers map[string]string
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		var err error
		headers, err = browserSentinelHeaders(w.browserPage, flow, w.log)
		if err == nil {
			w.exportBrowserCookies()
			return headers, nil
		}
		lastErr = err
		w.log(fmt.Sprintf("Browser Sentinel token 生成失败 (%d/2): %s", attempt, truncateText(err.Error(), 160)))
		if attempt < 2 {
			w.browserPage.humanIdleGesture(w.isCancelled)
			humanActionSleep(humanDelayRetry, w.humanPace(), w.isCancelled)
		}
	}
	w.browserSentinelDisabled = true
	if browserAllowGoSentinel() {
		w.log(fmt.Sprintf("按 BROWSER_ALLOW_GO_SENTINEL=1 显式降级纯 Go Sentinel: %s", truncateText(lastErrText(lastErr), 160)))
		return w.sentinel.buildHeaders(w.deviceID, flow)
	}
	return nil, fmt.Errorf("Browser Sentinel token 生成失败（已禁用纯 Go 静默降级，可设置 BROWSER_ALLOW_GO_SENTINEL=1 显式允许）: %s", truncateText(lastErrText(lastErr), 200))
}

func (w *chatGPTProtocolRegister) browserCompleteCallback(continueURL string) error {
	page := w.browserPage
	u := strings.TrimSpace(continueURL)
	if u == "" {
		return fmt.Errorf("登录未返回可继续的 OAuth 回调地址")
	}
	humanActionSleep(humanDelayNavigate, w.humanPace(), w.isCancelled)
	if err := page.navigate(u, 35*time.Second); err != nil {
		w.log(fmt.Sprintf("Browser OAuth callback 导航状态: %s", truncateText(err.Error(), 120)))
		if strings.TrimSpace(page.location()) == "" {
			w.exportBrowserCookies()
			return fmt.Errorf("浏览器回调页面不可用: %s", truncateText(err.Error(), 120))
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	landed := false
	for time.Now().Before(deadline) {
		current := strings.ToLower(page.location())
		if strings.Contains(current, "chatgpt.com") && !strings.Contains(current, "/api/auth/callback") {
			landed = true
			break
		}
		if current != "" && !strings.Contains(current, "/api/auth/callback") &&
			!strings.Contains(current, "/oauth/authorize") && !strings.Contains(current, "auth.openai.com") {
			landed = true
			break
		}
		humanShortPause(180, 420, w.isCancelled)
	}
	w.exportBrowserCookies()
	if !landed {
		return fmt.Errorf("浏览器 OAuth 回调未进入 ChatGPT（当前 %s）", truncateText(page.location(), 100))
	}
	return nil
}

func (w *chatGPTProtocolRegister) browserSessionPayload() map[string]any {
	page := w.browserPage
	res := page.fetch(chatGPTApp+"/api/auth/session", "GET", map[string]string{"accept": "application/json"}, "", "follow", 30000)
	payload := mapVal(res.Data)
	if strings.TrimSpace(strVal(payload["accessToken"])) == "" {
		parsed := jsonObjectFromString(res.Text)
		if strings.TrimSpace(strVal(parsed["accessToken"])) != "" {
			payload = parsed
		}
	}
	if strings.TrimSpace(strVal(payload["accessToken"])) == "" {
		return nil
	}
	w.exportBrowserCookies()
	return payload
}

// runWithOptionalBrowser executes fn with a hidden headless Chrome page when
// available. If Chrome cannot start, fn runs with browserPage unset (pure HTTP).
// shouldFallbackToBrowserAfterPureHTTP decides whether a failed pure-HTTP
// protocol attempt should be retried inside a browser context. Definitive
// auth/credential failures and mailbox OTP timeouts never benefit from a
// browser retry and would only burn proxy traffic.
func shouldFallbackToBrowserAfterPureHTTP(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, excluded := range []string{
		"任务已取消", "invalid_username_or_password", "invalid_credentials", "credentials_invalid",
		"account_deactivated", "invalid_password", "wrong_password",
		"等待验证码超时", "验证码超时", "未收到验证码", "等待 outlook 验证码", "code timeout",
		"无可用邮箱", "邮箱池", "未配置邮箱", "totp",
	} {
		if strings.Contains(text, strings.ToLower(excluded)) {
			return false
		}
	}
	for _, signal := range []string{
		"invalid_auth_step", "auth_page", "中间页面", "cloudflare", "challenge", "sentinel",
		"csrf", "authorize", "授权", "页面", "session", "http 403", "http 429", "tls", "浏览器",
	} {
		if strings.Contains(text, strings.ToLower(signal)) {
			return true
		}
	}
	return false
}

func (w *chatGPTProtocolRegister) runWithOptionalBrowser(fn func() (map[string]any, error)) (map[string]any, error) {
	if w.browserPage != nil {
		return fn()
	}
	// Browser-context-first by default, matching the current main project
	// (platforms/chatgpt/protocol_register.py uses _SentinelBrowserRuntime so
	// password/OTP/create-account requests carry Sentinel tokens produced by
	// the official SDK inside a real browser context). Pure-Go local Sentinel
	// tokens can pass password/OTP steps but OpenAI's risk engine rejects
	// create-account with registration_disallowed far more often.
	// CHATGPT_PROTOCOL_PURE_HTTP=1 (or CHATGPT_PROTOCOL_BROWSER_FIRST=0)
	// forces the low-traffic pure-HTTP-first strategy for experiments.
	pureFirst := strings.TrimSpace(os.Getenv("CHATGPT_PROTOCOL_PURE_HTTP")) == "1" ||
		strings.TrimSpace(os.Getenv("CHATGPT_PROTOCOL_BROWSER_FIRST")) == "0"
	if pureFirst {
		result, pureErr := fn()
		if pureErr == nil {
			return result, nil
		}
		if !shouldFallbackToBrowserAfterPureHTTP(pureErr) {
			return nil, pureErr
		}
		w.log(fmt.Sprintf("纯 HTTP 协议模式未完成（%s），回退浏览器上下文重试", truncateText(pureErr.Error(), 160)))
	}
	seedID := strings.TrimSpace(w.email)
	if seedID == "" {
		seedID = w.deviceID
	}
	var result map[string]any
	var runErr error
	profile := browserProfileForSeed(w.userAgent, "", browserProfileSeed(w.proxy, seedID, "chatgpt-protocol", ""))
	browserErr := withBrowserProfile(w.proxy, true, "", "", profile, func(bctx context.Context) error {
		w.browserPage = &browserPage{ctx: bctx, humanBaseline: w.humanPace()}
		defer func() { w.browserPage = nil }()
		result, runErr = fn()
		if runErr != nil {
			return runErr
		}
		return nil
	})
	if runErr != nil {
		return nil, runErr
	}
	if browserErr != nil {
		w.log(fmt.Sprintf("浏览器上下文不可用（%s），改用纯 HTTP 协议模式", truncateText(browserErr.Error(), 140)))
		return fn()
	}
	return result, nil
}

// browserOpenPage syncs session cookies into the page and navigates it to target.
func (w *chatGPTProtocolRegister) browserOpenPage(target string) {
	if w.browserPage == nil {
		return
	}
	t := strings.TrimSpace(target)
	if t == "" {
		return
	}
	w.syncSessionToBrowser()
	current := w.browserPage.location()
	if current != t {
		if err := w.browserPage.navigate(t, 15*time.Second); err != nil {
			w.log(fmt.Sprintf("浏览器页面同步导航失败（继续）: %s", truncateText(err.Error(), 120)))
		}
	}
	w.exportBrowserCookies()
}

// syncBrowserAuthPage keeps the browser tab aligned with protocol auth steps
// only while browser Sentinel still works. After a Sentinel failure the pure
// HTTP session drives the flow on its own (the tab is still used for callback
// and session fetch attempts).
func (w *chatGPTProtocolRegister) syncBrowserAuthPage(target string) {
	if w.browserPage == nil || w.browserSentinelDisabled {
		return
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return
	}
	// The auth app is an SPA: it keeps one page/SDK instance and changes
	// auth_page steps client-side. Reloading the full auth bundle for every
	// protocol step wastes several MB and triggers extra risk checks. Keep the
	// existing auth tab as long as both the current and target URLs are on
	// auth.openai.com; only navigate when crossing origins or entering auth.
	current := strings.ToLower(w.browserPage.location())
	if strings.Contains(current, "auth.openai.com") && strings.Contains(strings.ToLower(target), "auth.openai.com") {
		w.syncSessionToBrowser()
		w.exportBrowserCookies()
		return
	}
	w.browserOpenPage(target)
}
