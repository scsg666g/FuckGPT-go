package providers

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
)

// MaxPoolFileSize mirrors core.api_mailbox.MAX_POOL_FILE_SIZE.
const MaxPoolFileSize = 5 * 1024 * 1024

// ApiMailboxPoolEmptyError mirrors core.api_mailbox.ApiMailboxPoolEmptyError.
type ApiMailboxPoolEmptyError struct{ Message string }

func (e *ApiMailboxPoolEmptyError) Error() string { return e.Message }

// ApiMailboxEntry mirrors core.api_mailbox.ApiMailboxEntry.
type ApiMailboxEntry struct {
	Email    string
	APIURL   string
	Token    string
	Referer  string
	Provider string
}

// Key mirrors ApiMailboxEntry.key.
func (e ApiMailboxEntry) Key() string { return strings.ToLower(strings.TrimSpace(e.Email)) }

var shareMailHosts = map[string]string{
	"mail.no-replyca.xyz": "icloud",
	"manageh.shop":        "icloud",
}

var pickupHostProviders = map[string]string{
	"flysms.xyz":     "flysms",
	"www.flysms.xyz": "flysms",
	"flysms.top":     "flysms",
	"www.flysms.top": "flysms",
	"icsms.top":      "icsms",
	"www.icsms.top":  "icsms",
}

func stripFragment(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u2 := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}
	return u2.String()
}

func pickupProvider(pickupURL string) (string, error) {
	u, err := url.Parse(pickupURL)
	host := ""
	if err == nil {
		host = strings.ToLower(u.Hostname())
	}
	if provider, ok := pickupHostProviders[host]; ok {
		return provider, nil
	}
	return "", errors.New("token 取件格式目前仅支持 flysms.xyz/flysms.top/icsms.top")
}

func shareProvider(apiURL string) string {
	u, err := url.Parse(apiURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(strings.ToLower(u.Path), "/api/share/") {
		if p, ok := shareMailHosts[host]; ok {
			return p
		}
		return "icloud"
	}
	if p, ok := shareMailHosts[host]; ok {
		return p
	}
	return ""
}

func pickupAPIURL(pickupURL string) (string, string, error) {
	u, err := url.Parse(pickupURL)
	if err != nil {
		return "", "", errors.New("token 取件格式目前仅支持 flysms.xyz/flysms.top/icsms.top")
	}
	provider, err := pickupProvider(pickupURL)
	if err != nil {
		return "", "", err
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/pickup") {
		return "", "", errors.New("取件 URL 应为 .../pickup 页面地址")
	}
	basePath := path[:len(path)-len("/pickup")]
	apiPath := "/api/pickup/messages/latest"
	if basePath != "" {
		apiPath = basePath + "/api/pickup/messages/latest"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: apiPath}).String(), provider, nil
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Host != ""
}

// ParseAPIMailboxRows mirrors core.api_mailbox.parse_api_mailbox_rows.
func ParseAPIMailboxRows(text string) ([]ApiMailboxEntry, error) {
	entries := []ApiMailboxEntry{}
	seen := map[string]bool{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for idx, rawLine := range lines {
		lineNumber := idx + 1
		line := strings.Trim(rawLine, " \t\r\n\ufeff")
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		var entry ApiMailboxEntry
		if strings.Contains(line, "----") {
			parts := strings.SplitN(line, "----", 2)
			email := strings.TrimSpace(parts[0])
			apiURL := strings.TrimSpace(parts[1])
			if !strings.Contains(email, "@") || apiURL == "" {
				return nil, fmt.Errorf("API 邮箱第 %d 行格式错误，应为：邮箱----完整 API URL 或 邮箱---token---flysms/icsms取件URL", lineNumber)
			}
			if !validHTTPURL(apiURL) {
				return nil, fmt.Errorf("API 邮箱第 %d 行 URL 无效，仅支持 http/https", lineNumber)
			}
			provider := shareProvider(apiURL)
			if provider == "" {
				provider = "generic"
			}
			entry = ApiMailboxEntry{Email: email, APIURL: apiURL, Provider: provider}
		} else if strings.Contains(line, "---") {
			parts := strings.SplitN(line, "---", 3)
			if len(parts) != 3 {
				return nil, fmt.Errorf("API 邮箱第 %d 行格式错误，应为：邮箱---token---flysms/icsms取件URL", lineNumber)
			}
			for i := range parts {
				parts[i] = strings.TrimSpace(parts[i])
			}
			email, token, pickupURL := parts[0], parts[1], parts[2]
			if !strings.Contains(email, "@") || token == "" || pickupURL == "" {
				return nil, fmt.Errorf("API 邮箱第 %d 行格式错误，应为：邮箱---token---flysms/icsms取件URL", lineNumber)
			}
			if !validHTTPURL(pickupURL) {
				return nil, fmt.Errorf("API 邮箱第 %d 行 URL 无效，仅支持 http/https", lineNumber)
			}
			apiURL, provider, err := pickupAPIURL(pickupURL)
			if err != nil {
				return nil, fmt.Errorf("API 邮箱第 %d 行格式错误：%v", lineNumber, err)
			}
			entry = ApiMailboxEntry{Email: email, APIURL: apiURL, Token: token, Referer: stripFragment(pickupURL), Provider: provider}
		} else {
			return nil, fmt.Errorf("API 邮箱第 %d 行格式错误，应为：邮箱----完整 API URL 或 邮箱---token---flysms/icsms取件URL", lineNumber)
		}
		if seen[entry.Key()] {
			continue
		}
		seen[entry.Key()] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

func requiredJSONText(item map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := item[key]; ok && v != nil {
			text := strings.TrimSpace(core.Str(v))
			if text != "" {
				return text
			}
		}
	}
	return ""
}

// ParseAPIMailboxJSON mirrors core.api_mailbox.parse_api_mailbox_json.
func ParseAPIMailboxJSON(payload any) ([]ApiMailboxEntry, error) {
	var items any
	switch node := payload.(type) {
	case map[string]any:
		if v, ok := node["mailboxes"]; ok {
			items = v
		} else if _, ok := node["email"]; ok {
			items = []any{node}
		} else {
			return nil, errors.New(`JSON 根节点应为数组或包含 "mailboxes" 数组的对象`)
		}
	case []any:
		items = node
	default:
		return nil, errors.New(`JSON 根节点应为数组或包含 "mailboxes" 数组的对象`)
	}
	itemList, ok := items.([]any)
	if !ok {
		return nil, errors.New(`JSON 字段 "mailboxes" 必须是数组`)
	}
	entries := []ApiMailboxEntry{}
	seen := map[string]bool{}
	for index, item := range itemList {
		var entry ApiMailboxEntry
		var err error
		switch node := item.(type) {
		case string:
			parsed, perr := ParseAPIMailboxRows(node)
			if perr != nil {
				err = perr
			} else if len(parsed) != 1 {
				err = errors.New("字符串条目必须包含一组邮箱配置")
			} else {
				entry = parsed[0]
			}
		case map[string]any:
			email := requiredJSONText(node, "email", "mailbox")
			token := requiredJSONText(node, "token", "access_token")
			pickupURL := requiredJSONText(node, "pickup_url", "pickupUrl")
			apiURL := requiredJSONText(node, "api_url", "apiUrl")
			fallbackURL := requiredJSONText(node, "url")
			var rows []ApiMailboxEntry
			if pickupURL != "" || (token != "" && fallbackURL != "") {
				if pickupURL == "" {
					pickupURL = fallbackURL
				}
				rows, err = ParseAPIMailboxRows(email + "---" + token + "---" + pickupURL)
			} else {
				if apiURL == "" {
					apiURL = fallbackURL
				}
				rows, err = ParseAPIMailboxRows(email + "----" + apiURL)
			}
			if err == nil {
				if len(rows) == 0 {
					err = errors.New("格式错误")
				} else {
					entry = rows[0]
				}
			}
		default:
			err = errors.New("条目必须是字符串或对象")
		}
		if err != nil {
			return nil, fmt.Errorf("JSON 第 %d 项格式错误：%v", index+1, err)
		}
		if seen[entry.Key()] {
			continue
		}
		seen[entry.Key()] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

func splitLinesKeepEnds(text string) []string {
	parts := strings.SplitAfter(text, "\n")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// WithoutPoolEmails mirrors core.api_mailbox.without_pool_emails.
func WithoutPoolEmails(content []byte, emails map[string]bool) ([]byte, error) {
	hasBOM := bytes.HasPrefix(content, []byte{0xef, 0xbb, 0xbf})
	text := string(bytes.TrimPrefix(content, []byte{0xef, 0xbb, 0xbf}))
	if strings.TrimSpace(text) == "" {
		return content, nil
	}
	matches := func(item any) (bool, error) {
		switch node := item.(type) {
		case map[string]any:
			return emails[strings.ToLower(requiredJSONText(node, "email", "mailbox"))], nil
		case string:
			line := strings.Trim(strings.TrimLeft(node, "\ufeff"), " \t\r\n\ufeff")
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
				return false, nil
			}
			address := strings.TrimSpace(strings.SplitN(line, "---", 2)[0])
			return emails[strings.ToLower(address)], nil
		default:
			return false, errors.New("邮箱池条目类型错误")
		}
	}
	var updated string
	trimmed := strings.TrimLeft(text, " \t\r\n")
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		var payload any
		if err := json.Unmarshal([]byte(text), &payload); err != nil {
			return nil, err
		}
		var items []any
		switch node := payload.(type) {
		case []any:
			items = node
		case map[string]any:
			if list, ok := node["mailboxes"].([]any); ok {
				items = list
			} else if _, ok := node["email"]; ok {
				items = []any{node}
				payload = items
			} else {
				return nil, errors.New("邮箱池 JSON 格式错误")
			}
		default:
			return nil, errors.New("邮箱池 JSON 格式错误")
		}
		kept := make([]any, 0, len(items))
		changed := false
		for _, item := range items {
			matched, err := matches(item)
			if err != nil {
				return nil, err
			}
			if matched {
				changed = true
				continue
			}
			kept = append(kept, item)
		}
		if !changed {
			return content, nil
		}
		if m, ok := payload.(map[string]any); ok {
			if _, hasList := m["mailboxes"]; hasList {
				m["mailboxes"] = kept
			}
		} else if _, isList := payload.([]any); isList {
			payload = kept
		} else if m, ok := payload.(map[string]any); ok {
			if _, hasEmail := m["email"]; hasEmail {
				payload = kept
			}
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(payload); err != nil {
			return nil, err
		}
		updated = buf.String()
		if strings.Contains(text, "\r\n") {
			updated = strings.ReplaceAll(updated, "\n", "\r\n")
		}
	} else {
		var b strings.Builder
		for _, line := range splitLinesKeepEnds(text) {
			matched, err := matches(line)
			if err != nil {
				return nil, err
			}
			if !matched {
				b.WriteString(line)
			}
		}
		updated = b.String()
	}
	out := []byte(updated)
	if hasBOM {
		out = append([]byte{0xef, 0xbb, 0xbf}, out...)
	}
	return out, nil
}

// ApiMailboxPool mirrors core.api_mailbox.ApiMailboxPool.
type ApiMailboxPool struct {
	cancelState
	PoolText         string
	PoolFile         string
	StateFile        string
	AllowReuse       bool
	PollInterval     float64
	RequestTimeout   float64
	OTPSettleSeconds float64
	Proxy            string
	PreferredEmail   string
	client           *http.Client

	reserveMu      sync.Mutex
	reservedGroups map[string]string
}

// NewApiMailboxPool mirrors ApiMailboxPool.__init__.
func NewApiMailboxPool(poolText, poolFile, stateFile string, allowReuse bool, pollInterval, requestTimeout, otpSettleSeconds float64, proxy, preferredEmail string) *ApiMailboxPool {
	if stateFile == "" {
		stateFile = filepath.Join(core.ProjectRoot(), "data", ".api_mailbox_pool_state.json")
	}
	p := &ApiMailboxPool{
		PoolText:         poolText,
		PoolFile:         strings.TrimSpace(poolFile),
		StateFile:        stateFile,
		AllowReuse:       allowReuse,
		PollInterval:     pollInterval,
		RequestTimeout:   requestTimeout,
		OTPSettleSeconds: otpSettleSeconds,
		Proxy:            proxy,
		PreferredEmail:   strings.ToLower(strings.TrimSpace(preferredEmail)),
		reservedGroups:   map[string]string{},
	}
	if p.PollInterval < 0 {
		p.PollInterval = 0
	}
	if p.RequestTimeout < 1 {
		p.RequestTimeout = 1
	}
	if p.OTPSettleSeconds < 0 {
		p.OTPSettleSeconds = 0
	}
	p.client = newAPIMailboxHTTPClient(proxy, time.Duration(p.RequestTimeout*float64(time.Second)))
	return p
}

// newAPIMailboxHTTPClient builds an HTTP client with keep-alives disabled for
// shared API mailbox endpoints (api798 etc.). Reusing idle connections to this
// CDN intermittently hangs waiting for response headers until the 15s client
// timeout; a fresh connection per poll was consistently fast (1-4s).
func newAPIMailboxHTTPClient(proxy string, timeout time.Duration) *http.Client {
	transport := &http.Transport{DisableKeepAlives: true}
	if text := strings.TrimSpace(proxy); text != "" {
		if parsed, err := url.Parse(text); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	client := &http.Client{Transport: transport}
	if timeout > 0 {
		client.Timeout = timeout
	}
	return client
}

// ApiMailboxPoolFromConfig mirrors ApiMailboxPool.from_config.
func ApiMailboxPoolFromConfig(config map[string]any, preferredEmail string) *ApiMailboxPool {
	if config == nil {
		config = map[string]any{}
	}
	proxy := textAny(config["proxy"])
	if proxy == "" {
		proxy = textAny(config["mailbox_proxy"])
	}
	if preferredEmail == "" {
		preferredEmail = textAny(config["api_mailbox_selected_email"])
	}
	poll := 3.0
	if v, ok := config["api_mailbox_poll_interval"]; ok && v != nil && strings.TrimSpace(core.Str(v)) != "" {
		poll = floatValueAny(v, 3, 0)
	}
	reqTimeout := 15.0
	if v, ok := config["api_mailbox_request_timeout"]; ok && v != nil && strings.TrimSpace(core.Str(v)) != "" {
		reqTimeout = maxFloat(1, floatValueAny(v, 15, 1))
	}
	settle := 3.0
	if v, ok := config["api_mailbox_otp_settle_seconds"]; ok && v != nil && strings.TrimSpace(core.Str(v)) != "" {
		settle = floatValueAny(v, 3, 0)
	}
	return NewApiMailboxPool(
		textAny(config["api_mailbox_pool_text"]),
		textAny(config["api_mailbox_pool_file"]),
		textAny(config["api_mailbox_state_file"]),
		truthyAny(config["api_mailbox_allow_reuse"]),
		poll, reqTimeout, settle, proxy, preferredEmail,
	)
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func (p *ApiMailboxPool) poolFilePath() (string, error) {
	path := p.PoolFile
	if path == "" {
		return "", fmt.Errorf("")
	}
	if strings.HasPrefix(path, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), string(os.PathSeparator)))
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(core.ProjectRoot(), path)
	}
	return filepath.Abs(path)
}

func lineColFromOffset(text string, offset int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(text) {
		offset = len(text)
	}
	line := 1 + strings.Count(text[:offset], "\n")
	lastNL := strings.LastIndex(text[:offset], "\n")
	col := offset - lastNL
	return line, col
}

func (p *ApiMailboxPool) loadPoolFileEntries() ([]ApiMailboxEntry, error) {
	path, err := p.poolFilePath()
	if err != nil || path == "" {
		return nil, errors.New("API 邮箱池文件路径为空")
	}
	if strings.ToLower(filepath.Ext(path)) != ".json" {
		return nil, fmt.Errorf("API 邮箱池文件必须是 JSON 文件: %s", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("API 邮箱池 JSON 文件不存在: %s", path)
		}
		return nil, fmt.Errorf("读取 API 邮箱池 JSON 文件失败: %s: %v", path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("API 邮箱池 JSON 路径不是文件: %s", path)
	}
	if info.Size() > MaxPoolFileSize {
		return nil, fmt.Errorf("API 邮箱池 JSON 文件超过 %d MB 限制: %s", MaxPoolFileSize/1024/1024, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 API 邮箱池 JSON 文件失败: %s: %v", path, err)
	}
	text := string(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	if strings.TrimSpace(text) == "" {
		return []ApiMailboxEntry{}, nil
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var payload any
	decodeErr := dec.Decode(&payload)
	if decodeErr == nil {
		var trailing any
		if terr := dec.Decode(&trailing); terr != io.EOF {
			if terr != nil {
				decodeErr = terr
			} else {
				decodeErr = errors.New("trailing data")
			}
		}
	}
	if err := decodeErr; err != nil {
		trimmed := strings.TrimLeft(text, " \t\r\n")
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			offset := 0
			var syntaxErr *json.SyntaxError
			if errors.As(err, &syntaxErr) {
				offset = int(syntaxErr.Offset)
			}
			line, col := lineColFromOffset(text, offset)
			return nil, fmt.Errorf("API 邮箱池 JSON 格式错误: %s，第 %d 行第 %d 列", path, line, col)
		}
		rows, textErr := ParseAPIMailboxRows(text)
		if textErr != nil {
			offset := 0
			var syntaxErr *json.SyntaxError
			if errors.As(err, &syntaxErr) {
				offset = int(syntaxErr.Offset)
			}
			line, col := lineColFromOffset(text, offset)
			return nil, fmt.Errorf("API 邮箱池文件既不是有效 JSON，也不是逐行邮箱配置: %s；JSON 第 %d 行第 %d 列；文本格式错误: %v", path, line, col, textErr)
		}
		return rows, nil
	}
	entries, err := ParseAPIMailboxJSON(payload)
	if err != nil {
		return nil, fmt.Errorf("API 邮箱池 JSON 内容无效: %s: %v", path, err)
	}
	return entries, nil
}

// Entries mirrors ApiMailboxPool._entries.
func (p *ApiMailboxPool) Entries() ([]ApiMailboxEntry, error) {
	entries := []ApiMailboxEntry{}
	if strings.TrimSpace(p.PoolText) != "" {
		rows, err := ParseAPIMailboxRows(p.PoolText)
		if err != nil {
			return nil, err
		}
		entries = append(entries, rows...)
	}
	if p.PoolFile != "" {
		rows, err := p.loadPoolFileEntries()
		if err != nil {
			return nil, err
		}
		entries = append(entries, rows...)
	}
	seen := map[string]bool{}
	result := make([]ApiMailboxEntry, 0, len(entries))
	for _, entry := range entries {
		if seen[entry.Key()] {
			continue
		}
		seen[entry.Key()] = true
		result = append(result, entry)
	}
	if len(result) == 0 {
		return nil, &ApiMailboxPoolEmptyError{Message: "API 邮箱池为空，请填写邮箱 API 池或配置邮箱池 JSON 文件路径"}
	}
	return result, nil
}

// Inventory mirrors ApiMailboxPool.inventory.
func (p *ApiMailboxPool) Inventory() ([]ApiMailboxEntry, map[string]bool, error) {
	entries, err := p.Entries()
	if err != nil {
		return nil, nil, err
	}
	unavailable := MailboxUnavailableIdentifiers("api_mailbox")
	available := map[string]bool{}
	for _, entry := range entries {
		if !unavailable[entry.Key()] {
			available[entry.Key()] = true
		}
	}
	return entries, available, nil
}

func (p *ApiMailboxPool) availableEntry() (ApiMailboxEntry, error) {
	entries, err := p.Entries()
	if err != nil {
		return ApiMailboxEntry{}, err
	}
	unavailable := MailboxUnavailableIdentifiers("api_mailbox")
	allocatedGroups := map[string]bool{}
	for identifier := range MailboxAllocatedIdentifiers("api_mailbox") {
		if strings.Contains(identifier, "@") {
			allocatedGroups[aliasGroupKeyProvider(identifier)] = true
		}
	}
	preferred := strings.ToLower(strings.TrimSpace(p.PreferredEmail))
	if preferred != "" {
		var found *ApiMailboxEntry
		for i := range entries {
			if entries[i].Key() == preferred {
				found = &entries[i]
				break
			}
		}
		if found == nil {
			return ApiMailboxEntry{}, fmt.Errorf("API 邮箱池未找到指定邮箱: %s", preferred)
		}
		if unavailable[found.Key()] {
			return ApiMailboxEntry{}, fmt.Errorf("指定邮箱当前不可用: %s", firstNonEmptyStr(found.Email, preferred))
		}
		if len(allocatedGroups) > 0 && allocatedGroups[aliasGroupKeyProvider(found.Key())] {
			return ApiMailboxEntry{}, fmt.Errorf("指定邮箱所在收件箱正在被其他任务占用: %s", firstNonEmptyStr(found.Email, preferred))
		}
		return *found, nil
	}
	p.reserveMu.Lock()
	defer p.reserveMu.Unlock()
	if p.reservedGroups == nil {
		p.reservedGroups = map[string]string{}
	}
	for _, entry := range entries {
		if unavailable[entry.Key()] {
			continue
		}
		group := aliasGroupKeyProvider(entry.Key())
		if len(allocatedGroups) > 0 && allocatedGroups[group] {
			continue
		}
		// Reserve the whole iCloud base/alias group in memory for this task so
		// concurrent workers of the same batch don't pick sibling aliases
		// before the DB allocation becomes visible to each other.
		if _, taken := p.reservedGroups[group]; taken {
			continue
		}
		p.reservedGroups[group] = entry.Key()
		return entry, nil
	}
	return ApiMailboxEntry{}, fmt.Errorf("API 邮箱池已用尽（池条目 %d，当前可分配 0）", len(entries))
}

func aliasGroupKeyProvider(identifier string) string {
	text := strings.ToLower(strings.TrimSpace(identifier))
	if !strings.Contains(text, "@") {
		return text
	}
	idx := strings.LastIndex(text, "@")
	local, domain := text[:idx], text[idx+1:]
	if plus := strings.Index(local, "+"); plus >= 0 {
		local = local[:plus]
	}
	return local + "@" + domain
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// PeekEmail implements PeekableMailbox.
func (p *ApiMailboxPool) PeekEmail() (string, error) {
	entry, err := p.availableEntry()
	if err != nil {
		return "", err
	}
	return entry.Email, nil
}

// GetEmail implements Mailbox.
func (p *ApiMailboxPool) GetEmail() (MailboxAccount, error) {
	entry, err := p.availableEntry()
	if err != nil {
		return MailboxAccount{}, err
	}
	credentials := map[string]any{"email": entry.Email, "api_url": entry.APIURL}
	if entry.Token != "" {
		credentials["token"] = entry.Token
	}
	if entry.Referer != "" {
		credentials["referer"] = entry.Referer
	}
	if entry.Provider != "" {
		credentials["provider"] = entry.Provider
	}
	return MailboxAccount{
		Email:     entry.Email,
		AccountID: entry.Key(),
		Extra: map[string]any{
			"provider_account": map[string]any{
				"provider_type":    "mailbox",
				"provider_name":    "api_mailbox",
				"login_identifier": entry.Email,
				"display_name":     entry.Email,
				"credentials":      credentials,
				"metadata": map[string]any{
					"source":               "email_api_url",
					"api_mailbox_provider": entry.Provider,
				},
			},
			"provider_resource": map[string]any{
				"provider_type":       "mailbox",
				"provider_name":       "api_mailbox",
				"resource_type":       "mailbox",
				"resource_identifier": entry.Key(),
				"handle":              entry.Email,
				"display_name":        entry.Email,
				"metadata": map[string]any{
					"email":                entry.Email,
					"source":               "email_api_url",
					"api_mailbox_provider": entry.Provider,
					"reserved":             !p.AllowReuse,
				},
			},
		},
	}, nil
}

func (p *ApiMailboxPool) entryForAccount(account MailboxAccount) (ApiMailboxEntry, error) {
	providerAccount := mapFromAny(account.Extra["provider_account"])
	credentials := mapFromAny(providerAccount["credentials"])
	email := strings.TrimSpace(firstNonEmptyStr(textAny(credentials["email"]), account.Email))
	apiURL := strings.TrimSpace(textAny(credentials["api_url"]))
	if email != "" && apiURL != "" {
		provider := textAny(credentials["provider"])
		if provider == "" {
			provider = shareProvider(apiURL)
		}
		if provider == "" {
			provider = "generic"
		}
		return ApiMailboxEntry{
			Email:    email,
			APIURL:   apiURL,
			Token:    textAny(credentials["token"]),
			Referer:  textAny(credentials["referer"]),
			Provider: provider,
		}, nil
	}
	accountKey := strings.ToLower(strings.TrimSpace(account.Email))
	entries, err := p.Entries()
	if err != nil {
		return ApiMailboxEntry{}, err
	}
	for _, entry := range entries {
		if entry.Key() == accountKey {
			return entry, nil
		}
	}
	return ApiMailboxEntry{}, fmt.Errorf("API 邮箱池未找到账号: %s", account.Email)
}

func mapFromAny(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func invalidPayloadReason(payload any) string {
	if m, ok := payload.(map[string]any); ok {
		code := strings.ToLower(strings.TrimSpace(core.Str(m["code"])))
		message := textAny(m["message"])
		if message == "" {
			message = textAny(m["msg"])
		}
		switch code {
		case "invalid_access", "invalid_email", "revoked", "not_found", "mailbox_not_found", "email_not_found":
			if message != "" {
				return message
			}
			return code
		}
		success := m["success"]
		retryable := m["retryable"]
		if success == false && retryable == false {
			if message != "" {
				return message
			}
			if code != "" {
				return code
			}
			return "邮箱不可用"
		}
		if strings.Contains(message, "不存在或已撤销") || strings.Contains(message, "已撤销") || strings.Contains(message, "邮箱不存在") {
			return message
		}
	}
	return ""
}

// RequestEntry mirrors ApiMailboxPool._request for a specific entry.
func (p *ApiMailboxPool) RequestEntry(entry ApiMailboxEntry) (any, string, error) {
	headers := map[string]string{
		"Accept":     "application/json, text/plain, */*",
		"User-Agent": "FuckGPT/api-mailbox",
	}
	if (entry.Provider == "flysms" || entry.Provider == "icsms") && entry.Token != "" {
		headers["Authorization"] = "Bearer " + entry.Token
		headers["X-Mailbox-Email"] = entry.Email
		if entry.Referer != "" {
			headers["Referer"] = entry.Referer
		}
	}
	// Always bypass intermediary/CDN caches for OTP mailbox endpoints. A stale
	// cached response makes WaitForCode ignore a freshly delivered code until
	// cache expiry (observed 90-170s delays during registration/recovery).
	headers["Cache-Control"] = "no-cache, no-store"
	headers["Pragma"] = "no-cache"
	req, err := http.NewRequest(http.MethodGet, entry.APIURL, nil)
	if err != nil {
		return nil, "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := p.client
	if client == nil {
		client = newAPIMailboxHTTPClient(p.Proxy, time.Duration(p.RequestTimeout*float64(time.Second)))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}
	raw := strings.TrimSpace(html.UnescapeString(string(bodyBytes)))
	var payload any
	dec := json.NewDecoder(bytes.NewReader(bodyBytes))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		payload = nil
	}
	if reason := invalidPayloadReason(payload); reason != "" {
		return payload, raw, &MailboxInvalidError{Message: "API 邮箱不可用: " + reason}
	}
	return payload, raw, nil
}

func (p *ApiMailboxPool) request(entry ApiMailboxEntry) (any, string, error) {
	if err := p.raiseIfCancelled(); err != nil {
		return nil, "", err
	}
	return p.RequestEntry(entry)
}

// requestWithRetries retries transient HTTP/timeout failures immediately with
// a short backoff. Shared API mailbox endpoints frequently time out on the
// first connection attempt and succeed a fraction of a second later; without
// this the WaitForCode loop slept a full poll interval after each timeout and
// could take the entire 120s OTP deadline to obtain an already-delivered code.
func (p *ApiMailboxPool) requestWithRetries(entry ApiMailboxEntry, attempts int, delay time.Duration) (any, string, error) {
	if attempts < 1 {
		attempts = 1
	}
	var payload any
	var raw string
	var rerr error
	for i := range attempts {
		payload, raw, rerr = p.request(entry)
		if rerr == nil || IsMailboxInvalid(rerr) {
			return payload, raw, rerr
		}
		if i < attempts-1 {
			if serr := p.sleepInterruptibly(delay.Seconds() * float64(i+1)); serr != nil {
				return nil, "", serr
			}
		}
	}
	return payload, raw, rerr
}

// SleepInterruptibly mirrors ApiMailboxPool._sleep_interruptibly.
func (p *ApiMailboxPool) sleepInterruptibly(seconds float64) error {
	return p.cancelState.sleepInterruptibly(seconds)
}

// VisibleText mirrors ApiMailboxPool._visible_text.
func VisibleText(raw string) string {
	text := strAny(raw)
	if !strings.Contains(text, "<") {
		return text
	}
	for _, tag := range []string{"style", "script", "head", "svg"} {
		re := regexp.MustCompile(`(?is)<` + tag + `\b[^>]*>.*?</` + tag + `\s*>`)
		text = re.ReplaceAllString(text, " ")
	}
	re := regexp.MustCompile(`(?s)<[^>]+>`)
	text = re.ReplaceAllString(text, " ")
	return html.UnescapeString(text)
}

var (
	visibleBlankCN = []string{"暂未收到邮件", "暂无邮件", "尚未收到邮件"}
	visibleBlankEN = []string{"inbox is empty", "no emails yet", "no messages"}
	emailNoiseRe   = regexp.MustCompile(`(?i)[A-Z0-9._%+\-]+@[A-Z0-9.\-]+\.[A-Z]{2,}`)
	urlNoiseRe     = regexp.MustCompile(`(?i)https?://\S+`)
	exactSixRe     = regexp.MustCompile(`^[\s"']*(\d{6})[\s"']*$`)
	labelledCodeRe = regexp.MustCompile(`(?i)(?:验证码|校验码|动态码|verification\s*code|one[- ]?time\s*code|otp|code)[^0-9]{0,20}(\d{6})`)
)

func isEmptyValue(v any) bool {
	switch node := v.(type) {
	case nil:
		return true
	case bool:
		return !node
	case string:
		return strings.TrimSpace(node) == ""
	case []any:
		return len(node) == 0
	case map[string]any:
		return len(node) == 0
	case json.Number:
		f, err := node.Float64()
		return err == nil && f == 0
	case float64:
		return node == 0
	case int:
		return node == 0
	}
	return false
}

// HasMailContent mirrors ApiMailboxPool._has_mail_content.
func HasMailContent(payload any, raw string) bool {
	if payload != nil {
		switch node := payload.(type) {
		case map[string]any:
			if code, ok := node["code"]; ok && code != nil {
				if f, ok2 := toFloatStrict(code); ok2 && f == 0 {
					if !hasNonEmpty(node, "data") {
						return false
					}
				}
			}
			return len(node) > 0
		case []any:
			return len(node) > 0
		case string:
			return strings.TrimSpace(node) != ""
		default:
			return true
		}
	}
	text := VisibleText(raw)
	if strings.TrimSpace(text) == "" {
		return false
	}
	lowered := strings.ToLower(text)
	for _, marker := range visibleBlankCN {
		if strings.Contains(text, marker) {
			return false
		}
	}
	for _, marker := range visibleBlankEN {
		if strings.Contains(lowered, marker) {
			return false
		}
	}
	return true
}

func toFloatStrict(v any) (float64, bool) {
	switch node := v.(type) {
	case json.Number:
		f, err := node.Float64()
		return f, err == nil
	case float64:
		return node, true
	case int:
		return float64(node), true
	case int64:
		return float64(node), true
	}
	return 0, false
}

func hasNonEmpty(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok {
		return false
	}
	return !isEmptyValue(v)
}

var priorityCodeKeys = []string{
	"verification_code", "verificationcode", "verify_code", "verifycode",
	"mail_code", "mailcode", "otp", "one_time_code", "code",
}

var ignoredCodeKeys = map[string]bool{
	"email": true, "mail": true, "url": true, "api_url": true, "password": true,
	"pass": true, "token": true, "status": true, "status_code": true,
	"timestamp": true, "created_at": true, "updated_at": true,
}

// ExtractCode mirrors ApiMailboxPool._extract_code.
func ExtractCode(payload any, raw string, codePattern string) string {
	pattern := codePattern
	if pattern == "" {
		pattern = DefaultCodePattern
	}
	compiled, err := compileCodeRegex(pattern)
	if err != nil {
		return ""
	}
	var walk func(value any, parentKey string) string
	walk = func(value any, parentKey string) string {
		switch node := value.(type) {
		case map[string]any:
			for _, key := range priorityCodeKeys {
				if child, ok := node[key]; ok {
					if code, ok2 := compiled.find(core.Str(child)); ok2 {
						return code
					}
				}
			}
			// Exact key casing / hyphen variants.
			keys := make([]string, 0, len(node))
			for k := range node {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "-", "_")
				isPriority := false
				for _, pk := range priorityCodeKeys {
					if pk == normalized {
						isPriority = true
						break
					}
				}
				if isPriority {
					if code, ok := compiled.find(core.Str(node[k])); ok {
						return code
					}
				}
			}
			for _, k := range keys {
				normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "-", "_")
				if ignoredCodeKeys[normalized] {
					continue
				}
				if code := walk(node[k], normalized); code != "" {
					return code
				}
			}
			return ""
		case []any:
			for _, child := range node {
				if code := walk(child, parentKey); code != "" {
					return code
				}
			}
			return ""
		case string:
			if !ignoredCodeKeys[parentKey] {
				if code, ok := compiled.find(node); ok {
					return code
				}
			}
			return ""
		default:
			return ""
		}
	}
	code := walk(payload, "")
	if code != "" {
		return code
	}
	text := strings.TrimSpace(strAny(raw))
	if text == "" {
		return ""
	}
	if codePattern != "" {
		if c, ok := compiled.find(VisibleText(text)); ok {
			return c
		}
		return ""
	}
	if m := exactSixRe.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	visible := VisibleText(text)
	if locs := labelledCodeRe.FindAllStringSubmatchIndex(visible, -1); locs != nil {
		for _, m := range locs {
			end := m[1]
			if end < len(visible) && visible[end] >= '0' && visible[end] <= '9' {
				continue
			}
			return visible[m[2]:m[3]]
		}
	}
	safeText := emailNoiseRe.ReplaceAllString(visible, " ")
	safeText = urlNoiseRe.ReplaceAllString(safeText, " ")
	defaultCompiled, cerr := compileCodeRegex(DefaultCodePattern)
	if cerr != nil {
		return ""
	}
	seen := map[string]bool{}
	candidates := []string{}
	for _, m := range defaultCompiled.re.FindAllStringSubmatchIndex(safeText, -1) {
		if len(m) >= 4 && m[2] >= 0 {
			c := safeText[m[2]:m[3]]
			if !seen[c] {
				seen[c] = true
				candidates = append(candidates, c)
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0]
	}
	return ""
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func compactJSON(value any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return ""
	}
	return strings.TrimRight(buf.String(), "\n")
}

// Signatures mirrors ApiMailboxPool._signatures.
func Signatures(payload any, raw string) map[string]bool {
	out := map[string]bool{}
	code := ExtractCode(payload, raw, "")
	if code != "" {
		out["code:"+code] = true
	}
	if link := ExtractVerificationLink(raw, ""); link != "" {
		out["link:"+sha256Hex(link)] = true
	}
	normalized := raw
	if payload != nil {
		if encoded := compactJSON(payload); encoded != "" {
			normalized = encoded
		}
	}
	if normalized != "" {
		out["body:"+sha256Hex(normalized)] = true
	}
	return out
}

func firstSignature(signatures map[string]bool) string {
	keys := make([]string, 0, len(signatures))
	for k := range signatures {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	// Prefer code/link/body deterministically.
	for _, prefix := range []string{"code:", "link:", "body:"} {
		for _, k := range keys {
			if strings.HasPrefix(k, prefix) {
				return k
			}
		}
	}
	return keys[0]
}

func mergeSeen(seen map[string]bool, signatures map[string]bool) {
	for k := range signatures {
		seen[k] = true
	}
}

// GetCurrentIDs implements Mailbox.
func (p *ApiMailboxPool) GetCurrentIDs(account MailboxAccount) (map[string]bool, error) {
	entry, err := p.entryForAccount(account)
	if err != nil {
		return nil, err
	}
	lastError := ""
	// Shared API mailbox endpoints (api798 etc.) regularly hiccup under burst
	// concurrency; 2 tries only ~0.5s apart was not enough and caused whole
	// registrations to abort before submitting the email. Retry with a short
	// backoff before surfacing a transient mailbox error.
	for attempt := range 4 {
		payload, raw, rerr := p.request(entry)
		if rerr == nil {
			return Signatures(payload, raw), nil
		}
		if IsMailboxInvalid(rerr) {
			return nil, rerr
		}
		lastError = strings.TrimSpace(rerr.Error())
		if attempt < 3 {
			if serr := p.sleepInterruptibly(float64(attempt+1) * 0.8); serr != nil {
				return nil, serr
			}
		}
	}
	return nil, &MailboxTransientError{Message: "获取邮箱当前邮件基线失败: " + lastError}
}

// ListMessages implements Mailbox.
func (p *ApiMailboxPool) ListMessages(account MailboxAccount, limit int) ([]map[string]any, error) {
	entry, err := p.entryForAccount(account)
	if err != nil {
		return nil, err
	}
	payload, raw, err := p.request(entry)
	if err != nil {
		return nil, err
	}
	if !HasMailContent(payload, raw) {
		return []map[string]any{}, nil
	}
	code := ExtractCode(payload, raw, "")
	link := ExtractVerificationLink(raw, "")
	subject := ""
	receivedAt := ""
	if m, ok := payload.(map[string]any); ok {
		subject = firstNonEmptyStr(textAny(m["subject"]), textAny(m["title"]))
		receivedAt = firstNonEmptyStr(textAny(m["received_at"]), textAny(m["receivedAt"]), textAny(m["created_at"]), textAny(m["timestamp"]))
	}
	preview := raw
	if strings.Contains(raw, "<") {
		preview = VisibleText(raw)
	}
	preview = strings.TrimSpace(regexp.MustCompile(`\s+`).ReplaceAllString(preview, " "))
	runes := []rune(preview)
	if len(runes) > 1000 {
		preview = string(runes[:1000])
	}
	if subject == "" {
		if code != "" {
			subject = "验证码"
		} else {
			subject = "API 邮箱返回"
		}
	}
	to := []any{}
	if account.Email != "" {
		to = []any{account.Email}
	}
	item := map[string]any{
		"id":          firstSignature(Signatures(payload, raw)),
		"subject":     subject,
		"from":        "",
		"to":          to,
		"received_at": receivedAt,
		"preview":     preview,
		"code":        code,
		"link":        link,
		"provider":    "api_mailbox",
	}
	return []map[string]any{item}, nil
}

// WaitForCode implements Mailbox.
func (p *ApiMailboxPool) WaitForCode(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool, codePattern string) (string, error) {
	entry, err := p.entryForAccount(account)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for k, v := range beforeIDs {
		if v {
			seen[k] = true
		}
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	lastError := ""
	settle := 0.0
	if p.PollInterval > 0 {
		settle = p.OTPSettleSeconds
	}
	candidateCode := ""
	var candidateSince time.Time
	for time.Now().Before(deadline) {
		if cerr := p.raiseIfCancelled(); cerr != nil {
			return "", cerr
		}
		payload, raw, rerr := p.requestWithRetries(entry, 2, 400*time.Millisecond)
		if rerr != nil {
			if IsMailboxInvalid(rerr) {
				return "", rerr
			}
			lastError = strings.TrimSpace(rerr.Error())
		} else if !HasMailContent(payload, raw) {
			mergeSeen(seen, Signatures(payload, raw))
		} else {
			code := ExtractCode(payload, raw, codePattern)
			signatures := Signatures(payload, raw)
			codeSignature := ""
			if code != "" {
				codeSignature = "code:" + code
			}
			if code != "" && !seen[codeSignature] {
				now := time.Now()
				if candidateCode == "" || candidateCode != code {
					candidateCode = code
					candidateSince = now
				}
				if settle <= 0 || now.Sub(candidateSince).Seconds() >= settle {
					return candidateCode, nil
				}
			} else {
				mergeSeen(seen, signatures)
			}
		}
		if candidateCode != "" && !time.Now().Before(deadline) {
			return candidateCode, nil
		}
		if p.PollInterval > 0 {
			if serr := p.sleepInterruptibly(p.PollInterval); serr != nil {
				return "", serr
			}
		}
	}
	if candidateCode != "" {
		return candidateCode, nil
	}
	suffix := ""
	if lastError != "" {
		suffix = "，最后错误: " + lastError
	}
	return "", &MailboxCodeTimeoutError{Message: fmt.Sprintf("等待 API 邮箱验证码超时 (%ds)%s", timeout, suffix)}
}

// WaitForLink implements Mailbox.
func (p *ApiMailboxPool) WaitForLink(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool) (string, error) {
	entry, err := p.entryForAccount(account)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for k, v := range beforeIDs {
		if v {
			seen[k] = true
		}
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	lastError := ""
	for time.Now().Before(deadline) {
		if cerr := p.raiseIfCancelled(); cerr != nil {
			return "", cerr
		}
		payload, raw, rerr := p.request(entry)
		if rerr != nil {
			lastError = strings.TrimSpace(rerr.Error())
		} else if !HasMailContent(payload, raw) {
			mergeSeen(seen, Signatures(payload, raw))
			if p.PollInterval > 0 {
				if serr := p.sleepInterruptibly(p.PollInterval); serr != nil {
					return "", serr
				}
			}
			continue
		} else {
			link := ExtractVerificationLink(VisibleText(raw), keyword)
			linkSignature := ""
			if link != "" {
				linkSignature = "link:" + sha256Hex(link)
			}
			if link != "" && !seen[linkSignature] {
				return link, nil
			}
			mergeSeen(seen, Signatures(payload, raw))
		}
		if p.PollInterval > 0 {
			if serr := p.sleepInterruptibly(p.PollInterval); serr != nil {
				return "", serr
			}
		}
	}
	suffix := ""
	if lastError != "" {
		suffix = "，最后错误: " + lastError
	}
	return "", fmt.Errorf("等待 API 邮箱验证链接超时 (%ds)%s", timeout, suffix)
}

func init() {
	RegisterMailboxFactory("api_mailbox", func(extra map[string]any, proxy string) (Mailbox, error) {
		if extra == nil {
			extra = map[string]any{}
		}
		poll := 3.0
		if v, ok := extra["api_mailbox_poll_interval"]; ok && v != nil && strings.TrimSpace(core.Str(v)) != "" {
			poll = floatValueAny(v, 3, 0)
		}
		reqTimeout := 15.0
		if v, ok := extra["api_mailbox_request_timeout"]; ok && v != nil && strings.TrimSpace(core.Str(v)) != "" {
			reqTimeout = maxFloat(1, floatValueAny(v, 15, 1))
		}
		settle := 3.0
		if v, ok := extra["api_mailbox_otp_settle_seconds"]; ok && v != nil && strings.TrimSpace(core.Str(v)) != "" {
			settle = floatValueAny(v, 3, 0)
		}
		return NewApiMailboxPool(
			textAny(extra["api_mailbox_pool_text"]),
			textAny(extra["api_mailbox_pool_file"]),
			textAny(extra["api_mailbox_state_file"]),
			truthyAny(extra["api_mailbox_allow_reuse"]),
			poll, reqTimeout, settle, proxy,
			textAny(extra["api_mailbox_selected_email"]),
		), nil
	})
}

var _ = core.NowISO
