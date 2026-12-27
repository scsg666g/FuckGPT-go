package accounts

import (
	"database/sql"
	"strings"

	"fuckgpt-go/internal/core"
)

type graphPatch struct {
	HasLifecycleStatus       bool
	LifecycleStatus          any
	HasPrimaryToken          bool
	PrimaryToken             string
	HasCashierURL            bool
	CashierURL               string
	HasRegion                bool
	Region                   string
	HasTrialEndTime          bool
	TrialEndTime             int
	HasSummaryUpdates        bool
	SummaryUpdates           map[string]any
	HasCredentialUpdates     bool
	CredentialUpdates        map[string]any
	ReplaceCredentialKeys    []string
	HasProviderAccounts      bool
	ProviderAccounts         []any
	HasProviderResources     bool
	ProviderResources        []any
	ReplaceProviderAccounts  bool
	ReplaceProviderResources bool
}

func toMapSlice(items []any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, safeDict(item))
	}
	return out
}

func patchAccountGraphTx(tx querier, accountID int, platform string, patch graphPatch) error {
	if accountID <= 0 {
		return nil
	}
	summary := map[string]any{}
	if patch.HasSummaryUpdates {
		summary = safeDict(patch.SummaryUpdates)
	}
	if patch.HasCashierURL {
		summary["cashier_url"] = patch.CashierURL
	}
	if patch.HasRegion {
		summary["region"] = patch.Region
	}
	if patch.HasTrialEndTime {
		summary["trial_end_time"] = patch.TrialEndTime
	}
	updates := map[string]any{}
	if patch.HasCredentialUpdates {
		updates = safeDict(patch.CredentialUpdates)
	}
	incomingAccess := updates["access_token"]
	if !pyTruthy(incomingAccess) {
		incomingAccess = updates["accessToken"]
	}
	if pyTruthy(incomingAccess) {
		preservePreviousAccessToken(tx, accountID, platform, incomingAccess)
	}
	if len(patch.ReplaceCredentialKeys) > 0 {
		keys := []string{}
		for _, key := range patch.ReplaceCredentialKeys {
			if k := text(key); k != "" {
				keys = append(keys, k)
			}
		}
		if len(keys) > 0 {
			args := []any{accountID}
			for _, k := range keys {
				args = append(args, k)
			}
			_, _ = tx.Exec("DELETE FROM account_auth_credentials WHERE account_id=? AND scope='platform' AND key IN ("+placeholders(len(keys))+")", args...)
		}
	}
	codexUpdates := map[string]any{}
	for _, key := range codexMetadataKeys {
		if v, ok := updates[key]; ok {
			codexUpdates[key] = v
		}
	}
	rows := credentialRowsFromExtra(platform, updates, "", "runtime.patch")
	if patch.HasPrimaryToken && text(patch.PrimaryToken) != "" {
		key := defaultPrimaryTokenKey(platform)
		current := queryOneRow(tx, "SELECT key FROM account_auth_credentials WHERE account_id=? AND scope='platform' AND is_primary=1 LIMIT 1", accountID)
		if current != nil && text(current["key"]) != "" {
			key = text(current["key"])
		}
		rows = append(rows, map[string]any{
			"scope": "platform", "provider_name": platform, "credential_type": "token",
			"key": key, "value": patch.PrimaryToken, "is_primary": true,
			"source": "accounts.api", "metadata": map[string]any{},
		})
	}
	var lifecyclePtr *string
	if patch.HasLifecycleStatus && patch.LifecycleStatus != nil {
		s := text(patch.LifecycleStatus)
		lifecyclePtr = &s
	}
	applyStructuredUpdates(tx, accountID, platform, lifecyclePtr, summary, rows, codexUpdates)

	if patch.HasProviderAccounts || patch.HasProviderResources {
		current := loadAccountGraphs(tx, []int{accountID}, false)[accountID]
		currentAccounts := []map[string]any{}
		currentResources := []map[string]any{}
		if current != nil {
			currentAccounts = toMapSlice(safeList(current["provider_accounts"]))
			currentResources = toMapSlice(safeList(current["provider_resources"]))
		}
		nextAccounts := currentAccounts
		nextResources := currentResources
		if patch.HasProviderAccounts {
			normalized := providerAccountsFromExtra(map[string]any{"provider_accounts": patch.ProviderAccounts})
			if patch.ReplaceProviderAccounts {
				nextAccounts = normalized
			} else {
				nextAccounts = mergeProviderAccounts(currentAccounts, normalized, false)
			}
		}
		if patch.HasProviderResources {
			normalized := providerResourcesFromExtra(map[string]any{"provider_resources": patch.ProviderResources})
			if patch.ReplaceProviderResources {
				nextResources = normalized
			} else {
				nextResources = mergeProviderResources(currentResources, normalized, false)
			}
		}
		replaceProviderRelations(tx, accountID, nextAccounts, nextResources)
	}
	return nil
}

func syncAccountGraphTx(tx querier, accountID int, platform string) {
	applyStructuredUpdates(tx, accountID, platform, nil, map[string]any{}, nil, nil)
}

func syncPlatformAccountGraphTx(tx querier, accountID int, platform string, extra map[string]any, token, region, statusValue string, trialEndTime int) {
	if accountID <= 0 {
		return
	}
	if extra == nil {
		extra = map[string]any{}
	}
	current := loadAccountGraphs(tx, []int{accountID}, false)[accountID]
	summary := safeDict(extra["account_overview"])
	for _, key := range []string{
		"valid", "validity_status", "checked_at", "check_source", "subscription_source", "remote_email",
		"region", "plan", "plan_name", "plan_type", "plan_state", "phone_bound", "phone_number_masked",
		"phone_number", "mfa_enabled", "amr", "chatgpt_usage", "wham_usage", "usage", "usage_summary",
		"usage_provider", "subscription", "subscription_raw", "security", "security_raw",
		"last_error", "check_error", "totp_setup_status", "totp_setup_error",
	} {
		if v, ok := extra[key]; ok {
			summary[key] = v
		}
	}
	if trialEndTime != 0 {
		summary["trial_end_time"] = trialEndTime
	} else if v, ok := extra["trial_end_time"]; ok {
		summary["trial_end_time"] = core.ToInt(v, 0)
	}
	if v, ok := extra["cashier_url"]; ok {
		summary["cashier_url"] = v
	}
	if region != "" {
		summary["region"] = region
	}
	for _, key := range []string{"profile", "registration_auth_mode", "account_source", "import_method", "registration_executor"} {
		if v, ok := extra[key]; ok {
			if _, exists := summary[key]; !exists {
				summary[key] = v
			}
		}
	}
	profile := safeDict(summary["profile"])
	if pyTruthy(profile["email"]) && !pyTruthy(summary["remote_email"]) {
		summary["remote_email"] = profile["email"]
	}
	hasPlan := false
	for _, key := range []string{"plan_type", "plan", "plan_name", "membership_type"} {
		if !isNilOrEmpty(summary[key]) {
			hasPlan = true
			break
		}
	}
	if !hasPlan {
		profilePlan := profilePlanType(profile)
		tokenPlan := ""
		if profilePlan == "" {
			tokenPlan = jwtPlanClaim(extra["access_token"])
		}
		fallback := profilePlan
		if fallback == "" {
			fallback = tokenPlan
		}
		if fallback != "" {
			summary["plan_type"] = fallback
			if !pyTruthy(summary["subscription_source"]) {
				if profilePlan != "" {
					summary["subscription_source"] = "profile"
				} else {
					summary["subscription_source"] = "access_token"
				}
			}
		}
	}
	var lifecyclePtr *string
	if s := text(statusValue); s != "" {
		lifecyclePtr = &s
	}
	rows := credentialRowsFromExtra(platform, extra, token, "registration")
	codexUpdates := map[string]any{}
	for _, key := range codexMetadataKeys {
		if v, ok := extra[key]; ok {
			codexUpdates[key] = v
		}
	}
	applyStructuredUpdates(tx, accountID, platform, lifecyclePtr, summary, rows, codexUpdates)

	incomingAccounts := providerAccountsFromExtra(extra)
	incomingResources := providerResourcesFromExtra(extra)
	if len(incomingAccounts) > 0 || len(incomingResources) > 0 {
		currentAccounts := []map[string]any{}
		currentResources := []map[string]any{}
		if current != nil {
			currentAccounts = toMapSlice(safeList(current["provider_accounts"]))
			currentResources = toMapSlice(safeList(current["provider_resources"]))
		}
		providerAccounts := mergeProviderAccounts(currentAccounts, incomingAccounts, false)
		providerResources := mergeProviderResources(currentResources, incomingResources, false)
		replaceProviderRelations(tx, accountID, providerAccounts, providerResources)
	}
}

func backfillPlanMetadata(tx querier, accountIDs []int) int {
	if len(accountIDs) == 0 {
		return 0
	}
	args := intArgs(accountIDs)
	models := queryRows(tx, "SELECT id, platform FROM accounts WHERE id IN ("+placeholders(len(accountIDs))+") AND platform='chatgpt'", args...)
	if len(models) == 0 {
		return 0
	}
	changed := 0
	for _, model := range models {
		accountID := intOrZero(model["id"])
		if accountID <= 0 {
			continue
		}
		sub := loadSubscription(tx, accountID)
		if sub != nil && text(sub.PlanType) != "" && text(sub.PlanState) != "" && text(sub.PlanState) != "unknown" {
			continue
		}
		planRaw := ""
		source := ""
		securityRow := queryOneRow(tx, "SELECT raw_json FROM account_security_profile WHERE account_id=?", accountID)
		if securityRow != nil {
			securityRaw := core.ParseJSONObject(text(securityRow["raw_json"]))
			planRaw = profilePlanType(securityRaw["profile"])
			if planRaw != "" {
				source = "profile"
			}
		}
		if planRaw == "" {
			cred := queryOneRow(tx, "SELECT value FROM account_auth_credentials WHERE account_id=? AND scope='platform' AND key IN ('access_token','accessToken') ORDER BY id DESC LIMIT 1", accountID)
			if cred != nil {
				planRaw = jwtPlanClaim(cred["value"])
				if planRaw != "" {
					source = "access_token"
				}
			}
		}
		if planRaw == "" {
			continue
		}
		canonical := canonicalPlanType("chatgpt", planRaw)
		state := normalizePlanState(canonical)
		if canonical == "" || state == "" {
			continue
		}
		summary := map[string]any{"plan_type": canonical, "plan_state": state, "subscription_source": source}
		lifecycle := "registered"
		if statusRow := queryOneRow(tx, "SELECT lifecycle_status FROM account_status WHERE account_id=?", accountID); statusRow != nil {
			if lc := text(statusRow["lifecycle_status"]); lc != "" {
				lifecycle = lc
			}
		}
		updatedSub := upsertSubscription(tx, accountID, "chatgpt", lifecycle, summary, nil)
		if updatedSub == nil {
			updatedSub = loadSubscription(tx, accountID)
		}
		upsertStatus(tx, accountID, nil, summary, updatedSub)
		changed++
	}
	return changed
}

func purgeAccountGraphs(tx querier, accountIDs []int) {
	if len(accountIDs) == 0 {
		return
	}
	in := placeholders(len(accountIDs))
	args := intArgs(accountIDs)
	for _, table := range []string{
		"account_usage_snapshot", "account_codex_auth", "account_security_profile",
		"account_subscription", "account_status", "account_auth_credentials",
		"provider_resources", "provider_accounts",
	} {
		_, _ = tx.Exec("DELETE FROM "+table+" WHERE account_id IN ("+in+")", args...)
	}
}

func matchesStatusFilter(graph map[string]any, status string) bool {
	expected := text(status)
	if expected == "" {
		return true
	}
	return expected == text(graph["display_status"]) ||
		expected == text(graph["lifecycle_status"]) ||
		expected == text(graph["plan_state"]) ||
		expected == text(graph["validity_status"])
}

func computeAccountStats(graphs []map[string]any, platforms []string) map[string]map[string]int {
	byPlatform := map[string]int{}
	byLifecycle := map[string]int{}
	byPlanState := map[string]int{}
	byValidity := map[string]int{}
	byDisplay := map[string]int{}
	for _, platform := range platforms {
		byPlatform[platform]++
	}
	for _, graph := range graphs {
		lc := text(graph["lifecycle_status"])
		if lc == "" {
			lc = "registered"
		}
		byLifecycle[lc]++
		ps := text(graph["plan_state"])
		if ps == "" {
			ps = "unknown"
		}
		byPlanState[ps]++
		val := text(graph["validity_status"])
		if val == "" {
			val = "unknown"
		}
		if val == "unknown" && !pyTruthy(graph["checked_at"]) {
			val = "unchecked"
		}
		byValidity[val]++
		ds := text(graph["display_status"])
		if ds == "" {
			ds = "registered"
		}
		byDisplay[ds]++
	}
	return map[string]map[string]int{
		"by_platform":         byPlatform,
		"by_lifecycle_status": byLifecycle,
		"by_plan_state":       byPlanState,
		"by_validity_status":  byValidity,
		"by_display_status":   byDisplay,
	}
}

// PatchAccountGraph merges a structured patch into the account graph.
// Accepted patch keys mirror core.account_graph.patch_account_graph kwargs:
// lifecycle_status, primary_token, cashier_url, region, trial_end_time,
// summary_updates, credential_updates, replace_credential_keys,
// provider_accounts, provider_resources, replace_provider_accounts,
// replace_provider_resources.
func PatchAccountGraph(accountID int, patch map[string]any) error {
	db := core.DB()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := PatchAccountGraphTx(tx, accountID, patch); err != nil {
		return err
	}
	return tx.Commit()
}

// PatchAccountGraphTx applies PatchAccountGraph inside a caller-owned transaction.
func PatchAccountGraphTx(tx *sql.Tx, accountID int, patch map[string]any) error {
	return patchAccountGraphWithQuerier(tx, accountID, patch)
}

func patchAccountGraphWithQuerier(q querier, accountID int, patch map[string]any) error {
	row := queryOneRow(q, "SELECT id, platform FROM accounts WHERE id=?", accountID)
	if row == nil {
		return core.Err(404, "账号不存在")
	}
	platform := text(row["platform"])
	p := graphPatch{}
	if v, ok := patch["lifecycle_status"]; ok && v != nil {
		p.HasLifecycleStatus = true
		p.LifecycleStatus = v
	}
	if v, ok := patch["primary_token"]; ok && v != nil {
		p.HasPrimaryToken = true
		p.PrimaryToken = text(v)
	}
	if v, ok := patch["cashier_url"]; ok && v != nil {
		p.HasCashierURL = true
		p.CashierURL = text(v)
	}
	if v, ok := patch["region"]; ok && v != nil {
		p.HasRegion = true
		p.Region = text(v)
	}
	if v, ok := patch["trial_end_time"]; ok && v != nil {
		p.HasTrialEndTime = true
		p.TrialEndTime = core.ToInt(v, 0)
	}
	if v, ok := patch["summary_updates"]; ok && v != nil {
		p.HasSummaryUpdates = true
		p.SummaryUpdates = safeDict(v)
	}
	if v, ok := patch["credential_updates"]; ok && v != nil {
		p.HasCredentialUpdates = true
		p.CredentialUpdates = safeDict(v)
	}
	if v, ok := patch["replace_credential_keys"]; ok && v != nil {
		switch keys := v.(type) {
		case []string:
			p.ReplaceCredentialKeys = append(p.ReplaceCredentialKeys, keys...)
		case []any:
			for _, k := range keys {
				p.ReplaceCredentialKeys = append(p.ReplaceCredentialKeys, text(k))
			}
		}
	}
	if v, ok := patch["provider_accounts"]; ok && v != nil {
		p.HasProviderAccounts = true
		p.ProviderAccounts = safeList(v)
	}
	if v, ok := patch["provider_resources"]; ok && v != nil {
		p.HasProviderResources = true
		p.ProviderResources = safeList(v)
	}
	if v, ok := patch["replace_provider_accounts"]; ok {
		p.ReplaceProviderAccounts = pyTruthy(v)
	}
	if v, ok := patch["replace_provider_resources"]; ok {
		p.ReplaceProviderResources = pyTruthy(v)
	}
	return patchAccountGraphTx(q, accountID, platform, p)
}

func sortedStringSet(m map[string]bool) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}

var _ = strings.TrimSpace
