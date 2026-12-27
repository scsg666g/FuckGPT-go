package platforms

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
)

const (
	codexAuthURL          = "https://auth.openai.com/oauth/authorize"
	codexTokenURL         = "https://auth.openai.com/oauth/token"
	codexOAuthClientID    = "app_EMoamEEZ73f0CkXaXp7hrann"
	codexCallbackPort     = 1455
	codexOAuthRedirectURI = "http://localhost:1455/auth/callback"
	codexOAuthScope       = "openid email profile offline_access"
	codexUserAgent        = "codex_cli_rs/0.144.1 (Windows 10.0.0; x86_64)"
	codexAuthBrowserUA    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"
)

const (
	codexOAuthModeBrowser         = "browser"
	codexOAuthModeBrowserProtocol = "browser_protocol"
	codexOAuthModeProtocol        = "protocol"
)

func normalizeCodexOAuthMode(value string) string {
	text := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), "-", "_")
	switch text {
	case "", "browser", "dom", "headless", "headed", "浏览器", "浏览器模式":
		return codexOAuthModeBrowser
	case "browser_protocol", "browserprotocol", "browser_fetch", "浏览器协议", "浏览器协议模式":
		return codexOAuthModeBrowserProtocol
	case "protocol", "http", "direct", "协议", "协议模式":
		return codexOAuthModeProtocol
	}
	return codexOAuthModeBrowser
}

type pkceCodes struct {
	CodeVerifier  string
	CodeChallenge string
}

func generatePKCECodes() pkceCodes {
	verifier := base64URLEncode(randBytes(96))
	sum := sha256.Sum256([]byte(verifier))
	return pkceCodes{CodeVerifier: verifier, CodeChallenge: base64URLEncode(sum[:])}
}

type codexOAuthAttempt struct {
	PKCE    pkceCodes
	State   string
	AuthURL string
}

func buildCodexAuthorizeURL(state string, pkce pkceCodes) string {
	params := url.Values{}
	params.Set("client_id", codexOAuthClientID)
	params.Set("response_type", "code")
	params.Set("redirect_uri", codexOAuthRedirectURI)
	params.Set("scope", codexOAuthScope)
	params.Set("state", state)
	params.Set("code_challenge", pkce.CodeChallenge)
	params.Set("code_challenge_method", "S256")
	params.Set("prompt", "login")
	params.Set("id_token_add_organizations", "true")
	params.Set("codex_cli_simplified_flow", "true")
	return codexAuthURL + "?" + params.Encode()
}

func newCodexOAuthAttempt() codexOAuthAttempt {
	pkce := generatePKCECodes()
	state := tokenURLSafe(24)
	return codexOAuthAttempt{PKCE: pkce, State: state, AuthURL: buildCodexAuthorizeURL(state, pkce)}
}

// ---------------------------------------------------------------------------
// Cookie mapping helpers
// ---------------------------------------------------------------------------

var cookieLiteralRe = regexp.MustCompile(`['"]?([^'",:;{}\s]+)['"]?\s*:\s*['"]([^'"]*)['"]`)

func normalizeCookieMapping(cookies any) map[string]string {
	out := map[string]string{}
	if cookies == nil {
		return out
	}
	switch v := cookies.(type) {
	case map[string]any:
		for k, val := range v {
			name := strings.TrimSpace(k)
			if name != "" && val != nil && strVal(val) != "" {
				out[name] = strVal(val)
			}
		}
		return out
	case map[string]string:
		for k, val := range v {
			if strings.TrimSpace(k) != "" && val != "" {
				out[k] = val
			}
		}
		return out
	case []any:
		for _, raw := range v {
			item := mapVal(raw)
			name := strings.TrimSpace(strVal(item["name"]))
			val := item["value"]
			if name != "" && val != nil && strVal(val) != "" {
				out[name] = strVal(val)
			}
		}
		return out
	case []map[string]any:
		for _, item := range v {
			name := strings.TrimSpace(strVal(item["name"]))
			val := item["value"]
			if name != "" && val != nil && strVal(val) != "" {
				out[name] = strVal(val)
			}
		}
		return out
	}
	text := strings.TrimSpace(strVal(cookies))
	if text == "" {
		return out
	}
	if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
		var parsed any
		if err := json.Unmarshal([]byte(text), &parsed); err == nil {
			return normalizeCookieMapping(parsed)
		}
		if matches := cookieLiteralRe.FindAllStringSubmatch(text, -1); len(matches) > 0 {
			for _, m := range matches {
				out[strings.TrimSpace(m[1])] = m[2]
			}
			return out
		}
	}
	for _, part := range strings.Split(text, ";") {
		part = strings.TrimSpace(part)
		if part == "" || !strings.Contains(part, "=") {
			continue
		}
		idx := strings.Index(part, "=")
		name := strings.TrimSpace(part[:idx])
		if name != "" {
			out[name] = strings.TrimSpace(part[idx+1:])
		}
	}
	return out
}

func codexOAuthSessionCookieMap(sessionToken string, cookies any) map[string]string {
	cookieMap := normalizeCookieMapping(cookies)
	if token := strings.TrimSpace(sessionToken); token != "" {
		cookieMap["__Secure-next-auth.session-token"] = token
	}
	for name, value := range cookieMap {
		if name == "" || value == "" {
			delete(cookieMap, name)
		}
	}
	return cookieMap
}

func hasCodexOAuthReusableSession(sessionToken string, cookies any) bool {
	cookieMap := codexOAuthSessionCookieMap(sessionToken, cookies)
	if strings.TrimSpace(sessionToken) != "" {
		return true
	}
	for _, key := range []string{"__Secure-next-auth.session-token", "login_session", "oai-client-auth-session"} {
		if cookieMap[key] != "" {
			return true
		}
	}
	return false
}

func seedSessionCookies(jar *simpleJar, cookieMap map[string]string) {
	for name, value := range cookieMap {
		switch name {
		case "oai-did", "oaicom-stable-id":
			jar.set(name, value, "auth.openai.com", "/")
			jar.set(name, value, "chatgpt.com", "/")
			jar.set(name, value, "chat.openai.com", "/")
		case "__Secure-next-auth.session-token":
			jar.set(name, value, "chatgpt.com", "/")
			jar.set(name, value, "chat.openai.com", "/")
		}
	}
}

func callbackFromRedirectURL(rawurl string) map[string]string {
	parsed, err := url.Parse(strings.TrimSpace(rawurl))
	if err != nil || parsed == nil {
		return nil
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "localhost" && host != "127.0.0.1" {
		return nil
	}
	if parsed.Port() != fmt.Sprintf("%d", codexCallbackPort) {
		return nil
	}
	if parsed.Path != "/auth/callback" && parsed.Path != "/success" {
		return nil
	}
	q := parsed.Query()
	return map[string]string{
		"code":              q.Get("code"),
		"state":             q.Get("state"),
		"error":             q.Get("error"),
		"error_description": q.Get("error_description"),
	}
}

// ---------------------------------------------------------------------------
// OAuth callback broker (single HTTP listener on 127.0.0.1:1455)
// ---------------------------------------------------------------------------

type oauthCallbackWaiter struct {
	state  string
	event  chan struct{}
	result map[string]string
	log    func(string)
	once   sync.Once
}

func newOAuthWaiter(state string, log func(string)) *oauthCallbackWaiter {
	w := &oauthCallbackWaiter{state: state, event: make(chan struct{}), log: log}
	return w
}

func (w *oauthCallbackWaiter) wait(timeout int) (map[string]string, error) {
	if timeout < 1 {
		timeout = 1
	}
	select {
	case <-w.event:
		out := map[string]string{}
		for k, v := range w.result {
			out[k] = v
		}
		return out, nil
	case <-time.After(time.Duration(timeout) * time.Second):
		return nil, fmt.Errorf("等待 Codex OAuth 回调超时")
	}
}

func (w *oauthCallbackWaiter) fired() bool {
	select {
	case <-w.event:
		return true
	default:
		return false
	}
}

type oauthCallbackBroker struct {
	mu      sync.Mutex
	waiters map[string]*oauthCallbackWaiter
	server  *http.Server
	started bool
}

var codexOAuthBroker = &oauthCallbackBroker{waiters: map[string]*oauthCallbackWaiter{}}

func (b *oauthCallbackBroker) register(waiter *oauthCallbackWaiter) error {
	if waiter.state == "" {
		waiter.state = tokenURLSafe(12)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.ensureStartedLocked(); err != nil {
		return err
	}
	b.waiters[waiter.state] = waiter
	return nil
}

func (b *oauthCallbackBroker) unregister(waiter *oauthCallbackWaiter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.waiters[waiter.state] == waiter {
		delete(b.waiters, waiter.state)
	}
}

func (b *oauthCallbackBroker) deliver(result map[string]string) bool {
	state := result["state"]
	var logFn func(string)
	b.mu.Lock()
	waiter := b.waiters[state]
	if waiter == nil && len(b.waiters) == 1 {
		for _, w := range b.waiters {
			waiter = w
		}
	}
	if waiter == nil {
		b.mu.Unlock()
		return false
	}
	first := !waiter.fired()
	waiter.result = map[string]string{}
	for k, v := range result {
		waiter.result[k] = v
	}
	waiter.once.Do(func() { close(waiter.event) })
	if first {
		logFn = waiter.log
	}
	b.mu.Unlock()
	if logFn != nil {
		logFn("Codex OAuth 本地回调已到达")
	}
	return true
}

func (b *oauthCallbackBroker) ensureStartedLocked() error {
	if b.started && b.server != nil {
		return nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/success", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body><h1>Codex OAuth complete</h1><p>You can close this window.</p></body></html>"))
	})
	mux.HandleFunc("/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		result := map[string]string{
			"code":              q.Get("code"),
			"state":             q.Get("state"),
			"error":             q.Get("error"),
			"error_description": q.Get("error_description"),
		}
		b.deliver(result)
		w.Header().Set("Location", "/success")
		w.WriteHeader(http.StatusFound)
	})
	addr := fmt.Sprintf("127.0.0.1:%d", codexCallbackPort)
	ln, err := listenTCP(addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux}
	b.server = srv
	b.started = true
	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

// ---------------------------------------------------------------------------
// OAuth HTTP transport
// ---------------------------------------------------------------------------

type oauthHTTPResult struct {
	Status  int
	URL     string
	Headers map[string]string
	Text    string
	Data    map[string]any
}

func (r oauthHTTPResult) ok() bool { return r.Status >= 200 && r.Status < 400 }

type oauthTransport interface {
	kind() string
	get(rawurl string) oauthHTTPResult
	postJSON(rawurl string, payload any, referer string, headers map[string]string) oauthHTTPResult
	sentinelHeaders(flow string) map[string]string
	close()
}

type oauthExternalCompleter interface {
	completeExternal(rawurl string, waiter *oauthCallbackWaiter) (map[string]string, error)
	prepareAuthOrigin()
}

type curlCodexOAuthTransport struct {
	client   *httpClient
	sentinel *openAISentinelClient
	deviceID string
	proxy    string
	timeout  time.Duration
	log      func(string)
}

func newCurlCodexOAuthTransport(proxy, sessionToken string, cookies any, log func(string), timeout int) *curlCodexOAuthTransport {
	if timeout < 30 {
		timeout = 30
	}
	if timeout > 300 {
		timeout = 300
	}
	if log == nil {
		log = func(string) {}
	}
	client := newHTTPClient(proxy, time.Duration(timeout)*time.Second, false)
	client.ua = codexAuthBrowserUA
	cookieMap := codexOAuthSessionCookieMap(sessionToken, cookies)
	seedSessionCookies(client.jar, cookieMap)
	deviceID := strings.TrimSpace(cookieMap["oai-did"])
	if deviceID == "" {
		deviceID = uuidV4()
		client.jar.set("oai-did", deviceID, "auth.openai.com", "/")
	}
	sentinel := newOpenAISentinelClient(client, codexAuthBrowserUA, proxy, log)
	return &curlCodexOAuthTransport{
		client: client, sentinel: sentinel, deviceID: deviceID, proxy: proxy,
		timeout: time.Duration(timeout) * time.Second, log: log,
	}
}

func (t *curlCodexOAuthTransport) kind() string { return codexOAuthModeProtocol }

func (t *curlCodexOAuthTransport) result(resp *httpResponse, err error) oauthHTTPResult {
	if err != nil {
		return oauthHTTPResult{Status: 0, Text: err.Error(), Headers: map[string]string{}, Data: map[string]any{}}
	}
	headers := map[string]string{}
	for k, values := range resp.Headers {
		if len(values) > 0 {
			headers[strings.ToLower(k)] = values[0]
		}
	}
	data := map[string]any{}
	if len(resp.Body) > 0 {
		_ = json.Unmarshal(resp.Body, &data)
	}
	return oauthHTTPResult{Status: resp.StatusCode, URL: resp.URL, Headers: headers, Text: resp.Text, Data: data}
}

func (t *curlCodexOAuthTransport) get(rawurl string) oauthHTTPResult {
	headers := map[string]string{
		"Accept":          "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		"Accept-Language": "en-US,en;q=0.9",
		"User-Agent":      codexAuthBrowserUA,
	}
	resp, err := t.client.doRequest(http.MethodGet, rawurl, headers, nil, "", false, t.timeout)
	return t.result(resp, err)
}

func (t *curlCodexOAuthTransport) postJSON(rawurl string, payload any, referer string, headers map[string]string) oauthHTTPResult {
	reqHeaders := map[string]string{
		"Accept":          "application/json",
		"Origin":          "https://auth.openai.com",
		"Referer":         referer,
		"Accept-Language": "en-US,en;q=0.9",
		"User-Agent":      codexAuthBrowserUA,
	}
	for k, v := range headers {
		reqHeaders[k] = v
	}
	var body []byte
	if payload != nil {
		body, _ = json.Marshal(payload)
		reqHeaders["Content-Type"] = "application/json"
	}
	resp, err := t.client.doRequest(http.MethodPost, rawurl, reqHeaders, body, "", false, t.timeout)
	return t.result(resp, err)
}

func (t *curlCodexOAuthTransport) sentinelHeaders(flow string) map[string]string {
	headers, err := t.sentinel.buildHeaders(t.deviceID, flow)
	if err != nil {
		t.log(fmt.Sprintf("Codex OAuth Sentinel token 生成失败: %s", truncateText(err.Error(), 120)))
		return map[string]string{}
	}
	return headers
}

func (t *curlCodexOAuthTransport) close() {}

// ---------------------------------------------------------------------------
// OAuth payload helpers
// ---------------------------------------------------------------------------

func oauthPayload(result oauthHTTPResult) map[string]any {
	payload := mapVal(result.Data)
	if _, hasPage := payload["page"]; !hasPage {
		if nested, ok := payload["data"].(map[string]any); ok {
			return nested
		}
	}
	return payload
}

func oauthPage(payload map[string]any) map[string]any { return mapVal(payload["page"]) }

func oauthPageType(payload map[string]any) string {
	return strings.TrimSpace(firstNonEmptyStr(oauthPage(payload)["type"], payload["page_type"]))
}

func oauthPagePayload(payload map[string]any) map[string]any {
	return mapVal(oauthPage(payload)["payload"])
}

func oauthContinueURL(payload map[string]any) string {
	pp := oauthPagePayload(payload)
	return strings.TrimSpace(firstNonEmptyStr(
		payload["continue_url"], payload["redirect_url"], pp["continue_url"], pp["url"],
	))
}

func oauthErrorText(result oauthHTTPResult) string {
	payload := oauthPayload(result)
	if errVal, ok := payload["error"]; ok {
		if em, ok := errVal.(map[string]any); ok {
			code := strings.TrimSpace(strVal(em["code"]))
			message := strings.TrimSpace(strVal(em["message"]))
			if code != "" && message != "" {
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
	pp := oauthPagePayload(payload)
	if errs := pp["errors"]; errs != nil {
		return truncateText(marshalCompact(errs), 500)
	}
	snippet := strings.TrimSpace(whitespaceRe.ReplaceAllString(truncateText(result.Text, 300), " "))
	if snippet == "" {
		return fmt.Sprintf("HTTP %d", result.Status)
	}
	return snippet
}

var callbackTextRe = regexp.MustCompile(`https?://(?:localhost|127\.0\.0\.1):1455/(?:auth/callback|success)\?[^"'\s<>]+`)

func callbackFromOAuthResult(result oauthHTTPResult, waiter *oauthCallbackWaiter) map[string]string {
	if waiter != nil && waiter.fired() {
		cb, _ := waiter.wait(1)
		return cb
	}
	candidates := []string{result.URL, result.Headers["location"]}
	payload := oauthPayload(result)
	pp := oauthPagePayload(payload)
	for _, v := range []any{
		payload["continue_url"], payload["redirect_url"], payload["url"],
		pp["continue_url"], pp["redirect_url"], pp["url"],
	} {
		candidates = append(candidates, strVal(v))
	}
	for _, candidate := range candidates {
		candidate = strings.ReplaceAll(candidate, "&amp;", "&")
		if cb := callbackFromRedirectURL(candidate); cb != nil {
			return cb
		}
	}
	if match := callbackTextRe.FindString(result.Text); match != "" {
		return callbackFromRedirectURL(strings.ReplaceAll(match, "&amp;", "&"))
	}
	return nil
}

func followOAuthGET(transport oauthTransport, rawurl string, waiter *oauthCallbackWaiter) (oauthHTTPResult, map[string]string, error) {
	current := strings.TrimSpace(rawurl)
	result := oauthHTTPResult{URL: current, Headers: map[string]string{}, Data: map[string]any{}}
	for range 16 {
		result = transport.get(current)
		if cb := callbackFromOAuthResult(result, waiter); cb != nil {
			return result, cb, nil
		}
		location := strings.TrimSpace(result.Headers["location"])
		if result.Status >= 300 && result.Status < 400 && location != "" {
			current = urlJoin(current, location)
			continue
		}
		return result, nil, nil
	}
	return result, nil, fmt.Errorf("Codex OAuth 授权重定向次数过多")
}

func workspaceIDFromPayload(payload map[string]any) string {
	values := []map[string]any{payload, oauthPagePayload(payload)}
	if authSession, ok := payload["oai-client-auth-session"].(map[string]any); ok {
		values = append(values, authSession)
	}
	for _, value := range values {
		if current := strings.TrimSpace(strVal(value["current_workspace_id"])); current != "" {
			return current
		}
		for _, raw := range listVal(value["workspaces"]) {
			ws := mapVal(raw)
			if id := strings.TrimSpace(strVal(ws["id"])); id != "" {
				return id
			}
		}
	}
	return ""
}

func organizationSelectionFromPayload(payload map[string]any) (string, string) {
	values := []map[string]any{payload, oauthPagePayload(payload)}
	if authSession, ok := payload["oai-client-auth-session"].(map[string]any); ok {
		values = append(values, authSession)
	}
	for _, value := range values {
		orgs := listVal(value["orgs"])
		if len(orgs) == 0 {
			orgs = listVal(value["organizations"])
		}
		for _, rawOrg := range orgs {
			org := mapVal(rawOrg)
			orgID := strings.TrimSpace(firstNonEmptyStr(org["id"], org["org_id"]))
			projectID := ""
			for _, rawProject := range listVal(org["projects"]) {
				project := mapVal(rawProject)
				if id := strings.TrimSpace(strVal(project["id"])); id != "" {
					projectID = id
					break
				}
			}
			if orgID != "" {
				return orgID, projectID
			}
		}
	}
	return "", ""
}

func normalizeProtocolPhoneNumber(value string) string {
	text := strings.TrimSpace(value)
	digits := strings.Builder{}
	for _, r := range text {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	if digits.Len() == 0 {
		return ""
	}
	return "+" + digits.String()
}

func callbackValue(cb func() (string, error), label string) (string, error) {
	if cb == nil {
		return "", fmt.Errorf("Codex OAuth 遇到 %s，但未配置回调", label)
	}
	value, err := cb()
	if err != nil {
		return "", err
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("Codex OAuth %s 回调未返回数据", label)
	}
	return value, nil
}

// driveCodexOAuthProtocolStateMachine mirrors codex_oauth._drive_codex_oauth_protocol_state_machine.
func driveCodexOAuthProtocolStateMachine(
	transport oauthTransport,
	authURL, email, password, registrationAuthMode string,
	waiter *oauthCallbackWaiter,
	logFn func(string),
	otpCallback func() (string, error),
	phoneCallback codexPhoneCallback,
) (map[string]string, error) {
	if logFn == nil {
		logFn = func(string) {}
	}
	api := "https://auth.openai.com/api/accounts"
	result, callback, err := followOAuthGET(transport, authURL, waiter)
	if err != nil {
		return nil, err
	}
	if callback != nil {
		return callback, nil
	}
	if result.Status >= 400 {
		return nil, fmt.Errorf("Codex OAuth 授权初始化失败: %s", oauthErrorText(result))
	}
	payload := oauthPayload(result)
	pageType := oauthPageType(payload)
	if pageType == "" {
		identifierHeaders := transport.sentinelHeaders("authorize_continue")
		result = transport.postJSON(api+"/authorize/continue", map[string]any{
			"username": map[string]any{"kind": "email", "value": email},
		}, "https://auth.openai.com/log-in", identifierHeaders)
	}
	lastPageType := ""
	phoneNumber := ""
	phoneSent := false
	phoneAttempts := 0
	phoneAttemptLimit := 3
	if phoneCallback != nil {
		if n := phoneCallback.phoneMaxAttempts(); n > 0 {
			phoneAttemptLimit = n
		}
	}
	emailOTPAttempts := 0
	phoneOTPAttempts := 0
	externalResumeCount := 0
	for range 32 {
		callback := callbackFromOAuthResult(result, waiter)
		if callback != nil {
			return callback, nil
		}
		payload = oauthPayload(result)
		pageType = oauthPageType(payload)
		continueURL := oauthContinueURL(payload)
		if pageType != "" && pageType != lastPageType {
			logFn(fmt.Sprintf("Codex OAuth %s 状态: %s", transport.kind(), pageType))
			lastPageType = pageType
		}
		if result.Status >= 400 || !isEmptyValue(payload["error"]) {
			errorText := oauthErrorText(result)
			effectivePageType := pageType
			if effectivePageType == "" {
				effectivePageType = lastPageType
			}
			if effectivePageType == "add_phone" && phoneAttempts < phoneAttemptLimit {
				if phoneCallback != nil {
					phoneCallback.markSendFailed(errorText)
					phoneCallback.reset()
				}
				phoneNumber = ""
				phoneSent = false
				logFn(fmt.Sprintf("Codex OAuth add_phone 号码未通过，换号重试 (%d/%d): %s", phoneAttempts+1, phoneAttemptLimit, truncateText(errorText, 180)))
				result = oauthHTTPResult{Status: 200, URL: "https://auth.openai.com/add-phone", Headers: map[string]string{},
					Data: map[string]any{"page": map[string]any{"type": "add_phone"}}}
				continue
			}
			if pageType == "email_otp_verification" && emailOTPAttempts < 3 {
				logFn(fmt.Sprintf("Codex OAuth 邮箱验证码未通过，继续取件: %s", truncateText(errorText, 180)))
			} else if pageType == "phone_otp_verification" && phoneOTPAttempts < 3 {
				if phoneCallback != nil {
					phoneCallback.markCodeFailed(errorText)
				}
				logFn(fmt.Sprintf("Codex OAuth 手机验证码未通过，继续取码: %s", truncateText(errorText, 180)))
			} else {
				if phoneSent && phoneCallback != nil {
					phoneCallback.markSendFailed(errorText)
				}
				return nil, fmt.Errorf("Codex OAuth %s 状态请求失败: %s", transport.kind(), errorText)
			}
		}
		switch pageType {
		case "login_start", "login_or_signup_start":
			result = transport.postJSON(api+"/authorize/continue", map[string]any{
				"username": map[string]any{"kind": "email", "value": email},
			}, "https://auth.openai.com/log-in", transport.sentinelHeaders("authorize_continue"))
		case "login_password":
			if password != "" {
				result = transport.postJSON(api+"/password/verify", map[string]any{"password": password},
					"https://auth.openai.com/log-in/password", transport.sentinelHeaders("password_verify"))
			} else if strings.ToLower(strings.TrimSpace(registrationAuthMode)) == "email_otp" {
				result = transport.postJSON(api+"/passwordless/send-otp", nil, "https://auth.openai.com/log-in/password", nil)
			} else {
				return nil, fmt.Errorf("Codex OAuth 登录状态需要账号密码")
			}
		case "email_otp_verification", "email_otp_verification_registration":
			emailOTPAttempts++
			code, err := callbackValue(otpCallback, "邮箱验证码")
			if err != nil {
				return nil, err
			}
			result = transport.postJSON(api+"/email-otp/validate", map[string]any{"code": code}, "https://auth.openai.com/email-verification", nil)
		case "add_phone":
			phoneAttempts++
			if phoneCallback == nil {
				return nil, fmt.Errorf("Codex OAuth 遇到 add_phone，但未配置回调")
			}
			rawPhone, err := phoneCallback.call()
			if err != nil {
				return nil, err
			}
			phoneNumber = normalizeProtocolPhoneNumber(rawPhone)
			logFn(fmt.Sprintf("Codex OAuth %s: 提交手机号 %s", transport.kind(), maskPhoneNumber(phoneNumber)))
			result = transport.postJSON(api+"/add-phone/send", map[string]any{"phone_number": phoneNumber}, "https://auth.openai.com/add-phone", nil)
			if result.ok() && isEmptyValue(oauthPayload(result)["error"]) {
				phoneSent = true
				phoneCallback.markSendSucceeded()
			}
		case "phone_otp_verification":
			if phoneNumber == "" && !phoneSent {
				return nil, fmt.Errorf("Codex OAuth 进入手机验证页，但当前进程没有已提交的号码")
			}
			phoneOTPAttempts++
			if phoneCallback == nil {
				return nil, fmt.Errorf("Codex OAuth 遇到 phone_otp_verification，但未配置回调")
			}
			code, err := phoneCallback.call()
			if err != nil {
				return nil, err
			}
			result = transport.postJSON(api+"/phone-otp/validate", map[string]any{"code": code}, "https://auth.openai.com/phone-verification", transport.sentinelHeaders("verify_phone_otp"))
			if result.ok() && isEmptyValue(oauthPayload(result)["error"]) {
				phoneCallback.reportSuccess()
			}
		case "sign_in_with_chatgpt_codex_consent":
			workspaceID := workspaceIDFromPayload(payload)
			if workspaceID == "" {
				return nil, fmt.Errorf("Codex OAuth Consent 状态缺少 workspace_id")
			}
			result = transport.postJSON(api+"/workspace/select", map[string]any{"workspace_id": workspaceID},
				"https://auth.openai.com/sign-in-with-chatgpt/codex/consent", nil)
		case "sign_in_with_chatgpt_codex_org":
			orgID, projectID := organizationSelectionFromPayload(payload)
			if orgID == "" {
				return nil, fmt.Errorf("Codex OAuth Organization 状态缺少 org_id")
			}
			result = transport.postJSON(api+"/organization/select", map[string]any{"org_id": orgID, "project_id": projectID},
				"https://auth.openai.com/sign-in-with-chatgpt/codex/organization", nil)
		case "external_url":
			if continueURL == "" {
				break
			}
			targetParsed, _ := url.Parse(continueURL)
			host := ""
			if targetParsed != nil {
				host = strings.ToLower(targetParsed.Hostname())
			}
			isChatGPTSessionHop := host == "chatgpt.com" || host == "chat.openai.com"
			if comp, ok := transport.(oauthExternalCompleter); ok {
				logFn(fmt.Sprintf("Codex OAuth %s: 交付最终 external_url 到本地回调", transport.kind()))
				cb, cerr := comp.completeExternal(continueURL, waiter)
				if cb != nil {
					return cb, nil
				}
				if isChatGPTSessionHop {
					externalResumeCount++
					if externalResumeCount > 3 {
						return nil, fmt.Errorf("Codex OAuth ChatGPT 会话回调循环次数过多")
					}
					logFn("Codex OAuth browser_protocol: ChatGPT 会话已建立，恢复 Codex authorize")
					comp.prepareAuthOrigin()
					result, callback, err = followOAuthGET(transport, authURL, waiter)
					if err != nil {
						return nil, err
					}
					if callback != nil {
						return callback, nil
					}
					cb, _ = comp.completeExternal(authURL, waiter)
					if cb != nil {
						return cb, nil
					}
					continue
				}
				if cerr != nil {
					return nil, cerr
				}
				return nil, fmt.Errorf("Codex OAuth browser_protocol external_url 未到达本地回调")
			}
			result, callback, err = followOAuthGET(transport, continueURL, waiter)
			if err != nil {
				return nil, err
			}
			if callback != nil {
				return callback, nil
			}
			if isChatGPTSessionHop {
				externalResumeCount++
				if externalResumeCount > 3 {
					return nil, fmt.Errorf("Codex OAuth ChatGPT 会话回调循环次数过多")
				}
				result, callback, err = followOAuthGET(transport, authURL, waiter)
				if err != nil {
					return nil, err
				}
				if callback != nil {
					return callback, nil
				}
			}
		case "error", "account_deactivated":
			return nil, fmt.Errorf("Codex OAuth 认证状态异常: %s", oauthErrorText(result))
		default:
			if continueURL != "" {
				if direct := callbackFromRedirectURL(continueURL); direct != nil {
					return direct, nil
				}
				result, callback, err = followOAuthGET(transport, urlJoin("https://auth.openai.com", continueURL), waiter)
				if err != nil {
					return nil, err
				}
				if callback != nil {
					return callback, nil
				}
				continue
			}
			if waiter != nil {
				select {
				case <-waiter.event:
					cb, _ := waiter.wait(1)
					return cb, nil
				case <-time.After(500 * time.Millisecond):
				}
			}
			return nil, fmt.Errorf("Codex OAuth %s 未识别状态: page=%s HTTP %d %s",
				transport.kind(), firstNonEmptyStr(pageType, "-"), result.Status, truncateText(oauthErrorText(result), 240))
		}
	}
	return nil, fmt.Errorf("Codex OAuth %s 状态转换次数过多", transport.kind())
}

// ---------------------------------------------------------------------------
// Token exchange + auth file saving
// ---------------------------------------------------------------------------

func decodeJWT(token string) map[string]any { return decodeJWTPayload(token) }

func tokenIdentity(idToken string) map[string]string {
	claims := decodeJWTPayload(idToken)
	auth := mapVal(claims["https://api.openai.com/auth"])
	profile := mapVal(claims["https://api.openai.com/profile"])
	planType := strings.TrimSpace(strVal(auth["chatgpt_plan_type"]))
	if planType == "" {
		planType = "unknown"
	}
	return map[string]string{
		"email":      strings.TrimSpace(firstNonEmptyStr(claims["email"], profile["email"])),
		"account_id": strings.TrimSpace(strVal(auth["chatgpt_account_id"])),
		"chatgpt_user_id": strings.TrimSpace(firstNonEmptyStr(
			auth["chatgpt_user_id"], auth["chatgpt_account_user_id"], auth["user_id"],
		)),
		"plan_type": planType,
	}
}

func normalizeFilenamePart(value, fallback string) string {
	cleaned := []rune{}
	prevDash := false
	for _, ch := range strings.ToLower(strings.TrimSpace(value)) {
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			cleaned = append(cleaned, ch)
			prevDash = false
		} else if !prevDash {
			cleaned = append(cleaned, '-')
			prevDash = true
		}
	}
	out := strings.Trim(string(cleaned), "-")
	if out == "" {
		return fallback
	}
	return out
}

func codexCredentialFilename(email, planType, accountID string) string {
	accountHash := ""
	if accountID != "" {
		sum := sha256.Sum256([]byte(accountID))
		accountHash = hex.EncodeToString(sum[:])[:8]
	}
	emailPart := normalizeFilenamePart(email, "account")
	planPart := normalizeFilenamePart(planType, "")
	if accountHash != "" && planPart != "" {
		return fmt.Sprintf("codex-%s-%s-%s.json", accountHash, emailPart, planPart)
	}
	if accountHash != "" {
		return fmt.Sprintf("codex-%s-%s.json", accountHash, emailPart)
	}
	if planPart != "" {
		return fmt.Sprintf("codex-%s-%s.json", emailPart, planPart)
	}
	return fmt.Sprintf("codex-%s.json", emailPart)
}

func normalizeEmailForCompare(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func exchangeCodeForTokens(code string, pkce pkceCodes, proxy string, timeout int, logFn func(string)) (map[string]any, error) {
	if timeout <= 0 {
		timeout = 60
	}
	client := newHTTPClient(proxy, time.Duration(timeout)*time.Second, false)
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("client_id", codexOAuthClientID)
	form.Set("code", code)
	form.Set("redirect_uri", codexOAuthRedirectURI)
	form.Set("code_verifier", pkce.CodeVerifier)
	headers := map[string]string{
		"Accept":       "application/json",
		"Content-Type": "application/x-www-form-urlencoded",
		"User-Agent":   codexUserAgent,
	}
	retryableStatus := map[int]bool{408: true, 425: true, 429: true, 500: true, 502: true, 503: true, 504: true}
	var resp *httpResponse
	var lastErr error
	for attempt := 1; attempt <= 4; attempt++ {
		resp, lastErr = client.postForm(codexTokenURL, form, headers, true)
		if lastErr == nil && !retryableStatus[resp.StatusCode] {
			break
		}
		if attempt >= 4 {
			break
		}
		delay := 1 << (attempt - 1)
		if delay > 8 {
			delay = 8
		}
		msg := ""
		if lastErr != nil {
			msg = lastErr.Error()
		} else {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		if logFn != nil {
			logFn(fmt.Sprintf("Codex OAuth token 交换遇到瞬时网络/代理异常，%ds 后自动重试 (%d/4): %s", delay, attempt, msg))
		}
		time.Sleep(time.Duration(delay) * time.Second)
	}
	if lastErr != nil {
		return nil, fmt.Errorf("Codex OAuth token exchange 失败: %v", lastErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Codex OAuth token exchange 失败 HTTP %d: %s", resp.StatusCode, truncateText(resp.Text, 500))
	}
	payload := resp.jsonMap()
	if strings.TrimSpace(strVal(payload["access_token"])) == "" {
		return nil, fmt.Errorf("Codex OAuth token exchange 未返回 access_token")
	}
	return payload, nil
}

func saveCodexAuthFile(tokenRecord map[string]any) (string, error) {
	identity := tokenIdentity(strVal(tokenRecord["id_token"]))
	dir := strings.TrimSpace(os.Getenv("CODEX_AUTH_DIR"))
	if dir == "" {
		dir = filepath.Join(core.ProjectRoot(), "data", "codex_auths")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	filename := codexCredentialFilename(
		firstNonEmptyStr(identity["email"], tokenRecord["email"]),
		firstNonEmptyStr(identity["plan_type"], "unknown"),
		firstNonEmptyStr(identity["account_id"], tokenRecord["account_id"]),
	)
	path := filepath.Join(dir, filename)
	pretty, err := json.MarshalIndent(tokenRecord, "", "  ")
	if err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(pretty, '\n'), 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return path, nil
}

func finalizeCodexOAuthCallback(callback map[string]string, expectedState string, pkce pkceCodes, email, proxy string, logFn func(string)) (map[string]any, error) {
	if logFn == nil {
		logFn = func(string) {}
	}
	if errVal := strings.TrimSpace(callback["error"]); errVal != "" {
		detail := firstNonEmptyStr(callback["error_description"], errVal)
		return nil, fmt.Errorf("Codex OAuth 回调失败: %s", detail)
	}
	if callback["state"] != expectedState {
		return nil, fmt.Errorf("Codex OAuth state 校验失败")
	}
	code := strings.TrimSpace(callback["code"])
	if code == "" {
		return nil, fmt.Errorf("Codex OAuth 回调缺少 code")
	}
	logFn("Codex OAuth 回调已收到，正在交换 token")
	tokenPayload, err := exchangeCodeForTokens(code, pkce, proxy, 60, logFn)
	if err != nil {
		return nil, err
	}
	expiresIn := core.ToInt(tokenPayload["expires_in"], 0)
	identity := tokenIdentity(strVal(tokenPayload["id_token"]))
	identityEmail := strings.TrimSpace(identity["email"])
	if identityEmail != "" && normalizeEmailForCompare(identityEmail) != normalizeEmailForCompare(email) {
		return nil, fmt.Errorf("Codex OAuth 返回邮箱不匹配: 预期 %s，实际 %s", email, identityEmail)
	}
	expiresAt := ""
	if expiresIn > 0 {
		expiresAt = time.Now().UTC().Add(time.Duration(expiresIn) * time.Second).Format("2006-01-02T15:04:05Z")
	}
	recordEmail := identityEmail
	if recordEmail == "" {
		recordEmail = email
	}
	tokenRecord := map[string]any{
		"id_token":      strVal(tokenPayload["id_token"]),
		"access_token":  strVal(tokenPayload["access_token"]),
		"refresh_token": strVal(tokenPayload["refresh_token"]),
		"account_id":    identity["account_id"],
		"last_refresh":  utcnowISOSec(),
		"email":         recordEmail,
		"type":          "codex",
		"expired":       expiresAt,
	}
	authPath, err := saveCodexAuthFile(tokenRecord)
	if err != nil {
		return nil, fmt.Errorf("保存 Codex OAuth 登录数据失败: %v", err)
	}
	logFn(fmt.Sprintf("Codex OAuth 登录数据已保存: %s", authPath))
	return map[string]any{
		"message":                     "Codex OAuth 授权完成",
		"codex_auth_path":             authPath,
		"codex_email":                 tokenRecord["email"],
		"codex_account_id":            tokenRecord["account_id"],
		"codex_plan_type":             firstNonEmptyStr(identity["plan_type"], "unknown"),
		"codex_access_token":          tokenRecord["access_token"],
		"codex_refresh_token":         tokenRecord["refresh_token"],
		"codex_id_token":              tokenRecord["id_token"],
		"codex_expires_at":            tokenRecord["expired"],
		"codex_last_refresh":          tokenRecord["last_refresh"],
		"codex_access_token_preview":  maskSecretValue(tokenRecord["access_token"]),
		"codex_refresh_token_preview": maskSecretValue(tokenRecord["refresh_token"]),
		"codex_id_token_preview":      maskSecretValue(tokenRecord["id_token"]),
	}, nil
}

var _ = regexp.MustCompile
