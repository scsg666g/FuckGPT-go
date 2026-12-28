package mailboxes

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"fuckgpt-go/internal/bg"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

// MailboxUnavailableError mirrors core.mailbox_lifecycle.MailboxUnavailableError.
type MailboxUnavailableError struct{ Message string }

func (e *MailboxUnavailableError) Error() string { return e.Message }

// InputError mirrors ValueError/OSError style input errors surfaced by the API.
type InputError struct{ Message string }

func (e *InputError) Error() string { return e.Message }

const (
	resourceAvailable     = ResourceAvailable
	resourceAllocated     = ResourceAllocated
	resourceBound         = ResourceBound
	resourceExpired       = ResourceExpired
	resourceArchived      = ResourceArchived
	resourcePendingReview = ResourcePendingReview

	allocationActive      = AllocationActive
	allocationSucceeded   = AllocationSucceeded
	allocationFailed      = AllocationFailed
	allocationCodeTimeout = AllocationCodeTimeout
	allocationCancelled   = AllocationCancelled
	allocationInterrupted = AllocationInterrupted
)

var terminalAllocationStatuses = map[string]bool{
	allocationCodeTimeout: true,
	allocationSucceeded:   true,
	allocationFailed:      true,
	allocationCancelled:   true,
	allocationInterrupted: true,
}

var failureMetadataKeys = []string{"failure_count", "cooldown_until", "last_failure_at", "last_failure_reason"}
var reviewMetadataKeys = []string{
	"review_category", "failure_code", "failure_stage", "mailbox_consumed",
	"recoverable", "recover_action", "review_reason", "reviewed_at", "archived_reason",
}

const (
	reviewCategoryRetryable = "retryable"
	reviewCategoryConsumed  = "consumed_login"
	reviewCategoryDead      = "dead"
	reviewCategoryManual    = "manual"

	// RegistrationDisallowedCooldownSeconds is the minimum mailbox cooldown
	// after OpenAI rejects account creation (registration_disallowed). The
	// address never got a ChatGPT account, so it must NOT be sent to login
	// recovery; it waits in the pool for a later registration attempt.
	RegistrationDisallowedCooldownSeconds = 600
)

func reviewIsLoginRecoverable(review map[string]any) bool {
	return textValue(review["review_category"]) == reviewCategoryConsumed ||
		textValue(review["recover_action"]) == "login"
}

func init() {
	RegisterHooks(
		allocateImpl,
		succeedImpl,
		releaseImpl,
		interruptActiveImpl,
		archiveAccountMailboxImpl,
		parsePublicResourceIDImpl,
		publicResourceIDImpl,
		allocationIDFromAccountImpl,
	)
	// Wire provider availability hooks without creating an import cycle.
	providers.MailboxIsAvailable = isAvailableImpl
	providers.MailboxUnavailableIdentifiers = unavailableIdentifiersImpl
	providers.MailboxAllocatedIdentifiers = allocatedIdentifiersImpl
	bg.Register(func() error {
		if os.Getenv("PYTEST_CURRENT_TEST") == "" {
			_, _ = migrateLegacyJSONOnceImpl()
		}
		interruptActiveImpl()
		return nil
	}, nil)
}

func nowDBTime() string { return core.NowDB() }

func nowISOZ(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.999999") + "Z"
}

func nowISO() string { return nowISOZ(time.Now().UTC()) }

func uuidHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%0*d", n*2, time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func newUUID() string {
	h := uuidHex(16)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func textValue(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(core.Str(v))
}

func normalizeAddress(v any) string { return strings.ToLower(textValue(v)) }

// AliasGroupKey mirrors mailbox_lifecycle.alias_group_key.
func AliasGroupKey(identifier string) string {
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

func mapFrom(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func copyMap(src map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range src {
		out[k] = v
	}
	return out
}

func parseISODatetime(v any) (time.Time, bool) {
	raw := textValue(v)
	if raw == "" {
		return time.Time{}, false
	}
	return core.ParseTime(raw)
}

func cooldownRemainingSeconds(metadata map[string]any, now time.Time) float64 {
	until, ok := parseISODatetime(metadata["cooldown_until"])
	if !ok {
		return 0
	}
	diff := until.Sub(now).Seconds()
	if diff < 0 {
		return 0
	}
	return diff
}

func containsAnyLower(text string, tokens ...string) bool {
	lower := strings.ToLower(text)
	for _, token := range tokens {
		if strings.Contains(lower, strings.ToLower(token)) {
			return true
		}
	}
	return false
}

func containsAny(text string, tokens ...string) bool {
	for _, token := range tokens {
		if strings.Contains(text, token) {
			return true
		}
	}
	return false
}

// ClassifyFailure mirrors mailbox_lifecycle.classify_failure.
func ClassifyFailure(reason any) map[string]any {
	text := textValue(reason)
	lowered := strings.ToLower(text)
	stage := ""
	switch {
	case strings.Contains(lowered, "registration_disallowed"):
		stage = "create_account"
	case containsAnyLower(lowered, "authorize", "cloudflare", "csrf", "auth_page") || strings.Contains(text, "授权"):
		stage = "authorize"
	case strings.Contains(lowered, "设置 chatgpt 密码") || strings.Contains(lowered, "password") || strings.Contains(lowered, "register"):
		stage = "password"
	case containsAny(text, "验证码", "otp"):
		stage = "otp"
	case containsAny(text, "创建 chatgpt 账号", "创建账号", "create_account", "unsupported_region"):
		stage = "create_account"
	case strings.Contains(lowered, "session"):
		stage = "session"
	case containsAny(text, "撤销", "邮箱不存在", "invalid_access"):
		stage = "mailbox"
	}
	result := func(category, code string, consumed, recoverable bool, action string) map[string]any {
		return map[string]any{
			"review_category":  category,
			"failure_code":     code,
			"failure_stage":    stage,
			"mailbox_consumed": consumed,
			"recoverable":      recoverable,
			"recover_action":   action,
		}
	}
	if containsAnyLower(lowered, "api 邮箱不可用", "invalid_access", "invalid_email") ||
		containsAny(text, "邮箱不存在或已撤销", "已撤销", "邮箱不存在") {
		return result(reviewCategoryDead, "revoked", false, false, "none")
	}
	if strings.Contains(lowered, "account_creation_failed") {
		if strings.Contains(text, "创建 chatgpt 账号失败") {
			stage = "create_account"
		}
		return result(reviewCategoryDead, "domain_blocked", stage == "create_account", false, "none")
	}
	if containsAnyLower(lowered, "获取 chatgpt session 失败", "unable to load site") || strings.Contains(text, "session 未取回") {
		return result(reviewCategoryConsumed, "session_failed", true, true, "login")
	}
	if strings.Contains(lowered, "invalid_auth_step") {
		if strings.Contains(text, "创建") {
			stage = "create_account"
		}
		return result(reviewCategoryConsumed, "invalid_auth_step", true, true, "login")
	}
	if containsAnyLower(lowered, "等待 api 邮箱验证码超时") ||
		containsAny(text, "等待验证码超时", "验证码超时") ||
		strings.Contains(lowered, "code_timeout") {
		return result(reviewCategoryConsumed, "otp_timeout", true, true, "login")
	}
	if strings.Contains(lowered, "wrong_email_otp_code") || strings.Contains(text, "邮箱验证码校验失败") {
		return result(reviewCategoryConsumed, "wrong_otp_code", true, true, "login")
	}
	if strings.Contains(lowered, "unsupported_region") {
		return result(reviewCategoryConsumed, "unsupported_region", true, true, "login")
	}
	if strings.Contains(lowered, "registration_disallowed") {
		return result(reviewCategoryRetryable, "registration_disallowed", false, true, "retry")
	}
	if strings.Contains(text, "授权页") || strings.Contains(lowered, "cloudflare") || strings.Contains(text, "cloudflare") || strings.Contains(lowered, "csrf") {
		code := "authorize_timeout"
		if strings.Contains(lowered, "csrf") {
			code = "csrf_failed"
		} else if strings.Contains(lowered, "auth_page") {
			code = "auth_page_missing"
		}
		stage = "authorize"
		return result(reviewCategoryRetryable, code, false, true, "retry")
	}
	if strings.Contains(lowered, "invalid_state") {
		stage = "authorize"
		return result(reviewCategoryRetryable, "invalid_state", false, true, "retry")
	}
	if containsAny(text, "已用尽", "没有可用邮箱", "未获取到可用邮箱") {
		return result(reviewCategoryManual, "mailbox_pool_unavailable", false, true, "manual")
	}
	return result(reviewCategoryManual, "unknown", false, true, "manual")
}

// MaterialFromAccount mirrors MailboxAllocationLifecycle.material_from_account.
func MaterialFromAccount(mailboxAccount providers.MailboxAccount, provider string) (map[string]any, error) {
	extra := copyMap(mailboxAccount.Extra)
	providerAccount := copyMap(mapFrom(extra["provider_account"]))
	providerResource := copyMap(mapFrom(extra["provider_resource"]))
	credentials := copyMap(mapFrom(providerAccount["credentials"]))
	resourceMetadata := copyMap(mapFrom(providerResource["metadata"]))
	parentMeta := mapFrom(providerAccount["metadata"])

	address := textValue(providerResource["handle"])
	if address == "" {
		address = textValue(resourceMetadata["email"])
	}
	if address == "" {
		address = textValue(mailboxAccount.Email)
	}
	providerName := textValue(providerResource["provider_name"])
	if providerName == "" {
		providerName = textValue(providerAccount["provider_name"])
	}
	if providerName == "" {
		providerName = textValue(provider)
	}
	identifierRaw := providerResource["resource_identifier"]
	if textValue(identifierRaw) == "" {
		identifierRaw = mailboxAccount.AccountID
	}
	resourceIdentifier := normalizeAddress(identifierRaw)
	if resourceIdentifier == "" {
		resourceIdentifier = normalizeAddress(address)
	}
	parentAddress := textValue(credentials["email"])
	if parentAddress == "" {
		parentAddress = textValue(parentMeta["parent_email"])
	}
	if parentAddress == "" {
		parentAddress = textValue(resourceMetadata["parent_email"])
	}
	if parentAddress == "" {
		parentAddress = address
	}
	if providerName == "" || resourceIdentifier == "" || address == "" {
		return nil, &InputError{Message: "邮箱 provider 未返回完整的资源标识、地址和 provider 名称"}
	}
	return map[string]any{
		"provider_name":       providerName,
		"resource_identifier": resourceIdentifier,
		"address":             address,
		"parent_address":      parentAddress,
		"provider_account":    providerAccount,
		"provider_resource":   providerResource,
		"metadata":            resourceMetadata,
	}, nil
}

type queryable interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
	Exec(query string, args ...any) (sql.Result, error)
}

func getResourceRow(q queryable, id int) (map[string]any, error) {
	rows, err := q.Query(`SELECT id, provider_account_id, provider_name, resource_identifier, address, parent_address,
		status, provider_resource_json, metadata_json, created_at, updated_at FROM mailbox_resources WHERE id=?`, id)
	if err != nil {
		return nil, err
	}
	all, err := core.ScanAll(rows)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return all[0], nil
}

func getResourceByIdentifier(q queryable, providerName, identifier string) (map[string]any, error) {
	rows, err := q.Query(`SELECT id, provider_account_id, provider_name, resource_identifier, address, parent_address,
		status, provider_resource_json, metadata_json, created_at, updated_at FROM mailbox_resources
		WHERE provider_name=? AND resource_identifier=?`, providerName, identifier)
	if err != nil {
		return nil, err
	}
	all, err := core.ScanAll(rows)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return all[0], nil
}

func getProviderAccountByLogin(q queryable, providerName, login string) (map[string]any, error) {
	rows, err := q.Query(`SELECT id, provider_name, login_identifier, display_name, credentials_json, metadata_json,
		created_at, updated_at FROM mailbox_provider_accounts WHERE provider_name=? AND login_identifier=?`, providerName, login)
	if err != nil {
		return nil, err
	}
	all, err := core.ScanAll(rows)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return all[0], nil
}

func resourceStatus(row map[string]any) string { return core.Str(row["status"]) }

func resourceMetadata(row map[string]any) map[string]any {
	return core.ParseJSONObject(core.Str(row["metadata_json"]))
}

// IsAvailable mirrors MailboxAllocationLifecycle.is_available.
func IsAvailable(providerName, resourceIdentifier string) bool {
	return isAvailableImpl(providerName, resourceIdentifier)
}

func isAvailableImpl(providerName, resourceIdentifier string) bool {
	providerName = textValue(providerName)
	resourceIdentifier = normalizeAddress(resourceIdentifier)
	row, err := getResourceByIdentifier(core.DB(), providerName, resourceIdentifier)
	if err != nil || row == nil {
		return true
	}
	if resourceStatus(row) != resourceAvailable {
		return false
	}
	return cooldownRemainingSeconds(resourceMetadata(row), time.Now().UTC()) <= 0
}

func allocatedIdentifiersImpl(providerName string) map[string]bool {
	out := map[string]bool{}
	rows, err := core.QueryAll(`SELECT resource_identifier FROM mailbox_resources WHERE provider_name=? AND status=?`,
		textValue(providerName), resourceAllocated)
	if err != nil {
		return out
	}
	for _, r := range rows {
		out[core.Str(r["resource_identifier"])] = true
	}
	return out
}

func unavailableIdentifiersImpl(providerName string) map[string]bool {
	now := time.Now().UTC()
	out := map[string]bool{}
	rows, err := core.QueryAll(`SELECT resource_identifier, status, metadata_json FROM mailbox_resources WHERE provider_name=?`,
		textValue(providerName))
	if err != nil {
		return out
	}
	for _, r := range rows {
		if core.Str(r["status"]) != resourceAvailable ||
			cooldownRemainingSeconds(core.ParseJSONObject(core.Str(r["metadata_json"])), now) > 0 {
			out[core.Str(r["resource_identifier"])] = true
		}
	}
	return out
}

// NextCooldownRemaining mirrors MailboxAllocationLifecycle.next_cooldown_remaining.
func NextCooldownRemaining(providerName string) *float64 {
	now := time.Now().UTC()
	rows, err := core.QueryAll(`SELECT metadata_json FROM mailbox_resources WHERE provider_name=? AND status=?`,
		textValue(providerName), resourceAvailable)
	if err != nil {
		return nil
	}
	var best float64
	found := false
	for _, r := range rows {
		rem := cooldownRemainingSeconds(core.ParseJSONObject(core.Str(r["metadata_json"])), now)
		if rem > 0 && (!found || rem < best) {
			best = rem
			found = true
		}
	}
	if !found {
		return nil
	}
	return &best
}

// NextRetryDelay mirrors MailboxAllocationLifecycle.next_retry_delay.
func NextRetryDelay(providerName string) *float64 {
	now := time.Now().UTC()
	rows, err := core.QueryAll(`SELECT status, metadata_json FROM mailbox_resources WHERE provider_name=?`, textValue(providerName))
	if err != nil {
		return nil
	}
	var best float64
	found := false
	for _, r := range rows {
		status := core.Str(r["status"])
		var delay float64
		if status == resourceAllocated {
			delay = 1.0
		} else if status == resourceAvailable {
			delay = cooldownRemainingSeconds(core.ParseJSONObject(core.Str(r["metadata_json"])), now)
			if delay < 0 {
				delay = 0
			}
		} else {
			continue
		}
		if !found || delay < best {
			best = delay
			found = true
		}
	}
	if !found {
		return nil
	}
	return &best
}

func allocateImpl(mailboxAccount providers.MailboxAccount, provider, platform, attemptID, taskID, subtaskID string) (*Allocation, error) {
	material, err := MaterialFromAccount(mailboxAccount, provider)
	if err != nil {
		return nil, err
	}
	attemptID = textValue(attemptID)
	if attemptID == "" {
		attemptID = "manual:" + uuidHex(16)
	}
	now := time.Now().UTC()
	nowText := core.NowDB()

	tx, err := core.DB().Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var existingID string
	var existingResourceID int
	var existingStatus string
	err = tx.QueryRow(`SELECT id, resource_id, status FROM mailbox_allocations WHERE attempt_id=? LIMIT 1`, attemptID).
		Scan(&existingID, &existingResourceID, &existingStatus)
	if err == nil {
		resource, rerr := getResourceRow(tx, existingResourceID)
		if existingStatus != allocationActive || rerr != nil || resource == nil {
			return nil, &MailboxUnavailableError{Message: fmt.Sprintf("注册尝试 %s 已结束，不能重复领取邮箱", attemptID)}
		}
		return &Allocation{
			ID: existingID, ResourceID: existingResourceID, AttemptID: attemptID,
			Address: core.Str(resource["address"]), ProviderName: core.Str(resource["provider_name"]),
		}, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	providerName := textValue(material["provider_name"])
	identifier := textValue(material["resource_identifier"])
	address := textValue(material["address"])
	parentAddress := textValue(material["parent_address"])

	resource, err := getResourceByIdentifier(tx, providerName, identifier)
	if err != nil {
		return nil, err
	}

	providerAccountPayload := mapFrom(material["provider_account"])
	paCreds := mapFrom(providerAccountPayload["credentials"])
	loginRaw := providerAccountPayload["login_identifier"]
	if textValue(loginRaw) == "" {
		loginRaw = paCreds["login_account"]
	}
	if textValue(loginRaw) == "" {
		loginRaw = parentAddress
	}
	loginIdentifier := normalizeAddress(loginRaw)

	paRow, err := getProviderAccountByLogin(tx, providerName, loginIdentifier)
	if err != nil {
		return nil, err
	}
	displayName := textValue(providerAccountPayload["display_name"])
	if displayName == "" {
		displayName = parentAddress
	}
	credentialsJSON := core.DumpJSON(mapFrom(providerAccountPayload["credentials"]))
	metadataJSON := core.DumpJSON(mapFrom(providerAccountPayload["metadata"]))
	var providerAccountID int
	if paRow == nil {
		res, ierr := tx.Exec(`INSERT INTO mailbox_provider_accounts(provider_name, login_identifier, display_name, credentials_json, metadata_json, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?)`, providerName, loginIdentifier, displayName, credentialsJSON, metadataJSON, nowText, nowText)
		if ierr != nil {
			return nil, &MailboxUnavailableError{Message: fmt.Sprintf("邮箱 %s 已被另一个注册尝试领取", address)}
		}
		id, _ := res.LastInsertId()
		providerAccountID = int(id)
	} else {
		providerAccountID = core.ToInt(paRow["id"], 0)
		if _, uerr := tx.Exec(`UPDATE mailbox_provider_accounts SET display_name=?, credentials_json=?, metadata_json=?, updated_at=? WHERE id=?`,
			displayName, credentialsJSON, metadataJSON, nowText, providerAccountID); uerr != nil {
			return nil, uerr
		}
	}

	var resourceID int
	if resource == nil {
		res, ierr := tx.Exec(`INSERT INTO mailbox_resources(provider_account_id, provider_name, resource_identifier, address, parent_address, status, provider_resource_json, metadata_json, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			providerAccountID, providerName, identifier, address, parentAddress, resourceAllocated,
			core.DumpJSON(mapFrom(material["provider_resource"])), "{}", nowText, nowText)
		if ierr != nil {
			return nil, &MailboxUnavailableError{Message: fmt.Sprintf("邮箱 %s 已被另一个注册尝试领取", address)}
		}
		id, _ := res.LastInsertId()
		resourceID = int(id)
		metadata := mapFrom(material["metadata"])
		metadata = copyMap(metadata)
		delete(metadata, "cooldown_until")
		if _, uerr := tx.Exec(`UPDATE mailbox_resources SET metadata_json=?, updated_at=? WHERE id=?`,
			core.DumpJSON(metadata), nowText, resourceID); uerr != nil {
			return nil, uerr
		}
	} else {
		resourceID = core.ToInt(resource["id"], 0)
		if resourceStatus(resource) != resourceAvailable {
			return nil, &MailboxUnavailableError{
				Message: fmt.Sprintf("邮箱 %s 当前状态为 %s，不能再次分配", core.Str(resource["address"]), resourceStatus(resource)),
			}
		}
		meta := resourceMetadata(resource)
		if cooldownRemainingSeconds(meta, now) > 0 {
			return nil, &MailboxUnavailableError{Message: fmt.Sprintf("邮箱 %s 处于失败冷却中，稍后再试", core.Str(resource["address"]))}
		}
		metadata := copyMap(meta)
		for k, v := range mapFrom(material["metadata"]) {
			metadata[k] = v
		}
		delete(metadata, "cooldown_until")
		if _, uerr := tx.Exec(`UPDATE mailbox_resources SET address=?, parent_address=?, provider_account_id=?, status=?, provider_resource_json=?, metadata_json=?, updated_at=? WHERE id=?`,
			address, parentAddress, providerAccountID, resourceAllocated,
			core.DumpJSON(mapFrom(material["provider_resource"])), core.DumpJSON(metadata), nowText, resourceID); uerr != nil {
			if strings.Contains(strings.ToLower(uerr.Error()), "unique") {
				return nil, &MailboxUnavailableError{Message: fmt.Sprintf("邮箱 %s 已被另一个注册尝试领取", address)}
			}
			return nil, uerr
		}
	}

	allocationID := "mba_" + uuidHex(16)
	platformText := textValue(platform)
	if platformText == "" {
		platformText = "chatgpt"
	}
	if _, err := tx.Exec(`INSERT INTO mailbox_allocations(id, resource_id, attempt_id, task_id, subtask_id, platform, status, reason, account_id, started_at, finished_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		allocationID, resourceID, attemptID, textValue(taskID), textValue(subtaskID), platformText,
		allocationActive, "", nil, nowText, nil, nowText); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "constraint") {
			return nil, &MailboxUnavailableError{Message: fmt.Sprintf("邮箱 %s 已被另一个注册尝试领取", address)}
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, &MailboxUnavailableError{Message: fmt.Sprintf("邮箱 %s 已被另一个注册尝试领取", address)}
	}
	return &Allocation{ID: allocationID, ResourceID: resourceID, AttemptID: attemptID, Address: address, ProviderName: providerName}, nil
}

func succeedImpl(tx *sql.Tx, allocationID string, accountID int, accountEmail, platform string) error {
	if tx != nil {
		return succeedInSession(tx, allocationID, accountID, accountEmail, platform)
	}
	ownTx, err := core.DB().Begin()
	if err != nil {
		return err
	}
	defer ownTx.Rollback()
	if err := succeedInSession(ownTx, allocationID, accountID, accountEmail, platform); err != nil {
		return err
	}
	return ownTx.Commit()
}

func succeedInSession(q queryable, allocationID string, accountID int, accountEmail, platform string) error {
	nowText := core.NowDB()
	allocationID = textValue(allocationID)
	var resourceID int
	var status, allocationPlatform string
	err := q.QueryRow(`SELECT resource_id, status, platform FROM mailbox_allocations WHERE id=?`, allocationID).Scan(&resourceID, &status, &allocationPlatform)
	if errors.Is(err, sql.ErrNoRows) {
		return &InputError{Message: "邮箱分配记录不存在"}
	}
	if err != nil {
		return err
	}
	if status == allocationSucceeded {
		return nil
	}
	if status != allocationActive {
		return &InputError{Message: fmt.Sprintf("邮箱分配已经结束: %s", status)}
	}
	resource, err := getResourceRow(q, resourceID)
	if err != nil {
		return err
	}
	if resource == nil {
		return &InputError{Message: "邮箱资源不存在"}
	}

	var erResourceID int
	var erAccountID sql.NullInt64
	errResLink := q.QueryRow(`SELECT resource_id, account_id FROM mailbox_account_links WHERE resource_id=? LIMIT 1`, resourceID).Scan(&erResourceID, &erAccountID)
	var eaResourceID int
	var eaAccountID sql.NullInt64
	errAccLink := q.QueryRow(`SELECT resource_id, account_id FROM mailbox_account_links WHERE account_id=? LIMIT 1`, accountID).Scan(&eaResourceID, &eaAccountID)
	hasResLink := errResLink == nil
	hasAccLink := errAccLink == nil
	if hasResLink || hasAccLink {
		linkResourceID := erResourceID
		linkAccountID := erAccountID
		if !hasResLink {
			linkResourceID = eaResourceID
			linkAccountID = eaAccountID
		}
		if !(linkResourceID == resourceID && linkAccountID.Valid && int(linkAccountID.Int64) == accountID) {
			return &InputError{Message: "GPT 账户与验证邮箱必须保持一对一关系"}
		}
	} else {
		platformText := textValue(platform)
		if platformText == "" {
			platformText = allocationPlatform
		}
		if platformText == "" {
			platformText = "chatgpt"
		}
		if _, err := q.Exec(`INSERT INTO mailbox_account_links(resource_id, allocation_id, account_id, account_id_snapshot, account_email, platform, linked_at, archived_at)
			VALUES(?,?,?,?,?,?,?,NULL)`, resourceID, allocationID, accountID, accountID, textValue(accountEmail), platformText, nowText); err != nil {
			return err
		}
	}
	if _, err := q.Exec(`UPDATE mailbox_allocations SET status=?, account_id=?, finished_at=?, updated_at=? WHERE id=?`,
		allocationSucceeded, accountID, nowText, nowText, allocationID); err != nil {
		return err
	}
	if _, err := q.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, resourceBound, nowText, resourceID); err != nil {
		return err
	}
	metadata := resourceMetadata(resource)
	if len(metadata) > 0 {
		for _, k := range failureMetadataKeys {
			delete(metadata, k)
		}
		for _, k := range reviewMetadataKeys {
			delete(metadata, k)
		}
		if _, err := q.Exec(`UPDATE mailbox_resources SET metadata_json=? WHERE id=?`, core.DumpJSON(metadata), resourceID); err != nil {
			return err
		}
	}
	return nil
}

func getRetrySettings() (int, int) {
	limit := core.ToInt(core.ConfigGet("mailbox_retry_limit", "3"), 3)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	cooldown := core.ToInt(core.ConfigGet("mailbox_failure_cooldown_seconds", "10"), 10)
	if cooldown < 0 {
		cooldown = 0
	}
	if cooldown > 86400 {
		cooldown = 86400
	}
	return limit, cooldown
}

func releaseImpl(allocationID string, opts ReleaseOptions) (bool, error) {
	outcome := textValue(opts.Outcome)
	switch outcome {
	case allocationFailed, allocationCodeTimeout, allocationCancelled, allocationInterrupted:
	default:
		return false, &InputError{Message: fmt.Sprintf("无效的邮箱释放结果: %s", outcome)}
	}
	defLimit, defCooldown := getRetrySettings()
	retryLimit := defLimit
	if opts.RetryLimit != nil {
		retryLimit = *opts.RetryLimit
	}
	cooldownSeconds := defCooldown
	if opts.CooldownSeconds != nil {
		cooldownSeconds = *opts.CooldownSeconds
	}
	if retryLimit < 1 {
		retryLimit = 1
	}
	if cooldownSeconds < 0 {
		cooldownSeconds = 0
	}
	now := time.Now().UTC()
	nowText := core.NowDB()
	tx, err := core.DB().Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	allocationID = textValue(allocationID)
	var resourceID int
	var status string
	err = tx.QueryRow(`SELECT resource_id, status FROM mailbox_allocations WHERE id=?`, allocationID).Scan(&resourceID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if terminalAllocationStatuses[status] {
		return status == outcome, nil
	}
	reason := textValue(opts.Reason)
	if _, err := tx.Exec(`UPDATE mailbox_allocations SET status=?, reason=?, finished_at=?, updated_at=? WHERE id=?`,
		outcome, reason, nowText, nowText, allocationID); err != nil {
		return false, err
	}
	resource, err := getResourceRow(tx, resourceID)
	if err != nil {
		return false, err
	}
	if resource != nil && resourceStatus(resource) == resourceAllocated {
		metadata := resourceMetadata(resource)
		metadata = copyMap(metadata)
		if core.Truthy(metadata["existing_account"]) {
			if _, err := tx.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, resourceArchived, nowText, resourceID); err != nil {
				return false, err
			}
			delete(metadata, "cooldown_until")
		} else if (outcome == allocationFailed || outcome == allocationCodeTimeout) && opts.CountFailure {
			failures := core.ToInt(metadata["failure_count"], 0) + 1
			metadata["failure_count"] = failures
			metadata["last_failure_at"] = nowISOZ(now)
			metadata["last_failure_reason"] = reason
			delete(metadata, "cooldown_until")
			if failures >= retryLimit {
				review := ClassifyFailure(reason)
				for k, v := range review {
					metadata[k] = v
				}
				category := textValue(review["review_category"])
				if category == reviewCategoryDead {
					if _, err := tx.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, resourceArchived, nowText, resourceID); err != nil {
						return false, err
					}
					metadata["archived_reason"] = reason
				} else if reviewIsLoginRecoverable(review) {
					if _, err := tx.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, resourcePendingReview, nowText, resourceID); err != nil {
						return false, err
					}
				} else {
					// Retryable / manual failures (registration_disallowed,
					// CSRF/auth_page failures, etc.) did not create a login
					// account. Sending them to pending_review made the recovery
					// worker try password reset/login on non-existent accounts.
					// Release the mailbox back to available with a cooldown so a
					// later registration attempt can use it.
					if _, err := tx.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, resourceAvailable, nowText, resourceID); err != nil {
						return false, err
					}
					for _, k := range reviewMetadataKeys {
						delete(metadata, k)
					}
					cool := cooldownSeconds
					if cool < 0 {
						cool = 0
					}
					if strings.Contains(strings.ToLower(reason), "registration_disallowed") && cool < RegistrationDisallowedCooldownSeconds {
						cool = RegistrationDisallowedCooldownSeconds
					}
					if cool > 0 {
						metadata["cooldown_until"] = nowISOZ(now.Add(time.Duration(cool) * time.Second))
					}
				}
			} else {
				if _, err := tx.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, resourceAvailable, nowText, resourceID); err != nil {
					return false, err
				}
				for _, k := range reviewMetadataKeys {
					delete(metadata, k)
				}
				cool := cooldownSeconds
				if strings.Contains(strings.ToLower(reason), "registration_disallowed") && cool < RegistrationDisallowedCooldownSeconds {
					cool = RegistrationDisallowedCooldownSeconds
				}
				if cool > 0 {
					metadata["cooldown_until"] = nowISOZ(now.Add(time.Duration(cool) * time.Second))
				}
			}
		} else {
			if _, err := tx.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, resourceAvailable, nowText, resourceID); err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec(`UPDATE mailbox_resources SET metadata_json=? WHERE id=?`, core.DumpJSON(metadata), resourceID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// FlagExistingAccount mirrors MailboxAllocationLifecycle.flag_existing_account.
func FlagExistingAccount(allocationID, reason string) bool {
	if textValue(reason) == "" {
		reason = "检测到已有账号"
	}
	tx, err := core.DB().Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	allocationID = textValue(allocationID)
	var resourceID int
	var status string
	if err := tx.QueryRow(`SELECT resource_id, status FROM mailbox_allocations WHERE id=?`, allocationID).Scan(&resourceID, &status); err != nil {
		return false
	}
	if status != allocationActive {
		return false
	}
	resource, err := getResourceRow(tx, resourceID)
	if err != nil || resource == nil {
		return false
	}
	metadata := resourceMetadata(resource)
	metadata["existing_account"] = true
	metadata["account_status"] = "existing_account"
	metadata["existing_account_reason"] = textValue(reason)
	if _, err := tx.Exec(`UPDATE mailbox_resources SET metadata_json=?, updated_at=? WHERE id=?`,
		core.DumpJSON(metadata), core.NowDB(), resourceID); err != nil {
		return false
	}
	return tx.Commit() == nil
}

// MarkExistingAccount mirrors MailboxAllocationLifecycle.mark_existing_account.
func MarkExistingAccount(allocationID, reason string) bool {
	if textValue(reason) == "" {
		reason = "检测到已有账号"
	}
	nowText := core.NowDB()
	tx, err := core.DB().Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	allocationID = textValue(allocationID)
	var resourceID int
	var status string
	if err := tx.QueryRow(`SELECT resource_id, status FROM mailbox_allocations WHERE id=?`, allocationID).Scan(&resourceID, &status); err != nil {
		return false
	}
	if status == allocationActive {
		if _, err := tx.Exec(`UPDATE mailbox_allocations SET status=?, reason=?, finished_at=?, updated_at=? WHERE id=?`,
			allocationFailed, textValue(reason), nowText, nowText, allocationID); err != nil {
			return false
		}
	}
	resource, err := getResourceRow(tx, resourceID)
	if err != nil {
		return false
	}
	if resource != nil && resourceStatus(resource) != resourceBound {
		metadata := resourceMetadata(resource)
		metadata["existing_account"] = true
		metadata["account_status"] = "existing_account"
		metadata["existing_account_reason"] = textValue(reason)
		if _, err := tx.Exec(`UPDATE mailbox_resources SET metadata_json=?, status=?, updated_at=? WHERE id=?`,
			core.DumpJSON(metadata), resourceArchived, nowText, resourceID); err != nil {
			return false
		}
	}
	return tx.Commit() == nil
}

func interruptActiveImpl() int {
	nowText := core.NowDB()
	tx, err := core.DB().Begin()
	if err != nil {
		return 0
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, resource_id FROM mailbox_allocations WHERE status=?`, allocationActive)
	if err != nil {
		return 0
	}
	type item struct {
		id         string
		resourceID int
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.resourceID); err == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		_, _ = tx.Exec(`UPDATE mailbox_allocations SET status=?, reason=?, finished_at=?, updated_at=? WHERE id=?`,
			allocationInterrupted, "进程异常退出", nowText, nowText, it.id)
		resource, rerr := getResourceRow(tx, it.resourceID)
		if rerr == nil && resource != nil && resourceStatus(resource) == resourceAllocated {
			status := resourceAvailable
			if core.Truthy(resourceMetadata(resource)["existing_account"]) {
				status = resourceArchived
			}
			_, _ = tx.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, status, nowText, it.resourceID)
		}
	}
	_ = tx.Commit()
	return len(items)
}

// MigrateLegacyJSON mirrors MailboxAllocationLifecycle.migrate_legacy_json.
func MigrateLegacyJSON() (map[string]int, error) { return migrateLegacyJSONImpl() }

func migrateLegacyJSONImpl() (map[string]int, error) {
	imported, bound, err := migrateLegacyAccountGraph()
	if err != nil {
		return nil, err
	}
	released := 0
	accounts := readJSONList(accountsFilePath())
	addresses := readJSONList(addressesFilePath())
	links := readJSONList(linksFilePath())
	accountByID := map[string]map[string]any{}
	for _, item := range accounts {
		accountByID[textValue(item["id"])] = item
	}
	linkByAddress := map[string]map[string]any{}
	for _, item := range links {
		status := textValue(item["status"])
		if status == "" {
			status = "active"
		}
		if status == "active" {
			linkByAddress[textValue(item["mailbox_address_id"])] = item
		}
	}
	for _, address := range addresses {
		addressID := textValue(address["id"])
		parent := accountByID[textValue(address["mailbox_account_id"])]
		email := textValue(address["address"])
		provider := textValue(parent["provider"])
		if addressID == "" || parent == nil || email == "" || provider == "" {
			continue
		}
		attemptID := "legacy-mailbox:" + addressID
		var existing int
		err := core.DB().QueryRow(`SELECT id FROM mailbox_allocations WHERE attempt_id=? LIMIT 1`, attemptID).Scan(&existing)
		if err == nil {
			continue
		}
		credentials := copyMap(mapFrom(parent["credentials"]))
		if textValue(credentials["email"]) == "" {
			credentials["email"] = firstNonEmpty(parent["email"], email)
		}
		if textValue(credentials["login_account"]) == "" {
			credentials["login_account"] = firstNonEmpty(parent["login_account"], parent["email"], email)
		}
		identifier := addressID
		if provider == "api_mailbox" {
			identifier = normalizeAddress(email)
		}
		login := firstNonEmpty(parent["login_account"], parent["email"], email)
		mailboxAccount := providers.MailboxAccount{
			Email:     email,
			AccountID: identifier,
			Extra: map[string]any{
				"provider_account": map[string]any{
					"provider_type":    "mailbox",
					"provider_name":    provider,
					"login_identifier": login,
					"display_name":     firstNonEmpty(parent["email"], email),
					"credentials":      credentials,
					"metadata":         copyMap(mapFrom(parent["metadata"])),
				},
				"provider_resource": map[string]any{
					"provider_type":       "mailbox",
					"provider_name":       provider,
					"resource_type":       "mailbox",
					"resource_identifier": identifier,
					"handle":              email,
					"metadata":            copyMap(mapFrom(address["metadata"])),
				},
			},
		}
		allocation, aerr := allocateImpl(mailboxAccount, provider, "chatgpt", attemptID, "", "")
		if aerr != nil {
			if _, isUnavail := aerr.(*MailboxUnavailableError); isUnavail {
				continue
			}
			continue
		}
		imported++
		link := linkByAddress[addressID]
		linkedAccountID := 0
		if link != nil {
			linkedAccountID = core.ToInt(link["account_id"], 0)
		}
		accountExists := false
		if linkedAccountID > 0 {
			var aid int
			if core.DB().QueryRow(`SELECT id FROM accounts WHERE id=?`, linkedAccountID).Scan(&aid) == nil {
				accountExists = true
			}
		}
		if link != nil && accountExists {
			_ = succeedImpl(nil, allocation.ID, linkedAccountID, firstNonEmpty(link["account_email"], email), firstNonEmpty(link["platform"], "chatgpt"))
			bound++
		} else {
			opts := NewReleaseOptions(allocationInterrupted, "从旧 JSON 迁移；不存在成功 GPT 账户关系，已立即回池", nil, nil)
			opts.CountFailure = false
			_, _ = releaseImpl(allocation.ID, opts)
			released++
		}
		addrStatus := strings.ToLower(textValue(address["status"]))
		if addrStatus == "disabled" || addrStatus == "inactive" {
			ArchiveResource(allocation.ResourceID, "旧邮箱资源已禁用")
		}
	}
	return map[string]int{"imported": imported, "bound": bound, "released": released}, nil
}

func firstNonEmpty(values ...any) string {
	for _, v := range values {
		if s := textValue(v); s != "" {
			return s
		}
	}
	return ""
}

func migrateLegacyAccountGraph() (int, int, error) {
	imported := 0
	bound := 0
	rows, err := core.QueryAll(`SELECT id, account_id, provider_name, resource_identifier, handle, metadata_json
		FROM provider_resources WHERE provider_type='mailbox' AND resource_type='mailbox'
		ORDER BY account_id, id`)
	if err != nil {
		return 0, 0, err
	}
	linkedAccounts := map[int]bool{}
	for _, graphResource := range rows {
		accountID := core.ToInt(graphResource["account_id"], 0)
		if accountID == 0 || linkedAccounts[accountID] {
			continue
		}
		acc, _ := core.QueryOne(`SELECT id, platform, email FROM accounts WHERE id=?`, accountID)
		if acc == nil || strings.ToLower(core.Str(acc["platform"])) != "chatgpt" {
			continue
		}
		var linkCount int
		if core.DB().QueryRow(`SELECT COUNT(*) FROM mailbox_account_links WHERE account_id=?`, accountID).Scan(&linkCount) == nil && linkCount > 0 {
			linkedAccounts[accountID] = true
			continue
		}
		provider := textValue(graphResource["provider_name"])
		accountEmail := core.Str(acc["email"])
		accountPlatform := core.Str(acc["platform"])
		address := firstNonEmpty(graphResource["handle"], graphResource["resource_identifier"], accountEmail)
		identifier := normalizeAddress(firstNonEmpty(graphResource["resource_identifier"], address))
		if provider == "" || address == "" || identifier == "" {
			continue
		}
		var gaLogin, gaDisplay, gaCreds, gaMeta string
		gaErr := core.DB().QueryRow(`SELECT login_identifier, display_name, credentials_json, metadata_json FROM provider_accounts
			WHERE account_id=? AND provider_type='mailbox' AND provider_name=? LIMIT 1`, accountID, provider).
			Scan(&gaLogin, &gaDisplay, &gaCreds, &gaMeta)
		providerAccount := map[string]any{
			"provider_type":    "mailbox",
			"provider_name":    provider,
			"login_identifier": firstNonEmpty(gaLogin, address),
			"display_name":     firstNonEmpty(gaDisplay, address),
			"credentials":      map[string]any{},
			"metadata":         map[string]any{},
		}
		if gaErr == nil {
			providerAccount["credentials"] = core.ParseJSONObject(gaCreds)
			providerAccount["metadata"] = core.ParseJSONObject(gaMeta)
		}
		mailboxAccount := providers.MailboxAccount{
			Email:     address,
			AccountID: identifier,
			Extra: map[string]any{
				"provider_account": providerAccount,
				"provider_resource": map[string]any{
					"provider_type":       "mailbox",
					"provider_name":       provider,
					"resource_type":       "mailbox",
					"resource_identifier": identifier,
					"handle":              address,
					"metadata":            core.ParseJSONObject(core.Str(graphResource["metadata_json"])),
				},
			},
		}
		attemptID := fmt.Sprintf("legacy-account:%d:%d", accountID, core.ToInt(graphResource["id"], 0))
		allocation, aerr := allocateImpl(mailboxAccount, provider, accountPlatform, attemptID, "", "")
		if aerr != nil {
			continue
		}
		imported++
		_ = succeedImpl(nil, allocation.ID, accountID, accountEmail, accountPlatform)
		_, _ = core.DB().Exec(`DELETE FROM provider_resources WHERE account_id=? AND provider_type='mailbox'`, accountID)
		_, _ = core.DB().Exec(`DELETE FROM provider_accounts WHERE account_id=? AND provider_type='mailbox'`, accountID)
		bound++
		linkedAccounts[accountID] = true
	}
	return imported, bound, nil
}

// MigrateLegacyJSONOnce mirrors MailboxAllocationLifecycle.migrate_legacy_json_once.
func MigrateLegacyJSONOnce() map[string]int {
	result, err := migrateLegacyJSONOnceImpl()
	if err != nil {
		return map[string]int{"imported": 0, "bound": 0, "released": 0}
	}
	return result
}

func migrateLegacyJSONOnceImpl() (map[string]int, error) {
	key := "mailbox-lifecycle-json-v1"
	var existing string
	if core.DB().QueryRow(`SELECT key FROM data_migrations WHERE key=?`, key).Scan(&existing) == nil {
		return map[string]int{"imported": 0, "bound": 0, "released": 0}, nil
	}
	result, err := migrateLegacyJSONImpl()
	if err != nil {
		return nil, err
	}
	detail := map[string]any{
		"imported": result["imported"], "bound": result["bound"], "released": result["released"],
	}
	nowText := core.NowDB()
	_, err = core.DB().Exec(`INSERT INTO data_migrations(key, completed_at, detail_json) VALUES(?,?,?)
		ON CONFLICT(key) DO UPDATE SET completed_at=excluded.completed_at, detail_json=excluded.detail_json`,
		key, nowText, core.DumpJSON(detail))
	return result, err
}

// ArchiveAccountMailboxesTx mirrors MailboxAllocationLifecycle.archive_account_mailboxes.
func ArchiveAccountMailboxesTx(tx *sql.Tx, accountIDs []int) int {
	if tx == nil || len(accountIDs) == 0 {
		return 0
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(accountIDs)), ",")
	args := make([]any, 0, len(accountIDs)*2)
	for _, id := range accountIDs {
		args = append(args, id)
	}
	nowText := core.NowDB()
	_, _ = tx.Exec(fmt.Sprintf(`UPDATE mailbox_resources SET status=?, updated_at=?
		WHERE id IN (SELECT resource_id FROM mailbox_account_links WHERE account_id IN (%s))`, placeholders),
		append([]any{resourceArchived, nowText}, args...)...)
	_, _ = tx.Exec(fmt.Sprintf(`UPDATE mailbox_allocations SET account_id=NULL, updated_at=? WHERE account_id IN (%s)`, placeholders),
		append([]any{nowText}, args...)...)
	res, err := tx.Exec(fmt.Sprintf(`UPDATE mailbox_account_links SET account_id=NULL, archived_at=? WHERE account_id IN (%s)`, placeholders),
		append([]any{nowText}, args...)...)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return int(n)
}

func archiveAccountMailboxImpl(accountID int) int {
	tx, err := core.DB().Begin()
	if err != nil {
		return 0
	}
	defer tx.Rollback()
	n := ArchiveAccountMailboxesTx(tx, []int{accountID})
	if err := tx.Commit(); err != nil {
		return 0
	}
	return n
}

// ArchiveAccountMailboxesTxFor is exported convenience for accounts slice.
func ArchiveAccountMailboxTx(tx *sql.Tx, accountID int) int {
	return ArchiveAccountMailboxesTx(tx, []int{accountID})
}

// ListResources mirrors MailboxAllocationLifecycle.list_resources (serialized).
func ListResources() []map[string]any { return listResourcesImpl(-1) }

// ListResourcesByID mirrors list_resources(resource_id=...).
func ListResourcesByID(resourceID int) []map[string]any { return listResourcesImpl(resourceID) }

func listResourcesImpl(resourceID int) []map[string]any {
	rows, err := core.DB().Query(`
		SELECT r.id, r.provider_account_id, r.provider_name, r.resource_identifier, r.address, r.parent_address,
		       r.status, r.provider_resource_json, r.metadata_json, r.created_at, r.updated_at,
		       a.id AS latest_id, a.attempt_id AS latest_attempt_id, a.task_id AS latest_task_id,
		       a.subtask_id AS latest_subtask_id, a.platform AS latest_platform, a.status AS latest_status,
		       a.reason AS latest_reason, a.account_id AS latest_account_id,
		       l.id AS link_id, l.account_id AS link_account_id, l.account_email AS link_account_email,
		       l.platform AS link_platform, l.archived_at AS link_archived_at
		FROM mailbox_resources r
		LEFT JOIN mailbox_allocations a ON a.id = (
			SELECT h.id FROM mailbox_allocations h WHERE h.resource_id = r.id
			ORDER BY h.started_at DESC, h.id DESC LIMIT 1
		)
		LEFT JOIN mailbox_account_links l ON l.resource_id = r.id
		ORDER BY r.updated_at DESC, r.id DESC`)
	if err != nil {
		return []map[string]any{}
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		row, err := core.ScanRow(rows)
		if err != nil {
			continue
		}
		if resourceID >= 0 && core.ToInt(row["id"], 0) != resourceID {
			continue
		}
		out = append(out, serializeResourceRow(row))
	}
	return out
}

func serializeResourceRow(row map[string]any) map[string]any {
	id := core.ToInt(row["id"], 0)
	metadata := core.ParseJSONObject(core.Str(row["metadata_json"]))
	status := core.Str(row["status"])
	reviewCategory := textValue(metadata["review_category"])
	if reviewCategory == "" && (status == resourcePendingReview || status == resourceArchived) {
		legacyReason := firstNonEmpty(metadata["review_reason"], metadata["last_failure_reason"])
		if legacyReason != "" {
			review := ClassifyFailure(legacyReason)
			merged := map[string]any{}
			for k, v := range review {
				merged[k] = v
			}
			for k, v := range metadata {
				merged[k] = v
			}
			metadata = merged
			reviewCategory = textValue(review["review_category"])
		}
	}
	address := core.Str(row["address"])
	parentAddress := core.Str(row["parent_address"])
	addressType := "primary"
	if parentAddress != "" && strings.ToLower(parentAddress) != strings.ToLower(address) {
		addressType = "alias"
	}
	publicID := publicResourceIDImpl(id)
	mailboxStatus := "active"
	if status == resourceExpired || status == resourceArchived {
		mailboxStatus = "inactive"
	}
	reserved := status == resourceAllocated || status == resourceBound
	reservedFor := map[string]any{}
	latestStatus := core.Str(row["latest_status"])
	if core.Str(row["latest_id"]) != "" && latestStatus == allocationActive {
		reservedFor = map[string]any{
			"task_id":    core.Str(row["latest_task_id"]),
			"subtask_id": core.Str(row["latest_subtask_id"]),
			"platform":   core.Str(row["latest_platform"]),
		}
	}
	var chatgptAccountID any = nil
	if v := row["link_account_id"]; v != nil && core.Str(v) != "" {
		if n := core.ToInt(v, 0); n != 0 {
			chatgptAccountID = n
		}
	}
	linkID := ""
	if lid := row["link_id"]; lid != nil && core.Str(lid) != "" {
		linkID = fmt.Sprintf("mbl_%d", core.ToInt(lid, 0))
	}
	linkStatus := ""
	if row["link_id"] != nil && core.Str(row["link_id"]) != "" {
		if row["link_archived_at"] != nil && core.Str(row["link_archived_at"]) != "" {
			linkStatus = "archived"
		} else {
			linkStatus = "active"
		}
	}
	reviewReason := firstNonEmpty(metadata["review_reason"], metadata["last_failure_reason"])
	updatedAt := core.SerializeTime(row["updated_at"])
	if updatedAt == nil {
		updatedAt = ""
	}
	createdAt := core.SerializeTime(row["created_at"])
	if createdAt == nil {
		createdAt = ""
	}
	return map[string]any{
		"id":                    publicID,
		"resource_kind":         "address",
		"mailbox_account_id":    publicID,
		"mailbox_address_id":    publicID,
		"address":               address,
		"address_type":          addressType,
		"provider":              core.Str(row["provider_name"]),
		"parent_email":          parentAddress,
		"login_account":         parentAddress,
		"status":                status,
		"mailbox_status":        mailboxStatus,
		"reserved":              reserved,
		"reserved_for":          reservedFor,
		"usage":                 map[string]any{},
		"review_category":       reviewCategory,
		"failure_code":          textValue(metadata["failure_code"]),
		"failure_stage":         textValue(metadata["failure_stage"]),
		"mailbox_consumed":      metadata["mailbox_consumed"],
		"recoverable":           metadata["recoverable"],
		"recover_action":        textValue(metadata["recover_action"]),
		"review_reason":         reviewReason,
		"archived_reason":       textValue(metadata["archived_reason"]),
		"metadata":              metadata,
		"chatgpt_account_id":    chatgptAccountID,
		"chatgpt_account_email": core.Str(row["link_account_email"]),
		"link_id":               linkID,
		"link_status":           linkStatus,
		"allocation_id":         core.Str(row["latest_id"]),
		"allocation_status":     latestStatus,
		"allocation_reason":     core.Str(row["latest_reason"]),
		"updated_at":            updatedAt,
		"created_at":            createdAt,
	}
}

// GetResource mirrors MailboxAllocationLifecycle.get_resource (raw DB row).
func GetResource(resourceID int) map[string]any {
	row, err := getResourceRow(core.DB(), resourceID)
	if err != nil {
		return nil
	}
	return row
}

// GetProviderAccountForResource mirrors get_provider_account_for_resource.
func GetProviderAccountForResource(resourceID int) map[string]any {
	resource, err := getResourceRow(core.DB(), resourceID)
	if err != nil || resource == nil {
		return nil
	}
	rows, err := core.QueryAll(`SELECT id, provider_name, login_identifier, display_name, credentials_json, metadata_json, created_at, updated_at
		FROM mailbox_provider_accounts WHERE id=?`, core.ToInt(resource["provider_account_id"], 0))
	if err != nil || len(rows) == 0 {
		return nil
	}
	return rows[0]
}

// GetResourceForAccount mirrors get_resource_for_account.
func GetResourceForAccount(accountID int) map[string]any {
	row, err := core.QueryOne(`SELECT resource_id FROM mailbox_account_links WHERE account_id=? LIMIT 1`, accountID)
	if err != nil || row == nil {
		return nil
	}
	resource, err := getResourceRow(core.DB(), core.ToInt(row["resource_id"], 0))
	if err != nil {
		return nil
	}
	return resource
}

func parsePublicResourceIDImpl(value string) int {
	raw := textValue(value)
	if !strings.HasPrefix(raw, "mbr_") {
		return 0
	}
	n, err := strconv.Atoi(raw[4:])
	if err != nil {
		return 0
	}
	return n
}

func publicResourceIDImpl(resourceID int) string { return fmt.Sprintf("mbr_%d", resourceID) }

func allocationIDFromAccountImpl(accountID int) string {
	row, err := core.QueryOne(`SELECT id FROM mailbox_allocations WHERE account_id=? AND status IN (?,?) ORDER BY started_at DESC, id DESC LIMIT 1`,
		accountID, allocationActive, allocationSucceeded)
	if err != nil || row == nil {
		return ""
	}
	return core.Str(row["id"])
}

// AllocationIDFromPlatformMetadata mirrors allocation_id_from_platform.
func AllocationIDFromPlatformMetadata(metadata map[string]any) string {
	if metadata == nil {
		return ""
	}
	return textValue(metadata["mailbox_allocation_id"])
}

// AllocationIDFromAccountExtra mirrors allocation_id_from_account.
func AllocationIDFromAccountExtra(extra map[string]any) string {
	identity := mapFrom(extra["identity"])
	metadata := mapFrom(identity["metadata"])
	return textValue(metadata["mailbox_allocation_id"])
}

// ArchiveResource mirrors MailboxAllocationLifecycle.archive_resource.
func ArchiveResource(resourceID int, reason string) bool {
	if textValue(reason) == "" {
		reason = "用户归档"
	}
	nowText := core.NowDB()
	tx, err := core.DB().Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	resource, err := getResourceRow(tx, resourceID)
	if err != nil || resource == nil {
		return false
	}
	var activeID string
	if err := tx.QueryRow(`SELECT id FROM mailbox_allocations WHERE resource_id=? AND status=? LIMIT 1`, resourceID, allocationActive).Scan(&activeID); err == nil && activeID != "" {
		_, _ = tx.Exec(`UPDATE mailbox_allocations SET status=?, reason=?, finished_at=?, updated_at=? WHERE id=?`,
			allocationCancelled, textValue(reason), nowText, nowText, activeID)
	}
	if _, err := tx.Exec(`UPDATE mailbox_resources SET status=?, updated_at=? WHERE id=?`, resourceArchived, nowText, resourceID); err != nil {
		return false
	}
	return tx.Commit() == nil
}

// RestoreReviewed mirrors MailboxAllocationLifecycle.restore_reviewed.
func RestoreReviewed(resourceID int, allocationID string) bool {
	wanted := textValue(allocationID)
	tx, err := core.DB().Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	resource, err := getResourceRow(tx, resourceID)
	if err != nil || resource == nil || resourceStatus(resource) != resourcePendingReview {
		return false
	}
	var latest string
	_ = tx.QueryRow(`SELECT id FROM mailbox_allocations WHERE resource_id=? ORDER BY started_at DESC, id DESC LIMIT 1`, resourceID).Scan(&latest)
	if wanted == "" || latest != wanted {
		return false
	}
	metadata := resourceMetadata(resource)
	for _, k := range failureMetadataKeys {
		delete(metadata, k)
	}
	for _, k := range reviewMetadataKeys {
		delete(metadata, k)
	}
	if _, err := tx.Exec(`UPDATE mailbox_resources SET metadata_json=?, status=?, updated_at=? WHERE id=?`,
		core.DumpJSON(metadata), resourceAvailable, core.NowDB(), resourceID); err != nil {
		return false
	}
	return tx.Commit() == nil
}

// MarkResourceDead mirrors MailboxAllocationLifecycle.mark_resource_dead.
func MarkResourceDead(resourceID int, reason string) bool {
	now := time.Now().UTC()
	nowText := core.NowDB()
	tx, err := core.DB().Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	resource, err := getResourceRow(tx, resourceID)
	if err != nil || resource == nil || resourceStatus(resource) == resourceBound {
		return false
	}
	metadata := resourceMetadata(resource)
	for k, v := range ClassifyFailure(reason) {
		metadata[k] = v
	}
	metadata["last_failure_at"] = nowISOZ(now)
	metadata["last_failure_reason"] = textValue(reason)
	metadata["review_reason"] = textValue(reason)
	metadata["reviewed_at"] = nowISOZ(now)
	metadata["archived_reason"] = textValue(reason)
	delete(metadata, "cooldown_until")
	if _, err := tx.Exec(`UPDATE mailbox_resources SET metadata_json=?, status=?, updated_at=? WHERE id=?`,
		core.DumpJSON(metadata), resourceArchived, nowText, resourceID); err != nil {
		return false
	}
	return tx.Commit() == nil
}

// BackfillReviewCategories mirrors MailboxAllocationLifecycle.backfill_review_categories.
func BackfillReviewCategories() map[string]int {
	counts := map[string]int{"updated": 0}
	nowText := core.NowDB()
	tx, err := core.DB().Begin()
	if err != nil {
		return counts
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, status, metadata_json FROM mailbox_resources WHERE status IN (?,?)`,
		resourcePendingReview, resourceArchived)
	if err != nil {
		return counts
	}
	type item struct {
		id       int
		status   string
		metadata string
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.status, &it.metadata); err == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		metadata := core.ParseJSONObject(it.metadata)
		if textValue(metadata["review_category"]) != "" {
			continue
		}
		reason := firstNonEmpty(metadata["review_reason"], metadata["last_failure_reason"])
		if reason == "" {
			continue
		}
		review := ClassifyFailure(reason)
		for k, v := range review {
			metadata[k] = v
		}
		status := it.status
		if textValue(review["review_category"]) == reviewCategoryDead && status == resourcePendingReview {
			status = resourceArchived
			metadata["archived_reason"] = reason
		}
		_, _ = tx.Exec(`UPDATE mailbox_resources SET metadata_json=?, status=?, updated_at=? WHERE id=?`,
			core.DumpJSON(metadata), status, nowText, it.id)
		counts["updated"]++
		cat := textValue(review["review_category"])
		counts[cat]++
	}
	_ = tx.Commit()
	return counts
}

// ReleaseResource mirrors MailboxAllocationLifecycle.release_resource.
func ReleaseResource(resourceID int, reason string) error {
	if textValue(reason) == "" {
		reason = "用户释放"
	}
	resource, err := getResourceRow(core.DB(), resourceID)
	if err != nil {
		return err
	}
	if resource == nil {
		return nil
	}
	if resourceStatus(resource) == resourceBound {
		return &InputError{Message: "已关联 GPT 账户的邮箱不能释放；删除账户后只会归档"}
	}
	var allocationID string
	_ = core.DB().QueryRow(`SELECT id FROM mailbox_allocations WHERE resource_id=? AND status=? LIMIT 1`, resourceID, allocationActive).Scan(&allocationID)
	if allocationID != "" {
		opts := NewReleaseOptions(allocationCancelled, reason, nil, nil)
		if _, err := releaseImpl(allocationID, opts); err != nil {
			return err
		}
	}
	return nil
}

// PurgeResourcesResult carries purge outputs used by the store.
type PurgeResourcesResult struct {
	Removed   map[string]bool
	Protected map[string]bool
	Addresses map[[2]string]bool
}

// PurgeResourcesDB mirrors MailboxAllocationLifecycle.purge_resources.
func PurgeResourcesDB(q queryable, ids []int, versions map[string]string) (PurgeResourcesResult, error) {
	out := PurgeResourcesResult{
		Removed: map[string]bool{}, Protected: map[string]bool{}, Addresses: map[[2]string]bool{},
	}
	for offset := 0; offset < len(ids); offset += 400 {
		end := offset + 400
		if end > len(ids) {
			end = len(ids)
		}
		batch := ids[offset:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		query := fmt.Sprintf(`SELECT r.id, r.provider_account_id, r.provider_name, r.address, r.status, r.updated_at,
			EXISTS(SELECT 1 FROM mailbox_allocations a WHERE a.resource_id=r.id AND a.status=?) AS active
			FROM mailbox_resources r WHERE r.id IN (%s)`, placeholders)
		qargs := append([]any{allocationActive}, args...)
		rows, err := q.Query(query, qargs...)
		if err != nil {
			return out, err
		}
		var records []map[string]any
		for rows.Next() {
			row, err := core.ScanRow(rows)
			if err != nil {
				rows.Close()
				return out, err
			}
			records = append(records, row)
		}
		rows.Close()
		parents := map[int]bool{}
		var targets []int
		for _, row := range records {
			id := core.ToInt(row["id"], 0)
			key := publicResourceIDImpl(id)
			active := core.ToInt(row["active"], 0) != 0
			status := core.Str(row["status"])
			updated := core.SerializeTime(row["updated_at"])
			changedVersion := false
			if v, ok := versions[key]; ok {
				if vs, ok2 := updated.(string); ok2 && v != vs {
					changedVersion = true
				}
			}
			if active || status == resourceAllocated || changedVersion {
				out.Protected[key] = true
				continue
			}
			targets = append(targets, id)
			out.Removed[key] = true
			parents[core.ToInt(row["provider_account_id"], 0)] = true
			out.Addresses[[2]string{strings.ToLower(textValue(row["provider_name"])), normalizeAddress(row["address"])}] = true
		}
		if len(targets) == 0 {
			continue
		}
		tph := strings.TrimSuffix(strings.Repeat("?,", len(targets)), ",")
		targs := make([]any, len(targets))
		for i, id := range targets {
			targs[i] = id
		}
		// Remove matching legacy projections.
		_, _ = q.Exec(fmt.Sprintf(`DELETE FROM provider_resources WHERE id IN (
			SELECT g.id FROM mailbox_account_links l
			JOIN mailbox_resources r ON r.id = l.resource_id
			JOIN provider_resources g ON g.account_id = l.account_id
			WHERE l.resource_id IN (%s) AND g.provider_type='mailbox' AND g.resource_type='mailbox'
			  AND g.provider_name = r.provider_name
			  AND (lower(g.handle) = lower(r.address) OR g.resource_identifier = r.resource_identifier))`, tph), targs...)
		_, _ = q.Exec(fmt.Sprintf(`DELETE FROM mailbox_account_links WHERE resource_id IN (%s)`, tph), targs...)
		_, _ = q.Exec(fmt.Sprintf(`DELETE FROM mailbox_allocations WHERE resource_id IN (%s)`, tph), targs...)
		_, _ = q.Exec(fmt.Sprintf(`DELETE FROM mailbox_resources WHERE id IN (%s)`, tph), targs...)
		for pid := range parents {
			_, _ = q.Exec(`DELETE FROM mailbox_provider_accounts WHERE id=?
				AND NOT EXISTS (SELECT 1 FROM mailbox_resources WHERE provider_account_id=?)`, pid, pid)
		}
	}
	return out, nil
}

// readJSONList mirrors mailbox_lifecycle.read_list.
func readJSONList(path string) []map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return []map[string]any{}
	}
	var items []any
	switch node := v.(type) {
	case map[string]any:
		items = core.AsAnyList(node["items"])
	case []any:
		items = node
	default:
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, copyMap(m))
		}
	}
	return out
}

// sortedKeys returns sorted map keys (helper for deterministic loops).
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var _ = regexp.MustCompile
