package providers

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"fuckgpt-go/internal/core"
)

const (
	graphTokenURL          = "https://login.microsoftonline.com/common/oauth2/v2.0/token"
	graphConsumersTokenURL = "https://login.microsoftonline.com/consumers/oauth2/v2.0/token"
	graphMessagesURL       = "https://graph.microsoft.com/v1.0/me/mailFolders/inbox/messages"
	defaultGraphScope      = "offline_access https://graph.microsoft.com/Mail.Read https://graph.microsoft.com/User.Read"
	graphDefaultScope      = "https://graph.microsoft.com/.default"
	maxOutlookSubaddresses = 6
)

// LocalMicrosoftMailboxEntry mirrors core.local_ms_mailbox.LocalMicrosoftMailboxEntry.
type LocalMicrosoftMailboxEntry struct {
	Email           string
	Password        string
	LoginAccount    string
	IMAPHost        string
	IMAPPort        string
	IMAPAccountType string
	IMAPSecurity    string
	SMTPHost        string
	SMTPPort        string
	SMTPSecurity    string
	Note            string
	ProxyMode       string
	Proxy           string
	Label           string
	RecoveryEmail   string
	RecoveryPass    string
	ClientID        string
	RefreshToken    string
	TOTPSecret      string
	SourceFormat    string
	Raw             string
}

func (e LocalMicrosoftMailboxEntry) Key() string { return strings.ToLower(strings.TrimSpace(e.Email)) }

func (e LocalMicrosoftMailboxEntry) GraphReady() bool {
	return e.ClientID != "" && e.RefreshToken != ""
}

func (e LocalMicrosoftMailboxEntry) IMAPReady() bool {
	return e.IMAPHost != "" && (e.LoginAccount != "" || e.Email != "") && e.Password != ""
}

func (e LocalMicrosoftMailboxEntry) credentials() map[string]any {
	return map[string]any{
		"email":             e.Email,
		"password":          e.Password,
		"login_account":     e.LoginAccount,
		"imap_host":         e.IMAPHost,
		"imap_port":         e.IMAPPort,
		"imap_account_type": e.IMAPAccountType,
		"imap_security":     e.IMAPSecurity,
		"client_id":         e.ClientID,
		"refresh_token":     e.RefreshToken,
		"recovery_email":    e.RecoveryEmail,
		"recovery_password": e.RecoveryPass,
		"totp_secret":       e.TOTPSecret,
	}
}

func boundedAliasCount(v any) int {
	n := 1
	if v != nil && strings.TrimSpace(core.Str(v)) != "" {
		if parsed, err := strconv.Atoi(strings.TrimSpace(core.Str(v))); err == nil {
			n = parsed
		}
	}
	if n < 1 {
		n = 1
	}
	if n > maxOutlookSubaddresses {
		n = maxOutlookSubaddresses
	}
	return n
}

func safeTextAny(v any) string {
	return strings.Trim(strings.TrimSpace(core.Str(v)), "\ufeff")
}

func csvSplitLine(line string, delimiter rune) []string {
	reader := csv.NewReader(strings.NewReader(line))
	reader.Comma = delimiter
	reader.LazyQuotes = true
	reader.TrimLeadingSpace = true
	reader.FieldsPerRecord = -1
	record, err := reader.Read()
	if err != nil {
		return strings.Split(line, string(delimiter))
	}
	return record
}

var whitespaceSplitRe = regexp.MustCompile(`\s+`)

// SplitLocalMSPoolLine mirrors split_local_ms_pool_line.
func SplitLocalMSPoolLine(line string) []string {
	text := strings.Trim(strings.TrimSpace(line), "\ufeff")
	if text == "" {
		return []string{}
	}
	trimAll := func(parts []string) []string {
		out := make([]string, len(parts))
		for i, part := range parts {
			out[i] = strings.TrimSpace(part)
		}
		return out
	}
	if strings.Contains(text, "----") {
		return trimAll(strings.Split(text, "----"))
	}
	if strings.Contains(text, "\t") {
		return trimAll(strings.Split(text, "\t"))
	}
	if strings.Contains(text, "，") {
		return trimAll(csvSplitLine(text, '，'))
	}
	if strings.Contains(text, ",") {
		return trimAll(csvSplitLine(text, ','))
	}
	parts := whitespaceSplitRe.Split(text, -1)
	out := []string{}
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return out
}

// SplitXinlanCommonLine mirrors split_xinlan_common_line.
func SplitXinlanCommonLine(line string) []string { return SplitLocalMSPoolLine(line) }

func isGuJumpgateHeader(parts []string) bool {
	if len(parts) < 4 {
		return false
	}
	normalized := make([]string, 4)
	for i := range 4 {
		normalized[i] = strings.ToLower(strings.TrimSpace(parts[i]))
	}
	inSet := func(value string, set ...string) bool {
		for _, s := range set {
			if value == s {
				return true
			}
		}
		return false
	}
	return inSet(normalized[0], "account", "email", "mail", "账号", "郵箱", "邮箱") &&
		inSet(normalized[1], "password", "pass", "pwd", "密码", "密碼") &&
		inSet(normalized[2], "id", "clientid", "client_id", "client id") &&
		inSet(normalized[3], "token", "refreshtoken", "refresh_token", "refresh token")
}

func looksLikeGuJumpgateRow(parts []string) bool {
	return len(parts) == 4 && strings.Contains(safeTextAny(parts[0]), "@") &&
		safeTextAny(parts[2]) != "" && safeTextAny(parts[3]) != ""
}

// ParseLocalMSPoolRows mirrors parse_local_ms_pool_rows.
func ParseLocalMSPoolRows(text string) []LocalMicrosoftMailboxEntry {
	entries := []LocalMicrosoftMailboxEntry{}
	seen := map[string]bool{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "'") {
			continue
		}
		parts := SplitLocalMSPoolLine(line)
		if len(parts) == 0 {
			continue
		}
		if isGuJumpgateHeader(parts) {
			continue
		}
		var entry LocalMicrosoftMailboxEntry
		if looksLikeGuJumpgateRow(parts) {
			email := safeTextAny(parts[0])
			entry = LocalMicrosoftMailboxEntry{
				Email:        email,
				Password:     safeTextAny(parts[1]),
				LoginAccount: email,
				ClientID:     safeTextAny(parts[2]),
				RefreshToken: safeTextAny(parts[3]),
				SourceFormat: "gujumpgate_hotmail",
				Raw:          line,
			}
		} else {
			padded := make([]string, 19)
			for i := range padded {
				if i < len(parts) {
					padded[i] = parts[i]
				}
			}
			email := safeTextAny(padded[0])
			if !strings.Contains(email, "@") {
				continue
			}
			login := safeTextAny(padded[2])
			if login == "" {
				login = email
			}
			entry = LocalMicrosoftMailboxEntry{
				Email:           email,
				Password:        safeTextAny(padded[1]),
				LoginAccount:    login,
				IMAPHost:        safeTextAny(padded[3]),
				IMAPPort:        safeTextAny(padded[4]),
				IMAPAccountType: safeTextAny(padded[5]),
				IMAPSecurity:    safeTextAny(padded[6]),
				SMTPHost:        safeTextAny(padded[7]),
				SMTPPort:        safeTextAny(padded[8]),
				SMTPSecurity:    safeTextAny(padded[9]),
				Note:            safeTextAny(padded[10]),
				ProxyMode:       safeTextAny(padded[11]),
				Proxy:           safeTextAny(padded[12]),
				Label:           safeTextAny(padded[13]),
				RecoveryEmail:   safeTextAny(padded[14]),
				RecoveryPass:    safeTextAny(padded[15]),
				ClientID:        safeTextAny(padded[16]),
				RefreshToken:    safeTextAny(padded[17]),
				TOTPSecret:      safeTextAny(padded[18]),
				SourceFormat:    "xinlan_common",
				Raw:             line,
			}
		}
		if seen[entry.Key()] {
			continue
		}
		seen[entry.Key()] = true
		entries = append(entries, entry)
	}
	return entries
}

// ParseXinlanCommonRows mirrors parse_xinlan_common_rows.
func ParseXinlanCommonRows(text string) []LocalMicrosoftMailboxEntry {
	return ParseLocalMSPoolRows(text)
}

type localMSCandidate struct {
	Entry      LocalMicrosoftMailboxEntry
	Email      string
	Key        string
	AliasIndex int
}

// LocalMicrosoftMailboxPool mirrors core.local_ms_mailbox.LocalMicrosoftMailboxPool.
type LocalMicrosoftMailboxPool struct {
	cancelState
	PoolText   string
	PoolFile   string
	StateFile  string
	GraphScope string
	AllowReuse bool
	AliasCount int
	Proxy      string
	client     *http.Client
}

// NewLocalMicrosoftMailboxPool constructs a local Microsoft pool.
func NewLocalMicrosoftMailboxPool(poolText, poolFile, stateFile, graphScope string, allowReuse bool, aliasCount int, proxy string) *LocalMicrosoftMailboxPool {
	if stateFile == "" {
		stateFile = filepath.Join(core.ProjectRoot(), "data", ".local_ms_mailbox_pool_state.json")
	}
	scope := strings.TrimSpace(graphScope)
	if scope == "" {
		scope = defaultGraphScope
	}
	return &LocalMicrosoftMailboxPool{
		PoolText:   poolText,
		PoolFile:   strings.TrimSpace(poolFile),
		StateFile:  stateFile,
		GraphScope: scope,
		AllowReuse: allowReuse,
		AliasCount: boundedAliasCount(aliasCount),
		Proxy:      proxy,
		client:     newProxyHTTPClient(proxy, 0, nil),
	}
}

func (p *LocalMicrosoftMailboxPool) loadPoolText() (string, error) {
	chunks := []string{}
	if strings.TrimSpace(p.PoolText) != "" {
		chunks = append(chunks, p.PoolText)
	}
	if p.PoolFile != "" {
		path := p.PoolFile
		if strings.HasPrefix(path, "~") {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), string(os.PathSeparator)))
			}
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("本地微软邮箱池文件不存在: %s", path)
		}
		chunks = append(chunks, string(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})))
	}
	combined := strings.Join(chunks, "\n")
	if strings.TrimSpace(combined) == "" {
		return "", errors.New("本地微软邮箱池为空，请粘贴 Hotmail 四列格式或配置文件路径")
	}
	return combined, nil
}

func (p *LocalMicrosoftMailboxPool) entries() ([]LocalMicrosoftMailboxEntry, error) {
	text, err := p.loadPoolText()
	if err != nil {
		return nil, err
	}
	entries := ParseLocalMSPoolRows(text)
	if len(entries) == 0 {
		return nil, errors.New("本地微软邮箱池未解析到有效邮箱")
	}
	return entries, nil
}

func (p *LocalMicrosoftMailboxPool) candidateEmail(entry LocalMicrosoftMailboxEntry, aliasIndex int) (string, error) {
	if p.AliasCount <= 1 {
		return entry.Email, nil
	}
	email := strings.TrimSpace(entry.Email)
	idx := strings.LastIndex(email, "@")
	if idx <= 0 || idx == len(email)-1 {
		return "", fmt.Errorf("Outlook 邮箱格式无效，无法生成子邮箱: %s", entry.Email)
	}
	local, domain := email[:idx], email[idx+1:]
	if plus := strings.Index(local, "+"); plus >= 0 {
		local = local[:plus]
	}
	return fmt.Sprintf("%s+reg%d@%s", local, aliasIndex, domain), nil
}

func (p *LocalMicrosoftMailboxPool) candidates() ([]localMSCandidate, error) {
	entries, err := p.entries()
	if err != nil {
		return nil, err
	}
	out := []localMSCandidate{}
	for _, entry := range entries {
		for aliasIndex := 1; aliasIndex <= p.AliasCount; aliasIndex++ {
			email, err := p.candidateEmail(entry, aliasIndex)
			if err != nil {
				return nil, err
			}
			key := entry.Key()
			aliasUsed := 0
			if p.AliasCount > 1 {
				key = fmt.Sprintf("%s#sub-%d", entry.Key(), aliasIndex)
				aliasUsed = aliasIndex
			}
			out = append(out, localMSCandidate{Entry: entry, Email: email, Key: key, AliasIndex: aliasUsed})
		}
	}
	return out, nil
}

func (p *LocalMicrosoftMailboxPool) availableCandidate() (localMSCandidate, error) {
	candidates, err := p.candidates()
	if err != nil {
		return localMSCandidate{}, err
	}
	allocatedGroups := map[string]bool{}
	for identifier := range MailboxAllocatedIdentifiers("local_ms_pool") {
		if strings.Contains(identifier, "@") {
			allocatedGroups[aliasGroupKeyProvider(identifier)] = true
		}
	}
	for _, candidate := range candidates {
		if len(allocatedGroups) > 0 && allocatedGroups[aliasGroupKeyProvider(candidate.Email)] {
			continue
		}
		if MailboxIsAvailable("local_ms_pool", candidate.Key) {
			return candidate, nil
		}
	}
	return localMSCandidate{}, fmt.Errorf("本地微软邮箱池已用尽: total=%d", len(candidates))
}

// PeekEmail implements PeekableMailbox.
func (p *LocalMicrosoftMailboxPool) PeekEmail() (string, error) {
	candidate, err := p.availableCandidate()
	if err != nil {
		return "", err
	}
	return candidate.Email, nil
}

// GetEmail implements Mailbox.
func (p *LocalMicrosoftMailboxPool) GetEmail() (MailboxAccount, error) {
	candidate, err := p.availableCandidate()
	if err != nil {
		return MailboxAccount{}, err
	}
	entry := candidate.Entry
	filteredCredentials := map[string]any{}
	for k, v := range entry.credentials() {
		if v != nil && core.Str(v) != "" {
			filteredCredentials[k] = v
		}
	}
	loginIdentifier := entry.LoginAccount
	if loginIdentifier == "" {
		loginIdentifier = entry.Email
	}
	return MailboxAccount{
		Email:     candidate.Email,
		AccountID: candidate.Key,
		Extra: map[string]any{
			"provider_account": map[string]any{
				"provider_type":    "mailbox",
				"provider_name":    "local_ms_pool",
				"login_identifier": loginIdentifier,
				"display_name":     candidate.Email,
				"credentials":      filteredCredentials,
				"metadata": map[string]any{
					"source":                  entry.SourceFormat,
					"source_format":           entry.SourceFormat,
					"has_graph_refresh_token": entry.GraphReady(),
					"has_imap_config":         entry.IMAPReady(),
					"parent_email":            entry.Email,
					"alias_index":             candidate.AliasIndex,
				},
			},
			"provider_resource": map[string]any{
				"provider_type":       "mailbox",
				"provider_name":       "local_ms_pool",
				"resource_type":       "mailbox",
				"resource_identifier": candidate.Key,
				"handle":              candidate.Email,
				"display_name":        candidate.Email,
				"metadata": map[string]any{
					"email":        candidate.Email,
					"parent_email": entry.Email,
					"alias_index":  candidate.AliasIndex,
					"source":       entry.SourceFormat,
					"reserved":     !p.AllowReuse,
				},
			},
		},
	}, nil
}

func (p *LocalMicrosoftMailboxPool) entryForAccount(account MailboxAccount) (LocalMicrosoftMailboxEntry, error) {
	accountEmail := strings.ToLower(strings.TrimSpace(account.Email))
	providerAccount := mapFromAny(account.Extra["provider_account"])
	credentials := mapFromAny(providerAccount["credentials"])
	metadata := mapFromAny(providerAccount["metadata"])
	if len(credentials) > 0 {
		return LocalMicrosoftMailboxEntry{
			Email:           textAny(credentials["email"]),
			Password:        textAny(credentials["password"]),
			LoginAccount:    textAny(credentials["login_account"]),
			IMAPHost:        textAny(credentials["imap_host"]),
			IMAPPort:        textAny(credentials["imap_port"]),
			IMAPAccountType: textAny(credentials["imap_account_type"]),
			IMAPSecurity:    textAny(credentials["imap_security"]),
			ClientID:        textAny(credentials["client_id"]),
			RefreshToken:    textAny(credentials["refresh_token"]),
			RecoveryEmail:   textAny(credentials["recovery_email"]),
			RecoveryPass:    textAny(credentials["recovery_password"]),
			TOTPSecret:      textAny(credentials["totp_secret"]),
			SourceFormat:    firstNonEmptyStr(textAny(metadata["source"]), textAny(metadata["source_format"])),
		}, nil
	}
	accountParentKey := parentEmailKeyOf(accountEmail)
	entries, err := p.entries()
	if err != nil {
		return LocalMicrosoftMailboxEntry{}, err
	}
	for _, entry := range entries {
		if entry.Key() == accountEmail || parentEmailKeyOf(entry.Email) == accountParentKey {
			return entry, nil
		}
	}
	return LocalMicrosoftMailboxEntry{}, fmt.Errorf("本地微软邮箱池未找到账号: %s", account.Email)
}

func parentEmailKeyOf(email string) string {
	text := strings.ToLower(strings.TrimSpace(email))
	idx := strings.LastIndex(text, "@")
	if idx < 0 {
		return text
	}
	local, domain := text[:idx], text[idx+1:]
	if plus := strings.Index(local, "+"); plus >= 0 {
		local = local[:plus]
	}
	return local + "@" + domain
}

func messageIDOf(m map[string]any) string {
	return firstNonEmptyStr(textAny(m["id"]), textAny(m["internetMessageId"]), textAny(m["receivedDateTime"]))
}

func localMessageText(m map[string]any) string {
	body := mapFromAny(m["body"])
	parts := []string{strAny(m["subject"]), strAny(m["bodyPreview"])}
	if body != nil {
		parts = append(parts, strAny(body["content"]))
	}
	return strings.Join(parts, " ")
}

var addressEmailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

func localMessageRecipients(m map[string]any) map[string]bool {
	recipients := map[string]bool{}
	if raw, ok := m["toRecipients"].([]any); ok {
		for _, item := range raw {
			rm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			addr := mapFromAny(rm["emailAddress"])
			value := strings.ToLower(strings.TrimSpace(textAny(addr["address"])))
			if value != "" {
				recipients[value] = true
			}
		}
	}
	if rawTo := strings.TrimSpace(textAny(m["to"])); rawTo != "" {
		if parsed, err := mail.ParseAddressList(rawTo); err == nil {
			for _, addr := range parsed {
				value := strings.ToLower(strings.TrimSpace(addr.Address))
				if value != "" {
					recipients[value] = true
				}
			}
		} else {
			for _, match := range addressEmailRe.FindAllString(rawTo, -1) {
				recipients[strings.ToLower(match)] = true
			}
		}
	}
	return recipients
}

func localMessageIsForAccount(m map[string]any, account MailboxAccount) bool {
	target := strings.ToLower(strings.TrimSpace(account.Email))
	if target == "" {
		return true
	}
	at := strings.Index(target, "@")
	if at < 0 || !strings.Contains(target[:at], "+") {
		return true
	}
	recipients := localMessageRecipients(m)
	return recipients[target]
}

func (p *LocalMicrosoftMailboxPool) graphAccessToken(entry LocalMicrosoftMailboxEntry) (string, error) {
	if !entry.GraphReady() {
		return "", fmt.Errorf("微软邮箱缺少 Client Id 或刷新令牌: %s", entry.Email)
	}
	type strategy struct {
		name string
		url  string
		data map[string]string
	}
	strategies := []strategy{
		{"entra-common-delegated", graphTokenURL, map[string]string{"scope": p.GraphScope}},
		{"entra-consumers-delegated", graphConsumersTokenURL, map[string]string{"scope": p.GraphScope}},
		{"entra-common-default", graphTokenURL, map[string]string{"scope": graphDefaultScope}},
	}
	errorsList := []string{}
	for _, strat := range strategies {
		data := url.Values{}
		data.Set("client_id", entry.ClientID)
		data.Set("grant_type", "refresh_token")
		data.Set("refresh_token", entry.RefreshToken)
		for k, v := range strat.data {
			if v != "" {
				data.Set(k, v)
			}
		}
		client := p.client
		if client == nil {
			client = newProxyHTTPClient(p.Proxy, 0, nil)
		}
		req, err := http.NewRequest(http.MethodPost, strat.url, strings.NewReader(data.Encode()))
		if err != nil {
			errorsList = append(errorsList, fmt.Sprintf("%s: request failed: %v", strat.name, err))
			continue
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		timeoutClient := *client
		timeoutClient.Timeout = 25 * time.Second
		resp, err := timeoutClient.Do(req)
		if err != nil {
			msg := err.Error()
			if len(msg) > 200 {
				msg = msg[:200]
			}
			errorsList = append(errorsList, fmt.Sprintf("%s: request failed: %s", strat.name, msg))
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			text := string(body)
			if len(text) > 200 {
				text = text[:200]
			}
			errorsList = append(errorsList, fmt.Sprintf("%s: HTTP %d %s", strat.name, resp.StatusCode, text))
			continue
		}
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		token := strings.TrimSpace(core.Str(payload["access_token"]))
		if token != "" {
			return token, nil
		}
		errorsList = append(errorsList, fmt.Sprintf("%s: missing access_token", strat.name))
	}
	details := strings.Join(errorsList, " | ")
	if details == "" {
		details = "no token strategies attempted"
	}
	return "", fmt.Errorf("Microsoft refresh_token 换 access_token 失败: %s", details)
}

func (p *LocalMicrosoftMailboxPool) graphMessages(entry LocalMicrosoftMailboxEntry) ([]map[string]any, error) {
	token, err := p.graphAccessToken(entry)
	if err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("$top", "25")
	params.Set("$orderby", "receivedDateTime desc")
	params.Set("$select", "id,subject,bodyPreview,receivedDateTime,from,toRecipients,body")
	u := graphMessagesURL + "?" + params.Encode()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("accept", "application/json")
	client := p.client
	if client == nil {
		client = newProxyHTTPClient(p.Proxy, 0, nil)
	}
	timeoutClient := *client
	timeoutClient.Timeout = 25 * time.Second
	resp, err := timeoutClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		text := string(body)
		if len(text) > 200 {
			text = text[:200]
		}
		return nil, fmt.Errorf("Microsoft Graph 读取邮件失败: HTTP %d %s", resp.StatusCode, text)
	}
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	out := []map[string]any{}
	if list, ok := payload["value"].([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out, nil
}

// ---------- minimal IMAP client ----------

type imapConn struct {
	conn net.Conn
	r    *bufio.Reader
	w    *bufio.Writer
	tag  int
}

func (c *imapConn) nextTag() string {
	c.tag++
	return fmt.Sprintf("A%03d", c.tag)
}

func imapQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func (c *imapConn) readLine() (string, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return line, err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (c *imapConn) command(cmd string) (string, []string, error) {
	tag := c.nextTag()
	if _, err := c.w.WriteString(tag + " " + cmd + "\r\n"); err != nil {
		return "", nil, err
	}
	if err := c.w.Flush(); err != nil {
		return "", nil, err
	}
	lines := []string{}
	for {
		line, err := c.readLine()
		if err != nil {
			return "", lines, err
		}
		if strings.HasPrefix(line, tag+" ") {
			return line, lines, nil
		}
		lines = append(lines, line)
	}
}

func (p *LocalMicrosoftMailboxPool) imapConnect(entry LocalMicrosoftMailboxEntry) (*imapConn, error) {
	host := strings.TrimSpace(entry.IMAPHost)
	port := 993
	if strings.TrimSpace(entry.IMAPPort) != "" {
		if parsed, err := strconv.Atoi(strings.TrimSpace(entry.IMAPPort)); err == nil {
			port = parsed
		}
	}
	security := strings.ToLower(entry.IMAPSecurity)
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	tlsConfig := &tls.Config{ServerName: host}
	if port == 993 || strings.Contains(security, "ssl") {
		raw, err := tls.DialWithDialer(&net.Dialer{Timeout: 25 * time.Second}, "tcp", addr, tlsConfig)
		if err != nil {
			return nil, err
		}
		c := &imapConn{conn: raw, r: bufio.NewReader(raw), w: bufio.NewWriter(raw)}
		if _, err := c.readLine(); err != nil {
			_ = raw.Close()
			return nil, err
		}
		return c, nil
	}
	raw, err := net.DialTimeout("tcp", addr, 25*time.Second)
	if err != nil {
		return nil, err
	}
	c := &imapConn{conn: raw, r: bufio.NewReader(raw), w: bufio.NewWriter(raw)}
	if _, err := c.readLine(); err != nil {
		_ = raw.Close()
		return nil, err
	}
	if strings.Contains(security, "tls") {
		tag := c.nextTag()
		if _, err := c.w.WriteString(tag + " STARTTLS\r\n"); err != nil {
			_ = raw.Close()
			return nil, err
		}
		_ = c.w.Flush()
		for {
			line, err := c.readLine()
			if err != nil {
				_ = raw.Close()
				return nil, err
			}
			if strings.HasPrefix(line, tag+" ") {
				if !strings.Contains(line, "OK") {
					_ = raw.Close()
					return nil, errors.New("IMAP STARTTLS 失败")
				}
				break
			}
		}
		tlsConn := tls.Client(raw, tlsConfig)
		if err := tlsConn.Handshake(); err != nil {
			_ = raw.Close()
			return nil, err
		}
		c.conn = tlsConn
		c.r = bufio.NewReader(tlsConn)
		c.w = bufio.NewWriter(tlsConn)
	}
	return c, nil
}

func literalSizeFromLine(line string) int {
	idx := strings.LastIndex(line, "{")
	if idx < 0 || !strings.HasSuffix(line, "}") {
		return -1
	}
	inner := line[idx+1 : len(line)-1]
	inner = strings.TrimSuffix(inner, "+")
	n, err := strconv.Atoi(inner)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

func (c *imapConn) fetchRFCMessage(id string) ([]byte, error) {
	tag := c.nextTag()
	if _, err := c.w.WriteString(tag + " FETCH " + id + " (RFC822)\r\n"); err != nil {
		return nil, err
	}
	if err := c.w.Flush(); err != nil {
		return nil, err
	}
	var message []byte
	for {
		line, err := c.readLine()
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(line, tag+" ") {
			return message, nil
		}
		if n := literalSizeFromLine(line); n >= 0 {
			buf := make([]byte, n)
			if _, err := io.ReadFull(c.r, buf); err != nil {
				return nil, err
			}
			if message == nil {
				message = buf
			}
		}
	}
}

var mimeWordDecoder = &mime.WordDecoder{}

func decodeMIMEHeader(value string) string {
	decoded, err := mimeWordDecoder.DecodeHeader(value)
	if err != nil {
		return value
	}
	return decoded
}

func decodeTransferBody(part *multipart.Part) string {
	data, _ := io.ReadAll(part)
	encoding := strings.ToLower(strings.TrimSpace(part.Header.Get("Content-Transfer-Encoding")))
	switch encoding {
	case "base64":
		cleaned := strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, string(data))
		if decoded, err := base64.StdEncoding.DecodeString(cleaned); err == nil {
			return string(decoded)
		}
	case "quoted-printable":
		decoded, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(data)))
		if err == nil {
			return string(decoded)
		}
	}
	return string(data)
}

func readDecodedBody(encoding string, body io.Reader) []byte {
	data, _ := io.ReadAll(body)
	cte := strings.ToLower(strings.TrimSpace(encoding))
	switch cte {
	case "base64":
		cleaned := strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, string(data))
		if decoded, err := base64.StdEncoding.DecodeString(cleaned); err == nil {
			return decoded
		}
	case "quoted-printable":
		if decoded, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(data))); err == nil {
			return decoded
		}
	}
	return data
}

func collectParts(contentType string, body io.Reader, parts *[]string) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
		params = map[string]string{}
	}
	if strings.HasPrefix(mediaType, "multipart/") && params["boundary"] != "" {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			partCT := part.Header.Get("Content-Type")
			pt, _, perr := mime.ParseMediaType(partCT)
			if perr != nil {
				pt = strings.ToLower(strings.TrimSpace(strings.Split(partCT, ";")[0]))
			}
			if strings.HasPrefix(pt, "multipart/") {
				collectParts(partCT, part, parts)
				continue
			}
			if pt == "text/plain" || pt == "text/html" {
				*parts = append(*parts, decodeTransferBody(part))
			}
		}
		return
	}
	if mediaType == "text/plain" || mediaType == "text/html" {
		data, _ := io.ReadAll(body)
		*parts = append(*parts, string(data))
	}
}

func parseIMAPMessage(raw []byte, fallbackID string) (map[string]any, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	subject := decodeMIMEHeader(msg.Header.Get("Subject"))
	parts := []string{}
	contentType := msg.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "text/plain"
	}
	mediaType, params, perr := mime.ParseMediaType(contentType)
	if perr != nil {
		mediaType = strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
		params = map[string]string{}
	}
	if strings.HasPrefix(mediaType, "multipart/") && params["boundary"] != "" {
		// Need the multipart boundary; msg.Body is still at the start of the body.
		collectParts(contentType, msg.Body, &parts)
	} else if mediaType == "text/plain" || mediaType == "text/html" {
		decoded := readDecodedBody(msg.Header.Get("Content-Transfer-Encoding"), msg.Body)
		parts = append(parts, string(decoded))
	}
	id := strings.TrimSpace(msg.Header.Get("Message-ID"))
	if id == "" {
		id = fallbackID
	}
	return map[string]any{
		"id":          id,
		"subject":     subject,
		"bodyPreview": strings.Join(parts, " "),
		"to":          msg.Header.Get("To"),
	}, nil
}

func (c *imapConn) commandNoResult(cmd string) string {
	tag := c.nextTag()
	_, _ = c.w.WriteString(tag + " " + cmd + "\r\n")
	_ = c.w.Flush()
	for {
		line, err := c.readLine()
		if err != nil {
			return ""
		}
		if strings.HasPrefix(line, tag+" ") {
			return line
		}
	}
}

func (p *LocalMicrosoftMailboxPool) messagesForAccount(account MailboxAccount) ([]map[string]any, error) {
	entry, err := p.entryForAccount(account)
	if err != nil {
		return nil, err
	}
	if entry.GraphReady() {
		return p.graphMessages(entry)
	}
	return p.imapMessagesReal(entry)
}

func (p *LocalMicrosoftMailboxPool) imapMessagesReal(entry LocalMicrosoftMailboxEntry) ([]map[string]any, error) {
	if !entry.IMAPReady() {
		return nil, fmt.Errorf("微软邮箱没有可用的 Graph token，也没有 IMAP 收件配置: %s", entry.Email)
	}
	conn, err := p.imapConnect(entry)
	if err != nil {
		return nil, err
	}
	defer conn.conn.Close()
	login := entry.LoginAccount
	if login == "" {
		login = entry.Email
	}
	if line, _, err := conn.command("LOGIN " + imapQuote(login) + " " + imapQuote(entry.Password)); err != nil {
		return nil, err
	} else if !strings.Contains(strings.ToUpper(line), "OK") {
		return nil, fmt.Errorf("IMAP 登录失败: %s", line)
	}
	if _, _, err := conn.command("SELECT INBOX"); err != nil {
		return nil, err
	}
	_, lines, err := conn.command("SEARCH ALL")
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, line := range lines {
		if strings.HasPrefix(strings.ToUpper(line), "* SEARCH") {
			fields := strings.Fields(line)
			if len(fields) > 2 {
				ids = append(ids, fields[2:]...)
			}
		}
	}
	start := 0
	if len(ids) > 30 {
		start = len(ids) - 30
	}
	selected := ids[start:]
	results := []map[string]any{}
	for i := len(selected) - 1; i >= 0; i-- {
		id := selected[i]
		raw, ferr := conn.fetchRFCMessage(id)
		if ferr != nil || len(raw) == 0 {
			continue
		}
		parsed, perr := parseIMAPMessage(raw, id)
		if perr != nil {
			continue
		}
		results = append(results, parsed)
	}
	_ = conn.commandNoResult("LOGOUT")
	return results, nil
}

func (p *LocalMicrosoftMailboxPool) messages(account MailboxAccount) ([]map[string]any, error) {
	entry, err := p.entryForAccount(account)
	if err != nil {
		return nil, err
	}
	if entry.GraphReady() {
		return p.graphMessages(entry)
	}
	return p.imapMessagesReal(entry)
}

var localCleanStyleRe = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
var localCleanScriptRe = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
var localCleanTagRe = regexp.MustCompile(`<[^>]+>`)

func cleanSearchText(text string) string {
	cleaned := localCleanStyleRe.ReplaceAllString(text, " ")
	cleaned = localCleanScriptRe.ReplaceAllString(cleaned, " ")
	cleaned = localCleanTagRe.ReplaceAllString(cleaned, " ")
	cleaned = addressEmailRe.ReplaceAllString(cleaned, " ")
	return cleaned
}

// ListMessages implements Mailbox.
func (p *LocalMicrosoftMailboxPool) ListMessages(account MailboxAccount, limit int) ([]map[string]any, error) {
	if limit < 1 || limit > 50 {
		if limit < 1 {
			limit = 1
		} else {
			limit = 50
		}
	}
	messages := []map[string]any{}
	rawMessages, err := p.messages(account)
	if err != nil {
		return nil, err
	}
	for _, m := range rawMessages {
		if !localMessageIsForAccount(m, account) {
			continue
		}
		sender := m["from"]
		senderText := ""
		if senderMap, ok := sender.(map[string]any); ok {
			ea := mapFromAny(senderMap["emailAddress"])
			senderText = firstNonEmptyStr(textAny(ea["address"]), textAny(ea["name"]))
		} else if sender != nil {
			senderText = strAny(sender)
		}
		recipients := []string{}
		for r := range localMessageRecipients(m) {
			recipients = append(recipients, r)
		}
		sort.Strings(recipients)
		to := make([]any, 0, len(recipients))
		for _, r := range recipients {
			to = append(to, r)
		}
		preview := cleanSearchText(localMessageText(m))
		runes := []rune(preview)
		if len(runes) > 1000 {
			preview = string(runes[:1000])
		}
		messages = append(messages, map[string]any{
			"id":          messageIDOf(m),
			"subject":     strAny(m["subject"]),
			"from":        senderText,
			"to":          to,
			"received_at": strAny(m["receivedDateTime"]),
			"preview":     preview,
			"provider":    "local_ms_pool",
		})
		if len(messages) >= limit {
			break
		}
	}
	return messages, nil
}

// GetCurrentIDs implements Mailbox.
func (p *LocalMicrosoftMailboxPool) GetCurrentIDs(account MailboxAccount) (map[string]bool, error) {
	out := map[string]bool{}
	rawMessages, err := p.messages(account)
	if err != nil {
		return out, nil
	}
	for _, m := range rawMessages {
		if !localMessageIsForAccount(m, account) {
			continue
		}
		if id := messageIDOf(m); id != "" {
			out[id] = true
		}
	}
	return out, nil
}

// WaitForCode implements Mailbox.
func (p *LocalMicrosoftMailboxPool) WaitForCode(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool, codePattern string) (string, error) {
	seen := map[string]bool{}
	for k, v := range beforeIDs {
		if v {
			seen[k] = true
		}
	}
	pattern := codePattern
	if pattern == "" {
		pattern = DefaultCodePattern
	}
	compiled, err := compileCodeRegex(pattern)
	if err != nil {
		return "", err
	}
	start := time.Now()
	for time.Since(start) < time.Duration(timeout)*time.Second {
		if cerr := p.raiseIfCancelled(); cerr != nil {
			return "", cerr
		}
		rawMessages, merr := p.messages(account)
		if merr == nil {
			for _, m := range rawMessages {
				if !localMessageIsForAccount(m, account) {
					continue
				}
				mid := messageIDOf(m)
				if mid != "" && seen[mid] {
					continue
				}
				if mid != "" {
					seen[mid] = true
				}
				text := cleanSearchText(localMessageText(m))
				if keyword != "" && !strings.Contains(strings.ToLower(text), strings.ToLower(keyword)) {
					continue
				}
				if code, ok := compiled.find(text); ok {
					return code, nil
				}
			}
		}
		for range 5 {
			if cerr := p.raiseIfCancelled(); cerr != nil {
				return "", cerr
			}
			time.Sleep(time.Second)
		}
	}
	return "", &MailboxCodeTimeoutError{Message: fmt.Sprintf("等待验证码超时 (%ds)", timeout)}
}

// WaitForLink implements Mailbox.
func (p *LocalMicrosoftMailboxPool) WaitForLink(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool) (string, error) {
	seen := map[string]bool{}
	for k, v := range beforeIDs {
		if v {
			seen[k] = true
		}
	}
	start := time.Now()
	for time.Since(start) < time.Duration(timeout)*time.Second {
		if cerr := p.raiseIfCancelled(); cerr != nil {
			return "", cerr
		}
		rawMessages, merr := p.messages(account)
		if merr == nil {
			for _, m := range rawMessages {
				if !localMessageIsForAccount(m, account) {
					continue
				}
				mid := messageIDOf(m)
				if mid != "" && seen[mid] {
					continue
				}
				if mid != "" {
					seen[mid] = true
				}
				if link := ExtractVerificationLink(localMessageText(m), keyword); link != "" {
					return link, nil
				}
			}
		}
		for range 5 {
			if cerr := p.raiseIfCancelled(); cerr != nil {
				return "", cerr
			}
			time.Sleep(time.Second)
		}
	}
	return "", fmt.Errorf("等待验证链接超时 (%ds)", timeout)
}

func init() {
	RegisterMailboxFactory("local_ms_pool", func(extra map[string]any, proxy string) (Mailbox, error) {
		return NewLocalMicrosoftMailboxPool(
			textAny(extra["local_ms_pool_text"]),
			textAny(extra["local_ms_pool_file"]),
			textAny(extra["local_ms_pool_state_file"]),
			textAny(extra["local_ms_graph_scope"]),
			truthyAny(extra["local_ms_pool_allow_reuse"]),
			boundedAliasCount(extra["local_ms_pool_alias_count"]),
			proxy,
		), nil
	})
}

var _ = utf8.RuneLen
var _ = os.ErrNotExist
