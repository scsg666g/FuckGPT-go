package core

import (
	"database/sql"
	"strings"
	"time"
)

var timeLayouts = []string{
	"2006-01-02 15:04:05.999999-07:00",
	"2006-01-02 15:04:05.999999",
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05Z07:00",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05-07:00",
	"2006-01-02 15:04:05",
	"2006-01-02",
	time.RFC3339Nano,
	time.RFC3339,
}

// ParseTime parses sqlite/python iso datetimes into UTC time.
func ParseTime(value string) (time.Time, bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return time.Time{}, false
	}
	v = strings.Replace(v, "Z", "+00:00", 1)
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC(), true
		}
	}
	// tolerate fractional seconds of variable length by trimming
	if idx := strings.IndexByte(v, '.'); idx > 0 {
		rest := v[idx+1:]
		trimmed := v[:idx]
		j := 0
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
		}
		if j > 0 {
			return ParseTime(trimmed + rest[j:])
		}
	}
	return time.Time{}, false
}

// SerializeTime converts a db value to ISO8601 Z string (or nil when null/empty).
func SerializeTime(v any) any {
	switch value := v.(type) {
	case nil:
		return nil
	case time.Time:
		return value.UTC().Format("2006-01-02T15:04:05.999999Z07:00")
	case string:
		if strings.TrimSpace(value) == "" {
			return nil
		}
		if t, ok := ParseTime(value); ok {
			return t.UTC().Format("2006-01-02T15:04:05.999999Z07:00")
		}
		return value
	case []byte:
		return SerializeTime(string(value))
	case sql.NullString:
		if !value.Valid {
			return nil
		}
		return SerializeTime(value.String)
	case sql.NullTime:
		if !value.Valid {
			return nil
		}
		return SerializeTime(value.Time)
	}
	return nil
}

// EnsureTime parses a value into UTC time (zero when invalid).
func EnsureTime(v any) time.Time {
	switch value := v.(type) {
	case time.Time:
		return value.UTC()
	case string:
		if t, ok := ParseTime(value); ok {
			return t
		}
	case []byte:
		if t, ok := ParseTime(string(value)); ok {
			return t
		}
	case sql.NullString:
		if value.Valid {
			return EnsureTime(value.String)
		}
	case sql.NullTime:
		if value.Valid {
			return value.Time.UTC()
		}
	}
	return time.Time{}
}

// FormatDBTime formats a time in SQLAlchemy sqlite storage format.
func FormatDBTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05.999999")
}
