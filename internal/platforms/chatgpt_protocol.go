package platforms

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// OTP triggers (email-otp/send, resend, password send-otp) are globally paced,
// mirroring the Python implementation's _pace_otp_trigger() anti-burst guard.
// Without this, high-concurrency batches fire dozens of OTP emails at once and
// trigger OpenAI rate_limit_exceeded / risk controls.
const chatGPTOtpTriggerMinInterval = 1500 * time.Millisecond

var (
	chatGPTOtpTriggerMu     sync.Mutex
	chatGPTOtpLastTriggerAt time.Time
)

func paceChatGPTOtpTrigger(cancelCheck func() bool) error {
	chatGPTOtpTriggerMu.Lock()
	defer chatGPTOtpTriggerMu.Unlock()
	if !chatGPTOtpLastTriggerAt.IsZero() {
		minInterval := chatGPTOtpTriggerMinInterval + time.Duration(randIntRange(0, 700))*time.Millisecond
		wait := minInterval - time.Since(chatGPTOtpLastTriggerAt)
		for wait > 0 {
			if cancelCheck != nil && cancelCheck() {
				return fmt.Errorf("任务已取消")
			}
			step := 50 * time.Millisecond
			if wait < step {
				step = wait
			}
			time.Sleep(step)
			wait -= step
		}
	}
	if cancelCheck != nil && cancelCheck() {
		return fmt.Errorf("任务已取消")
	}
	chatGPTOtpLastTriggerAt = time.Now()
	return nil
}

var chatGPTFirstNames = []string{
	"James", "John", "Robert", "Michael", "David", "William", "Richard",
	"Joseph", "Thomas", "Daniel", "Matthew", "Anthony", "Mary", "Linda",
	"Jennifer", "Sarah", "Jessica", "Elizabeth",
}
var chatGPTLastNames = []string{
	"Smith", "Johnson", "Williams", "Brown", "Jones", "Garcia", "Miller",
	"Davis", "Wilson", "Anderson", "Taylor", "Thomas", "Moore", "Martin",
	"Lee", "White",
}

func chatGPTRandomProfile() (string, string) {
	name := randomFrom(chatGPTFirstNames) + " " + randomFrom(chatGPTLastNames)
	age := randIntRange(24, 36)
	// Add a random day offset so accounts don't all share the exact
	// age*365-day birthday pattern (anti-clustering fingerprint).
	birth := time.Now().AddDate(0, 0, -(age*365 + randIntRange(0, 364)))
	return name, birth.Format("2006-01-02")
}

// ---------------------------------------------------------------------------
// Sentinel token generator (pure-Go equivalent of _SentinelTokenGenerator)
// ---------------------------------------------------------------------------

type sentinelTokenGenerator struct {
	userAgent string
	sid       string
}

func newSentinelTokenGenerator(userAgent string) *sentinelTokenGenerator {
	return &sentinelTokenGenerator{userAgent: userAgent, sid: uuidV4()}
}

func fnv1a32(text string) string {
	var h uint32 = 2166136261
	for _, r := range text {
		h ^= uint32(r)
		h *= 16777619
	}
	h ^= h >> 16
	h *= 2246822507
	h ^= h >> 13
	h *= 3266489909
	h ^= h >> 16
	return fmt.Sprintf("%08x", h)
}

func sentinelEncode(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		raw = []byte("null")
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func (g *sentinelTokenGenerator) referenceFingerprint() []any {
	now := time.Now()
	perfNow := float64(time.Now().UnixMilli()) - 1000000 + 1000 + randFloat()*4000
	perfNow = float64(int(perfNow*10+0.5)) / 10
	timeOrigin := float64(time.Now().UnixMilli()) - 50000
	timeOrigin = float64(int(timeOrigin*10+0.5)) / 10
	return []any{
		3000,
		now.Format("2006-01-02 15:04:05.999999999 -0700 MST"),
		4294705152,
		0,
		g.userAgent,
		sentinelSDKURL(),
		nil,
		"en-US",
		"en-US,en",
		0,
		"webkitTemporaryStorage\u2212undefined",
		"location",
		"Object",
		perfNow,
		g.sid,
		"",
		8,
		timeOrigin,
		0,
		0,
		0,
		0,
		0,
		0,
		0,
	}
}

func (g *sentinelTokenGenerator) solveReferencePow(seed, difficulty string, data []any) string {
	started := time.Now()
	target := difficulty
	if target == "" {
		target = "0"
	}
	for nonce := 0; nonce < 500000; nonce++ {
		data[3] = nonce
		data[9] = float64(time.Since(started).Microseconds()) / 1000.0
		encoded := sentinelEncode(data)
		digest := fnv1a32(seed + encoded)
		cmpLen := len(target)
		if cmpLen > len(digest) {
			cmpLen = len(digest)
		}
		if digest[:cmpLen] <= target {
			return encoded + "~S"
		}
	}
	return sentinelEncode("e")
}

func (g *sentinelTokenGenerator) requirements() string {
	config := g.referenceFingerprint()
	config[3] = 1
	config[9] = float64(int((5+randFloat()*45)*100+0.5)) / 100
	return "gAAAAAC" + g.solveReferencePow(fmt.Sprintf("%v", randFloat()), "0", config)
}

func (g *sentinelTokenGenerator) enforcement(seed, difficulty string) string {
	return "gAAAAAB" + g.solveReferencePow(seed, difficulty, g.referenceFingerprint())
}

// ---------------------------------------------------------------------------
// Sentinel client
// ---------------------------------------------------------------------------

type openAISentinelClient struct {
	client    *httpClient
	userAgent string
	proxy     string
	log       func(string)
}

func newOpenAISentinelClient(client *httpClient, userAgent, proxy string, log func(string)) *openAISentinelClient {
	if log == nil {
		log = func(string) {}
	}
	return &openAISentinelClient{client: client, userAgent: userAgent, proxy: proxy, log: log}
}

func responseErrorText(resp *httpResponse, payload map[string]any) string {
	if len(payload) == 0 && resp != nil {
		payload = resp.jsonMap()
	}
	if errVal, ok := payload["error"]; ok {
		if em, ok := errVal.(map[string]any); ok {
			code := strings.TrimSpace(strVal(em["code"]))
			message := strings.TrimSpace(strVal(em["message"]))
			if code != "" && message != "" && !strings.Contains(message, code) {
				return code + ": " + message
			}
			if message != "" || code != "" {
				return firstNonEmptyStr(message, code)
			}
		} else if es, ok := errVal.(string); ok && es != "" {
			return es
		}
	}
	if resp != nil {
		if text := strings.TrimSpace(resp.Text); text != "" {
			return truncateText(text, 300)
		}
	}
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	return fmt.Sprintf("HTTP %d", status)
}

// buildLegacyHeader mirrors OpenAI SentinelClient._build_legacy_header.
func (s *openAISentinelClient) buildLegacyHeader(deviceID, flow string) (string, error) {
	generator := newSentinelTokenGenerator(s.userAgent)
	proof := generator.requirements()
	body := map[string]any{"p": proof, "id": deviceID, "flow": flow}
	resp, err := s.client.postJSON(sentinelReqURL(), body, map[string]string{
		"accept":       "*/*",
		"content-type": "text/plain;charset=UTF-8",
		"origin":       sentinelBase,
		"referer":      sentinelFrameURL(),
	}, true)
	if err != nil {
		return "", err
	}
	payload := resp.jsonMap()
	challenge := strings.TrimSpace(strVal(payload["token"]))
	if resp.StatusCode >= 400 || challenge == "" {
		return "", fmt.Errorf("Sentinel challenge 获取失败: %s", responseErrorText(resp, payload))
	}
	enforcement := proof
	powInfo := mapVal(payload["proofofwork"])
	if coreTruthy(powInfo["required"]) && strings.TrimSpace(strVal(powInfo["seed"])) != "" {
		enforcement = generator.enforcement(strVal(powInfo["seed"]), firstNonEmptyStr(powInfo["difficulty"], "0"))
	}
	token := map[string]any{
		"p": enforcement, "t": "", "c": challenge, "id": deviceID, "flow": flow,
	}
	return marshalCompact(token), nil
}

func (s *openAISentinelClient) buildHeaders(deviceID, flow string) (map[string]string, error) {
	header, err := s.buildLegacyHeader(deviceID, flow)
	if err != nil {
		return nil, err
	}
	return map[string]string{"openai-sentinel-token": header}, nil
}

// ---------------------------------------------------------------------------
// ChatGPTProtocolRegister
// ---------------------------------------------------------------------------

// Keep this aligned with the installed Chrome major version used by
// chromedp; a stale UA creates a UA/Client-Hints mismatch fingerprint.
const chatGPTProtocolUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36"

type chatGPTProtocolRegister struct {
	proxy            string
	email            string
	otpCallback      func() (string, error)
	logFn            func(string)
	cancelCheck      func() bool
	enable2FA        bool
	session          *httpClient
	userAgent        string
	deviceID         string
	sentinel         *openAISentinelClient
	authPageURL      string
	refreshBeforeIDs func()
	browserPage      *browserPage
	// browserSentinelDisabled is set after the browser Sentinel SDK fails once
	// for this worker. Subsequent auth calls use the pure-Go Sentinel generator
	// immediately instead of paying another SDK wait timeout, and skip page
	// synchronization that would only fail with the same broken browser tab.
	browserSentinelDisabled bool
	humanBaseline           float64
}

func newChatGPTProtocolRegister(proxy string, otpCallback func() (string, error), logFn func(string), cancelCheck func() bool) *chatGPTProtocolRegister {
	if logFn == nil {
		logFn = func(string) {}
	}
	if cancelCheck == nil {
		cancelCheck = func() bool { return false }
	}
	client := newHTTPClient(proxy, 60*time.Second, false)
	client.ua = chatGPTProtocolUA
	worker := &chatGPTProtocolRegister{
		proxy:         strings.TrimSpace(proxy),
		otpCallback:   otpCallback,
		logFn:         logFn,
		cancelCheck:   cancelCheck,
		session:       client,
		userAgent:     chatGPTProtocolUA,
		deviceID:      uuidV4(),
		humanBaseline: newHumanBaseline(),
	}
	worker.sentinel = newOpenAISentinelClient(client, worker.userAgent, worker.proxy, logFn)
	return worker
}

func (w *chatGPTProtocolRegister) log(message string) { w.logFn(message) }

func (w *chatGPTProtocolRegister) checkCancelled() error {
	if w.cancelCheck != nil && w.cancelCheck() {
		return fmt.Errorf("任务已取消")
	}
	return nil
}

func (w *chatGPTProtocolRegister) isCancelled() bool {
	return w.cancelCheck != nil && w.cancelCheck()
}

func (w *chatGPTProtocolRegister) stepDelay() error {
	humanActionSleep(humanDelayStep, w.humanPace(), w.isCancelled)
	return w.checkCancelled()
}

func (w *chatGPTProtocolRegister) commonHeaders(referer string) map[string]string {
	return map[string]string{
		"accept":       "application/json",
		"content-type": "application/json",
		"origin":       openAIAuth,
		"referer":      referer,
		"user-agent":   w.userAgent,
	}
}

func (w *chatGPTProtocolRegister) syncDeviceID() string {
	if cookieDevice := strings.TrimSpace(w.session.jar.value("oai-did")); cookieDevice != "" {
		w.deviceID = cookieDevice
	}
	return w.deviceID
}

func authPageTokenFromURL(rawurl string) string {
	values := parseURLQuery(rawurl)
	return strings.TrimSpace(queryFirst(values, "auth_page"))
}

func (w *chatGPTProtocolRegister) authScopedURL(currentURL, target string) string {
	u := urlJoin(openAIAuth, strings.TrimSpace(target))
	token := authPageTokenFromURL(currentURL)
	if token == "" || strings.Contains(u, "auth_page=") {
		return u
	}
	parsed, err := url.Parse(u)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "auth.openai.com") {
		return u
	}
	q := parsed.Query()
	q.Set("auth_page", token)
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func (w *chatGPTProtocolRegister) rememberAuthURL(resp *httpResponse, fallback string) string {
	u := ""
	if resp != nil {
		u = strings.TrimSpace(resp.URL)
	}
	if u == "" {
		u = strings.TrimSpace(fallback)
	}
	if u != "" {
		w.authPageURL = u
	}
	return u
}

func (w *chatGPTProtocolRegister) followAuthorizeChain(location string) (string, error) {
	current := strings.TrimSpace(location)
	if current == "" {
		return "", nil
	}
	if err := w.stepDelay(); err != nil {
		return "", err
	}
	for range 15 {
		if current == "" {
			return "", nil
		}
		if err := w.checkCancelled(); err != nil {
			return "", err
		}
		requested := urlJoin(openAIAuth, current)
		resp, err := w.session.get(requested, map[string]string{"user-agent": w.userAgent}, false)
		if err != nil {
			return "", err
		}
		next := strings.TrimSpace(resp.header("location"))
		if next == "" {
			if resp.URL != "" {
				return resp.URL, nil
			}
			return requested, nil
		}
		current = next
	}
	return "", fmt.Errorf("OpenAI 授权重定向次数过多")
}

func (w *chatGPTProtocolRegister) authStepInfo(payload map[string]any) (string, string) {
	data := payload
	if data == nil {
		data = map[string]any{}
	}
	page := mapVal(data["page"])
	inner := mapVal(page["payload"])
	pageType := strings.TrimSpace(firstNonEmptyStr(page["type"], data["type"]))
	continueURL := ""
	for _, source := range []map[string]any{data, page, inner} {
		if len(source) == 0 {
			continue
		}
		for _, key := range []string{"continue_url", "continueUrl", "external_url", "url"} {
			if value, ok := source[key].(string); ok && strings.TrimSpace(value) != "" {
				continueURL = strings.TrimSpace(value)
				break
			}
		}
		if continueURL != "" {
			break
		}
	}
	return pageType, continueURL
}

func (w *chatGPTProtocolRegister) initializeSignup(email string) (string, error) {
	if w.browserPage != nil {
		return w.browserInitializeSignup(email)
	}
	w.log("初始化 ChatGPT 协议注册会话...")
	uaHeaders := map[string]string{"user-agent": w.userAgent}
	// Skip the full chatgpt.com homepage (≈190 KB per attempt) unless the
	// direct CSRF request fails (e.g. Cloudflare/session cookie bootstrap).
	if err := w.stepDelay(); err != nil {
		return "", err
	}
	csrfResp, csrfErr := w.session.get(chatGPTApp+"/api/auth/csrf", uaHeaders, true)
	var csrfPayload map[string]any
	var csrfToken string
	if csrfErr == nil && csrfResp != nil {
		csrfPayload = csrfResp.jsonMap()
		csrfToken = strings.TrimSpace(strVal(csrfPayload["csrfToken"]))
	}
	if csrfErr != nil || csrfResp == nil || csrfResp.StatusCode != 200 || csrfToken == "" {
		if err := w.stepDelay(); err != nil {
			return "", err
		}
		home, err := w.session.get(chatGPTApp, uaHeaders, true)
		if err != nil {
			if csrfErr != nil {
				return "", csrfErr
			}
			return "", err
		}
		if home.StatusCode >= 400 {
			return "", fmt.Errorf("ChatGPT 首页访问失败: %s", responseErrorText(home, nil))
		}
		csrfResp, err = w.session.get(chatGPTApp+"/api/auth/csrf", uaHeaders, true)
		if err != nil {
			return "", err
		}
		csrfPayload = csrfResp.jsonMap()
		csrfToken = strings.TrimSpace(strVal(csrfPayload["csrfToken"]))
		if csrfResp.StatusCode != 200 || csrfToken == "" {
			return "", fmt.Errorf("CSRF 获取失败: %s", responseErrorText(csrfResp, csrfPayload))
		}
	}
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
	if err := w.stepDelay(); err != nil {
		return "", err
	}
	signinResp, err := w.session.postForm(chatGPTApp+"/api/auth/signin/openai?"+query.Encode(), form, map[string]string{
		"accept":     "application/json",
		"origin":     chatGPTApp,
		"referer":    chatGPTApp + "/",
		"user-agent": w.userAgent,
	}, false)
	if err != nil {
		return "", err
	}
	signinPayload := signinResp.jsonMap()
	location := firstNonEmptyStr(signinPayload["url"], signinResp.header("location"))
	if signinResp.StatusCode >= 400 || location == "" {
		return "", fmt.Errorf("OpenAI 注册授权初始化失败: %s", responseErrorText(signinResp, signinPayload))
	}
	finalURL, err := w.followAuthorizeChain(location)
	if err != nil {
		return "", err
	}
	w.syncDeviceID()
	w.authPageURL = finalURL
	return finalURL, nil
}

func (w *chatGPTProtocolRegister) registerPassword(email, password string) (map[string]any, error) {
	if err := w.stepDelay(); err != nil {
		return nil, err
	}
	w.syncDeviceID()
	targetReferer := w.authPageURL
	if targetReferer == "" {
		targetReferer = openAIAuth + "/create-account/password"
	}
	headers := w.commonHeaders(targetReferer)
	if w.browserPage != nil {
		w.syncBrowserAuthPage(targetReferer)
	}
	sentinelHeaders, err := w.sentinelHeaders("username_password_create")
	if err != nil {
		return nil, err
	}
	for k, v := range sentinelHeaders {
		headers[k] = v
	}
	resp, err := w.session.postJSON(openAIAPIEndpoints["register"], map[string]any{
		"password": password, "username": email,
	}, headers, true)
	if err != nil {
		return nil, err
	}
	payload := resp.jsonMap()
	if resp.StatusCode >= 400 || !isEmptyValue(payload["error"]) {
		return nil, fmt.Errorf("设置 ChatGPT 密码失败: %s", responseErrorText(resp, payload))
	}
	return payload, nil
}

func (w *chatGPTProtocolRegister) preparePasswordRegistration(email, password, referer string) (string, error) {
	currentAuthURL := strings.TrimSpace(referer)
	if currentAuthURL == "" {
		currentAuthURL = w.authPageURL
	}
	passwordURL := w.authScopedURL(currentAuthURL, "/create-account/password")
	if err := w.stepDelay(); err != nil {
		return "", err
	}
	response, err := w.session.get(passwordURL, map[string]string{
		"referer":    firstNonEmptyStr(currentAuthURL, openAIAuth+"/email-verification"),
		"user-agent": w.userAgent,
	}, true)
	if err != nil {
		return "", err
	}
	if response.StatusCode >= 400 {
		return "", fmt.Errorf("ChatGPT 密码设置页访问失败: %s", responseErrorText(response, nil))
	}
	currentAuthURL = w.rememberAuthURL(response, passwordURL)
	w.syncDeviceID()
	if err := paceChatGPTOtpTrigger(w.isCancelled); err != nil {
		return "", err
	}
	passwordResult, err := w.registerPassword(email, password)
	if err != nil {
		return "", err
	}
	continueURL := strings.TrimSpace(strVal(passwordResult["continue_url"]))
	if continueURL == "" {
		return "", fmt.Errorf("设置 ChatGPT 密码成功但缺少验证码跳转地址")
	}
	otpSendURL := urlJoin(openAIAuth, continueURL)
	if err := w.stepDelay(); err != nil {
		return "", err
	}
	sendResp, err := w.session.get(otpSendURL, map[string]string{
		"referer":    firstNonEmptyStr(currentAuthURL, passwordURL),
		"user-agent": w.userAgent,
	}, true)
	if err != nil {
		return "", err
	}
	if sendResp.StatusCode >= 400 {
		return "", fmt.Errorf("ChatGPT 验证码发送失败: %s", responseErrorText(sendResp, nil))
	}
	w.syncDeviceID()
	return w.rememberAuthURL(sendResp, otpSendURL), nil
}

func (w *chatGPTProtocolRegister) resendOTP(otpPageURL string) error {
	if err := paceChatGPTOtpTrigger(w.isCancelled); err != nil {
		return err
	}
	referer := firstNonEmptyStr(otpPageURL, w.authPageURL, openAIAuth+"/email-verification")
	headers := w.commonHeaders(referer)
	lastError := "重新发送邮箱验证码失败"
	type attempt struct {
		path    string
		payload any
	}
	for _, item := range []attempt{
		{"/api/accounts/email-otp/resend", nil},
		{"/api/accounts/passwordless/send-otp", map[string]any{}},
	} {
		if err := w.stepDelay(); err != nil {
			return err
		}
		resp, err := w.session.postJSON(openAIAuth+item.path, item.payload, headers, false)
		if err != nil {
			lastError = err.Error()
			continue
		}
		payload := resp.jsonMap()
		status := resp.StatusCode
		if (status == 200 || status == 201 || status == 204) && isEmptyValue(payload["error"]) && payload["success"] != false {
			w.log("邮箱验证码已重新发送")
			return nil
		}
		lastError = responseErrorText(resp, payload)
		if status == 400 || status == 404 || status == 405 || status == 409 {
			continue
		}
		return fmt.Errorf("重新发送邮箱验证码失败: %s", lastError)
	}
	return fmt.Errorf("重新发送邮箱验证码失败: %s", lastError)
}

func (w *chatGPTProtocolRegister) validateOTP(code, referer string) (map[string]any, error) {
	if err := w.stepDelay(); err != nil {
		return nil, err
	}
	w.syncDeviceID()
	target := firstNonEmptyStr(referer, w.authPageURL, openAIAuth+"/email-verification")
	headers := w.commonHeaders(target)
	if w.browserPage != nil {
		w.syncBrowserAuthPage(target)
	}
	sentinelHeaders, err := w.sentinelHeaders("email_otp_validate")
	if err != nil {
		return nil, err
	}
	for k, v := range sentinelHeaders {
		headers[k] = v
	}
	resp, err := w.session.postJSON(openAIAPIEndpoints["validate_otp"], map[string]any{"code": code}, headers, true)
	if err != nil {
		return nil, err
	}
	payload := resp.jsonMap()
	if resp.StatusCode >= 400 || !isEmptyValue(payload["error"]) {
		return nil, fmt.Errorf("邮箱验证码校验失败: %s", responseErrorText(resp, payload))
	}
	return payload, nil
}

func (w *chatGPTProtocolRegister) waitAndValidateOTP(otpPageURL string) (map[string]any, error) {
	lastError := ""
	for attempt := 1; attempt <= 3; attempt++ {
		if err := w.checkCancelled(); err != nil {
			return nil, err
		}
		code := ""
		if w.otpCallback != nil {
			value, err := w.otpCallback()
			if err != nil {
				return nil, err
			}
			code = strings.TrimSpace(value)
		}
		if code == "" {
			return nil, fmt.Errorf("未收到 Outlook 验证码")
		}
		validation, err := w.validateOTP(code, otpPageURL)
		if err == nil {
			w.log("邮箱验证码校验通过")
			return validation, nil
		}
		lastError = err.Error()
		lowered := strings.ToLower(lastError)
		retryable := strings.Contains(lowered, "wrong_email_otp_code") ||
			strings.Contains(lastError, "邮箱验证码校验失败") ||
			strings.Contains(lowered, "invalid code") ||
			strings.Contains(lowered, "incorrect code") ||
			strings.Contains(lowered, "expired")
		if !retryable || attempt >= 3 {
			return nil, err
		}
		w.log(fmt.Sprintf("邮箱验证码无效或已过期，重新发送后重试 (%d/3): %s", attempt, truncateText(lastError, 160)))
		if w.refreshBeforeIDs != nil {
			w.refreshBeforeIDs()
		}
		if err := w.resendOTP(otpPageURL); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("邮箱验证码校验失败: %s", lastError)
}

func (w *chatGPTProtocolRegister) createAccount(name, birthdate, referer, refreshURL, refreshReferer string) (map[string]any, error) {
	lastError := ""
	for attempt := 0; attempt < 3; attempt++ {
		if err := w.stepDelay(); err != nil {
			return nil, err
		}
		w.syncDeviceID()
		targetReferer := referer
		if targetReferer == "" {
			targetReferer = w.authPageURL
		}
		if targetReferer == "" {
			targetReferer = openAIAuth + "/about-you"
		}
		headers := w.commonHeaders(targetReferer)
		if w.browserPage != nil {
			w.syncBrowserAuthPage(targetReferer)
		}
		sentinelHeaders, err := w.sentinelHeaders("oauth_create_account")
		if err != nil {
			return nil, err
		}
		for k, v := range sentinelHeaders {
			headers[k] = v
		}
		resp, err := w.session.postJSON(openAIAPIEndpoints["create_account"], map[string]any{
			"name": name, "birthdate": birthdate,
		}, headers, true)
		if err != nil {
			lastError = err.Error()
		} else {
			payload := resp.jsonMap()
			if resp.StatusCode < 400 && isEmptyValue(payload["error"]) {
				return payload, nil
			}
			lastError = responseErrorText(resp, payload)
		}
		if attempt >= 2 {
			break
		}
		lowered := strings.ToLower(lastError)
		if strings.Contains(lowered, "registration_disallowed") {
			w.log(fmt.Sprintf("创建账号被临时拒绝，正在重试 (%d/3)...", attempt+1))
			continue
		}
		if strings.Contains(lowered, "invalid_auth_step") && refreshURL != "" {
			w.log(fmt.Sprintf("创建账号会话步骤失效，刷新资料页后重试 (%d/3)...", attempt+1))
			extraHeaders := map[string]string{
				"referer":    firstNonEmptyStr(refreshReferer, w.authPageURL, openAIAuth+"/email-verification"),
				"user-agent": w.userAgent,
			}
			if refreshed, err := w.session.get(refreshURL, extraHeaders, true); err == nil {
				referer = w.rememberAuthURL(refreshed, refreshURL)
				w.syncDeviceID()
			} else {
				w.log(fmt.Sprintf("刷新资料页失败: %s", truncateText(err.Error(), 120)))
			}
			continue
		}
		break
	}
	return nil, fmt.Errorf("创建 ChatGPT 账号失败: %s", lastError)
}

func (w *chatGPTProtocolRegister) sessionResult(email, password string) (map[string]any, error) {
	var lastResp *httpResponse
	payload := map[string]any{}
	accessToken := ""
	// Try the direct protocol session request first. The browser tab's
	// /api/auth/session fetch was taking ~6s and failing consistently before
	// the protocol fallback succeeded in <1s. Keep the browser path only as a
	// fallback if all protocol attempts fail.
	for attempt := 0; accessToken == "" && attempt < 3; attempt++ {
		if err := w.stepDelay(); err != nil {
			return nil, err
		}
		resp, err := w.session.get(chatGPTApp+"/api/auth/session", map[string]string{"user-agent": w.userAgent}, true)
		if err != nil {
			lastResp = nil
			continue
		}
		lastResp = resp
		payload = resp.jsonMap()
		accessToken = strings.TrimSpace(strVal(payload["accessToken"]))
		if resp.StatusCode == 200 && accessToken != "" {
			break
		}
	}
	if accessToken == "" && w.browserPage != nil && !w.browserSentinelDisabled {
		if err := w.stepDelay(); err != nil {
			return nil, err
		}
		w.log("协议请求获取 session 失败，尝试浏览器上下文兜底")
		if browserPayload := w.browserSessionPayload(); browserPayload != nil {
			payload = browserPayload
			accessToken = strings.TrimSpace(strVal(payload["accessToken"]))
		} else {
			w.log("浏览器上下文获取 session 失败")
		}
	}
	if accessToken == "" {
		detail := "未返回 accessToken"
		if lastResp != nil {
			detail = responseErrorText(lastResp, payload)
		}
		return nil, fmt.Errorf("注册完成但获取 ChatGPT session 失败: %s", detail)
	}
	account := mapVal(payload["account"])
	claims := decodeJWTPayload(accessToken)
	authClaims := mapVal(claims["https://api.openai.com/auth"])
	accountID := firstNonEmptyStr(authClaims["chatgpt_account_id"], account["id"])
	workspaceID := firstNonEmptyStr(authClaims["organization_id"], accountID)
	cookies := map[string]any{}
	for k, v := range w.session.jar.dict() {
		cookies[k] = v
	}
	return map[string]any{
		"email":         email,
		"password":      password,
		"account_id":    accountID,
		"workspace_id":  workspaceID,
		"access_token":  accessToken,
		"session_token": strVal(payload["sessionToken"]),
		"refresh_token": "",
		"id_token":      "",
		"cookies":       cookies,
		"profile":       account,
		"expires_at":    payload["expires"],
	}, nil
}

func (w *chatGPTProtocolRegister) run(email, password string) (map[string]any, error) {
	w.email = strings.TrimSpace(email)
	return w.runWithOptionalBrowser(func() (map[string]any, error) {
		return w.runInner(email, password)
	})
}

func (w *chatGPTProtocolRegister) runInner(email, password string) (map[string]any, error) {
	if strings.TrimSpace(email) == "" {
		return nil, fmt.Errorf("协议注册缺少邮箱")
	}
	if w.otpCallback == nil {
		return nil, fmt.Errorf("协议注册缺少 Outlook 验证码回调")
	}
	if err := w.checkCancelled(); err != nil {
		return nil, err
	}
	w.log(fmt.Sprintf("开始 ChatGPT 协议注册: %s", email))
	authorizeURL, err := w.initializeSignup(email)
	if err != nil {
		return nil, err
	}
	var validation map[string]any
	otpPageURL := ""
	// Always try password registration first: a fresh email legitimately passes
	// through /email-verification?auth_page= before setting the password.
	// invalid_auth_step / user_exists means the email already has an account
	// (or was submitted earlier); never turn that into a login-as-new flow.
	otpPageURL, err = w.preparePasswordRegistration(email, password, authorizeURL)
	if err != nil {
		lowerErr := strings.ToLower(err.Error())
		if strings.Contains(lowerErr, "invalid_auth_step") || strings.Contains(lowerErr, "user_exists") ||
			strings.Contains(lowerErr, "already exists") || strings.Contains(lowerErr, "already registered") {
			w.log("检测到已有账号或邮箱已提交过注册，跳过该邮箱")
			return nil, fmt.Errorf("检测到已有账号或邮箱已提交过注册（%s），无法用于新账号注册，已归档并跳过该邮箱", truncateText(err.Error(), 120))
		}
		return nil, err
	}
	w.log("ChatGPT 登录密码设置成功，验证码已触发")
	w.log("等待 Outlook 验证码...")
	validation, err = w.waitAndValidateOTP(otpPageURL)
	if err != nil {
		return nil, err
	}
	nextPage, nextURLRaw := w.authStepInfo(validation)
	nextURL := ""
	if nextURLRaw != "" {
		nextURL = w.authScopedURL(firstNonEmptyStr(otpPageURL, w.authPageURL), nextURLRaw)
	}
	nextHost := ""
	nextPath := "/"
	if nextURL != "" {
		if parsed, err := url.Parse(nextURL); err == nil {
			nextHost = strings.ToLower(parsed.Hostname())
			nextPath = strings.TrimRight(parsed.Path, "/")
			if nextPath == "" {
				nextPath = "/"
			}
		}
	}
	pageKind := strings.ReplaceAll(strings.ToLower(nextPage), "-", "_")
	landing := ""
	if nextURL != "" {
		if nextHost == "chatgpt.com" || strings.HasPrefix(nextPath, "/api/auth/callback") {
			landing = "external_url"
		} else if nextPath == "/about-you" {
			landing = "about_you"
		} else if nextPath == "/workspace" || nextPath == "/consent" || nextPath == "/choose-an-account" ||
			nextPath == "/authorize/continue" || strings.HasPrefix(nextPath, "/workspace/") ||
			strings.HasPrefix(nextPath, "/consent/") || strings.HasPrefix(nextPath, "/sign-in-with-chatgpt/") {
			landing = "external_url"
		} else if strings.HasPrefix(nextPath, "/mfa-challenge") || nextPath == "/add-phone" {
			landing = "challenge"
		}
	}
	if landing == "" {
		switch pageKind {
		case "about_you":
			landing = "about_you"
		case "external_url", "callback", "complete", "oauth_callback":
			landing = "external_url"
		case "mfa_challenge", "add_phone":
			landing = "challenge"
		default:
			if nextURL == "" && (pageKind == "" || pageKind == "email_otp_verification") {
				landing = "about_you"
			}
		}
	}
	resolvedCallback := ""
	switch landing {
	case "about_you":
		aboutURL := nextURL
		if aboutURL == "" {
			aboutURL = w.authScopedURL(firstNonEmptyStr(otpPageURL, w.authPageURL), "/about-you")
		}
		if err := w.stepDelay(); err != nil {
			return nil, err
		}
		aboutResp, err := w.session.get(aboutURL, map[string]string{
			"referer":    firstNonEmptyStr(otpPageURL, openAIAuth+"/email-verification"),
			"user-agent": w.userAgent,
		}, true)
		if err != nil {
			return nil, err
		}
		if aboutResp.StatusCode >= 400 {
			return nil, fmt.Errorf("ChatGPT 资料页访问失败: %s", responseErrorText(aboutResp, nil))
		}
		aboutFinalURL := w.rememberAuthURL(aboutResp, aboutURL)
		aboutHost := ""
		aboutPath := "/"
		if parsed, err := url.Parse(aboutFinalURL); err == nil {
			aboutHost = strings.ToLower(parsed.Hostname())
			aboutPath = strings.TrimRight(parsed.Path, "/")
			if aboutPath == "" {
				aboutPath = "/"
			}
		}
		if aboutHost == "chatgpt.com" || strings.HasPrefix(aboutPath, "/api/auth/callback") {
			return nil, fmt.Errorf("检测到已有账号（OTP 校验后资料页直接跳转到 OAuth 回调，未创建新账号资料），已归档并跳过该邮箱")
		} else if aboutPath != "/about-you" {
			return nil, fmt.Errorf("ChatGPT 资料页未进入 about-you: %s", firstNonEmptyStr(aboutPath, "@"+aboutHost))
		} else {
			name, birthdate := chatGPTRandomProfile()
			created, err := w.createAccount(name, birthdate, aboutFinalURL, aboutURL, otpPageURL)
			if err != nil {
				return nil, err
			}
			w.log("ChatGPT 账号资料创建成功")
			if cb := strings.TrimSpace(strVal(created["continue_url"])); cb != "" {
				resolvedCallback = urlJoin(openAIAuth, cb)
			}
		}
	case "external_url":
		if nextURL == "" {
			return nil, fmt.Errorf("检测到已有账号（OTP 校验后进入已有认证回调但缺少回调地址），已归档并跳过该邮箱")
		}
		return nil, fmt.Errorf("检测到已有账号（OTP 校验后直接进入已有认证回调分支，未创建新账号资料），已归档并跳过该邮箱")
	case "challenge":
		lowerPage := strings.ToLower(pageKind)
		lowerPath := strings.ToLower(nextPath)
		// Diagnostic context for the new OpenAI signup MFA challenge step:
		// log factor payload + rendered page text so we can see whether the
		// challenge offers an email-OTP path we can complete automatically.
		pagePayload := mapVal(mapVal(validation["page"])["payload"])
		w.log("挑战步骤响应: " + truncateText(marshalCompact(pagePayload), 500))
		if lowerPage == "mfa_challenge" || strings.HasPrefix(lowerPath, "/mfa-challenge") {
			return nil, fmt.Errorf("检测到已有账号且已开启 2FA/MFA（mfa_challenge: %s），无法继续新账号注册，已归档并跳过该邮箱", nextPath)
		}
		if lowerPage == "add_phone" || lowerPath == "/add-phone" {
			return nil, fmt.Errorf("检测到已有账号或需要手机验证（add_phone: %s），无法继续新账号注册，已归档并跳过该邮箱", nextPath)
		}
		return nil, fmt.Errorf("OTP 校验后需要额外验证步骤: page=%s path=%s", firstNonEmptyStr(nextPage, "-"), firstNonEmptyStr(nextPath, "-"))
	default:
		return nil, fmt.Errorf("OTP 校验后进入未预期的认证步骤: page=%s path=%s", firstNonEmptyStr(nextPage, "-"), firstNonEmptyStr(nextPath, "-"))
	}
	if resolvedCallback != "" {
		if err := w.stepDelay(); err != nil {
			return nil, err
		}
		if _, err := w.session.get(resolvedCallback, map[string]string{"user-agent": w.userAgent}, true); err != nil {
			w.log(fmt.Sprintf("跟随 OAuth callback 失败（继续获取 session）: %s", truncateText(err.Error(), 120)))
		}
	}
	result, err := w.sessionResult(email, password)
	if err != nil {
		return nil, err
	}
	w.log("ChatGPT 协议注册完成并已获取 session")
	return result, nil
}

// ---------------------------------------------------------------------------
// Protocol login (platforms/chatgpt/protocol_login.py)
// ---------------------------------------------------------------------------

var mfaChallengeRe = regexp.MustCompile(`(?i)/mfa[-_]challenge/([^/?#]+)`)

func protocolLoginStep(data map[string]any) (string, string) {
	payload := data
	if payload == nil {
		payload = map[string]any{}
	}
	page := mapVal(payload["page"])
	inner := mapVal(page["payload"])
	pageType := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(firstNonEmptyStr(page["type"], payload["type"]))), "-", "_")
	u := ""
	for _, source := range []map[string]any{payload, page, inner} {
		if len(source) == 0 {
			continue
		}
		for _, key := range []string{"continue_url", "external_url", "redirect_url", "url"} {
			if v := strVal(source[key]); v != "" {
				u = strings.TrimSpace(v)
				break
			}
		}
		if u != "" {
			break
		}
	}
	if u != "" {
		u = urlJoin(openAIAuth+"/", u)
	}
	return pageType, u
}

func mfaFactorIDFromPayload(pageType, currentURL string, payload map[string]any) string {
	if m := mfaChallengeRe.FindStringSubmatch(currentURL); len(m) > 1 {
		return m[1]
	}
	data := payload
	if data == nil {
		data = map[string]any{}
	}
	page := mapVal(data["page"])
	inner := mapVal(page["payload"])
	for _, source := range []map[string]any{data, page, inner} {
		factor := firstNonEmptyStr(source["factor_id"], source["factorId"])
		if factor == "" {
			typ := strings.ToLower(strVal(source["type"]))
			if typ == "mfa" || typ == "mfa_challenge" || typ == "totp" {
				factor = strVal(source["id"])
			}
		}
		if factor != "" {
			return strings.TrimSpace(factor)
		}
	}
	return ""
}

func normalizeLoginAuthorizeURL(authorizeURL, deviceID string) string {
	parsed, err := url.Parse(strings.TrimSpace(authorizeURL))
	if err != nil || !strings.EqualFold(parsed.Hostname(), "auth.openai.com") {
		return authorizeURL
	}
	values := parsed.Query()
	required := map[string]string{
		"ext-oai-did":                 deviceID,
		"screen_hint":                 "login_or_signup",
		"ui_locales":                  "en-US",
		"ccaps":                       "login_methods chatgpt_login_finalizer_v1",
		"auth_return_target_category": "chatgpt_home",
	}
	changed := false
	for k, v := range required {
		if v != "" && values.Get(k) == "" {
			values.Set(k, v)
			changed = true
		}
	}
	if !changed {
		return authorizeURL
	}
	parsed.RawQuery = values.Encode()
	return parsed.String()
}

func (w *chatGPTProtocolRegister) authPost(path string, body any, referer, flow string) (map[string]any, error) {
	w.syncDeviceID()
	headers := w.commonHeaders(referer)
	if flow != "" {
		if w.browserPage != nil {
			w.syncBrowserAuthPage(referer)
		}
		sentinelHeaders, err := w.sentinelHeaders(flow)
		if err != nil {
			return nil, err
		}
		for k, v := range sentinelHeaders {
			headers[k] = v
		}
	}
	resp, err := w.session.postJSON(openAIAuth+path, body, headers, false)
	if err != nil {
		return nil, err
	}
	payload := resp.jsonMap()
	if resp.StatusCode >= 400 || !isEmptyValue(payload["error"]) || payload["success"] == false {
		return nil, fmt.Errorf("登录接口 %s 失败: %s", path, responseErrorText(resp, payload))
	}
	return payload, nil
}

func (w *chatGPTProtocolRegister) bootstrapLoginSession(email string) (string, error) {
	if w.browserPage != nil {
		return w.browserBootstrapLoginSession(email)
	}
	csrfResp, err := w.session.get(chatGPTApp+"/api/auth/csrf", map[string]string{"user-agent": w.userAgent}, true)
	if err != nil {
		return "", err
	}
	csrfToken := strings.TrimSpace(strVal(csrfResp.jsonMap()["csrfToken"]))
	if csrfResp.StatusCode != 200 || csrfToken == "" {
		return "", fmt.Errorf("登录初始化失败: 未获取到 CSRF token")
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
	resp, err := w.session.postForm(chatGPTApp+"/api/auth/signin/openai?"+query.Encode(), form, map[string]string{
		"accept":     "application/json",
		"origin":     chatGPTApp,
		"referer":    chatGPTApp + "/",
		"user-agent": w.userAgent,
	}, false)
	if err != nil {
		return "", err
	}
	data := resp.jsonMap()
	authorizeURL := strings.TrimSpace(strVal(data["url"]))
	if resp.StatusCode >= 400 || authorizeURL == "" {
		return "", fmt.Errorf("登录初始化失败: %s", firstNonEmptyStr(truncateText(resp.Text, 200), "未返回授权地址"))
	}
	authorizeURL = normalizeLoginAuthorizeURL(authorizeURL, w.deviceID)
	finalURL, err := w.followAuthorizeChain(authorizeURL)
	if err != nil {
		return "", err
	}
	w.syncDeviceID()
	w.authPageURL = finalURL
	return finalURL, nil
}

func (w *chatGPTProtocolRegister) sendEmailOTP() error {
	if err := paceChatGPTOtpTrigger(w.isCancelled); err != nil {
		return err
	}
	referer := openAIAuth + "/email-verification"
	for _, item := range []struct {
		path    string
		payload any
	}{
		{"/api/accounts/email-otp/send", nil},
		{"/api/accounts/email-otp/resend", nil},
		{"/api/accounts/passwordless/send-otp", map[string]any{}},
	} {
		headers := w.commonHeaders(referer)
		resp, err := w.session.postJSON(openAIAuth+item.path, item.payload, headers, false)
		if err != nil {
			continue
		}
		if resp.StatusCode == 200 || resp.StatusCode == 201 || resp.StatusCode == 204 {
			w.log("邮箱验证码已发送")
			return nil
		}
	}
	return fmt.Errorf("无法触发邮箱验证码发送")
}

func (w *chatGPTProtocolRegister) completeCallback(continueURL string) error {
	u := strings.TrimSpace(continueURL)
	if u == "" {
		return fmt.Errorf("登录未返回可继续的 OAuth 回调地址")
	}
	// Prefer completing the OAuth callback in the HTTP protocol session: the
	// session already holds the auth state cookies and avoids flaky/dead browser
	// tabs (chromedp context timeouts) consuming single-use callback codes.
	var httpErr error
	if resp, err := w.session.get(u, map[string]string{"user-agent": w.userAgent}, true); err != nil {
		httpErr = err
	} else if resp != nil && resp.StatusCode < 400 {
		w.syncDeviceID()
		if w.browserPage != nil {
			w.exportBrowserCookies()
		}
		return nil
	} else if resp != nil {
		httpErr = fmt.Errorf("协议回调请求失败 HTTP %d", resp.StatusCode)
	}
	if w.browserPage != nil && !w.browserSentinelDisabled {
		msg := "未知错误"
		if httpErr != nil {
			msg = httpErr.Error()
		}
		w.log("协议回调未完成，尝试浏览器回调: " + truncateText(msg, 140))
		if err := w.browserCompleteCallback(u); err == nil {
			w.syncDeviceID()
			return nil
		} else {
			w.log("浏览器回调未完成: " + truncateText(err.Error(), 140))
		}
	}
	if httpErr != nil {
		return httpErr
	}
	return fmt.Errorf("OAuth 回调未完成")
}

func (w *chatGPTProtocolRegister) loginExisting(opts protocolLoginOptions) (map[string]any, error) {
	email := strings.TrimSpace(opts.Email)
	password := opts.Password
	secret := normalizeTOTPSecret(opts.TOTPSecret)
	w.log(fmt.Sprintf("开始协议登录: %s", email))
	if err := w.checkCancelled(); err != nil {
		return nil, err
	}
	finalURL, err := w.bootstrapLoginSession(email)
	if err != nil {
		return nil, err
	}
	currentURL := finalURL
	authMode := ""
	data := map[string]any{"continue_url": finalURL}
	passwordUsed := false
	passwordAttempted := false
	passwordError := ""
	otpUsed := false
	mfaUsed := false
	visited := map[string]bool{}
	for range 10 {
		if err := w.checkCancelled(); err != nil {
			return nil, err
		}
		pageType, nextURL := protocolLoginStep(data)
		if nextURL != "" {
			currentURL = nextURL
		}
		signature := pageType + "|" + currentURL
		if visited[signature] {
			return nil, fmt.Errorf("登录状态重复: page=%s url=%s", firstNonEmptyStr(pageType, "-"), truncateText(currentURL, 120))
		}
		visited[signature] = true
		host := ""
		path := "/"
		if parsed, err := url.Parse(currentURL); err == nil {
			host = strings.ToLower(parsed.Hostname())
			path = strings.TrimRight(parsed.Path, "/")
			if path == "" {
				path = "/"
			}
		}
		if strings.Contains(currentURL, "auth_page=") {
			w.authPageURL = currentURL
		}
		kind := pageType
		switch {
		case host == "chatgpt.com":
			kind = "complete"
		case strings.HasPrefix(path, "/mfa-challenge/"):
			kind = "mfa_challenge"
		case path == "/log-in/password":
			kind = "login_password"
		case path == "/log-in":
			kind = "login"
		case path == "/email-verification":
			kind = "email_otp_verification"
		case strings.HasPrefix(path, "/about-you"):
			kind = "about_you"
		case path == "/add-phone":
			kind = "add_phone"
		case path == "/authorize/continue" || path == "/workspace" || path == "/consent" || path == "/choose-an-account" ||
			strings.HasPrefix(path, "/workspace/") || strings.HasPrefix(path, "/consent/") || strings.HasPrefix(path, "/sign-in-with-chatgpt/"):
			kind = "external_url"
		case pageType == "" && path == "/":
			kind = "login"
		}
		switch kind {
		case "complete", "external_url", "callback", "oauth_callback":
			if err := w.completeCallback(currentURL); err != nil {
				return nil, err
			}
			goto done
		case "login", "":
			w.log("提交登录邮箱，请求密码登录步骤")
			data, err = w.authPost("/api/accounts/authorize/continue", map[string]any{
				"username":    map[string]any{"value": email, "kind": "email"},
				"screen_hint": "login",
			}, openAIAuth+"/log-in", "authorize_continue")
			if err != nil {
				return nil, err
			}
			continue
		case "login_password":
			if password == "" {
				w.log("账号没有可用密码，改用邮箱验证码登录")
				data, err = w.authPost("/api/accounts/passwordless/send-otp", map[string]any{}, openAIAuth+"/log-in/password", "authorize_continue")
				if err != nil {
					return nil, err
				}
				pType, cURL := protocolLoginStep(data)
				if pType == "" && cURL == "" {
					data = map[string]any{
						"page":         map[string]any{"type": "email_otp_verification"},
						"continue_url": openAIAuth + "/email-verification",
					}
				}
				continue
			}
			if passwordAttempted {
				return nil, fmt.Errorf("密码验证后仍返回密码页")
			}
			w.log("提交账号密码...")
			data, err = w.authPost("/api/accounts/password/verify", map[string]any{"password": password}, openAIAuth+"/log-in/password", "password_verify")
			if err != nil {
				return nil, err
			}
			passwordUsed = true
			passwordAttempted = true
			authMode = "password"
			w.log("密码验证通过")
			continue
		case "mfa_challenge", "mfa", "mfa_verification":
			if secret == "" {
				return nil, fmt.Errorf("账号已开启 2FA/MFA，但本地缺少 TOTP 密钥")
			}
			factorID := mfaFactorIDFromPayload(pageType, currentURL, data)
			if factorID == "" {
				return nil, fmt.Errorf("检测到 2FA 验证但缺少 factor_id")
			}
			w.log(fmt.Sprintf("提交 TOTP 验证码（factor_id=%s...）", truncateText(factorID, 8)))
			code, err := totpCode(secret, 0, 6, 30)
			if err != nil {
				return nil, err
			}
			data, err = w.authPost("/api/accounts/mfa/verify", map[string]any{
				"code": code, "type": "totp", "id": factorID,
			}, currentURL, "")
			if err != nil {
				return nil, err
			}
			mfaUsed = true
			if authMode != "" {
				authMode += "_totp"
			} else {
				authMode = "totp"
			}
			w.log("2FA/TOTP 验证通过")
			continue
		case "email_otp_verification", "passwordless_login", "email_otp":
			if password != "" && !passwordAttempted && !otpUsed {
				token := strings.TrimSpace(queryFirst(parseURLQuery(currentURL), "auth_page"))
				if token != "" {
					passwordURL := openAIAuth + "/log-in/password?auth_page=" + url.QueryEscape(token)
					w.log("尝试密码登录（避免邮箱验证码）")
					_, _ = w.session.get(passwordURL, map[string]string{"user-agent": w.userAgent, "referer": openAIAuth + "/log-in"}, true)
					w.syncDeviceID()
					w.authPageURL = passwordURL
					passwordAttempted = true
					nextData, pwErr := w.authPost("/api/accounts/password/verify", map[string]any{"password": password}, passwordURL, "password_verify")
					if pwErr == nil {
						data = nextData
						passwordUsed = true
						authMode = "password"
						w.log("密码验证通过")
						continue
					}
					passwordError = pwErr.Error()
					if strings.Contains(passwordError, "password_reset_required") {
						w.log("OpenAI 要求重置密码，回退到邮箱验证码登录")
					} else {
						w.log(fmt.Sprintf("密码验证未通过，回退到邮箱验证码登录: %s", truncateText(passwordError, 180)))
					}
				} else {
					w.log("验证码页面缺少 auth_page，保持邮箱验证码登录")
				}
			}
			if w.otpCallback == nil {
				detail := ""
				if passwordError != "" {
					detail = fmt.Sprintf("；密码验证结果: %s", truncateText(passwordError, 180))
				}
				return nil, fmt.Errorf("登录需要邮箱验证码，但当前账号未绑定可收码邮箱%s", detail)
			}
			if !otpUsed {
				if err := w.sendEmailOTP(); err != nil {
					return nil, err
				}
				w.log("等待登录邮箱验证码...")
				var otpErr error
				for otpAttempt := 1; otpAttempt <= 2; otpAttempt++ {
					code, cbErr := w.otpCallback()
					if cbErr != nil {
						return nil, cbErr
					}
					code = strings.TrimSpace(code)
					if code == "" {
						return nil, fmt.Errorf("未获取到登录邮箱验证码")
					}
					data, otpErr = w.authPost("/api/accounts/email-otp/validate", map[string]any{"code": code}, openAIAuth+"/email-verification", "email_otp_validate")
					if otpErr == nil {
						break
					}
					lowerErr := strings.ToLower(otpErr.Error())
					retryable := strings.Contains(lowerErr, "wrong_email_otp_code") || strings.Contains(lowerErr, "invalid code") ||
						strings.Contains(lowerErr, "expired") || strings.Contains(lowerErr, "incorrect code")
					if !retryable || otpAttempt >= 2 {
						return nil, otpErr
					}
					w.log(fmt.Sprintf("登录验证码校验失败，重新读取最新验证码重试 (%d/2): %s", otpAttempt+1, truncateText(otpErr.Error(), 140)))
				}
				if otpErr != nil {
					return nil, otpErr
				}
				otpUsed = true
				if authMode != "" {
					authMode += "_email_otp"
				} else {
					authMode = "email_otp"
				}
				w.log("登录邮箱验证码校验通过")
				continue
			}
			return nil, fmt.Errorf("邮箱验证码验证后仍返回验证码页面")
		case "about_you":
			w.log("登录验证进入 about-you 资料页，正在完成账号资料创建...")
			headers := map[string]string{
				"referer":    firstNonEmptyStr(w.authPageURL, openAIAuth+"/email-verification"),
				"user-agent": w.userAgent,
			}
			aboutResp, err := w.session.get(currentURL, headers, true)
			if err != nil {
				return nil, err
			}
			if aboutResp.StatusCode >= 400 {
				return nil, fmt.Errorf("ChatGPT 资料页访问失败: %s", responseErrorText(aboutResp, nil))
			}
			aboutFinalURL := w.rememberAuthURL(aboutResp, currentURL)
			name, birthdate := chatGPTRandomProfile()
			created, err := w.createAccount(name, birthdate, aboutFinalURL, currentURL, headers["referer"])
			if err != nil {
				return nil, err
			}
			w.log("ChatGPT 账号资料创建成功")
			continueURL := strings.TrimSpace(strVal(created["continue_url"]))
			if continueURL == "" {
				return nil, fmt.Errorf("创建账号资料成功但未返回 OAuth callback 地址")
			}
			data = map[string]any{
				"page":         map[string]any{"type": "external_url"},
				"continue_url": urlJoin(openAIAuth, continueURL),
			}
			continue
		case "add_phone":
			return nil, fmt.Errorf("登录需要手机号验证，当前协议登录流程不支持")
		default:
			return nil, fmt.Errorf("登录进入未支持状态: page=%s path=%s", firstNonEmptyStr(pageType, "-"), path)
		}
	}
done:
	result, err := w.sessionResult(email, password)
	if err != nil {
		return nil, err
	}
	if authMode == "" {
		switch {
		case mfaUsed:
			authMode = "password_totp"
		case passwordUsed:
			authMode = "password"
		default:
			authMode = "email_otp"
		}
	}
	result["registration_auth_mode"] = authMode
	w.log("协议登录成功并获取新的 session")
	if opts.OnCredentials != nil {
		copyMap := map[string]any{}
		for k, v := range result {
			copyMap[k] = v
		}
		opts.OnCredentials(copyMap)
	}
	if secret != "" {
		result["totp_enabled"] = true
		result["mfa_enabled"] = true
		result["totp_setup_status"] = "already_enabled"
		result["totp_setup_error"] = ""
	} else if opts.Enable2FA {
		w.log("登录成功，正在开启 TOTP 2FA...")
		accessToken := strings.TrimSpace(strVal(result["access_token"]))
		totpResult, setupErr := setupTOTPForWorker(w, accessToken, w.deviceID, opts.TOTPPending)
		if setupErr != nil {
			pending := map[string]any{}
			if te, ok := setupErr.(*totpSetupError); ok && te.pending != nil {
				pending = te.pending
			}
			if len(pending) > 0 {
				result["totp_pending_enrollment"] = marshalCompact(pending)
			} else {
				result["totp_pending_enrollment"] = ""
			}
			result["totp_enabled"] = false
			result["mfa_enabled"] = false
			result["totp_setup_status"] = "failed"
			result["totp_setup_error"] = truncateText(setupErr.Error(), 500)
			w.log(fmt.Sprintf("登录成功，但开启 2FA 失败: %s", truncateText(setupErr.Error(), 200)))
		} else {
			result["totp_secret"] = strVal(totpResult["totp_secret"])
			result["totp_enabled"] = true
			result["mfa_enabled"] = true
			result["totp_setup_status"] = "succeeded"
			result["totp_setup_error"] = ""
		}
	}
	return result, nil
}

func (w *chatGPTProtocolRegister) resetPasswordExisting(email, newPassword, totpSecret string, otpCallback func() (string, error)) (map[string]any, error) {
	email = strings.TrimSpace(email)
	password := strings.TrimSpace(newPassword)
	if email == "" {
		return nil, fmt.Errorf("重置密码缺少邮箱")
	}
	if len(password) < 8 {
		return nil, fmt.Errorf("新密码长度不足 8 位")
	}
	secret := normalizeTOTPSecret(totpSecret)
	if otpCallback == nil {
		return nil, fmt.Errorf("重置密码缺少可用的邮箱验证码回调")
	}
	w.log(fmt.Sprintf("开始重置账号密码: %s", email))
	if err := w.checkCancelled(); err != nil {
		return nil, err
	}
	w.session.jar.set("oai-did", w.deviceID, ".openai.com", "/")
	w.syncDeviceID()
	bootstrapURL, err := w.bootstrapLoginSession(email)
	if err != nil {
		return nil, err
	}
	data, err := w.authPost("/api/accounts/authorize/continue", map[string]any{
		"username":    map[string]any{"value": email, "kind": "email"},
		"screen_hint": "login",
	}, bootstrapURL, "authorize_continue")
	if err != nil {
		return nil, err
	}
	pageType, nextURL := protocolLoginStep(data)
	authURL := nextURL
	w.log(fmt.Sprintf("重置密码授权步骤: %s", firstNonEmptyStr(pageType, "email_verification")))
	token := ""
	for _, candidate := range []string{nextURL, bootstrapURL} {
		token = authPageTokenFromURL(candidate)
		if token != "" {
			break
		}
	}
	if token == "" {
		return nil, fmt.Errorf("重置密码初始化失败: 缺少 auth_page")
	}
	passwordURL := openAIAuth + "/log-in/password?auth_page=" + url.QueryEscape(token)
	pageResp, err := w.session.get(passwordURL, map[string]string{
		"accept":     "text/html,application/xhtml+xml",
		"referer":    firstNonEmptyStr(authURL, openAIAuth+"/log-in"),
		"user-agent": w.userAgent,
	}, true)
	if err != nil {
		return nil, err
	}
	if pageResp.StatusCode >= 400 {
		return nil, fmt.Errorf("重置密码页面访问失败: %s", responseErrorText(pageResp, nil))
	}
	w.rememberAuthURL(pageResp, passwordURL)
	w.syncDeviceID()
	// Detach the browser page before the OTP steps: reset-password auth APIs
	// work over the pure HTTP session + pure-Go Sentinel, and navigating a
	// stale/dead browser tab here can overwrite fresh session cookies. Keep the
	// page only for bootstrap/authorize where auth_page tokens are obtained.
	w.browserPage = nil
	w.log("请求重置密码邮箱验证码...")
	if err := paceChatGPTOtpTrigger(w.isCancelled); err != nil {
		return nil, err
	}
	sendPayload, err := w.authPost("/api/accounts/password/send-otp", map[string]any{}, passwordURL, "authorize_continue")
	if err != nil {
		return nil, err
	}
	w.log("等待重置密码邮箱验证码...")
	code, err := otpCallback()
	if err != nil {
		return nil, err
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, fmt.Errorf("未获取到重置密码邮箱验证码")
	}
	// send-otp returns a fresh continue_url with a new auth_page token; follow it
	// in the protocol session so the OTP validate request carries the step state
	// that belongs to the code that was just sent (otherwise OpenAI replies
	// wrong_email_otp_code even for the correct code).
	validateReferer := openAIAuth + "/email-verification"
	if rawNext := strings.TrimSpace(strVal(sendPayload["continue_url"])); rawNext != "" {
		verifyPageURL := urlJoin(openAIAuth, rawNext)
		if pageResp, rerr := w.session.get(verifyPageURL, map[string]string{"user-agent": w.userAgent}, true); rerr == nil && pageResp != nil && pageResp.StatusCode < 400 {
			w.rememberAuthURL(pageResp, verifyPageURL)
			w.syncDeviceID()
			validateReferer = firstNonEmptyStr(w.authPageURL, verifyPageURL)
		} else {
			validateReferer = verifyPageURL
		}
	}
	var validation map[string]any
	var validateErr error
	for attempt := 1; attempt <= 3; attempt++ {
		validation, validateErr = w.authPost("/api/accounts/email-otp/validate", map[string]any{"code": code}, validateReferer, "email_otp_validate")
		if validateErr == nil {
			break
		}
		lowered := strings.ToLower(validateErr.Error())
		retryable := strings.Contains(lowered, "wrong_email_otp_code") || strings.Contains(lowered, "invalid") || strings.Contains(lowered, "expired")
		if !retryable || attempt >= 3 {
			return nil, validateErr
		}
		// A newer OTP email may have arrived after the first one (e.g. a second
		// code triggered by the browser page); re-read the latest code from the
		// mailbox before giving up.
		w.log(fmt.Sprintf("重置密码验证码校验失败，重新获取最新验证码重试 (%d/3): %s", attempt+1, truncateText(validateErr.Error(), 140)))
		humanActionSleep(humanDelayRetry, w.humanPace(), w.isCancelled)
		nextCode, cbErr := otpCallback()
		if cbErr != nil {
			return nil, cbErr
		}
		nextCode = strings.TrimSpace(nextCode)
		if nextCode == "" {
			return nil, fmt.Errorf("未获取到重置密码邮箱验证码")
		}
		code = nextCode
	}
	if validateErr != nil {
		return nil, validateErr
	}
	w.log("重置密码邮箱验证码校验通过")
	verifyType, verifyURL := protocolLoginStep(validation)
	currentURL := firstNonEmptyStr(verifyURL, openAIAuth+"/email-verification")
	isMFA := verifyType == "mfa_challenge" || verifyType == "mfa" || verifyType == "mfa_verification" ||
		strings.Contains(currentURL, "/mfa-challenge/") || coreTruthy(validation["mfa"])
	if isMFA {
		if secret == "" {
			return nil, fmt.Errorf("重置密码需要 TOTP 验证，但本地缺少 2FA 密钥")
		}
		factorID := mfaFactorIDFromPayload(verifyType, currentURL, validation)
		if factorID == "" {
			return nil, fmt.Errorf("重置密码 MFA 验证缺少 factor_id")
		}
		w.log(fmt.Sprintf("提交 TOTP 验证码（factor_id=%s...）", truncateText(factorID, 8)))
		totp, err := totpCode(secret, 0, 6, 30)
		if err != nil {
			return nil, err
		}
		validation, err = w.authPost("/api/accounts/mfa/verify", map[string]any{
			"code": totp, "type": "totp", "id": factorID,
		}, currentURL, "")
		if err != nil {
			return nil, err
		}
		w.log("2FA/TOTP 验证通过")
		verifyType, verifyURL = protocolLoginStep(validation)
	}
	if verifyType == "external_url" || verifyType == "oauth_callback" || verifyType == "chatgpt_home" || verifyType == "mfa_challenge" {
		return nil, fmt.Errorf("重置密码步骤异常: page=%s", verifyType)
	}
	if verifyType != "" && verifyType != "reset_password_new_password" {
		w.log(fmt.Sprintf("重置密码页面类型: %s", verifyType))
	}
	resetToken := authPageTokenFromURL(verifyURL)
	if resetToken == "" {
		resetToken = authPageTokenFromURL(passwordURL)
	}
	if resetToken == "" {
		resetToken = token
	}
	resetURL := ""
	if strings.Contains(verifyURL, "/reset-password") {
		resetURL = verifyURL
	} else {
		resetURL = openAIAuth + "/reset-password?auth_page=" + url.QueryEscape(resetToken)
	}
	if w.browserPage != nil {
		w.syncBrowserAuthPage(resetURL)
	}
	w.log("正在提交新密码...")
	if _, err := w.authPost("/api/accounts/password/reset", map[string]any{"password": password}, resetURL, "password_reset"); err != nil {
		return nil, err
	}
	w.log("ChatGPT 账号密码重置成功")
	return map[string]any{
		"ok": true, "email": email, "registration_auth_mode": "password_reset",
	}, nil
}

func (w *chatGPTProtocolRegister) addPasswordExisting(email, newPassword, totpSecret string, otpCallback func() (string, error)) (map[string]any, error) {
	email = strings.TrimSpace(email)
	password := strings.TrimSpace(newPassword)
	if email == "" {
		return nil, fmt.Errorf("补设密码缺少邮箱")
	}
	if len(password) < 8 {
		return nil, fmt.Errorf("新密码长度不足 8 位")
	}
	secret := normalizeTOTPSecret(totpSecret)
	if otpCallback == nil {
		return nil, fmt.Errorf("补设密码缺少可用的邮箱验证码回调")
	}
	w.log(fmt.Sprintf("开始为账号补设密码: %s", email))
	if err := w.checkCancelled(); err != nil {
		return nil, err
	}
	verifier := tokenURLSafe(48)
	challengeRaw := sha256.Sum256([]byte(verifier))
	challenge := base64URLEncode(challengeRaw[:])
	params := url.Values{}
	params.Set("client_id", oauthClientIDDefault)
	params.Set("scope", oauthScopeDefault)
	params.Set("response_type", "code")
	params.Set("redirect_uri", chatGPTApp+"/api/auth/callback/openai")
	params.Set("audience", "https://api.openai.com/v1")
	params.Set("device_id", w.deviceID)
	params.Set("prompt", "login")
	params.Set("screen_hint", "login_or_signup")
	params.Set("reauth", "password")
	params.Set("max_age", "0")
	params.Set("login_hint", email)
	params.Set("post_login_add_password", "true")
	params.Set("ccaps", "login_methods chatgpt_login_finalizer_v1")
	params.Set("state", tokenURLSafe(12))
	params.Set("code_challenge", challenge)
	params.Set("code_challenge_method", "S256")
	authorizeURL := openAIAuth + "/oauth/authorize?" + params.Encode()
	w.session.jar.set("oai-did", w.deviceID, ".openai.com", "/")
	finalURL, err := w.followAuthorizeChain(authorizeURL)
	if err != nil {
		return nil, err
	}
	w.syncDeviceID()
	token := authPageTokenFromURL(finalURL)
	if token == "" {
		return nil, fmt.Errorf("补设密码授权页缺少 auth_page")
	}
	verifyURL := openAIAuth + "/email-verification?auth_page=" + url.QueryEscape(token)
	pageResp, err := w.session.get(verifyURL, map[string]string{
		"accept":     "text/html,application/xhtml+xml",
		"referer":    firstNonEmptyStr(finalURL, openAIAuth+"/"),
		"user-agent": w.userAgent,
	}, true)
	if err != nil {
		return nil, err
	}
	if pageResp.StatusCode >= 400 {
		return nil, fmt.Errorf("补设密码邮箱验证页访问失败: %s", responseErrorText(pageResp, nil))
	}
	w.rememberAuthURL(pageResp, verifyURL)
	w.syncDeviceID()
	if w.browserPage != nil {
		w.syncBrowserAuthPage(verifyURL)
	}
	w.log("请求补设密码邮箱验证码...")
	if err := paceChatGPTOtpTrigger(w.isCancelled); err != nil {
		return nil, err
	}
	headers := w.commonHeaders(verifyURL)
	sentinelHeaders, err := w.sentinelHeaders("authorize_continue")
	if err != nil {
		return nil, err
	}
	for k, v := range sentinelHeaders {
		headers[k] = v
	}
	sendResp, err := w.session.get(openAIAuth+"/api/accounts/email-otp/send", headers, false)
	if err != nil {
		return nil, err
	}
	if sendResp.StatusCode != 200 && sendResp.StatusCode != 202 && sendResp.StatusCode != 204 {
		return nil, fmt.Errorf("补设密码验证码发送失败: %s", responseErrorText(sendResp, nil))
	}
	w.log("等待补设密码邮箱验证码...")
	code, err := otpCallback()
	if err != nil {
		return nil, err
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, fmt.Errorf("未获取到补设密码邮箱验证码")
	}
	validation, err := w.authPost("/api/accounts/email-otp/validate", map[string]any{"code": code}, verifyURL, "email_otp_validate")
	if err != nil {
		return nil, err
	}
	w.log("补设密码邮箱验证码校验通过")
	verifyType, verifyNext := protocolLoginStep(validation)
	currentURL := firstNonEmptyStr(verifyNext, verifyURL)
	isMFA := verifyType == "mfa_challenge" || verifyType == "mfa" || verifyType == "mfa_verification" ||
		strings.Contains(currentURL, "/mfa-challenge/") || coreTruthy(validation["mfa"])
	if isMFA {
		if secret == "" {
			return nil, fmt.Errorf("补设密码需要 TOTP 验证，但本地缺少 2FA 密钥")
		}
		factorID := mfaFactorIDFromPayload(verifyType, currentURL, validation)
		if factorID == "" {
			return nil, fmt.Errorf("补设密码 MFA 验证缺少 factor_id")
		}
		w.log(fmt.Sprintf("提交 TOTP 验证码（factor_id=%s...）", truncateText(factorID, 8)))
		totp, err := totpCode(secret, 0, 6, 30)
		if err != nil {
			return nil, err
		}
		validation, err = w.authPost("/api/accounts/mfa/verify", map[string]any{
			"code": totp, "type": "totp", "id": factorID,
		}, currentURL, "")
		if err != nil {
			return nil, err
		}
		w.log("2FA/TOTP 验证通过")
		verifyType, _ = protocolLoginStep(validation)
	}
	if verifyType == "external_url" || verifyType == "oauth_callback" || verifyType == "chatgpt_home" || verifyType == "mfa_challenge" {
		return nil, fmt.Errorf("补设密码步骤异常: page=%s", verifyType)
	}
	resetURL := openAIAuth + "/reset-password?auth_page=" + url.QueryEscape(token)
	if w.browserPage != nil {
		w.syncBrowserAuthPage(resetURL)
	}
	w.log("正在设置新密码...")
	if _, err := w.authPost("/api/accounts/password/add", map[string]any{"password": password}, resetURL, "password_reset"); err != nil {
		return nil, err
	}
	w.log("ChatGPT 账号密码补设成功")
	return map[string]any{
		"ok": true, "email": email, "registration_auth_mode": "password_add",
	}, nil
}

// ---------------------------------------------------------------------------
// TOTP 2FA enrollment (platforms/chatgpt/mfa.py)
// ---------------------------------------------------------------------------

type totpSetupError struct {
	message string
	pending map[string]any
}

func (e *totpSetupError) Error() string { return e.message }

type mfaRequestFn func(method, rawurl string, headers map[string]string, payload any) (int, any, string)

const (
	mfaInfoURL     = chatGPTApp + "/backend-api/accounts/mfa_info"
	mfaEnrollURL   = chatGPTApp + "/backend-api/accounts/mfa/enroll"
	mfaActivateURL = chatGPTApp + "/backend-api/accounts/mfa/user/activate_enrollment"
)

func mfaUnwrap(payload any) map[string]any {
	m, ok := payload.(map[string]any)
	if !ok || m == nil {
		return map[string]any{}
	}
	nested, ok := m["data"].(map[string]any)
	if !ok || nested == nil {
		return m
	}
	for _, key := range []string{"secret", "session_id", "mfa_enabled", "success", "factors", "error"} {
		if _, exists := m[key]; exists {
			return m
		}
	}
	merged := map[string]any{}
	for k, v := range nested {
		merged[k] = v
	}
	for _, key := range []string{"success", "error", "message"} {
		if v, exists := m[key]; exists {
			if _, has := merged[key]; !has {
				merged[key] = v
			}
		}
	}
	return merged
}

func mfaResponseError(status int, payload any, text string) string {
	data := mfaUnwrap(payload)
	if errVal, ok := data["error"]; ok {
		if em, ok := errVal.(map[string]any); ok {
			code := strings.TrimSpace(firstNonEmptyStr(em["code"], em["type"]))
			message := strings.TrimSpace(strVal(em["message"]))
			if code != "" && message != "" && !strings.Contains(message, code) {
				return code + ": " + message
			}
			if code != "" || message != "" {
				return firstNonEmptyStr(code, message)
			}
		}
		if es, ok := errVal.(string); ok && strings.TrimSpace(es) != "" {
			return strings.TrimSpace(es)
		}
	}
	for _, key := range []string{"message", "detail", "reason", "code"} {
		if s, ok := data[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	snippet := strings.ReplaceAll(strings.TrimSpace(text), "\n", " ")
	if len(snippet) > 200 {
		snippet = snippet[:200]
	}
	if snippet != "" {
		return snippet
	}
	return fmt.Sprintf("HTTP %d", status)
}

func mfaHeaders(accessToken, deviceID, language string) map[string]string {
	if language == "" {
		language = "en-US"
	}
	return map[string]string{
		"accept":        "application/json",
		"content-type":  "application/json",
		"authorization": "Bearer " + accessToken,
		"oai-device-id": deviceID,
		"oai-language":  language,
		"origin":        chatGPTApp,
		"referer":       chatGPTApp + "/",
	}
}

func mfaFactorID(info map[string]any) string {
	factors := info["factors"]
	switch f := factors.(type) {
	case map[string]any:
		factor := mapVal(f["totp"])
		return strings.TrimSpace(strVal(factor["id"]))
	case []any:
		for _, raw := range f {
			item := mapVal(raw)
			if len(item) == 0 {
				continue
			}
			typ := strings.ToLower(firstNonEmptyStr(item["type"], item["factor_type"]))
			if typ == "totp" || typ == "" {
				return strings.TrimSpace(strVal(item["id"]))
			}
		}
	}
	return ""
}

func pendingEnrollmentValid(pending map[string]any) map[string]any {
	if pending == nil {
		return nil
	}
	secret := strings.TrimSpace(strVal(pending["secret"]))
	sessionID := strings.TrimSpace(strVal(pending["session_id"]))
	if secret == "" || sessionID == "" {
		return nil
	}
	return map[string]any{
		"secret":     secret,
		"session_id": sessionID,
		"factor_id":  strings.TrimSpace(strVal(pending["factor_id"])),
	}
}

func setupTOTP(request mfaRequestFn, accessToken, deviceID string, log func(string), pending map[string]any) (map[string]any, error) {
	if log == nil {
		log = func(string) {}
	}
	if strings.TrimSpace(accessToken) == "" {
		return nil, fmt.Errorf("开启 2FA 缺少 access_token")
	}
	headers := mfaHeaders(accessToken, deviceID, "en-US")
	call := func(method, rawurl string, payload any, step string) (map[string]any, error) {
		status, data, text := request(method, rawurl, headers, payload)
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("%s失败 HTTP %d: %s", step, status, mfaResponseError(status, data, text))
		}
		body := mfaUnwrap(data)
		if body["success"] == false || !isEmptyValue(body["error"]) {
			return nil, fmt.Errorf("%s失败: %s", step, mfaResponseError(status, data, text))
		}
		return body, nil
	}
	pendingData := pendingEnrollmentValid(pending)
	info, err := call("GET", mfaInfoURL, nil, "读取 2FA 状态")
	if err != nil {
		return nil, err
	}
	mfaEnabled := coreTruthy(info["mfa_enabled"])
	factorID := mfaFactorID(info)
	if mfaEnabled {
		if pendingData != nil && pendingData["secret"] != "" &&
			(pendingData["factor_id"] == "" || factorID == "" || factorID == pendingData["factor_id"]) {
			log("检测到 2FA 已启用且与待确认密钥一致，保存密钥")
			return map[string]any{
				"totp_secret":             pendingData["secret"],
				"totp_enabled":            true,
				"mfa_enabled":             true,
				"totp_pending_enrollment": nil,
				"totp_factor_id":          factorID,
			}, nil
		}
		return nil, fmt.Errorf("账号已启用 TOTP 2FA，但本地缺少对应的 TOTP 密钥，无法重复绑定")
	}
	var secret, sessionID string
	if pendingData != nil {
		secret = strVal(pendingData["secret"])
		sessionID = strVal(pendingData["session_id"])
		if fid := strVal(pendingData["factor_id"]); fid != "" {
			factorID = fid
		}
		log("恢复待确认的 TOTP enrollment，不重新绑定")
	} else {
		log("正在向 OpenAI 申请 TOTP 2FA enrollment...")
		enrolled, err := call("POST", mfaEnrollURL, map[string]any{"factor_type": "totp"}, "注册 TOTP")
		if err != nil {
			return nil, err
		}
		secret = strings.TrimSpace(strVal(enrolled["secret"]))
		sessionID = strings.TrimSpace(strVal(enrolled["session_id"]))
		factor := mapVal(enrolled["factor"])
		factorID = strings.TrimSpace(firstNonEmptyStr(factor["id"], enrolled["factor_id"]))
		if secret == "" || sessionID == "" {
			return nil, &totpSetupError{message: "TOTP enrollment 响应缺少 secret 或 session_id"}
		}
		pendingData = map[string]any{"secret": secret, "session_id": sessionID, "factor_id": factorID}
		log("TOTP 密钥已生成，正在激活")
	}
	code, err := totpCode(secret, 0, 6, 30)
	if err != nil {
		return nil, &totpSetupError{message: err.Error(), pending: pendingData}
	}
	activationConfirmed := false
	if _, err := call("POST", mfaActivateURL, map[string]any{
		"code": code, "factor_type": "totp", "session_id": sessionID,
	}, "激活 TOTP"); err != nil {
		infoAfter, infoErr := call("GET", mfaInfoURL, nil, "确认 2FA 状态")
		if infoErr == nil {
			confirmedID := mfaFactorID(infoAfter)
			if coreTruthy(infoAfter["mfa_enabled"]) && (factorID == "" || confirmedID == "" || confirmedID == factorID) {
				log("激活响应异常，但服务端已确认启用 2FA")
				activationConfirmed = true
			}
		}
		if !activationConfirmed {
			return nil, &totpSetupError{message: fmt.Sprintf("激活 TOTP 未确认: %s", truncateText(err.Error(), 200)), pending: pendingData}
		}
	} else {
		activationConfirmed = true
	}
	if !activationConfirmed {
		return nil, &totpSetupError{message: "激活 TOTP 返回失败", pending: pendingData}
	}
	if infoAfter, err := call("GET", mfaInfoURL, nil, "复核 2FA 状态"); err == nil {
		if !coreTruthy(infoAfter["mfa_enabled"]) {
			log("提示: 激活接口已确认成功，但 mfa_info 暂未显示启用")
		}
	}
	log("2FA/TOTP 开启成功")
	return map[string]any{
		"totp_secret":             secret,
		"totp_enabled":            true,
		"mfa_enabled":             true,
		"totp_pending_enrollment": nil,
		"totp_factor_id":          factorID,
	}, nil
}

func setupTOTPForWorker(w *chatGPTProtocolRegister, accessToken, deviceID string, pending map[string]any) (map[string]any, error) {
	request := func(method, rawurl string, headers map[string]string, payload any) (int, any, string) {
		reqHeaders := map[string]string{"user-agent": w.userAgent}
		for k, v := range headers {
			reqHeaders[k] = v
		}
		var body []byte
		if payload != nil {
			encoded, err := json.Marshal(payload)
			if err != nil {
				return 0, nil, err.Error()
			}
			body = encoded
		}
		resp, err := w.session.request(method, rawurl, reqHeaders, body, "", true)
		if err != nil {
			return 0, nil, err.Error()
		}
		var parsed any
		_ = json.Unmarshal(resp.Body, &parsed)
		return resp.StatusCode, parsed, resp.Text
	}
	return setupTOTP(request, accessToken, deviceID, w.log, pending)
}

// ---------------------------------------------------------------------------
// Exported protocol login helpers for tasks (mailbox recovery)
// ---------------------------------------------------------------------------

// ProtocolLoginOptions mirrors the parameters of ChatGPTProtocolLogin.login_existing.
type ProtocolLoginOptions struct {
	Email         string
	Password      string
	TOTPSecret    string
	TOTPPending   map[string]any
	Enable2FA     bool
	Proxy         string
	Log           func(string)
	CancelCheck   func() bool
	OTPCallback   func() (string, error)
	OnCredentials func(map[string]any)
}

type protocolLoginOptions struct {
	Email         string
	Password      string
	TOTPSecret    string
	TOTPPending   map[string]any
	Enable2FA     bool
	OnCredentials func(map[string]any)
}

// ChatGPTLoginExisting ports ChatGPTProtocolLogin.login_existing.
func ChatGPTLoginExisting(opt ProtocolLoginOptions) (map[string]any, error) {
	if strings.TrimSpace(opt.Email) == "" {
		return nil, fmt.Errorf("本地账号缺少邮箱")
	}
	if strings.TrimSpace(opt.Password) == "" && opt.OTPCallback == nil {
		return nil, fmt.Errorf("既没有可用密码，也没有绑定可收验证码的邮箱")
	}
	worker := newChatGPTProtocolRegister(opt.Proxy, opt.OTPCallback, opt.Log, opt.CancelCheck)
	worker.email = strings.TrimSpace(opt.Email)
	worker.enable2FA = opt.Enable2FA
	opts := protocolLoginOptions{
		Email: opt.Email, Password: opt.Password, TOTPSecret: opt.TOTPSecret,
		TOTPPending: opt.TOTPPending, Enable2FA: opt.Enable2FA, OnCredentials: opt.OnCredentials,
	}
	return worker.runWithOptionalBrowser(func() (map[string]any, error) {
		return worker.loginExisting(opts)
	})
}

// ChatGPTPasswordChangeOptions mirrors reset_password_existing/add_password_existing parameters.
type ChatGPTPasswordChangeOptions struct {
	Email       string
	NewPassword string
	TOTPSecret  string
	Proxy       string
	Log         func(string)
	CancelCheck func() bool
	OTPCallback func() (string, error)
}

// ChatGPTResetPasswordExisting ports ChatGPTProtocolLogin.reset_password_existing.
func ChatGPTResetPasswordExisting(opt ChatGPTPasswordChangeOptions) (map[string]any, error) {
	worker := newChatGPTProtocolRegister(opt.Proxy, opt.OTPCallback, opt.Log, opt.CancelCheck)
	worker.email = strings.TrimSpace(opt.Email)
	return worker.runWithOptionalBrowser(func() (map[string]any, error) {
		return worker.resetPasswordExisting(opt.Email, opt.NewPassword, opt.TOTPSecret, opt.OTPCallback)
	})
}

// ChatGPTAddPasswordExisting ports ChatGPTProtocolLogin.add_password_existing.
func ChatGPTAddPasswordExisting(opt ChatGPTPasswordChangeOptions) (map[string]any, error) {
	worker := newChatGPTProtocolRegister(opt.Proxy, opt.OTPCallback, opt.Log, opt.CancelCheck)
	worker.email = strings.TrimSpace(opt.Email)
	return worker.runWithOptionalBrowser(func() (map[string]any, error) {
		return worker.addPasswordExisting(opt.Email, opt.NewPassword, opt.TOTPSecret, opt.OTPCallback)
	})
}

// ---------------------------------------------------------------------------
// Relogin failure classification / validation (platforms/chatgpt/relogin.py)
// ---------------------------------------------------------------------------

type reloginFailure struct {
	Code   string
	Reason string
}

func (f reloginFailure) Message() string {
	return fmt.Sprintf("重新登录失败 [%s]: %s", f.Code, f.Reason)
}

type chatGPTReloginError struct {
	Failure reloginFailure
}

func (e *chatGPTReloginError) Error() string { return e.Failure.Message() }

func classifyReloginFailure(err error) reloginFailure {
	if rerr, ok := err.(*chatGPTReloginError); ok {
		return rerr.Failure
	}
	reason := ""
	if err != nil {
		reason = strings.TrimSpace(err.Error())
	}
	if reason == "" {
		reason = "未知错误"
	}
	lowered := strings.ToLower(reason)
	code := "unexpected"
	switch {
	case reason == "任务已取消" || strings.Contains(lowered, "cancel") || strings.Contains(reason, "取消"):
		code = "cancelled"
	case strings.Contains(lowered, "account_deactivated") || strings.Contains(lowered, "deactivated") ||
		strings.Contains(lowered, "deleted or disabled") || strings.Contains(reason, "削除または無効") ||
		strings.Contains(reason, "账号已停用") || strings.Contains(reason, "账号已禁用"):
		code = "account_deactivated"
	case strings.Contains(lowered, "cloudflare") || strings.Contains(lowered, "just a moment") ||
		strings.Contains(reason, "挑战页") || strings.Contains(reason, "授权页"):
		code = "network_or_proxy"
	case strings.Contains(reason, "密码") || strings.Contains(lowered, "password") || strings.Contains(lowered, "credential"):
		code = "credentials_invalid"
	case strings.Contains(lowered, "2fa") || strings.Contains(lowered, "mfa") || strings.Contains(lowered, "totp"):
		if strings.Contains(reason, "缺少") || strings.Contains(reason, "没有保存") {
			code = "totp_missing"
		} else {
			code = "mfa_failed"
		}
	case strings.Contains(reason, "验证码") || strings.Contains(lowered, "otp") || strings.Contains(reason, "邮箱") || strings.Contains(lowered, "mailbox"):
		if strings.Contains(reason, "未") || strings.Contains(reason, "不可用") {
			code = "otp_unavailable"
		} else {
			code = "otp_failed"
		}
	case strings.Contains(reason, "代理") || strings.Contains(lowered, "proxy") || strings.Contains(lowered, "network") || strings.Contains(reason, "网络"):
		code = "network_or_proxy"
	case strings.Contains(reason, "超时") || strings.Contains(lowered, "timeout") || strings.Contains(lowered, "timed out"):
		code = "timeout"
	case strings.Contains(reason, "账号不一致") || strings.Contains(lowered, "identity"):
		code = "identity_mismatch"
	case strings.Contains(lowered, "session") || strings.Contains(lowered, "token") || strings.Contains(reason, "会话"):
		code = "session_missing"
	}
	return reloginFailure{Code: code, Reason: reason}
}

func normalizeIdentityValue(v any) string {
	return strings.ToLower(strings.TrimSpace(strVal(v)))
}

func validateReloginResult(result map[string]any, expectedEmail, expectedAccountID string) (map[string]any, error) {
	payload := map[string]any{}
	for k, v := range result {
		payload[k] = v
	}
	accessToken := strings.TrimSpace(strVal(payload["access_token"]))
	sessionToken := strings.TrimSpace(strVal(payload["session_token"]))
	if accessToken == "" && sessionToken == "" {
		return nil, &chatGPTReloginError{Failure: reloginFailure{Code: "session_missing", Reason: "登录完成但未获取到可保存的会话令牌"}}
	}
	profile := mapVal(payload["profile"])
	remoteEmail := strings.TrimSpace(firstNonEmptyStr(profile["email"], payload["email"]))
	if remoteEmail != "" && expectedEmail != "" && normalizeIdentityValue(remoteEmail) != normalizeIdentityValue(expectedEmail) {
		return nil, &chatGPTReloginError{Failure: reloginFailure{
			Code:   "identity_mismatch",
			Reason: fmt.Sprintf("远端邮箱与本地账号不一致（远端 %s，本地 %s）", remoteEmail, expectedEmail),
		}}
	}
	remoteAccountID := strings.TrimSpace(strVal(payload["account_id"]))
	if remoteAccountID != "" && expectedAccountID != "" && remoteAccountID != strings.TrimSpace(expectedAccountID) {
		return nil, &chatGPTReloginError{Failure: reloginFailure{Code: "identity_mismatch", Reason: "远端账号 ID 与本地账号不一致"}}
	}
	authMode := strings.TrimSpace(strVal(payload["registration_auth_mode"]))
	if authMode == "" {
		authMode = "email_otp"
	}
	checkedAt := utcnowISO()
	if remoteEmail == "" {
		remoteEmail = expectedEmail
	}
	payload["message"] = "重新登录成功，本地登录数据已刷新"
	payload["valid"] = true
	payload["checked_at"] = checkedAt
	payload["remote_email"] = remoteEmail
	payload["registration_auth_mode"] = authMode
	payload["last_login_at"] = checkedAt
	payload["last_login_status"] = "succeeded"
	return payload, nil
}

var _ = strings.TrimSpace
