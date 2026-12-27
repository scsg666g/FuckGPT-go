package providers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math/rand/v2"
	"mime/quotedprintable"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
)

var remoteEmailPattern = regexp.MustCompile(`(?i)[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}`)
var remoteURLPattern = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)

var remoteDefaultCodePatterns = []string{
	`(?is)(?:verification\s+code|one[-\s]*time\s+(?:password|code)|security\s+code|login\s+code|验证码|校验码|动态码|認證碼|驗證碼)[^0-9]{0,30}(\d{4,8})`,
	`(?is)\bcode\b[^0-9]{0,12}(\d{4,8})`,
	`(?<![a-zA-Z0-9])(\d{4,8})(?![a-zA-Z0-9])`,
}

func normalizeDomainValue(v any) string {
	return strings.TrimLeft(strings.ToLower(strings.TrimSpace(strAny(v))), "@")
}

func mailboxPyQuote(s string) string {
	const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-~"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if strings.IndexByte(unreserved, c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString(fmt.Sprintf("%%%02X", c))
		}
	}
	return b.String()
}

type recordingJar struct {
	mu      sync.Mutex
	jar     http.CookieJar
	cookies map[string]string
}

func newRecordingJar() *recordingJar {
	inner, _ := cookiejar.New(nil)
	return &recordingJar{jar: inner, cookies: map[string]string{}}
}

func (r *recordingJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	r.mu.Lock()
	for _, c := range cookies {
		if c.MaxAge < 0 || c.Value == "" && c.MaxAge == 0 && c.Expires.Before(time.Now()) {
			delete(r.cookies, c.Name)
			continue
		}
		r.cookies[c.Name] = c.Value
	}
	r.mu.Unlock()
	r.jar.SetCookies(u, cookies)
}

func (r *recordingJar) Cookies(u *url.URL) []*http.Cookie {
	return r.jar.Cookies(u)
}

func (r *recordingJar) all() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]string{}
	for k, v := range r.cookies {
		out[k] = v
	}
	return out
}

func (r *recordingJar) setAll(values map[string]string) {
	r.mu.Lock()
	for k, v := range values {
		r.cookies[k] = v
	}
	r.mu.Unlock()
}

// RemoteMailbox mirrors core.remote_mailboxes.RemoteMailbox.
type RemoteMailbox struct {
	cancelState
	ProviderKey    string
	Proxy          string
	PollInterval   float64
	RequestTimeout float64
	client         *http.Client
	extraHeaders   map[string]string
	secretsMu      sync.Mutex
	secrets        map[string]bool
	logFn          func(string)
	fetchFn        func(MailboxAccount) ([]map[string]any, error)
}

func newRemoteMailbox(providerKey, proxy string, pollInterval, requestTimeout float64, logFn func(string)) *RemoteMailbox {
	if pollInterval < 0 {
		pollInterval = 0
	}
	if requestTimeout < 1 {
		requestTimeout = 1
	}
	return &RemoteMailbox{
		ProviderKey:    providerKey,
		Proxy:          proxy,
		PollInterval:   pollInterval,
		RequestTimeout: requestTimeout,
		client:         newProxyHTTPClient(proxy, 0, nil),
		secrets:        map[string]bool{},
		logFn:          logFn,
	}
}

func (r *RemoteMailbox) addSecret(value string) {
	if value == "" {
		return
	}
	r.secretsMu.Lock()
	r.secrets[value] = true
	r.secretsMu.Unlock()
}

func (r *RemoteMailbox) addSecrets(values ...string) {
	for _, v := range values {
		r.addSecret(v)
	}
}

func (r *RemoteMailbox) redact(value any) string {
	text := strAny(value)
	r.secretsMu.Lock()
	secrets := make([]string, 0, len(r.secrets))
	for secret := range r.secrets {
		secrets = append(secrets, secret)
	}
	r.secretsMu.Unlock()
	sort.SliceStable(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	return text
}

func (r *RemoteMailbox) log(message string) {
	if r.logFn == nil {
		return
	}
	defer func() { _ = recover() }()
	r.logFn(r.redact(message))
}

// SetLogger allows wiring a logger after construction.
func (r *RemoteMailbox) SetLogger(logFn func(string)) { r.logFn = logFn }

type httpReqOpts struct {
	Params   url.Values
	Headers  map[string]string
	JSONBody any
	HasJSON  bool
	Form     url.Values
}

func (r *RemoteMailbox) httpDo(method, rawURL string, opts httpReqOpts) ([]byte, int, http.Header, error) {
	if err := r.raiseIfCancelled(); err != nil {
		return nil, 0, nil, err
	}
	fullURL := rawURL
	if len(opts.Params) > 0 {
		sep := "?"
		if strings.Contains(fullURL, "?") {
			sep = "&"
		}
		fullURL += sep + opts.Params.Encode()
	}
	var body io.Reader
	contentType := ""
	if opts.HasJSON {
		encoded, err := json.Marshal(opts.JSONBody)
		if err != nil {
			return nil, 0, nil, err
		}
		body = bytes.NewReader(encoded)
		contentType = "application/json"
	} else if opts.Form != nil {
		body = strings.NewReader(opts.Form.Encode())
		contentType = "application/x-www-form-urlencoded"
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(r.RequestTimeout*float64(time.Second)))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, 0, nil, err
	}
	for k, v := range r.extraHeaders {
		req.Header.Set(k, v)
	}
	for k, v := range opts.Headers {
		req.Header.Set(k, v)
	}
	if contentType != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := r.client
	if client == nil {
		client = newProxyHTTPClient(r.Proxy, 0, nil)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, resp.Header, err
	}
	return data, resp.StatusCode, resp.Header, nil
}

func (r *RemoteMailbox) parseJSON(body []byte, status int, action string) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var payload any
	if err := dec.Decode(&payload); err != nil {
		preview := r.redact(string(body))
		if len(preview) > 200 {
			preview = preview[:200]
		}
		msg := fmt.Sprintf("%s返回非 JSON: HTTP %d %s", action, status, preview)
		return nil, errors.New(strings.TrimSpace(msg))
	}
	if status >= 400 {
		errorVal := any(payload)
		if m, ok := payload.(map[string]any); ok {
			for _, key := range []string{"error", "message", "detail"} {
				if v, exists := m[key]; exists && v != nil && core.Str(v) != "" {
					errorVal = v
					break
				}
			}
		}
		return nil, fmt.Errorf("%s失败: HTTP %d %s", action, status, r.redact(errorVal))
	}
	if m, ok := payload.(map[string]any); ok {
		if success, exists := m["success"]; exists && success == false {
			errVal := firstNonEmptyStr(strAny(m["error"]), strAny(m["message"]), "unknown error")
			return nil, fmt.Errorf("%s失败: %s", action, r.redact(errVal))
		}
	}
	return payload, nil
}

func (r *RemoteMailbox) jsonReq(method, rawURL string, opts httpReqOpts, action string) (any, error) {
	body, status, _, err := r.httpDo(method, rawURL, opts)
	if err != nil {
		return nil, err
	}
	return r.parseJSON(body, status, action)
}

func unwrapPayload(payload any) any {
	if m, ok := payload.(map[string]any); ok {
		if v, exists := m["data"]; exists {
			return v
		}
	}
	return payload
}

func (r *RemoteMailbox) credentialsOf(account MailboxAccount) map[string]any {
	providerAccount := mapFromAny(account.Extra["provider_account"])
	return mapFromAny(providerAccount["credentials"])
}

func (r *RemoteMailbox) makeAccount(email, accountID string, credentials, metadata map[string]any) MailboxAccount {
	creds := map[string]any{"email": email}
	for k, v := range credentials {
		creds[k] = v
	}
	meta := map[string]any{"source": r.ProviderKey}
	for k, v := range metadata {
		meta[k] = v
	}
	resourceID := strings.TrimSpace(accountID)
	if resourceID == "" {
		resourceID = strings.TrimSpace(email)
	}
	if resourceID == "" {
		resourceID = email
	}
	resourceMeta := map[string]any{"email": email}
	for k, v := range meta {
		resourceMeta[k] = v
	}
	return MailboxAccount{
		Email:     email,
		AccountID: resourceID,
		Extra: map[string]any{
			"provider": r.ProviderKey,
			"provider_account": map[string]any{
				"provider_type":    "mailbox",
				"provider_name":    r.ProviderKey,
				"login_identifier": email,
				"display_name":     email,
				"credentials":      creds,
				"metadata":         meta,
			},
			"provider_resource": map[string]any{
				"provider_type":       "mailbox",
				"provider_name":       r.ProviderKey,
				"resource_type":       "mailbox",
				"resource_identifier": resourceID,
				"handle":              email,
				"display_name":        email,
				"metadata":            resourceMeta,
			},
		},
	}
}

func remoteMessageID(message map[string]any) string {
	for _, key := range []string{"id", "message_id", "messageId", "msgid", "_id"} {
		if v, ok := message[key]; ok && v != nil && core.Str(v) != "" {
			return core.Str(v)
		}
	}
	material := strings.Join([]string{
		strAny(message["date"]), strAny(message["createdAt"]), strAny(message["receivedAt"]),
		strAny(message["from"]), strAny(message["subject"]), strAny(message["text"]),
		strAny(message["body"]), strAny(message["html"]),
	}, "|")
	sum := sha256.Sum256([]byte(material))
	return hex.EncodeToString(sum[:])
}

func normalizeRemoteMessage(message, detail map[string]any) map[string]any {
	source := map[string]any{}
	for k, v := range message {
		source[k] = v
	}
	for k, v := range detail {
		source[k] = v
	}
	messageID := remoteMessageID(source)
	subject := firstNonEmptyStr(strAny(source["subject"]), strAny(source["title"]))
	textParts := []string{}
	for _, key := range []string{"text", "content", "body", "snippet", "intro", "raw", "raw_headers"} {
		textParts = append(textParts, strAny(source[key]))
	}
	text := strings.TrimSpace(strings.Join(textParts, " "))
	htmlParts := []string{}
	for _, key := range []string{"html", "html_content", "htmlBody"} {
		htmlParts = append(htmlParts, strAny(source[key]))
	}
	htmlBody := strings.TrimSpace(strings.Join(htmlParts, " "))
	from := any("")
	for _, key := range []string{"from", "from_address", "sender"} {
		if v, ok := source[key]; ok && v != nil && core.Str(v) != "" {
			from = v
			break
		}
	}
	receivedAt := any("")
	for _, key := range []string{"date", "createdAt", "created_at", "receivedAt", "received_at"} {
		if v, ok := source[key]; ok && v != nil && core.Str(v) != "" {
			receivedAt = v
			break
		}
	}
	return map[string]any{
		"id":          messageID,
		"subject":     subject,
		"text":        text,
		"html":        htmlBody,
		"from":        from,
		"received_at": receivedAt,
	}
}

var remoteTagRe = regexp.MustCompile(`<[^>]+>`)
var remoteWhitespaceRe = regexp.MustCompile(`\s+`)

func remoteMailText(message map[string]any) string {
	raw := strings.Join([]string{
		strAny(message["subject"]), strAny(message["from"]),
		strAny(message["text"]), strAny(message["html"]),
	}, " ")
	if strings.Contains(raw, "=") {
		if decoded, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(raw))); err == nil {
			raw = string(decoded)
		}
	}
	raw = html.UnescapeString(raw)
	raw = remoteTagRe.ReplaceAllString(raw, " ")
	raw = remoteEmailPattern.ReplaceAllString(raw, " ")
	raw = remoteURLPattern.ReplaceAllString(raw, " ")
	return strings.TrimSpace(remoteWhitespaceRe.ReplaceAllString(raw, " "))
}

func remoteExtractCode(text, pattern string) (string, error) {
	patterns := []*codeRegex{}
	if pattern != "" {
		compiled, err := compileCodeRegex(pattern)
		if err != nil {
			return "", err
		}
		patterns = append(patterns, compiled)
	}
	for _, p := range remoteDefaultCodePatterns {
		compiled, err := compileCodeRegex(p)
		if err == nil {
			patterns = append(patterns, compiled)
		}
	}
	for _, regex := range patterns {
		if code, ok := regex.find(strAny(text)); ok {
			return code, nil
		}
	}
	return "", nil
}

// GetCurrentIDs implements Mailbox.
func (r *RemoteMailbox) GetCurrentIDs(account MailboxAccount) (map[string]bool, error) {
	out := map[string]bool{}
	items, err := r.fetchMessages(account)
	if err != nil {
		if cerr := r.raiseIfCancelled(); cerr != nil {
			return out, cerr
		}
		return out, nil
	}
	for _, item := range items {
		out[remoteMessageID(item)] = true
	}
	return out, nil
}

// ListMessages implements Mailbox.
func (r *RemoteMailbox) ListMessages(account MailboxAccount, limit int) ([]map[string]any, error) {
	items, err := r.fetchMessages(account)
	if err != nil {
		return nil, err
	}
	normalized := make([]map[string]any, 0, len(items))
	for _, item := range items {
		normalized = append(normalized, normalizeRemoteMessage(item, nil))
	}
	if limit < 1 || limit > 50 {
		if limit < 1 {
			limit = 1
		} else {
			limit = 50
		}
	}
	result := []map[string]any{}
	for index, message := range normalized {
		if index >= limit {
			break
		}
		content := remoteMailText(message)
		previewRunes := []rune(content)
		if len(previewRunes) > 1000 {
			previewRunes = previewRunes[:1000]
		}
		code, _ := remoteExtractCode(content, "")
		link := ExtractVerificationLink(strings.Join([]string{
			strAny(message["subject"]), strAny(message["text"]), strAny(message["html"]),
		}, " "), "")
		item := map[string]any{}
		for k, v := range message {
			item[k] = v
		}
		item["preview"] = string(previewRunes)
		item["code"] = code
		item["link"] = link
		item["provider"] = r.ProviderKey
		result = append(result, item)
	}
	return result, nil
}

func (r *RemoteMailbox) sleep(seconds float64) error {
	remaining := seconds
	if remaining < 0 {
		remaining = 0
	}
	for remaining > 0 {
		if err := r.raiseIfCancelled(); err != nil {
			return err
		}
		chunk := remaining
		if chunk > 0.25 {
			chunk = 0.25
		}
		time.Sleep(time.Duration(chunk * float64(time.Second)))
		remaining -= chunk
	}
	return nil
}

// WaitForCode implements Mailbox.
func (r *RemoteMailbox) WaitForCode(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool, codePattern string) (string, error) {
	seen := map[string]bool{}
	for k, v := range beforeIDs {
		if v {
			seen[k] = true
		}
	}
	timeoutFloat := float64(timeout)
	if timeoutFloat < 0.01 {
		timeoutFloat = 0.01
	}
	deadline := time.Now().Add(time.Duration(timeoutFloat * float64(time.Second)))
	lastError := ""
	for time.Now().Before(deadline) {
		if cerr := r.raiseIfCancelled(); cerr != nil {
			return "", cerr
		}
		items, ferr := r.fetchMessages(account)
		if ferr != nil {
			if cerr := r.raiseIfCancelled(); cerr != nil {
				return "", cerr
			}
			lastError = r.redact(ferr)
		} else {
			for _, raw := range items {
				message := normalizeRemoteMessage(raw, nil)
				messageID := strAny(message["id"])
				if seen[messageID] {
					continue
				}
				seen[messageID] = true
				content := remoteMailText(message)
				if keyword != "" && !strings.Contains(strings.ToLower(content), strings.ToLower(keyword)) {
					continue
				}
				code, cerr := remoteExtractCode(content, codePattern)
				if cerr != nil {
					lastError = r.redact(cerr)
					continue
				}
				if code != "" {
					r.log(fmt.Sprintf("%s 收到验证码", r.ProviderKey))
					return code, nil
				}
			}
		}
		remaining := time.Until(deadline).Seconds()
		if remaining > 0 {
			sleepSec := r.PollInterval
			if remaining < sleepSec {
				sleepSec = remaining
			}
			if serr := r.sleep(sleepSec); serr != nil {
				return "", serr
			}
		}
	}
	suffix := ""
	if lastError != "" {
		suffix = "，最后错误: " + lastError
	}
	return "", &MailboxCodeTimeoutError{Message: fmt.Sprintf("等待邮箱验证码超时 (%ds)%s", timeout, suffix)}
}

// WaitForLink implements Mailbox.
func (r *RemoteMailbox) WaitForLink(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool) (string, error) {
	seen := map[string]bool{}
	for k, v := range beforeIDs {
		if v {
			seen[k] = true
		}
	}
	timeoutFloat := float64(timeout)
	if timeoutFloat < 0.01 {
		timeoutFloat = 0.01
	}
	deadline := time.Now().Add(time.Duration(timeoutFloat * float64(time.Second)))
	for time.Now().Before(deadline) {
		if cerr := r.raiseIfCancelled(); cerr != nil {
			return "", cerr
		}
		items, err := r.fetchMessages(account)
		if err != nil {
			return "", err
		}
		for _, raw := range items {
			message := normalizeRemoteMessage(raw, nil)
			id := strAny(message["id"])
			if seen[id] {
				continue
			}
			seen[id] = true
			original := strings.Join([]string{
				strAny(message["subject"]), strAny(message["text"]), strAny(message["html"]),
			}, " ")
			link := ExtractVerificationLink(original, keyword)
			if link != "" {
				return link, nil
			}
		}
		remaining := time.Until(deadline).Seconds()
		if remaining > 0 {
			sleepSec := r.PollInterval
			if remaining < sleepSec {
				sleepSec = remaining
			}
			if serr := r.sleep(sleepSec); serr != nil {
				return "", serr
			}
		}
	}
	return "", fmt.Errorf("等待邮箱验证链接超时 (%ds)", timeout)
}

// fetchMessages dispatches to the concrete driver's fetch implementation.
func (r *RemoteMailbox) fetchMessages(account MailboxAccount) ([]map[string]any, error) {
	if r.fetchFn != nil {
		return r.fetchFn(account)
	}
	return nil, errors.New("remote mailbox driver not implemented")
}

// ---------- TempMail.lol ----------

type TempMailLolMailbox struct {
	*RemoteMailbox
	BaseURL string
}

func NewTempMailLolMailbox(baseURL string, pollInterval, requestTimeout float64, proxy string, logFn func(string)) *TempMailLolMailbox {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://api.tempmail.lol/v2"
	}
	mailbox := &TempMailLolMailbox{
		RemoteMailbox: newRemoteMailbox("tempmail_lol", proxy, pollInterval, requestTimeout, logFn),
		BaseURL:       strings.TrimRight(baseURL, "/"),
	}
	mailbox.RemoteMailbox.fetchFn = mailbox.fetchMessages
	return mailbox
}

func (t *TempMailLolMailbox) GetEmail() (MailboxAccount, error) {
	payload, err := t.jsonReq(http.MethodPost, t.BaseURL+"/inbox/create", httpReqOpts{HasJSON: true, JSONBody: map[string]any{}}, "TempMail.lol 创建邮箱")
	if err != nil {
		return MailboxAccount{}, err
	}
	data := unwrapPayload(payload)
	m, ok := data.(map[string]any)
	if !ok {
		return MailboxAccount{}, fmt.Errorf("TempMail.lol 创建邮箱返回异常: %v", data)
	}
	email := firstNonEmptyStr(textAny(m["address"]), textAny(m["email"]))
	token := textAny(m["token"])
	if email == "" || token == "" {
		return MailboxAccount{}, errors.New("TempMail.lol 创建邮箱未返回 address/token")
	}
	t.addSecret(token)
	return t.makeAccount(email, email, map[string]any{"inbox_token": token}, nil), nil
}

func (t *TempMailLolMailbox) fetchMessages(account MailboxAccount) ([]map[string]any, error) {
	credentials := t.credentialsOf(account)
	token := strings.TrimSpace(firstNonEmptyStr(textAny(credentials["inbox_token"]), account.AccountID))
	if token == "" {
		return nil, errors.New("TempMail.lol 邮箱缺少 inbox token")
	}
	t.addSecret(token)
	params := url.Values{}
	params.Set("token", token)
	payload, err := t.jsonReq(http.MethodGet, t.BaseURL+"/inbox", httpReqOpts{Params: params}, "TempMail.lol 获取邮件")
	if err != nil {
		return nil, err
	}
	data := unwrapPayload(payload)
	var list []any
	switch node := data.(type) {
	case map[string]any:
		list, _ = node["emails"].([]any)
	case []any:
		list = node
	}
	out := []map[string]any{}
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// ---------- DuckMail ----------

type DuckMailMailbox struct {
	*RemoteMailbox
	APIURL      string
	ProviderURL string
	Bearer      string
	Domain      string
	APIKey      string
	Direct      bool
}

func NewDuckMailMailbox(apiURL, providerURL, bearer, domain, apiKey string, pollInterval, requestTimeout float64, proxy string, logFn func(string)) *DuckMailMailbox {
	if strings.TrimSpace(apiURL) == "" {
		apiURL = "https://www.duckmail.sbs"
	}
	if strings.TrimSpace(providerURL) == "" {
		providerURL = "https://api.duckmail.sbs"
	}
	if bearer == "" {
		bearer = "kevin273945"
	}
	apiKey = strings.TrimSpace(apiKey)
	mailbox := &DuckMailMailbox{
		RemoteMailbox: newRemoteMailbox("duckmail", proxy, pollInterval, requestTimeout, logFn),
		APIURL:        strings.TrimRight(apiURL, "/"),
		ProviderURL:   strings.TrimRight(providerURL, "/"),
		Bearer:        strings.TrimSpace(bearer),
		Domain:        normalizeDomainValue(domain),
		APIKey:        apiKey,
		Direct:        apiKey != "",
	}
	mailbox.addSecrets(mailbox.Bearer, mailbox.APIKey)
	mailbox.RemoteMailbox.fetchFn = mailbox.fetchMessages
	return mailbox
}

func (d *DuckMailMailbox) apiRequest(method, endpoint, token string, opts httpReqOpts) (any, error) {
	var target string
	authorization := token
	headers := map[string]string{"Content-Type": "application/json"}
	if d.Direct {
		target = d.ProviderURL + endpoint
		if authorization == "" {
			authorization = d.APIKey
		}
	} else {
		target = d.APIURL + "/api/mail?endpoint=" + mailboxPyQuote(endpoint)
		if authorization == "" {
			authorization = d.Bearer
		}
		headers["X-API-Provider-Base-URL"] = d.ProviderURL
	}
	headers["Authorization"] = "Bearer " + authorization
	for k, v := range opts.Headers {
		headers[k] = v
	}
	opts.Headers = headers
	return d.jsonReq(method, target, opts, "")
}

func (d *DuckMailMailbox) apiRequestAction(method, endpoint, token string, opts httpReqOpts, action string) (any, error) {
	var target string
	authorization := token
	headers := map[string]string{"Content-Type": "application/json"}
	if d.Direct {
		target = d.ProviderURL + endpoint
		if authorization == "" {
			authorization = d.APIKey
		}
	} else {
		target = d.APIURL + "/api/mail?endpoint=" + mailboxPyQuote(endpoint)
		if authorization == "" {
			authorization = d.Bearer
		}
		headers["X-API-Provider-Base-URL"] = d.ProviderURL
	}
	headers["Authorization"] = "Bearer " + authorization
	for k, v := range opts.Headers {
		headers[k] = v
	}
	opts.Headers = headers
	return d.jsonReq(method, target, opts, action)
}

func (d *DuckMailMailbox) GetEmail() (MailboxAccount, error) {
	domain := d.Domain
	if domain == "" {
		hostname := "duckmail.sbs"
		if parsed, err := url.Parse(d.ProviderURL); err == nil && parsed.Hostname() != "" {
			hostname = strings.ToLower(parsed.Hostname())
		}
		if strings.HasPrefix(hostname, "api.") {
			domain = hostname[4:]
		} else {
			domain = hostname
		}
	}
	username := randomLowerAlnum(10)
	password := "Test" + randomDigits(8) + "!"
	address := username + "@" + domain
	created, err := d.apiRequestAction(http.MethodPost, "/accounts", "", httpReqOpts{
		HasJSON: true, JSONBody: map[string]any{"address": address, "password": password},
	}, "DuckMail 创建邮箱")
	if err != nil {
		return MailboxAccount{}, err
	}
	created = unwrapPayload(created)
	if m, ok := created.(map[string]any); ok {
		address = firstNonEmptyStr(textAny(m["address"]), textAny(m["email"]), address)
	}
	login, err := d.apiRequestAction(http.MethodPost, "/token", "", httpReqOpts{
		HasJSON: true, JSONBody: map[string]any{"address": address, "password": password},
	}, "DuckMail 登录邮箱")
	if err != nil {
		return MailboxAccount{}, err
	}
	login = unwrapPayload(login)
	token := ""
	if m, ok := login.(map[string]any); ok {
		token = textAny(m["token"])
	}
	if token == "" {
		return MailboxAccount{}, errors.New("DuckMail 登录邮箱未返回 token")
	}
	d.addSecrets(token, password)
	return d.makeAccount(address, address, map[string]any{"access_token": token, "password": password}, map[string]any{
		"direct_api": d.Direct, "domain": domain,
	}), nil
}

func (d *DuckMailMailbox) fetchMessages(account MailboxAccount) ([]map[string]any, error) {
	token := strings.TrimSpace(firstNonEmptyStr(textAny(d.credentialsOf(account)["access_token"]), account.AccountID))
	if token == "" {
		return nil, errors.New("DuckMail 邮箱缺少 access token")
	}
	d.addSecret(token)
	payload, err := d.apiRequestAction(http.MethodGet, "/messages?page=1", token, httpReqOpts{}, "DuckMail 获取邮件")
	if err != nil {
		return nil, err
	}
	data := unwrapPayload(payload)
	var messages []any
	switch node := data.(type) {
	case map[string]any:
		if list, ok := node["hydra:member"].([]any); ok {
			messages = list
		} else if list, ok := node["messages"].([]any); ok {
			messages = list
		}
	case []any:
		messages = node
	}
	result := []map[string]any{}
	for _, item := range messages {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		messageID := remoteMessageID(m)
		detailMap := map[string]any{}
		detail, derr := d.apiRequestAction(http.MethodGet, "/messages/"+mailboxPyQuote(messageID), token, httpReqOpts{}, "DuckMail 获取邮件详情")
		if derr == nil {
			detail = unwrapPayload(detail)
			if dm, ok := detail.(map[string]any); ok {
				detailMap = dm
			}
		} else if cerr := d.raiseIfCancelled(); cerr != nil {
			return nil, cerr
		}
		result = append(result, normalizeRemoteMessage(m, detailMap))
	}
	return result, nil
}

// ---------- GPTMail ----------

type GPTMailMailbox struct {
	*RemoteMailbox
	BaseURL string
	APIKey  string
	Domain  string
}

func NewGPTMailMailbox(baseURL, apiKey, domain string, pollInterval, requestTimeout float64, proxy string, logFn func(string)) *GPTMailMailbox {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://mail.chatgpt.org.uk"
	}
	mailbox := &GPTMailMailbox{
		RemoteMailbox: newRemoteMailbox("gptmail", proxy, pollInterval, requestTimeout, logFn),
		BaseURL:       strings.TrimRight(baseURL, "/"),
		APIKey:        strings.TrimSpace(apiKey),
		Domain:        normalizeDomainValue(domain),
	}
	mailbox.addSecret(mailbox.APIKey)
	mailbox.RemoteMailbox.fetchFn = mailbox.fetchMessages
	return mailbox
}

func (g *GPTMailMailbox) apiRequest(method, path string, opts httpReqOpts) (any, error) {
	headers := map[string]string{"Accept": "application/json"}
	if g.APIKey != "" {
		headers["X-API-Key"] = g.APIKey
	}
	for k, v := range opts.Headers {
		headers[k] = v
	}
	opts.Headers = headers
	return g.jsonReq(method, g.BaseURL+path, opts, "")
}

func (g *GPTMailMailbox) apiRequestAction(method, path string, opts httpReqOpts, action string) (any, error) {
	headers := map[string]string{"Accept": "application/json"}
	if g.APIKey != "" {
		headers["X-API-Key"] = g.APIKey
	}
	for k, v := range opts.Headers {
		headers[k] = v
	}
	opts.Headers = headers
	return g.jsonReq(method, g.BaseURL+path, opts, action)
}

func (g *GPTMailMailbox) GetEmail() (MailboxAccount, error) {
	if g.Domain != "" {
		email := randomLocalPart(6, 4) + "@" + g.Domain
		return g.makeAccount(email, email, nil, map[string]any{"domain": g.Domain, "local_address": true}), nil
	}
	payload, err := g.apiRequestAction(http.MethodGet, "/api/generate-email", httpReqOpts{}, "GPTMail 创建邮箱")
	if err != nil {
		return MailboxAccount{}, err
	}
	data := unwrapPayload(payload)
	email := ""
	if m, ok := data.(map[string]any); ok {
		email = firstNonEmptyStr(textAny(m["email"]), textAny(m["address"]))
	}
	if email == "" {
		return MailboxAccount{}, errors.New("GPTMail 创建邮箱未返回 email")
	}
	return g.makeAccount(email, email, nil, nil), nil
}

func (g *GPTMailMailbox) fetchMessages(account MailboxAccount) ([]map[string]any, error) {
	params := url.Values{}
	params.Set("email", account.Email)
	payload, err := g.apiRequestAction(http.MethodGet, "/api/emails", httpReqOpts{Params: params}, "GPTMail 获取邮件")
	if err != nil {
		return nil, err
	}
	data := unwrapPayload(payload)
	var messages []any
	switch node := data.(type) {
	case map[string]any:
		if list, ok := node["emails"].([]any); ok {
			messages = list
		} else if list, ok := node["messages"].([]any); ok {
			messages = list
		}
	case []any:
		messages = node
	}
	result := []map[string]any{}
	for _, item := range messages {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		messageID := remoteMessageID(m)
		detailMap := map[string]any{}
		detail, derr := g.apiRequestAction(http.MethodGet, "/api/email/"+mailboxPyQuote(messageID), httpReqOpts{}, "GPTMail 获取邮件详情")
		if derr == nil {
			detail = unwrapPayload(detail)
			if dm, ok := detail.(map[string]any); ok {
				detailMap = dm
			}
		} else if cerr := g.raiseIfCancelled(); cerr != nil {
			return nil, cerr
		}
		result = append(result, normalizeRemoteMessage(m, detailMap))
	}
	return result, nil
}

// ---------- MaliAPI ----------

type MaliAPIMailbox struct {
	*RemoteMailbox
	BaseURL            string
	APIKey             string
	Domain             string
	AutoDomainStrategy string
}

func NewMaliAPIMailbox(baseURL, apiKey, domain, autoDomainStrategy string, pollInterval, requestTimeout float64, proxy string, logFn func(string)) *MaliAPIMailbox {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://maliapi.215.im/v1"
	}
	mailbox := &MaliAPIMailbox{
		RemoteMailbox:      newRemoteMailbox("maliapi", proxy, pollInterval, requestTimeout, logFn),
		BaseURL:            strings.TrimRight(baseURL, "/"),
		APIKey:             strings.TrimSpace(apiKey),
		Domain:             normalizeDomainValue(domain),
		AutoDomainStrategy: strings.TrimSpace(autoDomainStrategy),
	}
	mailbox.addSecret(mailbox.APIKey)
	mailbox.RemoteMailbox.fetchFn = mailbox.fetchMessages
	return mailbox
}

func (m *MaliAPIMailbox) ensureAPIKey() error {
	if m.APIKey == "" {
		return errors.New("MaliAPI API Key 未配置")
	}
	return nil
}

func (m *MaliAPIMailbox) apiRequestAction(method, path, bearer string, opts httpReqOpts, action string) (any, error) {
	if err := m.ensureAPIKey(); err != nil {
		return nil, err
	}
	headers := map[string]string{
		"Accept":       "application/json",
		"Content-Type": "application/json",
		"X-API-Key":    m.APIKey,
	}
	if bearer != "" {
		headers["Authorization"] = "Bearer " + bearer
	}
	for k, v := range opts.Headers {
		headers[k] = v
	}
	opts.Headers = headers
	return m.jsonReq(method, m.BaseURL+path, opts, action)
}

func (m *MaliAPIMailbox) GetEmail() (MailboxAccount, error) {
	if err := m.ensureAPIKey(); err != nil {
		return MailboxAccount{}, err
	}
	body := map[string]any{}
	if m.Domain != "" {
		body["domain"] = m.Domain
	}
	if m.AutoDomainStrategy != "" {
		body["autoDomainStrategy"] = m.AutoDomainStrategy
	}
	payload, err := m.apiRequestAction(http.MethodPost, "/accounts", "", httpReqOpts{HasJSON: true, JSONBody: body}, "MaliAPI 创建邮箱")
	if err != nil {
		return MailboxAccount{}, err
	}
	data := unwrapPayload(payload)
	mm, ok := data.(map[string]any)
	if !ok {
		return MailboxAccount{}, fmt.Errorf("MaliAPI 创建邮箱返回异常: %v", data)
	}
	email := firstNonEmptyStr(textAny(mm["address"]), textAny(mm["email"]))
	tempToken := firstNonEmptyStr(textAny(mm["tempToken"]), textAny(mm["temp_token"]), textAny(mm["token"]))
	inboxID := textAny(mm["id"])
	if email == "" {
		return MailboxAccount{}, errors.New("MaliAPI 创建邮箱未返回 address/email")
	}
	m.addSecret(tempToken)
	accountID := inboxID
	if accountID == "" {
		accountID = email
	}
	return m.makeAccount(email, accountID, map[string]any{"temp_token": tempToken, "inbox_id": inboxID}, map[string]any{
		"domain": m.Domain, "auto_domain_strategy": m.AutoDomainStrategy,
	}), nil
}

func (m *MaliAPIMailbox) fetchMessages(account MailboxAccount) ([]map[string]any, error) {
	credentials := m.credentialsOf(account)
	bearer := strings.TrimSpace(textAny(credentials["temp_token"]))
	m.addSecret(bearer)
	params := url.Values{}
	params.Set("address", account.Email)
	payload, err := m.apiRequestAction(http.MethodGet, "/messages", bearer, httpReqOpts{Params: params}, "MaliAPI 获取邮件")
	if err != nil {
		return nil, err
	}
	data := unwrapPayload(payload)
	var messages []any
	switch node := data.(type) {
	case map[string]any:
		messages, _ = node["messages"].([]any)
	case []any:
		messages = node
	}
	result := []map[string]any{}
	for _, item := range messages {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		messageID := remoteMessageID(mm)
		detailMap := map[string]any{}
		detail, derr := m.apiRequestAction(http.MethodGet, "/messages/"+mailboxPyQuote(messageID), bearer, httpReqOpts{}, "MaliAPI 获取邮件详情")
		if derr == nil {
			detail = unwrapPayload(detail)
			if dm, ok := detail.(map[string]any); ok {
				if inner, ok2 := dm["message"].(map[string]any); ok2 {
					detailMap = inner
				} else {
					detailMap = dm
				}
			}
		} else if cerr := m.raiseIfCancelled(); cerr != nil {
			return nil, cerr
		}
		result = append(result, normalizeRemoteMessage(mm, detailMap))
	}
	return result, nil
}

// ---------- MoeMail ----------

type MoeMailMailbox struct {
	*RemoteMailbox
	APIURL       string
	APIKey       string
	jar          *recordingJar
	sessionReady bool
	sessionMu    sync.Mutex
}

func NewMoeMailMailbox(apiURL, apiKey string, pollInterval, requestTimeout float64, proxy string, logFn func(string)) *MoeMailMailbox {
	if strings.TrimSpace(apiURL) == "" {
		apiURL = "https://sall.cc"
	}
	base := strings.TrimRight(apiURL, "/")
	jar := newRecordingJar()
	rm := newRemoteMailbox("moemail", proxy, pollInterval, requestTimeout, logFn)
	rm.client = newProxyHTTPClient(proxy, 0, jar)
	rm.extraHeaders = map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/145 Safari/537.36",
		"Origin":     base,
		"Referer":    base + "/zh-CN/login",
	}
	mailbox := &MoeMailMailbox{
		RemoteMailbox: rm,
		APIURL:        base,
		APIKey:        strings.TrimSpace(apiKey),
		jar:           jar,
	}
	mailbox.addSecret(mailbox.APIKey)
	mailbox.RemoteMailbox.fetchFn = mailbox.fetchMessages
	return mailbox
}

func (m *MoeMailMailbox) headers() map[string]string {
	if m.APIKey != "" {
		return map[string]string{"X-API-Key": m.APIKey}
	}
	return map[string]string{}
}

func (m *MoeMailMailbox) baseURL() *url.URL {
	parsed, _ := url.Parse(m.APIURL)
	return parsed
}

func (m *MoeMailMailbox) jarCookies() map[string]any {
	out := map[string]any{}
	if m.jar == nil {
		return out
	}
	for k, v := range m.jar.all() {
		out[k] = v
	}
	return out
}

func (m *MoeMailMailbox) login(username, password string) error {
	csrfPayload, err := m.jsonReq(http.MethodGet, m.APIURL+"/api/auth/csrf", httpReqOpts{Headers: m.headers()}, "MoeMail 获取 CSRF")
	if err != nil {
		return err
	}
	csrf := ""
	if cm, ok := csrfPayload.(map[string]any); ok {
		csrf = textAny(cm["csrfToken"])
	}
	if csrf == "" {
		return errors.New("MoeMail 登录未获取到 CSRF token")
	}
	form := url.Values{}
	form.Set("username", username)
	form.Set("password", password)
	form.Set("csrfToken", csrf)
	form.Set("redirect", "false")
	form.Set("callbackUrl", m.APIURL)
	headers := m.headers()
	headers["Content-Type"] = "application/x-www-form-urlencoded"
	body, status, respHeaders, err := m.httpDo(http.MethodPost, m.APIURL+"/api/auth/callback/credentials", httpReqOpts{Headers: headers, Form: form})
	if err != nil {
		return err
	}
	if status >= 400 {
		return fmt.Errorf("MoeMail 登录失败: HTTP %d", status)
	}
	_ = body
	hasSession := false
	for key := range m.jarCookies() {
		if strings.Contains(key, "session-token") {
			hasSession = true
			break
		}
	}
	if !hasSession {
		for _, values := range respHeaders.Values("Set-Cookie") {
			if strings.Contains(values, "session-token") {
				hasSession = true
				break
			}
		}
	}
	if !hasSession {
		return errors.New("MoeMail 登录失败，未获得 session-token Cookie")
	}
	m.sessionMu.Lock()
	m.sessionReady = true
	m.sessionMu.Unlock()
	return nil
}

func (m *MoeMailMailbox) registerAndLogin() (string, string, error) {
	username := randomLowerAlnum(12)
	password := "Test" + randomDigits(8) + "!"
	body, status, _, err := m.httpDo(http.MethodPost, m.APIURL+"/api/auth/register", httpReqOpts{
		Headers: m.headers(), HasJSON: true,
		JSONBody: map[string]any{"username": username, "password": password, "turnstileToken": ""},
	})
	if err != nil {
		return "", "", err
	}
	if status >= 400 {
		preview := m.redact(string(body))
		if len(preview) > 200 {
			preview = preview[:200]
		}
		return "", "", fmt.Errorf("MoeMail 注册账号失败: HTTP %d %s", status, strings.TrimSpace(preview))
	}
	m.addSecrets(username, password)
	if err := m.login(username, password); err != nil {
		return "", "", err
	}
	return username, password, nil
}

func (m *MoeMailMailbox) ensureSession(account MailboxAccount) error {
	m.sessionMu.Lock()
	ready := m.sessionReady
	m.sessionMu.Unlock()
	if ready {
		return nil
	}
	credentials := m.credentialsOf(account)
	if cookies, ok := credentials["cookies"].(map[string]any); ok && len(cookies) > 0 {
		u := m.baseURL()
		httpCookies := make([]*http.Cookie, 0, len(cookies))
		for k, v := range cookies {
			value := core.Str(v)
			m.addSecret(value)
			httpCookies = append(httpCookies, &http.Cookie{Name: k, Value: value, Path: "/"})
		}
		if m.jar != nil && u != nil {
			m.jar.SetCookies(u, httpCookies)
		}
		if m.jar != nil {
			m.jar.setAll(func() map[string]string {
				out := map[string]string{}
				for k, v := range cookies {
					out[k] = core.Str(v)
				}
				return out
			}())
		}
		m.sessionMu.Lock()
		m.sessionReady = true
		m.sessionMu.Unlock()
		return nil
	}
	username := textAny(credentials["username"])
	password := strAny(credentials["password"])
	if username != "" && password != "" {
		return m.login(username, password)
	}
	return errors.New("MoeMail 邮箱缺少登录会话")
}

func (m *MoeMailMailbox) GetEmail() (MailboxAccount, error) {
	username, password, err := m.registerAndLogin()
	if err != nil {
		return MailboxAccount{}, err
	}
	configPayload, err := m.jsonReq(http.MethodGet, m.APIURL+"/api/config", httpReqOpts{Headers: m.headers()}, "MoeMail 获取域名")
	if err != nil {
		return MailboxAccount{}, err
	}
	configData := unwrapPayload(configPayload)
	domains := []string{}
	if cm, ok := configData.(map[string]any); ok {
		rawDomains, exists := cm["emailDomains"]
		if !exists || rawDomains == nil {
			domains = []string{"sall.cc"}
		} else if list, ok := rawDomains.([]any); ok {
			for _, item := range list {
				value := textAny(item)
				if value != "" {
					domains = append(domains, value)
				}
			}
		} else {
			for _, item := range strings.Split(core.Str(rawDomains), ",") {
				value := strings.TrimSpace(item)
				if value != "" {
					domains = append(domains, value)
				}
			}
		}
	} else {
		domains = []string{"sall.cc"}
	}
	if len(domains) == 0 {
		domains = []string{"sall.cc"}
	}
	domain := domains[randIntN(len(domains))]
	payload, err := m.jsonReq(http.MethodPost, m.APIURL+"/api/emails/generate", httpReqOpts{
		Headers: m.headers(), HasJSON: true,
		JSONBody: map[string]any{"name": randomLocalPart(8, 0), "domain": domain, "expiryTime": 86400000},
	}, "MoeMail 创建邮箱")
	if err != nil {
		return MailboxAccount{}, err
	}
	data := unwrapPayload(payload)
	mm, ok := data.(map[string]any)
	if !ok {
		return MailboxAccount{}, fmt.Errorf("MoeMail 创建邮箱返回异常: %v", data)
	}
	email := firstNonEmptyStr(textAny(mm["email"]), textAny(mm["address"]))
	emailID := textAny(mm["id"])
	if email == "" || emailID == "" {
		return MailboxAccount{}, errors.New("MoeMail 创建邮箱未返回 email/id")
	}
	cookies := m.jarCookies()
	sessionToken := ""
	for key, value := range cookies {
		if strings.Contains(key, "session-token") {
			sessionToken = core.Str(value)
			break
		}
	}
	m.addSecrets(sessionToken, username, password)
	return m.makeAccount(email, emailID, map[string]any{
		"email_id": emailID, "username": username, "password": password,
		"cookies": cookies, "session_token": sessionToken,
	}, map[string]any{
		"domain": domain, "expires_in_ms": 86400000,
	}), nil
}

func (m *MoeMailMailbox) fetchMessages(account MailboxAccount) ([]map[string]any, error) {
	if err := m.ensureSession(account); err != nil {
		return nil, err
	}
	credentials := m.credentialsOf(account)
	emailID := strings.TrimSpace(firstNonEmptyStr(textAny(credentials["email_id"]), account.AccountID))
	if emailID == "" {
		return nil, errors.New("MoeMail 邮箱缺少 email id")
	}
	payload, err := m.jsonReq(http.MethodGet, m.APIURL+"/api/emails/"+mailboxPyQuote(emailID), httpReqOpts{Headers: m.headers()}, "MoeMail 获取邮件")
	if err != nil {
		return nil, err
	}
	data := unwrapPayload(payload)
	var messages []any
	switch node := data.(type) {
	case map[string]any:
		messages, _ = node["messages"].([]any)
	case []any:
		messages = node
	}
	out := []map[string]any{}
	for _, item := range messages {
		if mm, ok := item.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out, nil
}

func randIntN(n int) int {
	if n <= 1 {
		return 0
	}
	return rand.IntN(n)
}

func remoteInt(v any, def, min int) int {
	if v == nil || strings.TrimSpace(core.Str(v)) == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(core.Str(v)))
	if err != nil {
		return def
	}
	if n < min {
		return min
	}
	return n
}

func remoteEffectiveProxy(proxy string, extra map[string]any) string {
	if strings.TrimSpace(proxy) != "" {
		return proxy
	}
	if text := textAny(extra["mailbox_proxy"]); text != "" {
		return text
	}
	return textAny(extra["proxy"])
}

func remoteLogFn(extra map[string]any) func(string) {
	if fn, ok := extra["_log_fn"].(func(string)); ok {
		return fn
	}
	return nil
}

func init() {
	RegisterMailboxFactory("tempmail_lol", func(extra map[string]any, proxy string) (Mailbox, error) {
		base := textAny(extra["tempmail_lol_base_url"])
		if base == "" {
			base = "https://api.tempmail.lol/v2"
		}
		poll := positiveFloatAny(extra["tempmail_lol_poll_interval"], 3, 0)
		timeout := positiveFloatAny(extra["tempmail_lol_request_timeout"], 15, 1)
		return NewTempMailLolMailbox(base, poll, timeout, remoteEffectiveProxy(proxy, extra), remoteLogFn(extra)), nil
	})
	RegisterMailboxFactory("duckmail", func(extra map[string]any, proxy string) (Mailbox, error) {
		apiURL := textAny(extra["duckmail_api_url"])
		if apiURL == "" {
			apiURL = "https://www.duckmail.sbs"
		}
		providerURL := textAny(extra["duckmail_provider_url"])
		if providerURL == "" {
			providerURL = "https://api.duckmail.sbs"
		}
		bearer := textAny(extra["duckmail_bearer"])
		if bearer == "" {
			bearer = "kevin273945"
		}
		poll := positiveFloatAny(extra["duckmail_poll_interval"], 3, 0)
		timeout := positiveFloatAny(extra["duckmail_request_timeout"], 15, 1)
		return NewDuckMailMailbox(apiURL, providerURL, bearer, textAny(extra["duckmail_domain"]), textAny(extra["duckmail_api_key"]), poll, timeout, remoteEffectiveProxy(proxy, extra), remoteLogFn(extra)), nil
	})
	RegisterMailboxFactory("gptmail", func(extra map[string]any, proxy string) (Mailbox, error) {
		base := textAny(extra["gptmail_base_url"])
		if base == "" {
			base = "https://mail.chatgpt.org.uk"
		}
		poll := positiveFloatAny(extra["gptmail_poll_interval"], 3, 0)
		timeout := positiveFloatAny(extra["gptmail_request_timeout"], 15, 1)
		return NewGPTMailMailbox(base, textAny(extra["gptmail_api_key"]), textAny(extra["gptmail_domain"]), poll, timeout, remoteEffectiveProxy(proxy, extra), remoteLogFn(extra)), nil
	})
	RegisterMailboxFactory("maliapi", func(extra map[string]any, proxy string) (Mailbox, error) {
		base := textAny(extra["maliapi_base_url"])
		if base == "" {
			base = "https://maliapi.215.im/v1"
		}
		strategy := textAny(extra["maliapi_auto_domain_strategy"])
		if strategy == "" {
			strategy = "balanced"
		}
		poll := positiveFloatAny(extra["maliapi_poll_interval"], 3, 0)
		timeout := positiveFloatAny(extra["maliapi_request_timeout"], 15, 1)
		return NewMaliAPIMailbox(base, textAny(extra["maliapi_api_key"]), textAny(extra["maliapi_domain"]), strategy, poll, timeout, remoteEffectiveProxy(proxy, extra), remoteLogFn(extra)), nil
	})
	RegisterMailboxFactory("moemail", func(extra map[string]any, proxy string) (Mailbox, error) {
		apiURL := textAny(extra["moemail_api_url"])
		if apiURL == "" {
			apiURL = "https://sall.cc"
		}
		poll := positiveFloatAny(extra["moemail_poll_interval"], 3, 0)
		timeout := positiveFloatAny(extra["moemail_request_timeout"], 15, 1)
		return NewMoeMailMailbox(apiURL, textAny(extra["moemail_api_key"]), poll, timeout, remoteEffectiveProxy(proxy, extra), remoteLogFn(extra)), nil
	})
}
