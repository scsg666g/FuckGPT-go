package accounts

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

// querier abstracts *sql.DB and *sql.Tx.
type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

func queryRows(q querier, query string, args ...any) []map[string]any {
	rows, err := q.Query(query, args...)
	if err != nil {
		return []map[string]any{}
	}
	out, err := core.ScanAll(rows)
	if err != nil {
		return []map[string]any{}
	}
	return out
}

func queryOneRow(q querier, query string, args ...any) map[string]any {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	if !rows.Next() {
		return nil
	}
	row, err := core.ScanRow(rows)
	if err != nil {
		return nil
	}
	return row
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func intArgs(ids []int) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// pyTruthy mirrors Python truthiness for JSON-ish values.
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
	case int32:
		return value != 0
	case float64:
		return value != 0
	case float32:
		return value != 0
	case json.Number:
		f, err := value.Float64()
		if err != nil {
			return len(string(value)) > 0
		}
		return f != 0
	case string:
		return value != ""
	case []byte:
		return len(value) > 0
	case []any:
		return len(value) > 0
	case []string:
		return len(value) > 0
	case []map[string]any:
		return len(value) > 0
	case map[string]any:
		return len(value) > 0
	case sql.NullString:
		return value.Valid && value.String != ""
	case sql.NullInt64:
		return value.Valid && value.Int64 != 0
	case sql.NullFloat64:
		return value.Valid && value.Float64 != 0
	}
	return true
}

// pyString mirrors str(value) for common JSON types.
func pyString(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	case []byte:
		return string(value)
	case bool:
		if value {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(value)
	case int64:
		return strconv.FormatInt(value, 10)
	case float64:
		if math.Trunc(value) == value {
			return strconv.FormatFloat(value, 'f', 1, 64)
		}
		return strconv.FormatFloat(value, 'f', -1, 64)
	case float32:
		return pyString(float64(value))
	case json.Number:
		return string(value)
	case sql.NullString:
		if value.Valid {
			return value.String
		}
		return ""
	case sql.NullInt64:
		if value.Valid {
			return strconv.FormatInt(value.Int64, 10)
		}
		return ""
	case sql.NullFloat64:
		if value.Valid {
			return pyString(value.Float64)
		}
		return ""
	}
	return fmt.Sprint(v)
}

// text mirrors core.account_graph._text: str(value or "").strip().
func text(v any) string {
	if !pyTruthy(v) {
		return ""
	}
	return strings.TrimSpace(pyString(v))
}

// strOf mirrors str(value or "") without stripping.
func strOf(v any) string {
	if !pyTruthy(v) {
		return ""
	}
	return pyString(v)
}

func firstText(values ...any) string {
	for _, v := range values {
		if s := text(v); s != "" {
			return s
		}
	}
	return ""
}

func safeDict(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	}
	return map[string]any{}
}

func safeList(v any) []any {
	switch l := v.(type) {
	case []any:
		out := make([]any, len(l))
		copy(out, l)
		return out
	case []string:
		out := make([]any, len(l))
		for i, item := range l {
			out[i] = item
		}
		return out
	case []map[string]any:
		out := make([]any, len(l))
		for i, item := range l {
			out[i] = item
		}
		return out
	}
	return []any{}
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func toFloatOrNil(v any) *float64 {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		if strings.TrimSpace(s) == "" {
			return nil
		}
	}
	switch value := v.(type) {
	case float64:
		f := value
		return &f
	case float32:
		f := float64(value)
		return &f
	case int:
		f := float64(value)
		return &f
	case int64:
		f := float64(value)
		return &f
	case json.Number:
		if f, err := value.Float64(); err == nil {
			return &f
		}
		return nil
	case bool:
		return nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			return nil
		}
		return &f
	}
	return nil
}

func formatDBTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05.000000")
}

// serializeISO mirrors Python datetime.isoformat().replace("+00:00","Z") for UTC datetimes:
// microseconds are printed with 6 digits when non-zero, omitted when zero.
func serializeISO(t time.Time) string {
	u := t.UTC()
	micro := u.Nanosecond() / 1000
	base := u.Format("2006-01-02T15:04:05")
	if micro == 0 {
		return base + "Z"
	}
	return fmt.Sprintf("%s.%06dZ", base, micro)
}

func nowDB() string  { return formatDBTime(time.Now().UTC()) }
func nowISO() string { return serializeISO(time.Now().UTC()) }

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// parseFlexibleTime mirrors core.account_graph._parse_datetime.
func parseFlexibleTime(v any) (time.Time, bool) {
	switch value := v.(type) {
	case nil:
		return time.Time{}, false
	case time.Time:
		return value.UTC(), true
	case int:
		return unixFromNumber(float64(value))
	case int64:
		return unixFromNumber(float64(value))
	case float64:
		return unixFromNumber(value)
	case float32:
		return unixFromNumber(float64(value))
	case json.Number:
		f, err := value.Float64()
		if err != nil {
			return time.Time{}, false
		}
		return unixFromNumber(f)
	case string:
		normalized := strings.TrimSpace(value)
		if normalized == "" {
			return time.Time{}, false
		}
		if isAllDigits(normalized) {
			n, err := strconv.ParseInt(normalized, 10, 64)
			if err != nil {
				f, ferr := strconv.ParseFloat(normalized, 64)
				if ferr != nil {
					return time.Time{}, false
				}
				return unixFromNumber(f)
			}
			return unixFromNumber(float64(n))
		}
		if t, ok := core.ParseTime(normalized); ok {
			return t.UTC(), true
		}
		// handle ISO strings with space separator and explicit offset (already covered mostly)
		if t, err := time.Parse("2006-01-02 15:04:05.999999-07:00", normalized); err == nil {
			return t.UTC(), true
		}
		return time.Time{}, false
	case []byte:
		return parseFlexibleTime(string(value))
	}
	return time.Time{}, false
}

func unixFromNumber(ts float64) (time.Time, bool) {
	if ts > 10_000_000_000 {
		ts /= 1000
	}
	if ts <= 0 {
		return time.Time{}, false
	}
	sec := math.Trunc(ts)
	nsec := int64(math.Round((ts - sec) * 1e9))
	return time.Unix(int64(sec), nsec).UTC(), true
}

// serializeDTValue mirrors serialize_datetime(value) -> ISO string or nil.
func serializeDTValue(v any) any {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return nil
	}
	if t, ok := parseFlexibleTime(v); ok {
		return serializeISO(t)
	}
	return nil
}

// timestamp mirrors _timestamp.
func timestampOf(v any) int {
	if t, ok := v.(time.Time); ok {
		return int(t.UTC().Unix())
	}
	switch value := v.(type) {
	case int:
		ts := value
		if ts > 10_000_000_000 {
			ts /= 1000
		}
		if ts < 0 {
			return 0
		}
		return ts
	case int64:
		ts := value
		if ts > 10_000_000_000 {
			ts /= 1000
		}
		if ts < 0 {
			return 0
		}
		return int(ts)
	case float64:
		ts := int64(value)
		if ts > 10_000_000_000 {
			ts /= 1000
		}
		if ts < 0 {
			return 0
		}
		return int(ts)
	case json.Number:
		if f, err := value.Float64(); err == nil {
			return timestampOf(f)
		}
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return timestampOf(f)
		}
		if t, ok := parseFlexibleTime(trimmed); ok {
			return int(t.UTC().Unix())
		}
	case nil:
		return 0
	default:
		if t, ok := parseFlexibleTime(v); ok {
			return int(t.UTC().Unix())
		}
	}
	return 0
}

var phoneMaskRe = regexp.MustCompile(`^\+?\d{1,4}\*{3,}\d{2,4}$`)

// maskPhone mirrors _mask_phone_number.
func maskPhone(v any) string {
	s := strings.TrimSpace(strOf(v))
	if s == "" {
		return ""
	}
	if phoneMaskRe.MatchString(s) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	if len(digits) <= 8 {
		return "***"
	}
	if strings.HasPrefix(s, "+") {
		if len(digits) < 3+4 {
			return "***"
		}
		return "+" + digits[:3] + "****" + digits[len(digits)-4:]
	}
	return digits[:4] + "****" + digits[len(digits)-4:]
}

// isSensitiveRawKey mirrors _is_sensitive_raw_key.
func isSensitiveRawKey(key string) bool {
	normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), "-", "_")
	compact := strings.ReplaceAll(normalized, "_", "")
	switch normalized {
	case "token", "authorization", "api_key", "client_secret", "password", "secret", "cookie", "cookies", "sso", "sso_rw", "wos_session":
		return true
	}
	switch compact {
	case "accesstoken", "refreshtoken", "idtoken", "sessiontoken", "authtoken", "apikey", "clientsecret":
		return true
	}
	for _, suffix := range []string{"_token_count", "_token_counts", "_token_used", "_token_usage", "_token_limit", "_token_remaining", "_token_total"} {
		if strings.HasSuffix(normalized, suffix) {
			return false
		}
	}
	switch normalized {
	case "new_password", "current_password", "old_password", "confirm_password", "password_hash":
		return true
	}
	if strings.HasSuffix(normalized, "_password") {
		return true
	}
	return strings.HasSuffix(normalized, "_token") || strings.Contains(normalized, "_token_") || strings.Contains(normalized, "cookie")
}

// isPhoneRawKey mirrors _is_phone_raw_key.
func isPhoneRawKey(key string) bool {
	normalized := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), "-", "_")
	var compactBuilder strings.Builder
	for _, r := range normalized {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			compactBuilder.WriteRune(r)
		}
	}
	compact := compactBuilder.String()
	switch compact {
	case "phonebound", "hasphone", "phoneverified", "mobileverified", "msisdnverified", "telverified":
		return false
	}
	if strings.Contains(compact, "phone") {
		return true
	}
	switch compact {
	case "mobile", "mobilenumber", "mobileno", "msisdn", "tel", "telephone", "telephonenumber":
		return true
	}
	for _, part := range strings.Split(normalized, "_") {
		switch part {
		case "mobile", "msisdn", "tel", "telephone":
			return true
		}
	}
	return false
}

// sanitizePhoneData mirrors _sanitize_phone_data(value, key=key).
func sanitizePhoneData(value any, key string) any {
	phoneContext := isPhoneRawKey(key)
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for childKey, childValue := range v {
			childKeyText := pyString(childKey)
			if isSensitiveRawKey(childKeyText) {
				continue
			}
			childContext := childKeyText
			if phoneContext && !isPhoneRawKey(childKeyText) {
				childContext = key
			}
			out[childKeyText] = sanitizePhoneData(childValue, childContext)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizePhoneData(item, key)
		}
		return out
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizePhoneData(item, key)
		}
		return out
	}
	if phoneContext {
		if _, isBool := value.(bool); !isBool {
			return maskPhone(value)
		}
	}
	return value
}

func decodeJWTPayload(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return map[string]any{}
	}
	payload := parts[1]
	payload = strings.TrimRight(payload, "=")
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		// fall back to standard URL encoding with padding
		padded := parts[1]
		if m := len(padded) % 4; m != 0 {
			padded += strings.Repeat("=", 4-m)
		}
		decoded, err = base64.URLEncoding.DecodeString(padded)
		if err != nil {
			return map[string]any{}
		}
	}
	dec := json.NewDecoder(strings.NewReader(string(decoded)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return map[string]any{}
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func jwtInt(payload map[string]any, key string) (int64, bool) {
	v, ok := payload[key]
	if !ok || v == nil {
		return 0, false
	}
	switch value := v.(type) {
	case json.Number:
		if strings.ContainsAny(string(value), ".eE") {
			return 0, false
		}
		n, err := value.Int64()
		if err != nil {
			return 0, false
		}
		return n, true
	case int64:
		return value, true
	case int:
		return int64(value), true
	case float64:
		if math.Trunc(value) == value {
			return int64(value), true
		}
		return 0, false
	}
	return 0, false
}

func compactJSON(v any) string {
	return core.DumpJSON(v)
}

// maskSecret mirrors _preview_secret in account_graph (6+...+4, <=10 => "***").
func previewSecret(v any) string {
	s := text(v)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= 10 {
		return "***"
	}
	if len(runes) <= 4 {
		return "***"
	}
	return string(runes[:6]) + "..." + string(runes[len(runes)-4:])
}
