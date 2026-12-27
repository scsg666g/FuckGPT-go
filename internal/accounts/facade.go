// Package accounts owns local account persistence, the account graph and exports.
// FACADE CONTRACT: exported functions below are consumed by tasks, platforms,
// workflows and kakaopipe.
package accounts

import (
	"database/sql"
	"fmt"
	"strings"

	"fuckgpt-go/internal/core"
)

// Account is a minimal raw account row.
type Account struct {
	ID        int
	Platform  string
	Email     string
	Password  string
	UserID    string
	CreatedAt any
	UpdatedAt any
}

// Get returns the serialized account dict identical to GET /api/accounts/{id}, or nil.
func Get(accountID int) map[string]any {
	record := GetRecord(accountID)
	if record == nil {
		return nil
	}
	return SerializeRecord(record)
}

// Raw returns the minimal raw account row or nil.
func Raw(accountID int) *Account {
	row, err := core.QueryOne("SELECT id, platform, email, password, user_id, created_at, updated_at FROM accounts WHERE id=?", accountID)
	if err != nil || row == nil {
		return nil
	}
	return &Account{
		ID: core.ToInt(row["id"], 0), Platform: core.Str(row["platform"]), Email: core.Str(row["email"]),
		Password: core.Str(row["password"]), UserID: core.Str(row["user_id"]),
		CreatedAt: row["created_at"], UpdatedAt: row["updated_at"],
	}
}

// SaveAccount upserts an account by (platform,email), syncs the account graph from
// extra and returns the account id.
func SaveAccount(platform, email, password, userID string, extra map[string]any) (int, error) {
	tx, err := core.DB().Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := SaveAccountTx(tx, platform, email, password, userID, extra)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// SaveAccountTx is SaveAccount inside a caller-owned transaction.
func SaveAccountTx(tx *sql.Tx, platform, email, password, userID string, extra map[string]any) (int, error) {
	now := nowDB()
	if extra == nil {
		extra = map[string]any{}
	}
	var id int
	row := queryOneRow(tx, "SELECT id FROM accounts WHERE platform=? AND email=? LIMIT 1", platform, email)
	if row != nil {
		id = intOrZero(row["id"])
		if _, err := tx.Exec("UPDATE accounts SET password=?, user_id=?, updated_at=? WHERE id=?", password, userID, now, id); err != nil {
			return 0, err
		}
	} else {
		res, err := tx.Exec("INSERT INTO accounts(platform, email, password, user_id, created_at, updated_at) VALUES(?,?,?,?,?,?)",
			platform, email, password, userID, now, now)
		if err != nil {
			return 0, err
		}
		newID, _ := res.LastInsertId()
		id = int(newID)
	}
	token := text(extra["token"])
	statusValue := firstText(extra["lifecycle_status"], extra["status"])
	region := text(extra["region"])
	trialEnd := core.ToInt(extra["trial_end_time"], 0)
	syncPlatformAccountGraphTx(tx, id, platform, extra, token, region, statusValue, trialEnd)
	return id, nil
}

// PlatformAccount returns id/platform/email/password/user_id/extra for platform operations.
func PlatformAccount(accountID int) map[string]any {
	return BuildPlatformAccount(accountID)
}

// ListAccountIDs lists account ids for a platform (empty platform = all).
func ListAccountIDs(platform string, limit int) []int {
	q := "SELECT id FROM accounts"
	args := []any{}
	if platform != "" {
		q += " WHERE platform=?"
		args = append(args, platform)
	}
	q += " ORDER BY id"
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	rows := queryRows(core.DB(), q, args...)
	out := make([]int, 0, len(rows))
	for _, r := range rows {
		out = append(out, intOrZero(r["id"]))
	}
	return out
}

// RecordCheckResult persists a normalized check result for a platform account.
func RecordCheckResult(accountID int, platform string, result map[string]any) error {
	if result == nil {
		result = map[string]any{}
	}
	valid := pyTruthy(result["valid"])
	overview := map[string]any{}
	for k, v := range result {
		overview[k] = v
	}
	if nested, ok := result["overview"].(map[string]any); ok {
		for k, v := range nested {
			overview[k] = v
		}
	}
	delete(overview, "overview")
	delete(overview, "_error")
	trackInvalid := pyTruthy(result["track_invalid_attempt"]) || pyTruthy(result["_track_invalid_attempt"])
	recovered := firstText(result["_recovered_access_token"], result["recovered_access_token"])
	return ApplyCheckResult(accountID, platform, valid, overview, trackInvalid, recovered)
}

// BuildPlatformAccount returns merged account data consumed by platforms.CheckValid /
// platforms.ExecuteAction: {"id","platform","email","password","user_id","extra"} plus
// region/token/status/trial_end_time mirroring core.platform_accounts.build_platform_account.
func BuildPlatformAccount(accountID int) map[string]any {
	db := core.DB()
	row := queryOneRow(db, "SELECT * FROM accounts WHERE id=?", accountID)
	if row == nil {
		return nil
	}
	platform := text(row["platform"])
	graph := loadAccountGraphs(db, []int{accountID}, false)[accountID]
	if graph == nil {
		graph = map[string]any{}
	}
	overview := safeDict(graph["overview"])
	status := text(overview["lifecycle_status"])
	if status == "" {
		status = "registered"
	}
	switch status {
	case "registered", "trial", "subscribed", "expired", "invalid", "deactivated":
	default:
		status = "registered"
	}
	extra := buildPlatformExtra(graph)
	return map[string]any{
		"id":             accountID,
		"platform":       platform,
		"email":          text(row["email"]),
		"password":       text(row["password"]),
		"user_id":        text(row["user_id"]),
		"region":         text(overview["region"]),
		"token":          resolvePrimaryToken(platform, graph),
		"status":         status,
		"trial_end_time": intOrZero(overview["trial_end_time"]),
		"extra":          extra,
	}
}

// LoadAccountViews returns serialized account dicts for the given ids (used by tasks/API).
func LoadAccountViews(accountIDs []int) map[int]map[string]any {
	out := map[int]map[string]any{}
	if len(accountIDs) == 0 {
		return out
	}
	db := core.DB()
	seen := map[int]bool{}
	ids := []int{}
	for _, id := range accountIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out
	}
	models := queryRows(db, "SELECT * FROM accounts WHERE id IN ("+placeholders(len(ids))+")", intArgs(ids)...)
	records := loadRecords(db, models, false)
	for _, record := range records {
		out[record.ID] = SerializeRecord(record)
	}
	return out
}

// ApplyCheckResult persists a platform validity check result for an account.
// valid/overview mirror the plugin check overview (checked_at, last_error, profile,
// failure_code, chatgpt_usage, subscription_status, validity_status, ...).
// recoveredAccessToken (optional) replaces the stored access_token.
func ApplyCheckResult(accountID int, platform string, valid bool, overview map[string]any, trackInvalid bool, recoveredAccessToken string) error {
	tx, err := core.DB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row := queryOneRow(tx, "SELECT id, platform FROM accounts WHERE id=?", accountID)
	if row == nil {
		return fmt.Errorf("账号不存在")
	}
	if platform == "" {
		platform = text(row["platform"])
	}
	now := nowDB()
	if _, err := tx.Exec("UPDATE accounts SET updated_at=? WHERE id=?", now, accountID); err != nil {
		return err
	}
	currentGraph := loadAccountGraphs(tx, []int{accountID}, false)[accountID]
	if currentGraph == nil {
		currentGraph = map[string]any{}
	}
	summaryUpdates := map[string]any{
		"checked_at":             nowISO(),
		"valid":                  valid,
		"_track_invalid_attempt": trackInvalid,
	}
	for k, v := range overview {
		if k == "_recovered_access_token" || k == "_error" {
			continue
		}
		summaryUpdates[k] = v
	}
	failureCode := text(summaryUpdates["failure_code"])
	if failureCode == "token_revoked" || failureCode == "credential_invalid" {
		summaryUpdates["_track_invalid_attempt"] = false
	}
	var credentialUpdates map[string]any
	if strings.TrimSpace(recoveredAccessToken) != "" {
		credentialUpdates = map[string]any{"access_token": strings.TrimSpace(recoveredAccessToken)}
	}
	patch := graphPatch{
		HasSummaryUpdates: true,
		SummaryUpdates:    summaryUpdates,
	}
	if valid {
		mergedGraph := map[string]any{}
		for k, v := range currentGraph {
			mergedGraph[k] = v
		}
		mergedOverview := safeDict(currentGraph["overview"])
		for k, v := range summaryUpdates {
			mergedOverview[k] = v
		}
		mergedGraph["overview"] = mergedOverview
		lifecycle := recoverLifecycleStatusForValidAccount(mergedGraph)
		patch.HasLifecycleStatus = true
		patch.LifecycleStatus = lifecycle
	}
	if credentialUpdates != nil {
		patch.HasCredentialUpdates = true
		patch.CredentialUpdates = credentialUpdates
		patch.ReplaceCredentialKeys = []string{"access_token", "accessToken"}
	}
	if err := patchAccountGraphTx(tx, accountID, platform, patch); err != nil {
		return err
	}
	return tx.Commit()
}

// ApplyActionResult persists a platform action result (mirrors
// infrastructure.platform_runtime._persist_action_result / persist_action_failure).
func ApplyActionResult(accountID int, platform, actionID string, result map[string]any) error {
	return applyActionResultInternal(accountID, platform, actionID, result)
}

// PersistActionFailure mirrors infrastructure.platform_runtime.persist_action_failure.
func PersistActionFailure(platform string, accountID int, actionID, errMsg string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	return applyActionResultInternal(accountID, platform, actionID, map[string]any{
		"ok": false, "error": errMsg, "data": data,
	})
}
