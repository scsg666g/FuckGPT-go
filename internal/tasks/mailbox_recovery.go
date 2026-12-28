package tasks

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/mailboxes"
	"fuckgpt-go/internal/platforms"
	"fuckgpt-go/internal/providers"
)

func utcNowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func anyFloat(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return f
		}
	case string:
		return core.ToFloat(strings.TrimSpace(v), 0)
	}
	return 0
}

func anyInt(value any, def int) int {
	switch v := value.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
		if f, err := v.Float64(); err == nil {
			return int(f)
		}
	}
	return core.ToInt(value, def)
}

func generateRecoveryPassword() string {
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	chars := make([]byte, 0, 16)
	for range 12 {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		if err != nil {
			chars = append(chars, 'x')
			continue
		}
		chars = append(chars, letters[n.Int64()])
	}
	chars = append(chars, 'A', 'a', '2', '#')
	// Fisher-Yates shuffle using crypto randomness
	for i := len(chars) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			break
		}
		j := int(n.Int64())
		chars[i], chars[j] = chars[j], chars[i]
	}
	return string(chars)
}

func mailboxResourceJSON(resource map[string]any) map[string]any {
	metadata := core.ParseJSONObject(core.Str(resource["metadata_json"]))
	reviewCategory := core.Str(metadata["review_category"])
	recoverable := false
	if v, ok := metadata["recoverable"]; ok {
		recoverable = pythonTruthy(v)
	}
	lastFailure := core.Str(metadata["last_failure_reason"])
	if lastFailure == "" {
		lastFailure = core.Str(metadata["review_reason"])
	}
	return map[string]any{
		"resource_id":         anyInt(resource["id"], 0),
		"email":               core.Str(resource["address"]),
		"provider_name":       core.Str(resource["provider_name"]),
		"status":              core.Str(resource["status"]),
		"review_category":     reviewCategory,
		"failure_code":        core.Str(metadata["failure_code"]),
		"failure_stage":       core.Str(metadata["failure_stage"]),
		"recoverable":         recoverable,
		"recover_action":      core.Str(metadata["recover_action"]),
		"recovery_attempts":   anyInt(metadata["recovery_attempts"], 0),
		"recovery_next_at":    anyFloat(metadata["recovery_next_at"]),
		"recovery_last_error": core.Str(metadata["recovery_last_error"]),
		"recovery_exhausted":  pythonTruthy(metadata["recovery_exhausted"]),
		"last_failure_reason": lastFailure,
	}
}

func resourceIsRecoverable(item map[string]any) bool {
	// Only failures that actually created a login account are eligible for the
	// password-reset/login recovery schemes. Retryable registration failures
	// (e.g. registration_disallowed) have no account to log into and are
	// requeued to the mailbox pool instead.
	action := strings.ToLower(strings.TrimSpace(core.Str(item["recover_action"])))
	return core.Str(item["review_category"]) == "consumed_login" || action == "login"
}

// ReclaimOrphanedAllocations releases mailbox resources whose active
// allocation points at a task that no longer exists or already ended in a
// failed/cancelled state. Such stuck allocations otherwise permanently hide
// fresh mailbox addresses from the pool.
func ReclaimOrphanedAllocations() []string {
	rows, err := core.QueryAll(`SELECT a.id AS allocation_id, a.resource_id, a.task_id, r.resource_identifier
		FROM mailbox_allocations a JOIN mailbox_resources r ON r.id = a.resource_id
		WHERE a.status=? AND r.status=?`, mailboxes.AllocationActive, mailboxes.ResourceAllocated)
	if err != nil || len(rows) == 0 {
		return nil
	}
	reclaimed := []string{}
	for _, row := range rows {
		taskID := strings.TrimSpace(core.Str(row["task_id"]))
		orphan := false
		if taskID == "" {
			orphan = true
		} else {
			task, terr := core.QueryOne(`SELECT status FROM tasks WHERE id=?`, taskID)
			if terr != nil || task == nil {
				orphan = true
			} else if status := core.Str(task["status"]); TerminalTaskStatuses[status] && status != StatusSucceeded {
				orphan = true
			}
		}
		if !orphan {
			continue
		}
		rid := core.ToInt(row["resource_id"], 0)
		if rid <= 0 {
			continue
		}
		if err := mailboxes.ReleaseResource(rid, "清理孤儿邮箱占用"); err == nil {
			email := strings.ToLower(strings.TrimSpace(core.Str(row["resource_identifier"])))
			if email != "" {
				reclaimed = append(reclaimed, email)
			}
		}
	}
	return reclaimed
}

// NormalizeRetryablePendingReviews requeues pending_review resources that are
// not login-recoverable (recover_action=retry/manual, e.g. registration_disallowed).
// Such addresses never had a ChatGPT account created, so previously the
// recovery worker wrongly tried password reset/login on them and then marked
// them exhausted. They are returned to available with a cooldown instead.
func NormalizeRetryablePendingReviews() []string {
	rows, err := core.QueryAll(`SELECT id, resource_identifier, metadata_json FROM mailbox_resources WHERE status=?`, mailboxes.ResourcePendingReview)
	if err != nil || len(rows) == 0 {
		return nil
	}
	now := time.Now().UTC()
	normalized := []string{}
	clearKeys := []string{
		"review_category", "failure_code", "failure_stage", "mailbox_consumed",
		"recoverable", "recover_action", "review_reason", "reviewed_at", "archived_reason",
		"recovery_attempts", "recovery_next_at", "recovery_last_error", "recovery_last_at", "recovery_exhausted",
	}
	for _, row := range rows {
		id := core.ToInt(row["id"], 0)
		metadata := core.ParseJSONObject(core.Str(row["metadata_json"]))
		item := map[string]any{
			"review_category": core.Str(metadata["review_category"]),
			"recover_action":  core.Str(metadata["recover_action"]),
		}
		if id <= 0 || resourceIsRecoverable(item) {
			continue
		}
		reasonLower := strings.ToLower(core.Str(metadata["last_failure_reason"]))
		cooldown := mailboxes.RegistrationDisallowedCooldownSeconds
		if !strings.Contains(reasonLower, "registration_disallowed") {
			cooldown = 120
		}
		for _, key := range clearKeys {
			delete(metadata, key)
		}
		metadata["cooldown_until"] = now.Add(time.Duration(cooldown) * time.Second).Format(time.RFC3339)
		metadata["requeued_from_pending_review_at"] = now.Format(time.RFC3339)
		if _, err := core.DB().Exec(`UPDATE mailbox_resources SET status=?, metadata_json=?, updated_at=? WHERE id=?`,
			mailboxes.ResourceAvailable, core.DumpJSON(metadata), core.NowDB(), id); err == nil {
			email := strings.ToLower(strings.TrimSpace(core.Str(row["resource_identifier"])))
			if email != "" {
				normalized = append(normalized, email)
			}
		}
	}
	return normalized
}

func loadMailboxResource(resourceID int) map[string]any {
	row, err := core.QueryOne(`SELECT id, provider_account_id, provider_name, resource_identifier, address, parent_address,
		status, provider_resource_json, metadata_json, created_at, updated_at FROM mailbox_resources WHERE id=?`, resourceID)
	if err != nil || row == nil {
		return nil
	}
	return row
}

// ListPendingRecoverableResources mirrors services.mailbox_recovery.list_pending_recoverable_resources.
func ListPendingRecoverableResources() []map[string]any {
	rows, err := core.QueryAll(`SELECT id, provider_account_id, provider_name, resource_identifier, address, parent_address,
		status, provider_resource_json, metadata_json, created_at, updated_at
		FROM mailbox_resources WHERE status=? ORDER BY updated_at, id`, mailboxes.ResourcePendingReview)
	if err != nil {
		return []map[string]any{}
	}
	result := []map[string]any{}
	for _, row := range rows {
		item := mailboxResourceJSON(row)
		if resourceIsRecoverable(item) {
			result = append(result, item)
		}
	}
	return result
}

// GetRecoverableResource mirrors get_recoverable_resource.
func GetRecoverableResource(resourceID int) (map[string]any, error) {
	resource := loadMailboxResource(resourceID)
	if resource == nil {
		return nil, fmt.Errorf("邮箱资源不存在: %d", resourceID)
	}
	item := mailboxResourceJSON(resource)
	if core.Str(resource["status"]) != mailboxes.ResourcePendingReview {
		return nil, fmt.Errorf("邮箱状态不是待复核: %s", core.Str(resource["status"]))
	}
	if !resourceIsRecoverable(item) {
		return nil, errors.New("该待复核邮箱不支持登录恢复")
	}
	return item, nil
}

func saveResourceMetadata(resourceID int, metadata map[string]any, status string, touchUpdated bool) {
	now := core.NowDB()
	if status != "" {
		if touchUpdated {
			_, _ = core.DB().Exec("UPDATE mailbox_resources SET metadata_json=?, status=?, updated_at=? WHERE id=?",
				core.DumpJSON(metadata), status, now, resourceID)
		} else {
			_, _ = core.DB().Exec("UPDATE mailbox_resources SET metadata_json=?, status=? WHERE id=?",
				core.DumpJSON(metadata), status, resourceID)
		}
		return
	}
	if touchUpdated {
		_, _ = core.DB().Exec("UPDATE mailbox_resources SET metadata_json=?, updated_at=? WHERE id=?",
			core.DumpJSON(metadata), now, resourceID)
	} else {
		_, _ = core.DB().Exec("UPDATE mailbox_resources SET metadata_json=? WHERE id=?", core.DumpJSON(metadata), resourceID)
	}
}

// RecordRecoveryFailure mirrors record_recovery_failure.
func RecordRecoveryFailure(resourceID int, errText string, maxAttempts int, cooldownSeconds int) (map[string]any, error) {
	resource := loadMailboxResource(resourceID)
	if resource == nil {
		return nil, fmt.Errorf("邮箱资源不存在: %d", resourceID)
	}
	metadata := core.ParseJSONObject(core.Str(resource["metadata_json"]))
	now := float64(time.Now().UnixNano()) / 1e9
	attempts := anyInt(metadata["recovery_attempts"], 0) + 1
	metadata["recovery_attempts"] = attempts
	metadata["recovery_last_at"] = utcNowISO()
	metadata["recovery_last_error"] = truncateRunes(errText, 500)
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	exhausted := attempts >= maxAttempts
	metadata["recovery_exhausted"] = exhausted
	if exhausted {
		metadata["recovery_next_at"] = 0.0
	} else {
		if cooldownSeconds < 0 {
			cooldownSeconds = 0
		}
		metadata["recovery_next_at"] = now + float64(cooldownSeconds)
	}
	saveResourceMetadata(resourceID, metadata, "", true)
	updated := loadMailboxResource(resourceID)
	if updated == nil {
		return mailboxResourceJSON(resource), nil
	}
	return mailboxResourceJSON(updated), nil
}

// ClearRecoveryFailure mirrors clear_recovery_failure.
func ClearRecoveryFailure(resourceID int) {
	resource := loadMailboxResource(resourceID)
	if resource == nil {
		return
	}
	metadata := core.ParseJSONObject(core.Str(resource["metadata_json"]))
	for _, key := range []string{"recovery_attempts", "recovery_next_at", "recovery_last_error", "recovery_last_at", "recovery_exhausted"} {
		delete(metadata, key)
	}
	saveResourceMetadata(resourceID, metadata, "", false)
}

// AllowManualRecovery mirrors allow_manual_recovery.
func AllowManualRecovery(resourceID int) {
	resource := loadMailboxResource(resourceID)
	if resource == nil || core.Str(resource["status"]) != mailboxes.ResourcePendingReview {
		return
	}
	metadata := core.ParseJSONObject(core.Str(resource["metadata_json"]))
	changed := false
	if pythonTruthy(metadata["recovery_exhausted"]) {
		delete(metadata, "recovery_exhausted")
		changed = true
	}
	if anyFloat(metadata["recovery_next_at"]) > 0 {
		metadata["recovery_next_at"] = 0.0
		changed = true
	}
	if !changed {
		return
	}
	saveResourceMetadata(resourceID, metadata, "", true)
}

// DeletePendingRecoveryResource mirrors delete_pending_recovery_resource.
func DeletePendingRecoveryResource(resourceID int) bool {
	resource := loadMailboxResource(resourceID)
	if resource == nil || core.Str(resource["status"]) != mailboxes.ResourcePendingReview {
		return false
	}
	metadata := core.ParseJSONObject(core.Str(resource["metadata_json"]))
	metadata["pending_review_deleted_at"] = utcNowISO()
	metadata["pending_review_deleted_reason"] = "用户从待复核恢复列表删除"
	delete(metadata, "recovery_next_at")
	saveResourceMetadata(resourceID, metadata, mailboxes.ResourceArchived, true)
	return true
}

func bindRecoveredAccount(resourceID, accountID int, email string) error {
	resource := loadMailboxResource(resourceID)
	if resource == nil {
		return fmt.Errorf("邮箱资源不存在: %d", resourceID)
	}
	now := core.NowDB()
	linkByResource, _ := core.QueryOne("SELECT id, resource_id, account_id, archived_at FROM mailbox_account_links WHERE resource_id=?", resourceID)
	linkByAccount, _ := core.QueryOne("SELECT id, resource_id, account_id, archived_at FROM mailbox_account_links WHERE account_id=?", accountID)
	if linkByResource != nil || linkByAccount != nil {
		link := linkByResource
		if link == nil {
			link = linkByAccount
		}
		if anyInt(link["resource_id"], 0) != resourceID || anyInt(link["account_id"], 0) != accountID {
			return errors.New("GPT 账号与该邮箱的一对一绑定关系冲突")
		}
		_, err := core.DB().Exec("UPDATE mailbox_account_links SET archived_at=NULL WHERE id=?", anyInt(link["id"], 0))
		if err != nil {
			return err
		}
	} else {
		allocationID := "recover_" + core.RandomID("", 16)
		_, err := core.DB().Exec(`INSERT INTO mailbox_allocations(id, resource_id, attempt_id, task_id, subtask_id, platform, status, reason, account_id, started_at, finished_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			allocationID, resourceID, fmt.Sprintf("recover:%d:%s", resourceID, allocationID), "pending-review-recovery", "", "chatgpt",
			mailboxes.AllocationSucceeded, "pending_review_login_recovery", accountID, now, now, now)
		if err != nil {
			return err
		}
		_, err = core.DB().Exec(`INSERT INTO mailbox_account_links(resource_id, allocation_id, account_id, account_id_snapshot, account_email, platform, linked_at)
			VALUES(?,?,?,?,?,?,?)`, resourceID, allocationID, accountID, accountID, email, "chatgpt", now)
		if err != nil {
			return err
		}
	}
	metadata := core.ParseJSONObject(core.Str(resource["metadata_json"]))
	for _, key := range []string{
		"failure_count", "cooldown_until", "last_failure_at", "last_failure_reason",
		"review_category", "failure_code", "failure_stage", "mailbox_consumed", "recoverable",
		"recover_action", "review_reason", "reviewed_at", "archived_reason", "recovery_attempts",
		"recovery_next_at", "recovery_last_error", "recovery_last_at", "recovery_exhausted",
	} {
		delete(metadata, key)
	}
	metadata["recovered_at"] = utcNowISO()
	metadata["recovery_source"] = "pending_review_login_recovery"
	saveResourceMetadata(resourceID, metadata, mailboxes.ResourceBound, true)
	return nil
}

func findAccountByPlatformEmail(platform, email string) map[string]any {
	rows, _ := core.QueryAll("SELECT id, platform, email, password, user_id FROM accounts WHERE platform=?", platform)
	for _, row := range rows {
		if strings.EqualFold(strings.TrimSpace(core.Str(row["email"])), strings.TrimSpace(email)) {
			return row
		}
	}
	return nil
}

func saveRecoveredAccount(email, password string, result map[string]any) (int, bool, error) {
	existing := findAccountByPlatformEmail("chatgpt", email)
	existingAccountID := anyInt(existing["id"], 0)
	profile := map[string]any{}
	if p, ok := result["profile"].(map[string]any); ok {
		profile = p
	}
	accountIDValue := core.Str(result["account_id"])
	if accountIDValue == "" {
		accountIDValue = core.Str(profile["id"])
	}
	accessToken := core.Str(result["access_token"])
	if accessToken == "" {
		return 0, false, errors.New("登录成功但未返回 access_token")
	}
	extra := map[string]any{}
	keys := []string{
		"access_token", "refresh_token", "id_token", "session_token", "account_id", "workspace_id",
		"client_id", "totp_secret", "totp_enabled", "mfa_enabled", "totp_setup_status", "totp_setup_error",
		"totp_pending_enrollment", "registration_auth_mode", "checked_at", "last_login_at",
		"last_login_status", "last_login_auth_mode", "last_login_failure_code",
	}
	for _, key := range keys {
		value := result[key]
		if value == nil || core.Str(value) == "" {
			continue
		}
		if key == "totp_pending_enrollment" {
			if m, ok := value.(map[string]any); ok {
				value = core.DumpJSON(m)
			}
		}
		extra[key] = value
	}
	if cookies, ok := result["cookies"]; ok && cookies != nil && core.Str(cookies) != "" {
		switch c := cookies.(type) {
		case map[string]any, []any:
			extra["cookies"] = core.DumpJSON(c)
		default:
			extra["cookies"] = core.Str(cookies)
		}
	}
	extra["profile"] = profile
	remoteEmail := core.Str(profile["email"])
	if strings.TrimSpace(remoteEmail) == "" {
		remoteEmail = email
	}
	extra["remote_email"] = strings.TrimSpace(remoteEmail)
	extra["email"] = email
	extra["account_id"] = accountIDValue
	extra["account_source"] = "pending_review_login_recovery"
	if password != "" {
		extra["password"] = password
	}

	localAccountID := 0
	if existingAccountID > 0 {
		localAccountID = existingAccountID
		nowDB := core.NowDB()
		if password != "" && accountIDValue != "" {
			_, _ = core.DB().Exec("UPDATE accounts SET password=?, user_id=?, updated_at=? WHERE id=?",
				password, accountIDValue, nowDB, existingAccountID)
		} else if password != "" {
			_, _ = core.DB().Exec("UPDATE accounts SET password=?, updated_at=? WHERE id=?",
				password, nowDB, existingAccountID)
		} else if accountIDValue != "" {
			_, _ = core.DB().Exec("UPDATE accounts SET user_id=?, updated_at=? WHERE id=?",
				accountIDValue, nowDB, existingAccountID)
		} else {
			_, _ = core.DB().Exec("UPDATE accounts SET updated_at=? WHERE id=?", nowDB, existingAccountID)
		}
	} else {
		savedID, err := accounts.SaveAccount("chatgpt", email, password, accountIDValue, extra)
		if err != nil {
			return 0, false, err
		}
		localAccountID = savedID
	}

	authMode := core.Str(result["registration_auth_mode"])
	if authMode == "" {
		if core.Str(result["totp_secret"]) != "" {
			authMode = "password_totp"
		} else {
			authMode = "email_otp"
		}
	}
	totpStatus := core.Str(result["totp_setup_status"])
	if totpStatus == "" {
		if core.Str(result["totp_secret"]) != "" {
			totpStatus = "succeeded"
		} else {
			totpStatus = "not_configured"
		}
	}
	now := utcNowISO()
	credentialUpdates := map[string]any{}
	for _, key := range []string{"access_token", "refresh_token", "id_token", "session_token", "account_id", "workspace_id", "cookies", "totp_secret", "totp_pending_enrollment"} {
		if value, ok := extra[key]; ok && value != nil && core.Str(value) != "" {
			credentialUpdates[key] = value
		}
	}
	patch := map[string]any{
		"summary_updates": map[string]any{
			"checked_at":             now,
			"valid":                  true,
			"last_error":             "",
			"profile":                profile,
			"remote_email":           email,
			"registration_auth_mode": authMode,
			"security_raw": map[string]any{
				"last_login_at":           now,
				"last_login_status":       "succeeded",
				"last_login_auth_mode":    authMode,
				"last_login_failure_code": "",
				"totp_setup_status":       totpStatus,
				"totp_setup_error":        truncateRunes(core.Str(result["totp_setup_error"]), 500),
				"recovery_source":         "pending_review_login_recovery",
				"recovered_at":            now,
			},
		},
		"credential_updates": credentialUpdates,
	}
	if err := accounts.PatchAccountGraph(localAccountID, patch); err != nil {
		return 0, false, err
	}
	return localAccountID, totpStatus == "succeeded", nil
}

func makeOTPCallback(mailbox providers.Mailbox, mailboxAccount providers.MailboxAccount, otpTimeout int, label string, logFn func(string)) func() (string, error) {
	var beforeIDs map[string]bool
	if mailbox != nil {
		if ids, err := mailbox.GetCurrentIDs(mailboxAccount); err == nil {
			beforeIDs = ids
		} else {
			beforeIDs = map[string]bool{}
		}
	}
	return func() (string, error) {
		logFn(fmt.Sprintf("等待%s邮箱验证码（最长 %d 秒）...", label, otpTimeout))
		if mailbox == nil {
			return "", fmt.Errorf("未获取到%s邮箱验证码", label)
		}
		code, err := mailbox.WaitForCode(mailboxAccount, "", otpTimeout, beforeIDs, "")
		if err != nil {
			if errors.Is(err, providers.ErrMailboxCodeTimeout) || strings.Contains(strings.ToLower(err.Error()), "timeout") {
				return "", fmt.Errorf("未获取到%s邮箱验证码", label)
			}
			return "", err
		}
		if code == "" {
			return "", fmt.Errorf("未获取到%s邮箱验证码", label)
		}
		logFn(fmt.Sprintf("已获取%s邮箱验证码", label))
		return code, nil
	}
}

func existingTOTPSecret(email string) string {
	existing := findAccountByPlatformEmail("chatgpt", email)
	if existing == nil {
		return ""
	}
	accountID := anyInt(existing["id"], 0)
	if accountID <= 0 {
		return ""
	}
	var value string
	err := core.DB().QueryRow("SELECT value FROM account_auth_credentials WHERE account_id=? AND key='totp_secret' LIMIT 1", accountID).Scan(&value)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

// RecoverPendingMailbox mirrors services.mailbox_recovery.recover_pending_mailbox.
func RecoverPendingMailbox(resourceID int, proxy string, otpTimeout int, enable2FA bool, logFn func(string)) map[string]any {
	if logFn == nil {
		logFn = func(string) {}
	}
	resource, err := GetRecoverableResource(resourceID)
	if err != nil {
		return map[string]any{"ok": false, "resource_id": resourceID, "email": "", "error": truncateRunes(err.Error(), 500)}
	}
	email := strings.TrimSpace(core.Str(resource["email"]))
	provider := strings.TrimSpace(core.Str(resource["provider_name"]))
	if provider == "" {
		provider = "api_mailbox"
	}
	if provider != "api_mailbox" {
		errorText := fmt.Sprintf("待复核登录恢复目前仅支持 api_mailbox，当前 provider=%s", provider)
		logFn(errorText)
		return map[string]any{"ok": false, "resource_id": resourceID, "email": email, "error": errorText}
	}
	logFn(fmt.Sprintf("开始待复核邮箱登录恢复: %s（resource #%d）", email, resourceID))
	steps := []string{}
	store := mailboxes.NewStore()
	mailbox, mailboxAccount, _, resolveErr := store.ResolveMailboxForAddress(fmt.Sprintf("mbr_%d", resourceID), "", nil)
	if resolveErr != nil {
		errorText := "无法初始化邮箱取码: " + truncateRunes(resolveErr.Error(), 300)
		logFn(errorText)
		return map[string]any{"ok": false, "resource_id": resourceID, "email": email, "error": errorText}
	}

	password := generateRecoveryPassword()
	var loginResult map[string]any
	passwordSaved := false
	errorsList := []string{}
	existingTOTP := existingTOTPSecret(email)
	if existingTOTP != "" {
		logFn("检测到本地已有恢复账号，登录时将复用已保存的 TOTP 密钥")
	}
	mfaRequiredNoSecret := false
	timeout := otpTimeout
	if timeout < 30 {
		timeout = 30
	}

	// 方案 A：邮箱 OTP 重置密码 → 用新密码登录
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				errorText := truncateRunes(fmt.Sprint(rec), 300)
				errorsList = append(errorsList, "方案A失败: "+errorText)
				steps = append(steps, "reset_password:"+errorText)
				logFn("方案 A 失败: " + errorText)
			}
		}()
		logFn("恢复方案 A: 尝试邮箱验证码重置密码...")
		otpCb := makeOTPCallback(mailbox, mailboxAccount, timeout, "重置密码", logFn)
		if _, err := platforms.ChatGPTResetPasswordExisting(platforms.ChatGPTPasswordChangeOptions{
			Email: email, NewPassword: password, TOTPSecret: existingTOTP, Proxy: proxy,
			Log: logFn, OTPCallback: otpCb,
		}); err != nil {
			errorText := truncateRunes(err.Error(), 300)
			errorsList = append(errorsList, "方案A失败: "+errorText)
			steps = append(steps, "reset_password:"+errorText)
			logFn("方案 A 失败: " + errorText)
			return
		}
		passwordSaved = true
		steps = append(steps, "reset_password:ok")
		logFn("重置密码成功，正在使用新密码登录并验证...")
		otpCb = makeOTPCallback(mailbox, mailboxAccount, timeout, "登录", logFn)
		res, loginErr := platforms.ChatGPTLoginExisting(platforms.ProtocolLoginOptions{
			Email: email, Password: password, TOTPSecret: existingTOTP, Enable2FA: enable2FA,
			Proxy: proxy, Log: logFn, OTPCallback: otpCb,
		})
		if loginErr != nil {
			errorText := truncateRunes(loginErr.Error(), 300)
			errorsList = append(errorsList, "方案A失败: "+errorText)
			steps = append(steps, "reset_password:"+errorText)
			logFn("方案 A 失败: " + errorText)
			if existingTOTP == "" {
				lowered := strings.ToLower(errorText)
				if strings.Contains(errorText, "缺少 TOTP 密钥") || strings.Contains(lowered, "2fa/mfa") ||
					strings.Contains(lowered, "mfa_challenge") || strings.Contains(lowered, "totp") {
					mfaRequiredNoSecret = true
				}
			}
			return
		}
		loginResult = res
		steps = append(steps, "login_with_new_password:ok")
	}()

	if mfaRequiredNoSecret {
		msg := "检测到账号已开启 2FA/MFA，但本地缺少 TOTP 密钥，跳过后续登录恢复方案"
		errorsList = append(errorsList, msg)
		steps = append(steps, "skip_remaining_mfa_without_secret")
		logFn(msg)
	}
	// 方案 B：邮箱验证码免密登录
	if loginResult == nil && !mfaRequiredNoSecret {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					errorText := truncateRunes(fmt.Sprint(rec), 300)
					errorsList = append(errorsList, "方案B失败: "+errorText)
					steps = append(steps, "passwordless_login:"+errorText)
					logFn("方案 B 失败: " + errorText)
				}
			}()
			logFn("恢复方案 B: 尝试邮箱验证码登录...")
			otpCb := makeOTPCallback(mailbox, mailboxAccount, timeout, "登录", logFn)
			res, loginErr := platforms.ChatGPTLoginExisting(platforms.ProtocolLoginOptions{
				Email: email, Password: "", TOTPSecret: existingTOTP, Enable2FA: enable2FA,
				Proxy: proxy, Log: logFn, OTPCallback: otpCb,
			})
			if loginErr != nil {
				errorText := truncateRunes(loginErr.Error(), 300)
				errorsList = append(errorsList, "方案B失败: "+errorText)
				steps = append(steps, "passwordless_login:"+errorText)
				logFn("方案 B 失败: " + errorText)
				return
			}
			loginResult = res
			steps = append(steps, "passwordless_login:ok")
			logFn("邮箱验证码登录成功")
			if !passwordSaved {
				resetSucceeded := false
				otpReset := makeOTPCallback(mailbox, mailboxAccount, timeout, "重置密码", logFn)
				logFn("登录成功，尝试通过邮箱验证码重置为新密码...")
				if _, err := platforms.ChatGPTResetPasswordExisting(platforms.ChatGPTPasswordChangeOptions{
					Email: email, NewPassword: password, TOTPSecret: existingTOTP, Proxy: proxy,
					Log: logFn, OTPCallback: otpReset,
				}); err != nil {
					errorText := truncateRunes(err.Error(), 240)
					steps = append(steps, "reset_password_after_login:"+errorText)
					logFn("登录成功，但设置新密码失败（账号仍可按本次登录 token 恢复）: " + errorText)
				} else {
					resetSucceeded = true
					passwordSaved = true
					steps = append(steps, "reset_password_after_login:ok")
					logFn("密码已重置为新密码")
				}
				if resetSucceeded {
					finalTOTP := core.Str(loginResult["totp_secret"])
					if finalTOTP == "" {
						finalTOTP = existingTOTP
					}
					finalEnable2FA := enable2FA && finalTOTP == ""
					loginResult = nil
					reloginErrors := []string{}
					logFn("密码重置成功，正在使用新密码重新登录以获取最终有效凭据...")
					otpLogin := makeOTPCallback(mailbox, mailboxAccount, timeout, "登录", logFn)
					if newRes, err := platforms.ChatGPTLoginExisting(platforms.ProtocolLoginOptions{
						Email: email, Password: password, TOTPSecret: finalTOTP, Enable2FA: finalEnable2FA,
						Proxy: proxy, Log: logFn, OTPCallback: otpLogin,
					}); err != nil {
						errText := truncateRunes(err.Error(), 240)
						reloginErrors = append(reloginErrors, errText)
						steps = append(steps, "relogin_after_reset_password:"+errText)
						logFn("新密码登录失败，尝试使用邮箱验证码重新登录获取最终凭据: " + errText)
					} else {
						loginResult = newRes
						steps = append(steps, "relogin_after_reset_password:ok")
					}
					if loginResult == nil {
						otpLogin2 := makeOTPCallback(mailbox, mailboxAccount, timeout, "登录", logFn)
						if newRes, err := platforms.ChatGPTLoginExisting(platforms.ProtocolLoginOptions{
							Email: email, Password: "", TOTPSecret: finalTOTP, Enable2FA: finalEnable2FA,
							Proxy: proxy, Log: logFn, OTPCallback: otpLogin2,
						}); err != nil {
							errText := truncateRunes(err.Error(), 240)
							reloginErrors = append(reloginErrors, errText)
							steps = append(steps, "passwordless_relogin_after_reset_password:"+errText)
							logFn("邮箱验证码重新登录失败: " + errText)
						} else {
							loginResult = newRes
							steps = append(steps, "passwordless_relogin_after_reset_password:ok")
						}
					}
					if loginResult == nil {
						errText := strings.Join(reloginErrors, "；")
						if errText == "" {
							errText = "密码已重置但重新登录未完成"
						}
						errorsList = append(errorsList, "方案B改密后重新登录失败: "+errText)
						logFn("密码重置成功但重新登录失败，不保存已失效旧 token: " + truncateRunes(errText, 300))
					} else {
						if finalTOTP != "" {
							if core.Str(loginResult["totp_secret"]) == "" {
								loginResult["totp_secret"] = finalTOTP
							}
							loginResult["totp_enabled"] = true
							loginResult["mfa_enabled"] = true
							if core.Str(loginResult["totp_setup_status"]) == "" {
								loginResult["totp_setup_status"] = "already_enabled"
							}
						}
						logFn("已使用新密码重新登录并获取最终有效凭据")
					}
				}
			}
		}()
	}

	// 方案 C：post_login_add_password 补设密码后登录
	if loginResult == nil && !passwordSaved && !mfaRequiredNoSecret {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					errorText := truncateRunes(fmt.Sprint(rec), 300)
					errorsList = append(errorsList, "方案C失败: "+errorText)
					steps = append(steps, "add_password:"+errorText)
					logFn("方案 C 失败: " + errorText)
				}
			}()
			logFn("恢复方案 C: 尝试补设密码流程...")
			otpCb := makeOTPCallback(mailbox, mailboxAccount, timeout, "补设密码", logFn)
			if _, err := platforms.ChatGPTAddPasswordExisting(platforms.ChatGPTPasswordChangeOptions{
				Email: email, NewPassword: password, TOTPSecret: existingTOTP, Proxy: proxy,
				Log: logFn, OTPCallback: otpCb,
			}); err != nil {
				errorText := truncateRunes(err.Error(), 300)
				errorsList = append(errorsList, "方案C失败: "+errorText)
				steps = append(steps, "add_password:"+errorText)
				logFn("方案 C 失败: " + errorText)
				return
			}
			passwordSaved = true
			steps = append(steps, "add_password:ok")
			otpLogin := makeOTPCallback(mailbox, mailboxAccount, timeout, "登录", logFn)
			res, loginErr := platforms.ChatGPTLoginExisting(platforms.ProtocolLoginOptions{
				Email: email, Password: password, TOTPSecret: existingTOTP, Enable2FA: enable2FA,
				Proxy: proxy, Log: logFn, OTPCallback: otpLogin,
			})
			if loginErr != nil {
				errorText := truncateRunes(loginErr.Error(), 300)
				errorsList = append(errorsList, "方案C失败: "+errorText)
				steps = append(steps, "add_password:"+errorText)
				logFn("方案 C 失败: " + errorText)
				return
			}
			loginResult = res
			steps = append(steps, "login_after_add_password:ok")
		}()
	}

	if loginResult == nil {
		errorText := strings.Join(errorsList, "；")
		if errorText == "" {
			errorText = "登录恢复失败"
		}
		logFn("恢复失败: " + truncateRunes(errorText, 500))
		return map[string]any{
			"ok": false, "resource_id": resourceID, "email": email,
			"error": truncateRunes(errorText, 500), "steps": steps, "password_saved": passwordSaved,
		}
	}
	if existingTOTP != "" {
		if core.Str(loginResult["totp_secret"]) == "" {
			loginResult["totp_secret"] = existingTOTP
		}
		loginResult["totp_enabled"] = true
		loginResult["mfa_enabled"] = true
		if core.Str(loginResult["totp_setup_status"]) == "" {
			loginResult["totp_setup_status"] = "succeeded"
		}
	}

	savedPassword := ""
	if passwordSaved {
		savedPassword = password
	}
	localAccountID, totpEnabled, saveErr := saveRecoveredAccount(email, savedPassword, loginResult)
	if saveErr != nil {
		errorText := "保存恢复账号失败: " + truncateRunes(saveErr.Error(), 300)
		logFn(errorText)
		return map[string]any{
			"ok": false, "resource_id": resourceID, "email": email, "error": errorText,
			"steps": steps, "password_saved": passwordSaved,
		}
	}
	twoFAText := "未开启"
	if totpEnabled {
		twoFAText = "已开启"
	}
	logFn(fmt.Sprintf("恢复账号已保存: 账号 #%d，2FA=%s", localAccountID, twoFAText))

	if bindErr := bindRecoveredAccount(resourceID, localAccountID, email); bindErr != nil {
		errorText := "账号已保存但绑定邮箱失败: " + truncateRunes(bindErr.Error(), 300)
		logFn(errorText)
		return map[string]any{
			"ok": false, "resource_id": resourceID, "email": email, "account_id": localAccountID,
			"error": errorText, "steps": steps, "password_saved": passwordSaved,
		}
	}
	logFn(fmt.Sprintf("邮箱 %s 已从待复核恢复并绑定账号 #%d", email, localAccountID))
	message := fmt.Sprintf("登录恢复成功，已保存账号 #%d", localAccountID)
	if totpEnabled {
		message += "（含 2FA）"
	}
	return map[string]any{
		"ok": true, "resource_id": resourceID, "email": email, "account_id": localAccountID,
		"password_saved": passwordSaved, "totp_enabled": totpEnabled, "steps": steps, "message": message,
	}
}
