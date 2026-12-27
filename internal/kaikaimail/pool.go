package kaikaimail

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"fuckgpt-go/internal/core"
)

// MaxPoolFileSize mirrors core.api_mailbox.MAX_POOL_FILE_SIZE.
const MaxPoolFileSize = 5 * 1024 * 1024

// InputError mirrors Python ValueError raised by pool validation.
type InputError struct {
	Message string
}

func (e *InputError) Error() string { return e.Message }

func inputErrorf(format string, args ...any) *InputError {
	return &InputError{Message: fmt.Sprintf(format, args...)}
}

// EncodingError signals a UTF-8 decoding failure (Python UnicodeError).
type EncodingError struct {
	Message string
}

func (e *EncodingError) Error() string { return e.Message }

// ApiMailboxEntry mirrors core.api_mailbox.ApiMailboxEntry.
type ApiMailboxEntry struct {
	Email    string
	APIURL   string
	Token    string
	Referer  string
	Provider string
}

// Key returns the normalized lookup key (email lowercased).
func (e ApiMailboxEntry) Key() string {
	return strings.ToLower(strings.TrimSpace(e.Email))
}

var poolWriteMu sync.Mutex

// KaikaiMailPoolPath mirrors core.kaikaimail_pool.kaikaimail_pool_path.
func KaikaiMailPoolPath(value string) (string, error) {
	p := value
	if strings.HasPrefix(p, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				p = home
			} else if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	resolved := p
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(core.ProjectRoot(), resolved)
	}
	resolved = filepath.Clean(resolved)
	if eval, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = eval
	}
	if strings.ToLower(filepath.Ext(resolved)) != ".json" {
		return "", &InputError{Message: "邮箱池文件必须以 .json 结尾"}
	}
	info, err := os.Stat(resolved)
	if err == nil {
		if !info.Mode().IsRegular() {
			return "", &InputError{Message: "邮箱池路径必须指向文件"}
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return resolved, nil
}

func stripFragment(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String()
}

func pickupProvider(pickupURL string) (string, error) {
	parsed, err := url.Parse(pickupURL)
	if err != nil {
		return "", errors.New("token 取件格式目前仅支持 flysms.xyz/flysms.top/icsms.top")
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "flysms.xyz", "www.flysms.xyz", "flysms.top", "www.flysms.top":
		return "flysms", nil
	case "icsms.top", "www.icsms.top":
		return "icsms", nil
	}
	return "", errors.New("token 取件格式目前仅支持 flysms.xyz/flysms.top/icsms.top")
}

func shareProvider(apiURL string) string {
	parsed, err := url.Parse(apiURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "mail.no-replyca.xyz", "manageh.shop":
		return "icloud"
	}
	if strings.Contains(strings.ToLower(parsed.Path), "/api/share/") {
		return "icloud"
	}
	return ""
}

func pickupAPIURL(pickupURL string) (string, error) {
	if _, err := pickupProvider(pickupURL); err != nil {
		return "", err
	}
	parsed, err := url.Parse(pickupURL)
	if err != nil {
		return "", errors.New("取件 URL 应为 .../pickup 页面地址")
	}
	path := strings.TrimRight(parsed.Path, "/")
	if !strings.HasSuffix(path, "/pickup") {
		return "", errors.New("取件 URL 应为 .../pickup 页面地址")
	}
	basePath := strings.TrimSuffix(path, "/pickup")
	apiPath := "/api/pickup/messages/latest"
	if basePath != "" {
		apiPath = basePath + "/api/pickup/messages/latest"
	}
	return fmt.Sprintf("%s://%s%s", parsed.Scheme, parsed.Host, apiPath), nil
}

// ParseAPIMailboxRows mirrors core.api_mailbox.parse_api_mailbox_rows.
func ParseAPIMailboxRows(text string) ([]ApiMailboxEntry, error) {
	entries := []ApiMailboxEntry{}
	seen := map[string]bool{}
	lines := strings.Split(text, "\n")
	for idx, rawLine := range lines {
		lineNumber := idx + 1
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		line = strings.TrimSpace(strings.Trim(line, "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		var entry ApiMailboxEntry
		switch {
		case strings.Contains(line, "----"):
			pos := strings.Index(line, "----")
			email := strings.TrimSpace(line[:pos])
			apiURL := strings.TrimSpace(line[pos+4:])
			if !strings.Contains(email, "@") || apiURL == "" {
				return nil, inputErrorf("API 邮箱第 %d 行格式错误，应为：邮箱----完整 API URL 或 邮箱---token---flysms/icsms取件URL", lineNumber)
			}
			parsed, err := url.Parse(apiURL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return nil, inputErrorf("API 邮箱第 %d 行 URL 无效，仅支持 http/https", lineNumber)
			}
			provider := shareProvider(apiURL)
			if provider == "" {
				provider = "generic"
			}
			entry = ApiMailboxEntry{Email: email, APIURL: apiURL, Provider: provider}
		case strings.Contains(line, "---"):
			rawParts := strings.SplitN(line, "---", 3)
			badFormat := inputErrorf("API 邮箱第 %d 行格式错误，应为：邮箱---token---flysms/icsms取件URL", lineNumber)
			if len(rawParts) != 3 {
				return nil, badFormat
			}
			parts := make([]string, 3)
			for i := range rawParts {
				parts[i] = strings.TrimSpace(rawParts[i])
			}
			email, token, pickupURL := parts[0], parts[1], parts[2]
			if !strings.Contains(email, "@") || token == "" || pickupURL == "" {
				return nil, badFormat
			}
			parsed, err := url.Parse(pickupURL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return nil, inputErrorf("API 邮箱第 %d 行 URL 无效，仅支持 http/https", lineNumber)
			}
			apiURL, aerr := pickupAPIURL(pickupURL)
			if aerr != nil {
				return nil, inputErrorf("API 邮箱第 %d 行格式错误：%v", lineNumber, aerr)
			}
			provider, perr := pickupProvider(pickupURL)
			if perr != nil {
				return nil, inputErrorf("API 邮箱第 %d 行格式错误：%v", lineNumber, perr)
			}
			entry = ApiMailboxEntry{Email: email, APIURL: apiURL, Token: token, Referer: stripFragment(pickupURL), Provider: provider}
		default:
			return nil, inputErrorf("API 邮箱第 %d 行格式错误，应为：邮箱----完整 API URL 或 邮箱---token---flysms/icsms取件URL", lineNumber)
		}
		if seen[entry.Key()] {
			continue
		}
		seen[entry.Key()] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

// ---------- ordered JSON helpers ----------

type orderedMap struct {
	Keys   []string
	Values map[string]any
}

func (m *orderedMap) set(key string, value any) {
	if _, exists := m.Values[key]; !exists {
		m.Keys = append(m.Keys, key)
	}
	m.Values[key] = value
}

func parseOrderedValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			obj := &orderedMap{Values: map[string]any{}}
			for dec.More() {
				keyTok, kerr := dec.Token()
				if kerr != nil {
					return nil, kerr
				}
				key, _ := keyTok.(string)
				value, verr := parseOrderedValue(dec)
				if verr != nil {
					return nil, verr
				}
				obj.set(key, value)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				value, verr := parseOrderedValue(dec)
				if verr != nil {
					return nil, verr
				}
				arr = append(arr, value)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
	}
	return tok, nil
}

func decodeOrderedJSON(raw string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	return parseOrderedValue(dec)
}

func orderedToGeneric(v any) any {
	switch value := v.(type) {
	case *orderedMap:
		out := map[string]any{}
		for _, key := range value.Keys {
			out[key] = orderedToGeneric(value.Values[key])
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i := range value {
			out[i] = orderedToGeneric(value[i])
		}
		return out
	default:
		return v
	}
}

func pyJSONString(value string) string {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
	return strings.TrimRight(buf.String(), "\n")
}

func pyDumpsValue(v any) string {
	switch value := v.(type) {
	case *orderedMap:
		parts := make([]string, 0, len(value.Keys))
		for _, key := range value.Keys {
			parts = append(parts, pyJSONString(key)+": "+pyDumpsValue(value.Values[key]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case []any:
		parts := make([]string, 0, len(value))
		for _, item := range value {
			parts = append(parts, pyDumpsValue(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case string:
		return pyJSONString(value)
	case json.Number:
		return value.String()
	case nil:
		return "null"
	case bool:
		if value {
			return "true"
		}
		return "false"
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return "null"
		}
		return string(raw)
	}
}

func requiredJSONText(item map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := item[key]
		if !ok || value == nil {
			continue
		}
		if s, isStr := value.(string); isStr && s == "" {
			continue
		}
		return strings.TrimSpace(pyStrValue(value))
	}
	return ""
}

func pyStrValue(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	case json.Number:
		return value.String()
	case bool:
		if value {
			return "True"
		}
		return "False"
	case float64:
		return core.Str(value)
	default:
		return fmt.Sprint(v)
	}
}

// ParseAPIMailboxJSON mirrors core.api_mailbox.parse_api_mailbox_json.
func ParseAPIMailboxJSON(payload any) ([]ApiMailboxEntry, error) {
	var items any
	switch p := payload.(type) {
	case map[string]any:
		if mailboxes, exists := p["mailboxes"]; exists {
			items = mailboxes
		} else if _, hasEmail := p["email"]; hasEmail {
			items = []any{p}
		} else {
			return nil, errors.New(`JSON 根节点应为数组或包含 "mailboxes" 数组的对象`)
		}
	case []any:
		items = p
	default:
		return nil, errors.New(`JSON 根节点应为数组或包含 "mailboxes" 数组的对象`)
	}
	list, ok := items.([]any)
	if !ok {
		return nil, errors.New(`JSON 字段 "mailboxes" 必须是数组`)
	}
	entries := []ApiMailboxEntry{}
	seen := map[string]bool{}
	for idx, rawItem := range list {
		index := idx + 1
		var entry ApiMailboxEntry
		switch item := rawItem.(type) {
		case string:
			parsed, err := ParseAPIMailboxRows(item)
			if err != nil {
				return nil, inputErrorf("JSON 第 %d 项格式错误：%v", index, err)
			}
			if len(parsed) != 1 {
				return nil, inputErrorf("JSON 第 %d 项格式错误：字符串条目必须包含一组邮箱配置", index)
			}
			entry = parsed[0]
		case map[string]any:
			email := requiredJSONText(item, "email", "mailbox")
			token := requiredJSONText(item, "token", "access_token")
			pickupURL := requiredJSONText(item, "pickup_url", "pickupUrl")
			apiURL := requiredJSONText(item, "api_url", "apiUrl")
			fallbackURL := requiredJSONText(item, "url")
			if pickupURL != "" || (token != "" && fallbackURL != "") {
				if pickupURL == "" {
					pickupURL = fallbackURL
				}
				parsed, err := ParseAPIMailboxRows(fmt.Sprintf("%s---%s---%s", email, token, pickupURL))
				if err != nil {
					return nil, inputErrorf("JSON 第 %d 项格式错误：%v", index, err)
				}
				entry = parsed[0]
			} else {
				if apiURL == "" {
					apiURL = fallbackURL
				}
				parsed, err := ParseAPIMailboxRows(fmt.Sprintf("%s----%s", email, apiURL))
				if err != nil {
					return nil, inputErrorf("JSON 第 %d 项格式错误：%v", index, err)
				}
				entry = parsed[0]
			}
		default:
			return nil, inputErrorf("JSON 第 %d 项格式错误：条目必须是字符串或对象", index)
		}
		if seen[entry.Key()] {
			continue
		}
		seen[entry.Key()] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

// ---------- pool merge / append ----------

func poolArray(items []any, indent string) string {
	entries := make([]string, 0, len(items))
	for _, item := range items {
		entries = append(entries, indent+"  "+pyDumpsValue(item))
	}
	return "[\n" + strings.Join(entries, ",\n") + "\n" + indent + "]"
}

const aliasAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

func randomAliasSuffix() string {
	var b strings.Builder
	max := big.NewInt(int64(len(aliasAlphabet)))
	for range 6 {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			b.WriteByte(aliasAlphabet[0])
			continue
		}
		b.WriteByte(aliasAlphabet[n.Int64()])
	}
	return b.String()
}

func mailboxAliases(mailboxes []ApiMailboxEntry, known map[string]bool) ([]ApiMailboxEntry, error) {
	reserved := map[string]bool{}
	for key := range known {
		reserved[key] = true
	}
	for _, mailbox := range mailboxes {
		reserved[mailbox.Key()] = true
	}
	db := core.DB()
	aliases := make([]ApiMailboxEntry, 0, len(mailboxes))
	for offset := 0; offset < len(mailboxes); offset += 500 {
		end := offset + 500
		if end > len(mailboxes) {
			end = len(mailboxes)
		}
		batch := mailboxes[offset:end]
		existing := map[string]string{}
		query := func() error {
			placeholders := make([]string, 0, len(batch))
			args := make([]any, 0, len(batch))
			for _, mailbox := range batch {
				placeholders = append(placeholders, "?")
				args = append(args, mailbox.Key())
			}
			rows, err := db.Query("SELECT mother_email, alias_email FROM kaikaimail_aliases WHERE mother_email IN ("+strings.Join(placeholders, ",")+")", args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var mother, alias string
				if err := rows.Scan(&mother, &alias); err == nil {
					existing[mother] = alias
				}
			}
			return rows.Err()
		}
		if err := query(); err != nil {
			return nil, err
		}
		type newRow struct{ mother, alias string }
		newRows := []newRow{}
		for _, mailbox := range batch {
			key := mailbox.Key()
			if _, exists := existing[key]; exists {
				continue
			}
			at := strings.LastIndex(mailbox.Email, "@")
			if at < 0 {
				continue
			}
			local, domain := mailbox.Email[:at], mailbox.Email[at+1:]
			var alias string
			for {
				alias = fmt.Sprintf("%s+%s@%s", local, randomAliasSuffix(), domain)
				if !reserved[strings.ToLower(alias)] {
					break
				}
			}
			reserved[strings.ToLower(alias)] = true
			newRows = append(newRows, newRow{mother: key, alias: alias})
		}
		if len(newRows) > 0 {
			tx, err := db.Begin()
			if err != nil {
				return nil, err
			}
			for _, row := range newRows {
				if _, err := tx.Exec("INSERT OR IGNORE INTO kaikaimail_aliases(mother_email, alias_email) VALUES(?, ?)", row.mother, row.alias); err != nil {
					_ = tx.Rollback()
					return nil, err
				}
			}
			if err := tx.Commit(); err != nil {
				return nil, err
			}
			existing = map[string]string{}
			if err := query(); err != nil {
				return nil, err
			}
		}
		for _, mailbox := range batch {
			if alias, ok := existing[mailbox.Key()]; ok {
				copied := mailbox
				copied.Email = alias
				aliases = append(aliases, copied)
			}
		}
	}
	return aliases, nil
}

func jsonErrorPosition(doc string, err error) (int, int) {
	offset := 0
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) && syntaxErr.Offset > 0 {
		offset = int(syntaxErr.Offset) - 1
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(doc) {
		offset = len(doc)
	}
	prefix := doc[:offset]
	line := 1 + strings.Count(prefix, "\n")
	lastNewline := strings.LastIndex(prefix, "\n")
	col := offset - lastNewline
	return line, col
}

func mergePool(existing, exportText string, splitAlias bool) (string, int, int, error) {
	for _, line := range strings.Split(exportText, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) != "" && !strings.Contains(line, "----") {
			return "", 0, 0, &InputError{Message: "提取文件应为每行一个邮箱和取码 URL"}
		}
	}
	exported, err := ParseAPIMailboxRows(exportText)
	if err != nil {
		return "", 0, 0, err
	}
	if len(exported) == 0 {
		return "", 0, 0, &InputError{Message: "提取文件没有可保存的邮箱"}
	}
	trimmedExisting := strings.TrimLeftFunc(existing, unicode.IsSpace)
	isJSON := strings.HasPrefix(trimmedExisting, "[") || strings.HasPrefix(trimmedExisting, "{")
	var payloadOrdered any
	var payloadGeneric any
	if isJSON {
		if err := json.Unmarshal([]byte(existing), &payloadGeneric); err != nil {
			line, col := jsonErrorPosition(existing, err)
			return "", 0, 0, inputErrorf("现有邮箱池 JSON 格式有误，第 %d 行第 %d 列，请勿混用 JSON 和逐行文本", line, col)
		}
		ordered, oerr := decodeOrderedJSON(existing)
		if oerr != nil {
			return "", 0, 0, &InputError{Message: "现有邮箱池 JSON 格式有误，请勿混用 JSON 和逐行文本"}
		}
		payloadOrdered = ordered
		payloadGeneric = orderedToGeneric(ordered)
	}
	var current []ApiMailboxEntry
	if isJSON {
		current, err = ParseAPIMailboxJSON(payloadGeneric)
	} else {
		current, err = ParseAPIMailboxRows(existing)
	}
	if err != nil {
		return "", 0, 0, err
	}
	known := map[string]bool{}
	for _, entry := range current {
		known[entry.Key()] = true
	}
	rows := []string{}
	for _, entry := range exported {
		if known[entry.Key()] {
			continue
		}
		rows = append(rows, entry.Email+"----"+entry.APIURL)
	}
	aliasesAdded := 0
	if splitAlias {
		for _, entry := range exported {
			known[entry.Key()] = true
		}
		aliases, aerr := mailboxAliases(exported, known)
		if aerr != nil {
			return "", 0, 0, aerr
		}
		aliasRows := []string{}
		for _, entry := range aliases {
			if known[entry.Key()] {
				continue
			}
			aliasRows = append(aliasRows, entry.Email+"----"+entry.APIURL)
		}
		rows = append(rows, aliasRows...)
		aliasesAdded = len(aliasRows)
	}
	if len(rows) == 0 {
		return existing, 0, 0, nil
	}
	if !isJSON {
		newline := "\n"
		if strings.Contains(existing, "\r\n") {
			newline = "\r\n"
		}
		if strings.TrimSpace(existing) == "" {
			existing = ""
		}
		separator := ""
		if existing != "" && !strings.HasSuffix(existing, "\r") && !strings.HasSuffix(existing, "\n") {
			separator = newline
		}
		return existing + separator + strings.Join(rows, newline) + newline, len(rows), aliasesAdded, nil
	}
	rowItems := make([]any, len(rows))
	for i, row := range rows {
		rowItems[i] = row
	}
	if obj, ok := payloadOrdered.(*orderedMap); ok {
		if _, hasMailboxes := obj.Values["mailboxes"]; hasMailboxes {
			fields := make([]string, 0, len(obj.Keys))
			for _, key := range obj.Keys {
				value := obj.Values[key]
				if key == "mailboxes" {
					list, isList := value.([]any)
					if !isList {
						return "", 0, 0, &InputError{Message: `JSON 字段 "mailboxes" 必须是数组`}
					}
					combined := append(append([]any{}, list...), rowItems...)
					fields = append(fields, "  "+pyJSONString(key)+": "+poolArray(combined, "  "))
				} else {
					fields = append(fields, "  "+pyJSONString(key)+": "+pyDumpsValue(value))
				}
			}
			return "{\n" + strings.Join(fields, ",\n") + "\n}\n", len(rows), aliasesAdded, nil
		}
	}
	var items []any
	if list, isList := payloadOrdered.([]any); isList {
		items = append(append([]any{}, list...), rowItems...)
	} else {
		items = append([]any{payloadOrdered}, rowItems...)
	}
	return poolArray(items, "") + "\n", len(rows), aliasesAdded, nil
}

// AppendKaikaiMailPool mirrors core.kaikaimail_pool.append_kaikaimail_pool.
func AppendKaikaiMailPool(path string, export []byte, splitAlias bool) (int, int, error) {
	poolWriteMu.Lock()
	defer poolWriteMu.Unlock()
	existing := ""
	if info, err := os.Stat(path); err == nil {
		if info.Size() > MaxPoolFileSize {
			return 0, 0, &InputError{Message: "现有邮箱池文件超过大小限制"}
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return 0, 0, rerr
		}
		if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
			raw = raw[3:]
		}
		if !utf8.Valid(raw) {
			return 0, 0, &EncodingError{Message: "邮箱池文件编码有误"}
		}
		existing = string(raw)
	} else if !os.IsNotExist(err) {
		return 0, 0, err
	}
	exportBytes := export
	if len(exportBytes) >= 3 && exportBytes[0] == 0xEF && exportBytes[1] == 0xBB && exportBytes[2] == 0xBF {
		exportBytes = exportBytes[3:]
	}
	if !utf8.Valid(exportBytes) {
		return 0, 0, &EncodingError{Message: "提取文件编码有误"}
	}
	merged, added, aliasesAdded, err := mergePool(existing, string(exportBytes), splitAlias)
	if err != nil {
		return 0, 0, err
	}
	if added == 0 {
		return 0, 0, nil
	}
	data := []byte(merged)
	if len(data) > MaxPoolFileSize {
		return 0, 0, &InputError{Message: "追加后邮箱池文件会超过 5 MB"}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, 0, err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return 0, 0, err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return 0, 0, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return 0, 0, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return 0, 0, err
	}
	return added, aliasesAdded, nil
}
