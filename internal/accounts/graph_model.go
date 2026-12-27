package accounts

import (
	"fmt"
	"sort"
	"strings"

	"fuckgpt-go/internal/core"
)

// Ordered credential key/type declarations mirroring account_graph.py.
type keyType struct{ key, typ string }

var platformCredentialTypes = []keyType{
	{"access_token", "token"},
	{"refresh_token", "token"},
	{"firebase_refresh_token", "token"},
	{"session_token", "token"},
	{"session_cookie", "cookie"},
	{"id_token", "token"},
	{"client_id", "identifier"},
	{"client_secret", "secret"},
	{"workspace_id", "identifier"},
	{"workspace_slug", "identifier"},
	{"customer_id", "identifier"},
	{"referral_code", "identifier"},
	{"account_id", "identifier"},
	{"chatgpt_account_id", "identifier"},
	{"org_id", "identifier"},
	{"auth_token", "token"},
	{"accessToken", "token"},
	{"refreshToken", "token"},
	{"sessionToken", "token"},
	{"idToken", "token"},
	{"clientId", "identifier"},
	{"clientSecret", "secret"},
	{"workspaceId", "identifier"},
	{"accountId", "identifier"},
	{"orgId", "identifier"},
	{"authToken", "token"},
	{"cookies", "cookie"},
	{"cookie", "cookie"},
	{"api_key", "secret"},
	{"wos_session", "token"},
	{"sso", "cookie"},
	{"sso_rw", "cookie"},
	{"totp_secret", "secret"},
	{"totp_pending_enrollment", "secret"},
}

var codexCredentialTypes = []keyType{
	{"codex_access_token", "token"},
	{"codex_refresh_token", "token"},
	{"codex_id_token", "token"},
}

var platformCredentialTypeSet = func() map[string]string {
	out := map[string]string{}
	for _, item := range platformCredentialTypes {
		out[item.key] = item.typ
	}
	return out
}()

var codexCredentialTypeSet = func() map[string]string {
	out := map[string]string{}
	for _, item := range codexCredentialTypes {
		out[item.key] = item.typ
	}
	return out
}()

var codexMetadataKeys = []string{
	"codex_account_id", "codex_email", "codex_plan_type",
	"codex_expires_at", "codex_last_refresh", "codex_auth_path",
}

var primaryTokenWriteKeys = map[string]string{
	"cursor":        "session_token",
	"chatgpt":       "access_token",
	"kiro":          "accessToken",
	"trae":          "access_token",
	"blink":         "firebase_refresh_token",
	"openblocklabs": "wos_session",
}

var genericUsageKeys = []string{
	"remaining_credits", "usage_total", "plan_credits", "next_reset_at",
	"days_until_reset", "prompt_credits_limit", "flow_action_credits_limit",
	"prompt_remaining_percent", "flow_action_remaining_percent",
	"usage_models", "usage_breakdowns", "quota_note",
}

var derivedOverviewSecurityKeys = []string{
	"registration_auth_mode", "account_source", "import_method", "registration_executor",
	"last_login_at", "last_login_status", "last_login_auth_mode", "last_login_error",
	"last_login_failure_code", "deactivation_reason", "deactivation_error",
	"deactivation_detected_at", "totp_setup_status", "totp_setup_error", "totp_enabled_at",
	"password_reset_status", "password_reset_error", "password_reset_required",
	"password_reset_at", "email_verification_warning",
}

var securitySummaryKeys = []string{
	"account_source", "import_method", "registration_executor",
	"deactivation_reason", "deactivation_error", "deactivation_detected_at",
	"totp_setup_status", "totp_setup_error", "totp_enabled_at",
	"last_login_at", "last_login_status", "last_login_auth_mode",
	"last_login_failure_code",
}

func isNilOrEmpty(v any) bool {
	if v == nil {
		return true
	}
	if s, ok := v.(string); ok {
		return s == ""
	}
	return false
}

func isNoneOrEmptyContainer(v any) bool {
	if v == nil {
		return true
	}
	switch val := v.(type) {
	case string:
		return val == ""
	case []any:
		return len(val) == 0
	case []string:
		return len(val) == 0
	case []map[string]any:
		return len(val) == 0
	case map[string]any:
		return len(val) == 0
	}
	return false
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func defaultPrimaryTokenKey(platform string) string {
	if key, ok := primaryTokenWriteKeys[platform]; ok {
		return key
	}
	return "access_token"
}

func inferCredentialType(key string) string {
	if t, ok := platformCredentialTypeSet[key]; ok {
		return t
	}
	if t, ok := codexCredentialTypeSet[key]; ok {
		return t
	}
	lower := strings.ToLower(key)
	if strings.Contains(lower, "cookie") {
		return "cookie"
	}
	if strings.Contains(lower, "token") {
		return "token"
	}
	if strings.Contains(lower, "secret") {
		return "secret"
	}
	if strings.Contains(lower, "client") || strings.Contains(lower, "workspace") || strings.HasSuffix(lower, "_id") {
		return "identifier"
	}
	return "credential"
}

func normalizeCredentialRows(platform string, items []map[string]any) []map[string]any {
	order := []string{}
	byKey := map[string]map[string]any{}
	for _, raw := range items {
		key := text(raw["key"])
		value := raw["value"]
		if key == "" || isNilOrEmpty(value) {
			continue
		}
		scope := text(raw["scope"])
		if scope == "" {
			if _, ok := codexCredentialTypeSet[key]; ok {
				scope = "codex"
			} else {
				scope = "platform"
			}
		}
		providerName := text(raw["provider_name"])
		if providerName == "" {
			if scope == "codex" {
				providerName = "openai"
			} else {
				providerName = platform
			}
		}
		credType := text(raw["credential_type"])
		if credType == "" {
			credType = inferCredentialType(key)
		}
		tuple := scope + "\x00" + providerName + "\x00" + key
		item := map[string]any{
			"scope":           scope,
			"provider_name":   providerName,
			"credential_type": credType,
			"key":             key,
			"value":           text(value),
			"is_primary":      pyTruthy(raw["is_primary"]),
			"source":          text(raw["source"]),
			"metadata":        safeDict(raw["metadata"]),
		}
		if _, exists := byKey[tuple]; !exists {
			order = append(order, tuple)
		}
		byKey[tuple] = item
	}
	// find primary key among platform rows
	primaryKey := ""
	platformRows := []map[string]any{}
	for _, tuple := range order {
		item := byKey[tuple]
		if item["scope"] == "platform" {
			platformRows = append(platformRows, item)
			if primaryKey == "" && pyTruthy(item["is_primary"]) {
				primaryKey = text(item["key"])
			}
		}
	}
	if primaryKey == "" && len(platformRows) > 0 {
		preferred := defaultPrimaryTokenKey(platform)
		for _, item := range platformRows {
			if text(item["key"]) == preferred {
				primaryKey = preferred
				break
			}
		}
	}
	if primaryKey != "" {
		for _, item := range platformRows {
			item["is_primary"] = text(item["key"]) == primaryKey
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, tuple := range order {
		out = append(out, byKey[tuple])
	}
	return out
}

func credentialRowsFromExtra(platform string, extra map[string]any, primaryToken, source string) []map[string]any {
	rows := []map[string]any{}
	preferred := defaultPrimaryTokenKey(platform)
	if primaryToken != "" && isNilOrEmpty(extra[preferred]) {
		rows = append(rows, map[string]any{
			"scope": "platform", "provider_name": platform, "credential_type": "token",
			"key": preferred, "value": primaryToken, "is_primary": false,
			"source": source, "metadata": map[string]any{},
		})
	}
	for _, item := range platformCredentialTypes {
		if v := extra[item.key]; !isNilOrEmpty(v) {
			rows = append(rows, map[string]any{
				"scope": "platform", "provider_name": platform, "credential_type": item.typ,
				"key": item.key, "value": v, "is_primary": false,
				"source": source, "metadata": map[string]any{},
			})
		}
	}
	for _, item := range codexCredentialTypes {
		if v := extra[item.key]; !isNilOrEmpty(v) {
			rows = append(rows, map[string]any{
				"scope": "codex", "provider_name": "openai", "credential_type": item.typ,
				"key": item.key, "value": v, "is_primary": item.key == "codex_access_token",
				"source": source, "metadata": map[string]any{},
			})
		}
	}
	return normalizeCredentialRows(platform, rows)
}

func upsertCredentials(q querier, accountID int, platform string, rows []map[string]any) bool {
	normalized := normalizeCredentialRows(platform, rows)
	if len(normalized) == 0 {
		return false
	}
	now := nowDB()
	primaryScopes := map[string][2]string{}
	for _, item := range normalized {
		if pyTruthy(item["is_primary"]) {
			primaryScopes[text(item["scope"])+"\x00"+text(item["provider_name"])] = [2]string{text(item["scope"]), text(item["provider_name"])}
		}
	}
	for _, sc := range primaryScopes {
		_, _ = q.Exec("UPDATE account_auth_credentials SET is_primary=0, updated_at=? WHERE account_id=? AND scope=? AND provider_name=? AND is_primary=1",
			now, accountID, sc[0], sc[1])
	}
	hasCodex := false
	for _, item := range normalized {
		scope := text(item["scope"])
		providerName := text(item["provider_name"])
		key := text(item["key"])
		existing := queryOneRow(q, "SELECT id FROM account_auth_credentials WHERE account_id=? AND scope=? AND provider_name=? AND key=? LIMIT 1",
			accountID, scope, providerName, key)
		metaJSON := compactJSON(safeDict(item["metadata"]))
		if existing == nil {
			_, _ = q.Exec(`INSERT INTO account_auth_credentials(account_id, scope, provider_name, credential_type, key, value, is_primary, source, metadata_json, created_at, updated_at)
				VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
				accountID, scope, providerName, text(item["credential_type"]), key, text(item["value"]),
				boolInt(pyTruthy(item["is_primary"])), text(item["source"]), metaJSON, now, now)
		} else {
			_, _ = q.Exec(`UPDATE account_auth_credentials SET credential_type=?, value=?, is_primary=?, source=?, metadata_json=?, updated_at=? WHERE id=?`,
				text(item["credential_type"]), text(item["value"]), boolInt(pyTruthy(item["is_primary"])),
				text(item["source"]), metaJSON, now, int64Field(existing["id"]))
		}
		if scope == "codex" {
			hasCodex = true
		}
	}
	return hasCodex
}

func int64Field(v any) int64 {
	switch val := v.(type) {
	case int64:
		return val
	case int:
		return int64(val)
	case float64:
		return int64(val)
	case string:
		n, _ := parseInt64(val)
		return n
	}
	return 0
}

func parseInt64(s string) (int64, error) {
	var n int64
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &n)
	return n, err
}

func preservePreviousAccessToken(q querier, accountID int, platform string, newToken any) {
	incoming := text(newToken)
	if accountID <= 0 || incoming == "" {
		return
	}
	existing := queryOneRow(q, "SELECT id, provider_name, value, source FROM account_auth_credentials WHERE account_id=? AND scope='platform' AND key IN ('access_token','accessToken') ORDER BY id LIMIT 1", accountID)
	if existing == nil {
		return
	}
	previous := text(existing["value"])
	if previous == "" || previous == incoming {
		return
	}
	backup := queryOneRow(q, "SELECT id FROM account_auth_credentials WHERE account_id=? AND scope='platform' AND key='access_token_previous' LIMIT 1", accountID)
	providerName := firstText(existing["provider_name"], platform, "chatgpt")
	source := text(existing["source"])
	if source == "" {
		source = "backup"
	}
	now := nowDB()
	if backup == nil {
		_, _ = q.Exec(`INSERT INTO account_auth_credentials(account_id, scope, provider_name, credential_type, key, value, is_primary, source, metadata_json, created_at, updated_at)
			VALUES(?,?,?,?,?,?,0,?,?,?,?)`,
			accountID, "platform", providerName, "token", "access_token_previous", previous, source, "{}", now, now)
	} else {
		_, _ = q.Exec("UPDATE account_auth_credentials SET value=?, updated_at=? WHERE id=?", previous, now, int64Field(backup["id"]))
	}
}

func mergeMaps(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func providerAccountsFromExtra(extra map[string]any) []map[string]any {
	items := safeList(extra["provider_accounts"])
	identity := safeDict(extra["identity"])
	if pa, ok := identity["provider_account"].(map[string]any); ok {
		items = append(items, pa)
	}
	identityMailbox := safeDict(identity["mailbox"])
	mailbox := identityMailbox
	if len(mailbox) == 0 {
		mailbox = safeDict(extra["verification_mailbox"])
	}
	if len(mailbox) > 0 {
		items = append(items, map[string]any{
			"provider_type":    "mailbox",
			"provider_name":    mailbox["provider"],
			"login_identifier": mailbox["email"],
			"display_name":     mailbox["email"],
			"metadata":         map[string]any{"account_id": mailbox["account_id"]},
		})
	}
	order := []string{}
	byKey := map[string]map[string]any{}
	for _, raw := range items {
		item := safeDict(raw)
		providerType := text(item["provider_type"])
		if providerType == "" {
			providerType = "mailbox"
		}
		providerName := firstText(item["provider_name"], item["provider"])
		loginIdentifier := firstText(item["login_identifier"], item["email"], item["username"])
		tuple := providerType + "\x00" + providerName + "\x00" + loginIdentifier
		previous := byKey[tuple]
		if previous == nil {
			previous = map[string]any{}
		}
		credentials := mergeMaps(safeDict(previous["credentials"]), safeDict(item["credentials"]))
		metadata := mergeMaps(safeDict(previous["metadata"]), safeDict(item["metadata"]))
		for _, field := range []string{"email", "username", "account_id", "api_url", "login_url", "auth_type"} {
			if v := item[field]; !isNilOrEmpty(v) {
				if _, exists := metadata[field]; !exists {
					metadata[field] = v
				}
			}
		}
		displayName := firstText(item["display_name"], loginIdentifier, providerName)
		if previous == nil || byKey[tuple] == nil {
			order = append(order, tuple)
		}
		byKey[tuple] = map[string]any{
			"provider_type":    providerType,
			"provider_name":    providerName,
			"login_identifier": loginIdentifier,
			"display_name":     displayName,
			"credentials":      credentials,
			"metadata":         metadata,
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, tuple := range order {
		out = append(out, byKey[tuple])
	}
	return out
}

func providerResourcesFromExtra(extra map[string]any) []map[string]any {
	items := safeList(extra["provider_resources"])
	identity := safeDict(extra["identity"])
	if pr, ok := identity["provider_resource"].(map[string]any); ok {
		items = append(items, pr)
	}
	identityMailbox := safeDict(identity["mailbox"])
	mailbox := identityMailbox
	if len(mailbox) == 0 {
		mailbox = safeDict(extra["verification_mailbox"])
	}
	if len(mailbox) > 0 {
		items = append(items, map[string]any{
			"provider_type":       "mailbox",
			"provider_name":       mailbox["provider"],
			"resource_type":       "mailbox",
			"resource_identifier": mailbox["account_id"],
			"handle":              mailbox["email"],
			"display_name":        mailbox["email"],
			"metadata":            map[string]any{"account_id": mailbox["account_id"], "email": mailbox["email"]},
		})
	}
	order := []string{}
	byKey := map[string]map[string]any{}
	for _, raw := range items {
		item := safeDict(raw)
		providerType := text(item["provider_type"])
		if providerType == "" {
			providerType = "mailbox"
		}
		providerName := firstText(item["provider_name"], item["provider"])
		resourceType := text(item["resource_type"])
		if resourceType == "" {
			resourceType = "resource"
		}
		resourceIdentifier := firstText(item["resource_identifier"], item["account_id"], item["external_id"], item["id"])
		handle := firstText(item["handle"], item["email"], item["address"])
		metadata := safeDict(item["metadata"])
		for _, field := range []string{"email", "account_id", "address", "api_url"} {
			if v := item[field]; !isNilOrEmpty(v) {
				if _, exists := metadata[field]; !exists {
					metadata[field] = v
				}
			}
		}
		keyPart := resourceIdentifier
		if keyPart == "" {
			keyPart = handle
		}
		tuple := providerType + "\x00" + providerName + "\x00" + resourceType + "\x00" + keyPart
		displayName := firstText(item["display_name"], handle, resourceIdentifier)
		if _, exists := byKey[tuple]; !exists {
			order = append(order, tuple)
		}
		byKey[tuple] = map[string]any{
			"provider_type":       providerType,
			"provider_name":       providerName,
			"resource_type":       resourceType,
			"resource_identifier": resourceIdentifier,
			"handle":              handle,
			"display_name":        displayName,
			"metadata":            metadata,
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, tuple := range order {
		out = append(out, byKey[tuple])
	}
	return out
}

func toAnySliceOfMaps(items []map[string]any) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

func mergeProviderAccounts(existing, incoming []map[string]any, preferExisting bool) []map[string]any {
	ordered := []any{}
	if preferExisting {
		ordered = append(ordered, toAnySliceOfMaps(incoming)...)
		ordered = append(ordered, toAnySliceOfMaps(existing)...)
	} else {
		ordered = append(ordered, toAnySliceOfMaps(existing)...)
		ordered = append(ordered, toAnySliceOfMaps(incoming)...)
	}
	return providerAccountsFromExtra(map[string]any{"provider_accounts": ordered})
}

func mergeProviderResources(existing, incoming []map[string]any, preferExisting bool) []map[string]any {
	ordered := []any{}
	if preferExisting {
		ordered = append(ordered, toAnySliceOfMaps(incoming)...)
		ordered = append(ordered, toAnySliceOfMaps(existing)...)
	} else {
		ordered = append(ordered, toAnySliceOfMaps(existing)...)
		ordered = append(ordered, toAnySliceOfMaps(incoming)...)
	}
	return providerResourcesFromExtra(map[string]any{"provider_resources": ordered})
}

func replaceProviderRelations(q querier, accountID int, providerAccounts, providerResources []map[string]any) {
	_, _ = q.Exec("DELETE FROM provider_resources WHERE account_id=?", accountID)
	_, _ = q.Exec("DELETE FROM provider_accounts WHERE account_id=?", accountID)
	now := nowDB()
	for _, item := range providerAccounts {
		_, _ = q.Exec(`INSERT INTO provider_accounts(account_id, provider_type, provider_name, login_identifier, display_name, credentials_json, metadata_json, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`,
			accountID, text(item["provider_type"]), text(item["provider_name"]), text(item["login_identifier"]),
			text(item["display_name"]), compactJSON(safeDict(item["credentials"])), compactJSON(safeDict(item["metadata"])), now, now)
	}
	for _, item := range providerResources {
		_, _ = q.Exec(`INSERT INTO provider_resources(account_id, provider_type, provider_name, resource_type, resource_identifier, handle, display_name, metadata_json, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			accountID, text(item["provider_type"]), text(item["provider_name"]), text(item["resource_type"]),
			text(item["resource_identifier"]), text(item["handle"]), text(item["display_name"]),
			compactJSON(safeDict(item["metadata"])), now, now)
	}
}

func sanitizeMapOrEmpty(v any) map[string]any {
	got := sanitizePhoneData(v, "")
	if m, ok := got.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func extractUsagePayload(summary map[string]any) map[string]any {
	for _, key := range []string{"chatgpt_usage", "wham_usage", "usage"} {
		if v, ok := summary[key].(map[string]any); ok && len(v) > 0 {
			return sanitizeMapOrEmpty(v)
		}
	}
	if v, ok := summary["usage_summary"].(map[string]any); ok && len(v) > 0 {
		return sanitizeMapOrEmpty(v)
	}
	generic := map[string]any{}
	for _, key := range genericUsageKeys {
		if v, exists := summary[key]; exists && !isNoneOrEmptyContainer(v) {
			generic[key] = v
		}
	}
	if len(generic) > 0 {
		return sanitizeMapOrEmpty(generic)
	}
	return nil
}

func usageWindow(raw map[string]any) map[string]any {
	rateLimit := safeDict(raw["rate_limit"])
	pw := safeDict(rateLimit["primary_window"])
	if len(pw) > 0 {
		return pw
	}
	return safeDict(raw["primary_window"])
}

func normalizePlanState(v any) string {
	raw := strings.ToLower(text(v))
	if raw == "" {
		return ""
	}
	switch raw {
	case "trial", "trialing", "free_trial", "trial-active", "trial_active":
		return "trial"
	case "expired", "cancelled", "canceled", "inactive", "ended", "invalid", "banned":
		return "expired"
	case "free", "basic", "starter", "hobby":
		return "free"
	case "eligible", "trial_eligible":
		return "eligible"
	}
	for _, token := range []string{"pro", "plus", "premium", "paid", "student", "team", "business", "enterprise", "member"} {
		if strings.Contains(raw, token) {
			return "subscribed"
		}
	}
	return raw
}

func canonicalPlanType(platform string, v any) string {
	raw := text(v)
	lowered := strings.ToLower(raw)
	if lowered == "" {
		return ""
	}
	if platform == "chatgpt" {
		for _, token := range []string{"team", "enterprise", "business"} {
			if strings.Contains(lowered, token) {
				return "team"
			}
		}
		for _, token := range []string{"plus", "pro", "premium", "paid"} {
			if strings.Contains(lowered, token) {
				return "plus"
			}
		}
		for _, token := range []string{"free", "basic", "starter"} {
			if strings.Contains(lowered, token) {
				return "free"
			}
		}
	}
	return lowered
}

func deriveDisplayStatus(lifecycleStatus, validityStatus, planState string) string {
	if validityStatus == "deactivated" || lifecycleStatus == "deactivated" {
		return "deactivated"
	}
	if validityStatus == "invalid" {
		return "invalid"
	}
	if lifecycleStatus == "expired" || planState == "expired" {
		return "expired"
	}
	if planState == "subscribed" {
		return "subscribed"
	}
	if planState == "trial" {
		return "trial"
	}
	if planState == "free" && (lifecycleStatus == "trial" || lifecycleStatus == "subscribed" || lifecycleStatus == "expired") {
		return "registered"
	}
	if lifecycleStatus != "" {
		return lifecycleStatus
	}
	return "registered"
}

func profilePlanType(profile any) string {
	data := safeDict(profile)
	for _, key := range []string{"planType", "plan_type", "plan", "plan_name", "membership_type", "individual_membership_type", "subscription_status"} {
		if value := text(data[key]); value != "" {
			return value
		}
	}
	return ""
}

func jwtPlanClaim(token any) string {
	raw := strings.TrimSpace(strOf(token))
	if strings.Count(raw, ".") < 2 {
		return ""
	}
	decoded := decodeJWTPayload(raw)
	auth := safeDict(decoded["https://api.openai.com/auth"])
	if len(auth) == 0 {
		return ""
	}
	return firstText(auth["chatgpt_plan_type"], auth["plan_type"])
}

func recoverLifecycleStatusForValidAccount(graph map[string]any) string {
	overview := safeDict(graph["overview"])
	lifecycleStatus := text(firstText(overview["lifecycle_status"], graph["lifecycle_status"]))
	planState := normalizePlanState(firstText(overview["plan_state"], graph["plan_state"]))
	if lifecycleStatus == "invalid" || lifecycleStatus == "deactivated" {
		switch planState {
		case "trial", "subscribed", "expired":
			return planState
		}
		return "registered"
	}
	switch lifecycleStatus {
	case "trial", "subscribed", "expired":
		if planState == "free" {
			return "registered"
		}
		if planState == "trial" || planState == "subscribed" || planState == "expired" {
			return planState
		}
	}
	if lifecycleStatus != "" {
		return lifecycleStatus
	}
	return "registered"
}

// subscriptionState is a loaded/mutated account_subscription row.
type subscriptionState struct {
	PlanType     string
	PlanState    string
	Source       string
	TrialEndTime int
	CashierURL   string
	RawJSON      string
	CheckedAt    any
	Exists       bool
}

func loadSubscription(q querier, accountID int) *subscriptionState {
	row := queryOneRow(q, "SELECT plan_type, plan_state, source, trial_end_time, cashier_url, raw_json, checked_at FROM account_subscription WHERE account_id=?", accountID)
	if row == nil {
		return nil
	}
	return &subscriptionState{
		PlanType:     text(row["plan_type"]),
		PlanState:    text(row["plan_state"]),
		Source:       text(row["source"]),
		TrialEndTime: intOrZero(row["trial_end_time"]),
		CashierURL:   text(row["cashier_url"]),
		RawJSON:      text(row["raw_json"]),
		CheckedAt:    row["checked_at"],
		Exists:       true,
	}
}

func intOrZero(v any) int {
	switch val := v.(type) {
	case int:
		return val
	case int64:
		return int(val)
	case float64:
		return int(val)
	case string:
		n, _ := parseInt64(val)
		return int(n)
	}
	return 0
}

func saveSubscription(q querier, accountID int, st *subscriptionState, now string) {
	if st == nil {
		return
	}
	if !st.Exists {
		_, _ = q.Exec(`INSERT INTO account_subscription(account_id, plan_type, plan_state, source, trial_end_time, cashier_url, raw_json, checked_at, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			accountID, st.PlanType, st.PlanState, st.Source, st.TrialEndTime, st.CashierURL, st.RawJSON, st.CheckedAt, now, now)
		st.Exists = true
		return
	}
	_, _ = q.Exec(`UPDATE account_subscription SET plan_type=?, plan_state=?, source=?, trial_end_time=?, cashier_url=?, raw_json=?, checked_at=?, updated_at=? WHERE account_id=?`,
		st.PlanType, st.PlanState, st.Source, st.TrialEndTime, st.CashierURL, st.RawJSON, st.CheckedAt, now, accountID)
}

func upsertSubscription(q querier, accountID int, platform, lifecycleStatus string, summary map[string]any, usageRaw map[string]any) *subscriptionState {
	usagePlan := text(safeDict(usageRaw)["plan_type"])
	directPlan := firstText(summary["plan_type"], summary["plan"], summary["plan_name"], summary["membership_type"], summary["individual_membership_type"], summary["subscription_status"])
	planCandidate := usagePlan
	if planCandidate == "" {
		planCandidate = directPlan
	}
	hasUpdate := usagePlan != ""
	for _, key := range []string{"plan_type", "plan", "plan_name", "membership_type", "individual_membership_type", "subscription_status", "plan_state", "trial_end_time", "cashier_url", "check_source", "subscription_source", "subscription_raw", "subscription"} {
		if _, ok := summary[key]; ok {
			hasUpdate = true
			break
		}
	}
	st := loadSubscription(q, accountID)
	if st == nil && !hasUpdate {
		return nil
	}
	if st == nil {
		st = &subscriptionState{PlanState: "unknown", RawJSON: "{}"}
	}
	incomingSource := firstText(summary["check_source"], summary["subscription_source"], summary["source"])
	if platform == "chatgpt" && usagePlan != "" && incomingSource == "" {
		incomingSource = "backend-api/wham/usage"
	}
	keepCachedWham := platform == "chatgpt" && usagePlan == "" && directPlan != "" &&
		!strings.Contains(strings.ToLower(incomingSource), "wham/usage") &&
		st.PlanType != "" && strings.Contains(strings.ToLower(st.Source), "wham/usage")
	if keepCachedWham {
		planCandidate = st.PlanType
	}
	if planCandidate != "" {
		st.PlanType = canonicalPlanType(platform, planCandidate)
	}
	explicitState := normalizePlanState(summary["plan_state"])
	normalizedPlan := normalizePlanState(st.PlanType)
	orUnknown := func(s string) string {
		if s == "" {
			return "unknown"
		}
		return s
	}
	if usagePlan != "" || keepCachedWham {
		st.PlanState = orUnknown(normalizedPlan)
	} else if explicitState != "" {
		st.PlanState = explicitState
	} else if planCandidate != "" {
		st.PlanState = orUnknown(normalizedPlan)
	} else if (lifecycleStatus == "trial" || lifecycleStatus == "subscribed" || lifecycleStatus == "expired") && st.PlanState == "unknown" {
		st.PlanState = lifecycleStatus
	}
	if _, ok := summary["trial_end_time"]; ok {
		st.TrialEndTime = timestampOf(summary["trial_end_time"])
	}
	if _, ok := summary["cashier_url"]; ok {
		st.CashierURL = text(summary["cashier_url"])
	}
	if incomingSource != "" && !keepCachedWham {
		st.Source = incomingSource
	}
	var rawVal any
	if _, ok := summary["subscription_raw"].(map[string]any); ok {
		rawVal = summary["subscription_raw"]
	} else if v, ok := summary["subscription"].(map[string]any); ok {
		rawVal = v
	}
	if rawMap, ok := rawVal.(map[string]any); ok {
		st.RawJSON = compactJSON(sanitizeMapOrEmpty(rawMap))
	}
	if _, ok := summary["checked_at"]; ok && !keepCachedWham {
		if t, ok2 := parseFlexibleTime(summary["checked_at"]); ok2 {
			st.CheckedAt = formatDBTime(t)
		} else {
			st.CheckedAt = nil
		}
	}
	saveSubscription(q, accountID, st, nowDB())
	return st
}

func upsertSecurity(q querier, accountID int, summary map[string]any) {
	profile := safeDict(summary["profile"])
	if len(profile) == 0 {
		profile = safeDict(summary["me"])
	}
	securityRawIsDict := false
	var securityRaw map[string]any
	if m, ok := summary["security_raw"].(map[string]any); ok {
		securityRaw = m
		securityRawIsDict = true
	} else if m, ok := summary["security"].(map[string]any); ok {
		securityRaw = m
		securityRawIsDict = true
	}
	amrList := []any{}
	amrIsList := false
	if l, ok := summary["amr"].([]any); ok {
		amrList = l
		amrIsList = true
	} else if l, ok := summary["amr"].([]string); ok {
		for _, item := range l {
			amrList = append(amrList, item)
		}
		amrIsList = true
	}
	if !amrIsList {
		if l, ok := profile["amr"].([]any); ok {
			amrList = l
			amrIsList = true
		}
	}
	var phoneValue any
	for _, candidate := range []any{summary["phone_number_masked"], summary["phone_number"], profile["phone_number_masked"], profile["phone_number"]} {
		if pyTruthy(candidate) {
			phoneValue = candidate
			break
		}
	}
	hasUpdate := len(profile) > 0 || securityRawIsDict
	for _, key := range []string{"phone_bound", "phone_number_masked", "phone_number", "mfa_enabled", "amr", "registration_auth_mode", "account_source", "import_method", "registration_executor"} {
		if _, ok := summary[key]; ok {
			hasUpdate = true
			break
		}
	}
	row := queryOneRow(q, "SELECT phone_bound, phone_number_masked, mfa_enabled, amr_json, raw_json, checked_at FROM account_security_profile WHERE account_id=?", accountID)
	exists := row != nil
	if !exists && !hasUpdate {
		return
	}
	phoneBound := false
	phoneMasked := ""
	mfaEnabled := false
	amrJSON := "[]"
	rawJSON := "{}"
	checkedAt := any(nil)
	if exists {
		phoneBound = pyTruthy(row["phone_bound"])
		phoneMasked = text(row["phone_number_masked"])
		mfaEnabled = pyTruthy(row["mfa_enabled"])
		amrJSON = text(row["amr_json"])
		if amrJSON == "" {
			amrJSON = "[]"
		}
		rawJSON = text(row["raw_json"])
		if rawJSON == "" {
			rawJSON = "{}"
		}
		checkedAt = row["checked_at"]
	}
	if !isNilOrEmpty(phoneValue) {
		phoneMasked = maskPhone(phoneValue)
		phoneBound = true
	}
	if _, ok := summary["phone_bound"]; ok {
		phoneBound = pyTruthy(summary["phone_bound"])
		if !phoneBound {
			phoneMasked = ""
		}
	}
	if _, ok := summary["mfa_enabled"]; ok {
		mfaEnabled = pyTruthy(summary["mfa_enabled"])
	} else if _, ok := profile["mfa_enabled"]; ok {
		mfaEnabled = pyTruthy(profile["mfa_enabled"])
	} else if amrIsList {
		mfaEnabled = false
		for _, method := range amrList {
			m := strings.ToLower(text(method))
			if m != "pwd" && m != "password" && m != "email" && m != "otp_email" {
				mfaEnabled = true
			}
		}
	}
	if amrIsList {
		out := []any{}
		for _, item := range amrList {
			if s := text(item); s != "" {
				out = append(out, s)
			}
		}
		amrJSON = compactJSON(out)
	}
	rawPayload := parseJSONObjectToMap(rawJSON)
	if securityRawIsDict {
		incoming := map[string]any{}
		for k, v := range securityRaw {
			incoming[k] = v
		}
		var incomingProfile map[string]any
		if p, ok := incoming["profile"].(map[string]any); ok {
			incomingProfile = p
		}
		delete(incoming, "profile")
		for k, v := range incoming {
			rawPayload[k] = v
		}
		if incomingProfile != nil {
			merged := safeDict(rawPayload["profile"])
			for k, v := range incomingProfile {
				merged[k] = v
			}
			rawPayload["profile"] = merged
		}
	}
	if len(profile) > 0 {
		merged := safeDict(rawPayload["profile"])
		for k, v := range profile {
			merged[k] = v
		}
		rawPayload["profile"] = merged
	}
	if v := summary["registration_auth_mode"]; !isNilOrEmpty(v) {
		rawPayload["registration_auth_mode"] = v
	}
	if _, ok := summary["mfa_enabled"]; ok || amrIsList {
		rawPayload["_mfa_observed"] = true
	}
	for _, key := range []string{"phone_bound", "phone_number_masked", "phone_number"} {
		if _, ok := summary[key]; ok {
			rawPayload["_phone_observed"] = true
			break
		}
	}
	for _, key := range securitySummaryKeys {
		if v, ok := summary[key]; ok {
			if isNilOrEmpty(v) {
				delete(rawPayload, key)
			} else {
				rawPayload[key] = v
			}
		}
	}
	if len(rawPayload) > 0 {
		rawJSON = compactJSON(sanitizeMapOrEmpty(rawPayload))
	}
	if _, ok := summary["checked_at"]; ok {
		if t, ok2 := parseFlexibleTime(summary["checked_at"]); ok2 {
			checkedAt = formatDBTime(t)
		} else {
			checkedAt = nil
		}
	}
	now := nowDB()
	if !exists {
		_, _ = q.Exec(`INSERT INTO account_security_profile(account_id, phone_bound, phone_number_masked, mfa_enabled, amr_json, raw_json, checked_at, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`,
			accountID, boolInt(phoneBound), phoneMasked, boolInt(mfaEnabled), amrJSON, rawJSON, checkedAt, now, now)
	} else {
		_, _ = q.Exec(`UPDATE account_security_profile SET phone_bound=?, phone_number_masked=?, mfa_enabled=?, amr_json=?, raw_json=?, checked_at=?, updated_at=? WHERE account_id=?`,
			boolInt(phoneBound), phoneMasked, boolInt(mfaEnabled), amrJSON, rawJSON, checkedAt, now, accountID)
	}
}

func parseJSONObjectToMap(raw string) map[string]any {
	return core.ParseJSONObject(raw)
}

func appendUsageSnapshot(q querier, accountID int, platform string, summary map[string]any, raw map[string]any, subscription *subscriptionState) {
	if len(raw) == 0 {
		return
	}
	window := usageWindow(raw)
	rateLimit := safeDict(raw["rate_limit"])
	subPlan := ""
	if subscription != nil {
		subPlan = subscription.PlanType
	}
	planSource := raw["plan_type"]
	if !pyTruthy(planSource) {
		planSource = subPlan
	}
	if !pyTruthy(planSource) {
		planSource = summary["plan_type"]
	}
	if !pyTruthy(planSource) {
		planSource = summary["plan"]
	}
	planType := canonicalPlanType(platform, planSource)
	usedPercent := toFloatOrNil(raw["used_percent"])
	if usedPercent == nil {
		usedPercent = toFloatOrNil(window["used_percent"])
	}
	limitReached := pyTruthy(raw["limit_reached"]) || pyTruthy(rateLimit["limit_reached"]) || pyTruthy(window["limit_reached"])
	resetSource := raw["reset_at"]
	if !pyTruthy(resetSource) {
		resetSource = window["reset_at"]
	}
	resetAt := timestampOf(resetSource)
	credits := sanitizeMapOrEmpty(safeDict(raw["credits"]))
	var checkedAt string
	if t, ok := parseFlexibleTime(summary["checked_at"]); ok {
		checkedAt = formatDBTime(t)
	} else {
		checkedAt = nowDB()
	}
	provider := text(summary["usage_provider"])
	if provider == "" {
		provider = platform
	}
	var usedArg any
	if usedPercent != nil {
		usedArg = *usedPercent
	}
	now := nowDB()
	_, _ = q.Exec(`INSERT INTO account_usage_snapshot(account_id, provider, plan_type, used_percent, limit_reached, reset_at, credits_json, raw_json, checked_at, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		accountID, provider, planType, usedArg, boolInt(limitReached), resetAt,
		compactJSON(credits), compactJSON(sanitizeMapOrEmpty(raw)), checkedAt, now)
}

func upsertCodexAuth(q querier, accountID int, updates map[string]any, credentialsTouched bool) {
	row := queryOneRow(q, "SELECT codex_email, codex_account_id, codex_plan_type, auth_path, expires_at, last_refresh, has_access_token, has_refresh_token FROM account_codex_auth WHERE account_id=?", accountID)
	exists := row != nil
	if !exists && len(updates) == 0 && !credentialsTouched {
		return
	}
	codexEmail, codexAccountID, codexPlanType, authPath := "", "", "", ""
	var expiresAt, lastRefresh any
	hasAccess, hasRefresh := false, false
	if exists {
		codexEmail = text(row["codex_email"])
		codexAccountID = text(row["codex_account_id"])
		codexPlanType = text(row["codex_plan_type"])
		authPath = text(row["auth_path"])
		expiresAt = row["expires_at"]
		lastRefresh = row["last_refresh"]
		hasAccess = pyTruthy(row["has_access_token"])
		hasRefresh = pyTruthy(row["has_refresh_token"])
	}
	if _, ok := updates["codex_email"]; ok {
		codexEmail = text(updates["codex_email"])
	}
	if _, ok := updates["codex_account_id"]; ok {
		codexAccountID = text(updates["codex_account_id"])
	}
	if _, ok := updates["codex_plan_type"]; ok {
		codexPlanType = strings.ToLower(text(updates["codex_plan_type"]))
	}
	if _, ok := updates["codex_auth_path"]; ok {
		authPath = text(updates["codex_auth_path"])
	}
	if _, ok := updates["codex_expires_at"]; ok {
		if t, ok2 := parseFlexibleTime(updates["codex_expires_at"]); ok2 {
			expiresAt = formatDBTime(t)
		} else {
			expiresAt = nil
		}
	}
	if _, ok := updates["codex_last_refresh"]; ok {
		if t, ok2 := parseFlexibleTime(updates["codex_last_refresh"]); ok2 {
			lastRefresh = formatDBTime(t)
		} else {
			lastRefresh = nil
		}
	}
	credRows := queryRows(q, "SELECT key, value FROM account_auth_credentials WHERE account_id=? AND scope='codex'", accountID)
	populated := map[string]bool{}
	for _, cr := range credRows {
		if text(cr["value"]) != "" {
			populated[text(cr["key"])] = true
		}
	}
	hasAccess = populated["codex_access_token"] || populated["access_token"]
	hasRefresh = populated["codex_refresh_token"] || populated["refresh_token"]
	now := nowDB()
	if !exists {
		_, _ = q.Exec(`INSERT INTO account_codex_auth(account_id, codex_email, codex_account_id, codex_plan_type, auth_path, expires_at, last_refresh, has_access_token, has_refresh_token, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			accountID, codexEmail, codexAccountID, codexPlanType, authPath, expiresAt, lastRefresh, boolInt(hasAccess), boolInt(hasRefresh), now, now)
	} else {
		_, _ = q.Exec(`UPDATE account_codex_auth SET codex_email=?, codex_account_id=?, codex_plan_type=?, auth_path=?, expires_at=?, last_refresh=?, has_access_token=?, has_refresh_token=?, updated_at=? WHERE account_id=?`,
			codexEmail, codexAccountID, codexPlanType, authPath, expiresAt, lastRefresh, boolInt(hasAccess), boolInt(hasRefresh), now, accountID)
	}
}

type statusState struct {
	LifecycleStatus   string
	ValidityStatus    string
	DisplayStatus     string
	RemoteEmail       string
	Region            string
	CheckedAt         any
	LastError         string
	InvalidCheckCount int
	Exists            bool
}

func parseBoolAny(v any) bool { return pyTruthy(v) }

func upsertStatus(q querier, accountID int, lifecycleStatus *string, summary map[string]any, subscription *subscriptionState) {
	row := queryOneRow(q, "SELECT lifecycle_status, validity_status, display_status, remote_email, region, checked_at, last_error, invalid_check_count FROM account_status WHERE account_id=?", accountID)
	st := &statusState{LifecycleStatus: "registered", ValidityStatus: "unknown", DisplayStatus: "registered"}
	if row != nil {
		st.Exists = true
		st.LifecycleStatus = text(row["lifecycle_status"])
		if st.LifecycleStatus == "" {
			st.LifecycleStatus = "registered"
		}
		st.ValidityStatus = text(row["validity_status"])
		if st.ValidityStatus == "" {
			st.ValidityStatus = "unknown"
		}
		st.DisplayStatus = text(row["display_status"])
		if st.DisplayStatus == "" {
			st.DisplayStatus = "registered"
		}
		st.RemoteEmail = text(row["remote_email"])
		st.Region = text(row["region"])
		st.CheckedAt = row["checked_at"]
		st.LastError = text(row["last_error"])
		st.InvalidCheckCount = intOrZero(row["invalid_check_count"])
	}
	if lifecycleStatus != nil && text(*lifecycleStatus) != "" {
		st.LifecycleStatus = text(*lifecycleStatus)
	} else if v := summary["lifecycle_status"]; !isNilOrEmpty(v) {
		st.LifecycleStatus = text(v)
		if st.LifecycleStatus == "" {
			st.LifecycleStatus = "registered"
		}
	}
	explicitValidity := text(summary["validity_status"])
	if explicitValidity == "deactivated" {
		st.ValidityStatus = "deactivated"
	} else if validVal, hasValid := summary["valid"]; hasValid {
		if pyTruthy(validVal) {
			st.ValidityStatus = "valid"
			st.InvalidCheckCount = 0
			_, hasLastErr := summary["last_error"]
			_, hasCheckErr := summary["check_error"]
			if !hasLastErr && !hasCheckErr {
				st.LastError = ""
			}
		} else {
			st.ValidityStatus = "invalid"
			if pyTruthy(summary["_track_invalid_attempt"]) {
				n := st.InvalidCheckCount
				if n < 0 {
					n = 0
				}
				n++
				if n > 2 {
					n = 2
				}
				st.InvalidCheckCount = n
			}
		}
	} else if explicitValidity != "" {
		st.ValidityStatus = explicitValidity
	} else if st.LifecycleStatus == "invalid" || st.LifecycleStatus == "deactivated" {
		st.ValidityStatus = st.LifecycleStatus
	}
	if st.ValidityStatus == "deactivated" && st.InvalidCheckCount < 2 {
		st.InvalidCheckCount = 2
	}
	if _, ok := summary["remote_email"]; ok {
		st.RemoteEmail = text(summary["remote_email"])
	}
	if _, ok := summary["region"]; ok {
		st.Region = text(summary["region"])
	}
	if _, ok := summary["checked_at"]; ok {
		if t, ok2 := parseFlexibleTime(summary["checked_at"]); ok2 {
			st.CheckedAt = formatDBTime(t)
		} else {
			st.CheckedAt = nil
		}
	}
	if _, ok := summary["last_error"]; ok {
		st.LastError = firstText(summary["last_error"], summary["check_error"])
	} else if _, ok := summary["check_error"]; ok {
		st.LastError = firstText(summary["last_error"], summary["check_error"])
	}
	planState := "unknown"
	if subscription != nil && subscription.PlanState != "" {
		planState = subscription.PlanState
	}
	observedUsage := extractUsagePayload(summary)
	observedPlan := text(safeDict(observedUsage)["plan_type"]) != ""
	if !observedPlan {
		for _, key := range []string{"plan_type", "plan", "plan_name", "membership_type", "individual_membership_type", "subscription_status", "plan_state"} {
			if v, ok := summary[key]; ok && !isNilOrEmpty(v) {
				observedPlan = true
				break
			}
		}
	}
	if st.ValidityStatus == "valid" && observedPlan {
		lc := st.LifecycleStatus
		switch {
		case planState == "free" && (lc == "trial" || lc == "subscribed" || lc == "expired"):
			st.LifecycleStatus = "registered"
		case planState == "subscribed" && (lc == "trial" || lc == "expired"):
			st.LifecycleStatus = "subscribed"
		case planState == "trial" && (lc == "subscribed" || lc == "expired"):
			st.LifecycleStatus = "trial"
		case planState == "expired":
			st.LifecycleStatus = "expired"
		}
	}
	st.DisplayStatus = deriveDisplayStatus(st.LifecycleStatus, st.ValidityStatus, planState)
	now := nowDB()
	if !st.Exists {
		_, _ = q.Exec(`INSERT INTO account_status(account_id, lifecycle_status, validity_status, display_status, remote_email, region, checked_at, last_error, invalid_check_count, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			accountID, st.LifecycleStatus, st.ValidityStatus, st.DisplayStatus, st.RemoteEmail, st.Region, st.CheckedAt, st.LastError, st.InvalidCheckCount, now, now)
	} else {
		_, _ = q.Exec(`UPDATE account_status SET lifecycle_status=?, validity_status=?, display_status=?, remote_email=?, region=?, checked_at=?, last_error=?, invalid_check_count=?, updated_at=? WHERE account_id=?`,
			st.LifecycleStatus, st.ValidityStatus, st.DisplayStatus, st.RemoteEmail, st.Region, st.CheckedAt, st.LastError, st.InvalidCheckCount, now, accountID)
	}
}

func applyStructuredUpdates(q querier, accountID int, platform string, lifecycleStatus *string, summary map[string]any, credentialRows []map[string]any, codexUpdates map[string]any) {
	if accountID <= 0 {
		return
	}
	if summary == nil {
		summary = map[string]any{}
	} else {
		summary = safeDict(summary)
	}
	if credentialRows == nil {
		credentialRows = []map[string]any{}
	}
	for _, row := range credentialRows {
		key := text(row["key"])
		if key == "access_token" || key == "accessToken" {
			preservePreviousAccessToken(q, accountID, platform, row["value"])
			break
		}
	}
	totpSecretSaved := false
	for _, row := range credentialRows {
		if text(row["key"]) == "totp_secret" && !isNilOrEmpty(row["value"]) {
			totpSecretSaved = true
			break
		}
	}
	if totpSecretSaved {
		summary["mfa_enabled"] = true
	}
	credentialsTouched := upsertCredentials(q, accountID, platform, credentialRows)
	if totpSecretSaved {
		_, _ = q.Exec("DELETE FROM account_auth_credentials WHERE account_id=? AND scope='platform' AND key='totp_pending_enrollment'", accountID)
	}
	usageRaw := extractUsagePayload(summary)
	existingStatus := queryOneRow(q, "SELECT lifecycle_status FROM account_status WHERE account_id=?", accountID)
	effectiveLifecycle := ""
	if lifecycleStatus != nil {
		effectiveLifecycle = text(*lifecycleStatus)
	}
	if effectiveLifecycle == "" {
		effectiveLifecycle = text(summary["lifecycle_status"])
	}
	if effectiveLifecycle == "" && existingStatus != nil {
		effectiveLifecycle = text(existingStatus["lifecycle_status"])
	}
	if effectiveLifecycle == "" {
		effectiveLifecycle = "registered"
	}
	subscription := upsertSubscription(q, accountID, platform, effectiveLifecycle, summary, usageRaw)
	upsertSecurity(q, accountID, summary)
	appendUsageSnapshot(q, accountID, platform, summary, usageRaw, subscription)
	if subscription == nil {
		subscription = loadSubscription(q, accountID)
	}
	upsertCodexAuth(q, accountID, codexUpdates, credentialsTouched)
	upsertStatus(q, accountID, lifecycleStatus, summary, subscription)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
