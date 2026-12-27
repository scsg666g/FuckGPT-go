package kakaopipe

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"fuckgpt-go/internal/core"
)

func coreStr(v any) string { return core.Str(v) }

func coreTruthy(v any) bool { return core.Truthy(v) }

// pyTruthy matches Python truthiness (non-empty strings are truthy).
func pyTruthy(v any) bool {
	switch value := v.(type) {
	case nil:
		return false
	case bool:
		return value
	case int:
		return value != 0
	case int64:
		return value != 0
	case float64:
		return value != 0
	case json.Number:
		if f, err := value.Float64(); err == nil {
			return f != 0
		}
		return strings.TrimSpace(value.String()) != ""
	case string:
		return value != ""
	case []byte:
		return len(value) > 0
	case []any:
		return len(value) > 0
	case map[string]any:
		return len(value) > 0
	}
	return true
}

func text(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(value)
	case bool:
		if !value {
			return ""
		}
		return "True"
	case int:
		if value == 0 {
			return ""
		}
		return core.Str(value)
	case int64:
		if value == 0 {
			return ""
		}
		return core.Str(value)
	case float64:
		if value == 0 {
			return ""
		}
		return core.Str(value)
	case json.Number:
		s := strings.TrimSpace(value.String())
		if f, err := value.Float64(); err == nil && f == 0 {
			return ""
		}
		return s
	}
	return strings.TrimSpace(core.Str(v))
}

func asAnyMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func asAnyList(v any) []any {
	switch value := v.(type) {
	case []any:
		return value
	case []map[string]any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = item
		}
		return out
	case []string:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = item
		}
		return out
	}
	return []any{}
}

func asMapList(v any) []map[string]any {
	switch value := v.(type) {
	case []map[string]any:
		return value
	case []any:
		out := make([]map[string]any, 0, len(value))
		for _, item := range value {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return []map[string]any{}
}

func pyInt(v any) int {
	switch value := v.(type) {
	case bool:
		if value {
			return 1
		}
		return 0
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return int(n)
		}
		if f, err := value.Float64(); err == nil {
			return int(f)
		}
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return 0
		}
		var n int
		if _, err := fmt.Sscanf(s, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

func dumpJSON(v any, fallback string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fallback
	}
	return strings.TrimRight(buf.String(), "\n")
}

func nowUTC() time.Time { return time.Now().UTC() }

func dbTimeString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return core.FormatDBTime(t.UTC())
}

func nullDBTime(t time.Time) sql.NullString {
	if t.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: dbTimeString(t), Valid: true}
}

func isValidNullString(ns sql.NullString) bool {
	return ns.Valid && strings.TrimSpace(ns.String) != ""
}

func parseTimeValue(v any) (time.Time, bool) {
	switch value := v.(type) {
	case nil:
		return time.Time{}, false
	case time.Time:
		if value.IsZero() {
			return time.Time{}, false
		}
		return value.UTC(), true
	case sql.NullString:
		if !value.Valid {
			return time.Time{}, false
		}
		return parseTimeValue(value.String)
	case sql.NullTime:
		if !value.Valid {
			return time.Time{}, false
		}
		return value.Time.UTC(), true
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return time.Time{}, false
		}
		if t, ok := core.ParseTime(s); ok {
			return t, true
		}
		return time.Time{}, false
	case []byte:
		return parseTimeValue(string(value))
	}
	return time.Time{}, false
}

func parseDateTime(v any) (time.Time, bool) {
	switch value := v.(type) {
	case nil:
		return time.Time{}, false
	case time.Time:
		if value.IsZero() {
			return time.Time{}, false
		}
		return value.UTC(), true
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return time.Time{}, false
		}
		normalized := strings.Replace(s, "Z", "+00:00", 1)
		for _, layout := range []string{
			time.RFC3339Nano,
			"2006-01-02T15:04:05.999999999",
			"2006-01-02T15:04:05",
			"2006-01-02 15:04:05.999999999",
			"2006-01-02 15:04:05",
			"2006-01-02",
		} {
			if t, err := time.Parse(layout, normalized); err == nil {
				return t.UTC(), true
			}
		}
		if t, ok := core.ParseTime(s); ok {
			return t, true
		}
		return time.Time{}, false
	}
	return parseTimeValue(v)
}

func formatNaiveISO(t time.Time) string {
	t = t.UTC()
	base := t.Format("2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		base += fmt.Sprintf(".%06d", us)
	}
	return base
}

func formatDBISO(ns sql.NullString) any {
	if !isValidNullString(ns) {
		return nil
	}
	if t, ok := parseDateTime(ns.String); ok {
		return formatNaiveISO(t)
	}
	return ns.String
}

func formatAnyISO(v any) any {
	if v == nil {
		return nil
	}
	if ns, ok := v.(sql.NullString); ok {
		return formatDBISO(ns)
	}
	if t, ok := parseDateTime(v); ok {
		return formatNaiveISO(t)
	}
	s := strings.TrimSpace(core.Str(v))
	if s == "" {
		return nil
	}
	return s
}

func formatNowZ() string {
	t := nowUTC()
	base := t.Format("2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		base += fmt.Sprintf(".%06d", us)
	}
	return base + "Z"
}

func ageSeconds(v any) float64 {
	t, ok := parseDateTime(v)
	if !ok {
		return 1e18
	}
	diff := nowUTC().Sub(t).Seconds()
	if diff < 0 {
		return 0
	}
	return diff
}

func earlierDeadline(defaultDeadline time.Time, remoteValue string) time.Time {
	remote, ok := parseDateTime(remoteValue)
	if !ok {
		return defaultDeadline
	}
	if remote.Before(defaultDeadline) {
		return remote
	}
	return defaultDeadline
}

// ---------- sanitization ----------

func normalizedKey(value any) string {
	raw := core.Str(value)
	var b strings.Builder
	var prev rune
	first := true
	for _, r := range raw {
		if !first && ((prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9')) && (r >= 'A' && r <= 'Z') {
			b.WriteByte('_')
		}
		prev = r
		first = false
		b.WriteRune(r)
	}
	lower := strings.ToLower(b.String())
	var out strings.Builder
	inSep := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			out.WriteRune(r)
			inSep = false
		} else if !inSep {
			out.WriteByte('_')
			inSep = true
		}
	}
	return strings.Trim(out.String(), "_")
}

func isSecretKey(value any) bool {
	key := normalizedKey(value)
	compact := strings.ReplaceAll(key, "_", "")
	switch compact {
	case "accesstoken", "refreshtoken", "idtoken", "sessiontoken", "customertoken", "cdkkey",
		"authorization", "password", "cookie", "cookies", "secret":
		return true
	}
	for _, suffix := range []string{"accesstoken", "customertoken", "cdkkey", "password", "secret"} {
		if strings.HasSuffix(compact, suffix) {
			return true
		}
	}
	return false
}

// sanitizeRemote mirrors service.sanitize_remote.
func sanitizeRemote(value any, key any) any {
	if isSecretKey(key) {
		return "***"
	}
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for childKey, childValue := range v {
			out[childKey] = sanitizeRemote(childValue, childKey)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeRemote(item, key)
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeRemote(item, key)
		}
		return out
	}
	return value
}

// ---------- sensitive error redaction ----------

var (
	errorURLRegex             = regexp.MustCompile(`(?i)\b(?:https?|socks4|socks5)://[^\s<>"']+`)
	errorBearerRegex          = regexp.MustCompile(`(?i)\bBearer\s+[^\s,;]+`)
	errorSecretAssignmentExpr = regexp.MustCompile(`(?i)(["']?(?:access[_-]?token|refresh[_-]?token|id[_-]?token|session[_-]?token|client[_-]?secret|api[_-]?key|authorization|password|passwd|proxy[_-]?password|cookie)["']?\s*[:=]\s*)(?:"(?:\\.|[^"])*"|'(?:\\.|[^'])*'|[^\s,;}\]]+)`)
	errorEmailRegex           = regexp.MustCompile(`(?i)\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b`)
)

func redactErrorURL(raw string) string {
	suffix := ""
	for len(raw) > 0 {
		last := raw[len(raw)-1]
		if strings.ContainsRune(".,;!)]}", rune(last)) {
			suffix = string(last) + suffix
			raw = raw[:len(raw)-1]
		} else {
			break
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return "[redacted-url]" + suffix
	}
	host := parsed.Hostname()
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	netloc := host
	if port := parsed.Port(); port != "" {
		netloc = host + ":" + port
	}
	safe := parsed.Scheme + "://" + netloc + parsed.Path
	if parsed.RawQuery != "" {
		safe += "?***"
	}
	if parsed.Fragment != "" {
		safe += "#***"
	}
	return safe + suffix
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isPhoneDigit(r rune) bool { return r >= '0' && r <= '9' }

func isPhoneSeparator(r rune) bool {
	return unicode.IsSpace(r) || r == '(' || r == ')' || r == '.' || r == '-'
}

func redactPhones(value string) string {
	runes := []rune(value)
	var out strings.Builder
	for i := 0; i < len(runes); {
		prevWord := i > 0 && isWordRune(runes[i-1])
		if !prevWord && (runes[i] == '+' || isPhoneDigit(runes[i])) {
			j := i
			if runes[j] == '+' {
				j++
			}
			digits := 0
			end := j
			for j < len(runes) && digits < 15 {
				if !isPhoneDigit(runes[j]) {
					break
				}
				j++
				digits++
				if j < len(runes) && isPhoneSeparator(runes[j]) {
					j++
				}
				end = j
			}
			nextWord := end < len(runes) && isWordRune(runes[end])
			if digits >= 8 && !nextWord {
				out.WriteString("***")
				i = end
				continue
			}
		}
		out.WriteRune(runes[i])
		i++
	}
	return out.String()
}

// redactSensitiveError mirrors service._redact_sensitive_error.
func redactSensitiveError(value string) string {
	if value == "" {
		return ""
	}
	textVal := errorURLRegex.ReplaceAllStringFunc(value, redactErrorURL)
	textVal = errorBearerRegex.ReplaceAllString(textVal, "Bearer ***")
	textVal = errorSecretAssignmentExpr.ReplaceAllString(textVal, "${1}***")
	textVal = errorEmailRegex.ReplaceAllString(textVal, "***@***")
	textVal = redactPhones(textVal)
	return truncateRunes(textVal, 1000)
}
