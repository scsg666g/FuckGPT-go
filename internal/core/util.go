package core

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Truthy mirrors python truthy parsing used across the project.
func Truthy(v any) bool {
	switch value := v.(type) {
	case bool:
		return value
	case int:
		return value != 0
	case int64:
		return value != 0
	case float64:
		return value != 0
	case nil:
		return false
	}
	s := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
	switch s {
	case "1", "true", "yes", "on", "是", "开启", "启用":
		return true
	}
	return false
}

// ToInt converts common values to int with fallback.
func ToInt(v any, def int) int {
	switch value := v.(type) {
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
	case bool:
		if value {
			return 1
		}
		return 0
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return def
		}
		if n, err := strconv.Atoi(s); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f)
		}
	}
	return def
}

// ToInt64 converts common values to int64.
func ToInt64(v any, def int64) int64 {
	switch value := v.(type) {
	case int64:
		return value
	case int:
		return int64(value)
	case float64:
		return int64(value)
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return def
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int64(f)
		}
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return n
		}
	}
	return def
}

// ToFloat converts common values to float64.
func ToFloat(v any, def float64) float64 {
	switch value := v.(type) {
	case float64:
		return value
	case float32:
		return float64(value)
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return def
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
	}
	return def
}

// Str returns fmt.Sprint of a possibly-nil sql value.
func Str(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	case []byte:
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
			return strconv.FormatFloat(value.Float64, 'f', -1, 64)
		}
		return ""
	case bool:
		if value {
			return "1"
		}
		return "0"
	case float64:
		if value == math.Trunc(value) {
			return strconv.FormatInt(int64(value), 10)
		}
		return strconv.FormatFloat(value, 'f', -1, 64)
	case int:
		return strconv.Itoa(value)
	case int64:
		return strconv.FormatInt(value, 10)
	}
	return fmt.Sprint(v)
}

// NullableStr returns empty string for null sql values.
func NullableStr(v any) string { return Str(v) }

// ParseJSONObject parses a JSON string into a map (returns {} on failure).
func ParseJSONObject(raw string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return out
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return out
}

// ParseJSONAny parses JSON into any value; returns fallback on error.
func ParseJSONAny(raw string, fallback any) any {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return fallback
	}
	return v
}

// ParseJSONList parses a JSON string into a list (returns [] on failure).
func ParseJSONList(raw string) []any {
	if strings.TrimSpace(raw) == "" {
		return []any{}
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return []any{}
	}
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}

// DumpJSON marshals compactly with utf-8 preserved.
func DumpJSON(v any) string {
	if v == nil {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// DumpJSONList marshals a list (null becomes []).
func DumpJSONList(v any) string {
	if v == nil {
		return "[]"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// RandomID returns prefix + hex random string.
func RandomID(prefix string, nbytes int) string {
	if nbytes <= 0 {
		nbytes = 8
	}
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		return prefix + fmt.Sprintf("%d", len(prefix))
	}
	return prefix + hex.EncodeToString(b)
}

// MapGet fetches dotted path from nested map/slices.
func MapGet(root any, path string, def any) any {
	if path == "" {
		return root
	}
	cur := root
	for _, part := range strings.Split(path, ".") {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[part]
			if !ok {
				return def
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(node) {
				return def
			}
			cur = node[idx]
		default:
			return def
		}
	}
	if cur == nil {
		return def
	}
	return cur
}

// AsStringMap converts a JSON object into map[string]string.
func AsStringMap(v any) map[string]string {
	out := map[string]string{}
	if m, ok := v.(map[string]any); ok {
		for k, val := range m {
			if val == nil {
				out[k] = ""
			} else {
				out[k] = Str(val)
			}
		}
	}
	return out
}

// AsAnyMap converts unknown JSON object to map[string]any.
func AsAnyMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// AsAnyList converts unknown JSON value to []any.
func AsAnyList(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}

// SplitCSV splits by comma, trimming whitespace and dropping empties.
func SplitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// FirstNonEmpty returns first non-empty trimmed string.
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// BoundedInt clamps an int.
func BoundedInt(v, min, max, def int) int {
	if v < min {
		if v == 0 {
			return clamp(def, min, max)
		}
		return min
	}
	if v > max {
		return max
	}
	return v
}

func clamp(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// ScanRow loads one row of query into map[string]any keyed by column name.
func ScanRow(rows *sql.Rows) (map[string]any, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	out := make(map[string]any, len(cols))
	for i, c := range cols {
		v := vals[i]
		switch b := v.(type) {
		case []byte:
			out[c] = string(b)
		default:
			out[c] = v
		}
	}
	return out, nil
}

// ScanAll loads all rows into maps.
func ScanAll(rows *sql.Rows) ([]map[string]any, error) {
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		row, err := ScanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// QueryAll runs a select and returns maps.
func QueryAll(query string, args ...any) ([]map[string]any, error) {
	rows, err := DB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	return ScanAll(rows)
}

// QueryOne runs a select and returns the first row map or nil.
func QueryOne(query string, args ...any) (map[string]any, error) {
	rows, err := DB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	row, err := ScanRow(rows)
	if err != nil {
		return nil, err
	}
	return row, nil
}

// ToBool converts sqlite boolish values to bool.
func ToBool(v any) bool {
	switch value := v.(type) {
	case bool:
		return value
	case int:
		return value != 0
	case int64:
		return value != 0
	case float64:
		return value != 0
	}
	return Truthy(v)
}
