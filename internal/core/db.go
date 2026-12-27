package core

import (
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

var (
	dbOnce sync.Once
	dbConn *sql.DB
	dbErr  error
)

// ProjectRoot returns the application root directory (where go.mod / data live).
func ProjectRoot() string {
	if v := strings.TrimSpace(os.Getenv("APP_ROOT")); v != "" {
		return v
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	exe, _ := os.Executable()
	return filepath.Dir(exe)
}

func defaultDatabasePath() string {
	return filepath.Join(ProjectRoot(), "account_manager.db")
}

// DatabasePath resolves ACCOUNT_MANAGER_DATABASE_URL / ACCOUNT_MANAGER_DATABASE into a sqlite file path.
func DatabasePath() string {
	raw := strings.TrimSpace(os.Getenv("ACCOUNT_MANAGER_DATABASE_URL"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("ACCOUNT_MANAGER_DATABASE"))
	}
	if raw == "" {
		return defaultDatabasePath()
	}
	if strings.HasPrefix(raw, "sqlite:///") {
		p := strings.TrimPrefix(raw, "sqlite:///")
		if strings.HasPrefix(p, "/") && len(p) > 3 && p[2] != ':' {
			// absolute posix path sqlite:////abs/path => /abs/path
			p = p
		}
		if strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") {
			return p
		}
		return p
	}
	return raw
}

// DB returns the singleton sqlite connection, initializing schema on first use.
func DB() *sql.DB {
	dbOnce.Do(func() {
		path := DatabasePath()
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			_ = os.MkdirAll(dir, 0o755)
		}
		dsn := path
		if strings.Contains(path, "?") {
			dsn += "&_pragma=foreign_keys(1)&_pragma=busy_timeout(15000)"
		} else {
			dsn += "?_pragma=foreign_keys(1)&_pragma=busy_timeout(15000)"
		}
		conn, err := sql.Open("sqlite", dsn)
		if err != nil {
			dbErr = err
			return
		}
		conn.SetMaxOpenConns(8)
		conn.SetMaxIdleConns(4)
		if err := conn.Ping(); err != nil {
			dbErr = err
			return
		}
		if err := applySchema(conn); err != nil {
			dbErr = err
			return
		}
		dbConn = conn
	})
	if dbErr != nil {
		panic(fmt.Sprintf("database init failed: %v", dbErr))
	}
	return dbConn
}

// CloseDB closes the sqlite handle if opened.
func CloseDB() {
	if dbConn != nil {
		_ = dbConn.Close()
		dbConn = nil
	}
}

func applySchema(conn *sql.DB) error {
	// make all statements idempotent
	ddl := schemaSQL
	ddl = strings.ReplaceAll(ddl, "CREATE TABLE ", "CREATE TABLE IF NOT EXISTS ")
	ddl = strings.ReplaceAll(ddl, "CREATE UNIQUE INDEX ", "CREATE UNIQUE INDEX IF NOT EXISTS ")
	ddl = strings.ReplaceAll(ddl, "CREATE INDEX ", "CREATE INDEX IF NOT EXISTS ")
	if _, err := conn.Exec(ddl); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	// column migrations for older databases
	cols := []struct{ table, col, typ string }{
		{"provider_definitions", "category", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "scanner_driver", "TEXT DEFAULT 'customer_api'"},
		{"account_status", "invalid_check_count", "INTEGER DEFAULT 0"},
		{"kakao_pipelines", "supplier_processing_started_at", "DATETIME"},
		{"kakao_pipelines", "supplier_deadline_at", "DATETIME"},
		{"kakao_pipelines", "scanner_submit_attempts", "INTEGER DEFAULT 0"},
		{"kakao_pipelines", "scanner_compensation_attempted", "BOOLEAN DEFAULT 0"},
		{"kakao_pipelines", "scanner_poll_failures", "INTEGER DEFAULT 0"},
		{"kakao_pipelines", "scanner_recovery_reason", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "scanner_recovery_check_count", "INTEGER DEFAULT 0"},
		{"kakao_pipelines", "scanner_recovery_started_at", "DATETIME"},
		{"kakao_pipelines", "scanner_recovery_next_check_at", "DATETIME"},
		{"kakao_pipelines", "scanner_recovery_deadline_at", "DATETIME"},
		{"kakao_pipelines", "scanner_processing_started_at", "DATETIME"},
		{"kakao_pipelines", "scanner_deadline_at", "DATETIME"},
		{"kakao_pipelines", "completion_source", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "plus_check_count", "INTEGER DEFAULT 0"},
		{"kakao_pipelines", "plus_check_started_at", "DATETIME"},
		{"kakao_pipelines", "plus_next_check_at", "DATETIME"},
		{"kakao_pipelines", "plus_check_deadline_at", "DATETIME"},
		{"kakao_pipelines", "plus_check_paused_at", "DATETIME"},
		{"kakao_pipelines", "codex_post_action_armed", "BOOLEAN DEFAULT 0"},
		{"kakao_pipelines", "codex_task_id", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "codex_attempt_count", "INTEGER DEFAULT 0"},
		{"kakao_pipelines", "codex_interrupted_retry_count", "INTEGER DEFAULT 0"},
		{"kakao_pipelines", "codex_skipped_at", "DATETIME"},
		{"kakao_pipelines", "codex_enqueue_error", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "codex_push_task_id", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "codex_push_attempt_count", "INTEGER DEFAULT 0"},
		{"kakao_pipelines", "codex_push_skip_reason", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "codex_push_enqueue_error", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "codex_post_action_done_at", "DATETIME"},
		{"kakao_pipelines", "archived_at", "DATETIME"},
		{"kakao_pipelines", "archive_reason", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "archive_disposition", "TEXT DEFAULT ''"},
		{"kakao_pipelines", "purged_at", "DATETIME"},
		{"workflow_runs", "batch_id", "TEXT DEFAULT ''"},
		{"workflow_runs", "batch_item_index", "INTEGER DEFAULT 0"},
		{"workflow_runs", "metadata_json", "TEXT DEFAULT '{}'"},
	}
	for _, m := range cols {
		_ = EnsureColumn(conn, m.table, m.col, m.typ)
	}
	return nil
}

// EnsureColumn adds a column to an existing table when missing.
func EnsureColumn(conn *sql.DB, table, column, colType string) error {
	rows, err := conn.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			found = true
		}
	}
	if found {
		return nil
	}
	_, err = conn.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, colType))
	return err
}

// NowDB returns current UTC time formatted the way SQLAlchemy stores sqlite datetimes.
func NowDB() string {
	return time.Now().UTC().Format("2006-01-02 15:04:05.999999")
}

// NowISO returns RFC3339 UTC with Z.
func NowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.999999Z07:00")
}
