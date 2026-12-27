package accounts

import (
	"strings"
	"unicode"

	"fuckgpt-go/internal/core"
)

func serializeDTValueChecked(v any) any {
	return serializeDTValue(v)
}

func serializeStatusRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	return map[string]any{
		"lifecycle_status":    text(row["lifecycle_status"]),
		"validity_status":     text(row["validity_status"]),
		"display_status":      text(row["display_status"]),
		"remote_email":        text(row["remote_email"]),
		"region":              text(row["region"]),
		"checked_at":          serializeDTValue(row["checked_at"]),
		"last_error":          text(row["last_error"]),
		"invalid_check_count": intOrZero(row["invalid_check_count"]),
		"updated_at":          serializeDTValue(row["updated_at"]),
	}
}

func serializeSubscriptionRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	return map[string]any{
		"plan_type":      text(row["plan_type"]),
		"plan_state":     text(row["plan_state"]),
		"source":         text(row["source"]),
		"trial_end_time": intOrZero(row["trial_end_time"]),
		"cashier_url":    text(row["cashier_url"]),
		"raw":            core.ParseJSONObject(text(row["raw_json"])),
		"checked_at":     serializeDTValue(row["checked_at"]),
		"updated_at":     serializeDTValue(row["updated_at"]),
	}
}

func serializeSecurityRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	return map[string]any{
		"phone_bound":         pyTruthy(row["phone_bound"]),
		"phone_number_masked": maskPhone(row["phone_number_masked"]),
		"mfa_enabled":         pyTruthy(row["mfa_enabled"]),
		"amr":                 core.ParseJSONList(text(row["amr_json"])),
		"raw":                 sanitizeMapOrEmpty(core.ParseJSONObject(text(row["raw_json"]))),
		"checked_at":          serializeDTValue(row["checked_at"]),
		"updated_at":          serializeDTValue(row["updated_at"]),
	}
}

func serializeUsageRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	var used any
	if f := toFloatOrNil(row["used_percent"]); f != nil {
		used = *f
	}
	return map[string]any{
		"id":            intOrZero(row["id"]),
		"provider":      text(row["provider"]),
		"plan_type":     text(row["plan_type"]),
		"used_percent":  used,
		"limit_reached": pyTruthy(row["limit_reached"]),
		"reset_at":      intOrZero(row["reset_at"]),
		"credits":       sanitizeMapOrEmpty(core.ParseJSONObject(text(row["credits_json"]))),
		"raw":           sanitizeMapOrEmpty(core.ParseJSONObject(text(row["raw_json"]))),
		"checked_at":    serializeDTValue(row["checked_at"]),
	}
}

func serializeCodexRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	return map[string]any{
		"codex_email":       text(row["codex_email"]),
		"codex_account_id":  text(row["codex_account_id"]),
		"codex_plan_type":   text(row["codex_plan_type"]),
		"auth_path":         text(row["auth_path"]),
		"expires_at":        serializeDTValue(row["expires_at"]),
		"last_refresh":      serializeDTValue(row["last_refresh"]),
		"has_access_token":  pyTruthy(row["has_access_token"]),
		"has_refresh_token": pyTruthy(row["has_refresh_token"]),
		"updated_at":        serializeDTValue(row["updated_at"]),
	}
}

func serializeCredentialRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	value := text(row["value"])
	return map[string]any{
		"id":              intOrZero(row["id"]),
		"scope":           text(row["scope"]),
		"provider_name":   text(row["provider_name"]),
		"credential_type": text(row["credential_type"]),
		"key":             text(row["key"]),
		"value":           value,
		"preview":         previewSecret(value),
		"is_primary":      pyTruthy(row["is_primary"]),
		"source":          text(row["source"]),
		"metadata":        core.ParseJSONObject(text(row["metadata_json"])),
	}
}

func serializeProviderAccountRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	credentials := core.ParseJSONObject(text(row["credentials_json"]))
	previews := map[string]any{}
	for k, v := range credentials {
		previews[k] = previewSecret(v)
	}
	return map[string]any{
		"id":                  intOrZero(row["id"]),
		"provider_type":       text(row["provider_type"]),
		"provider_name":       text(row["provider_name"]),
		"login_identifier":    text(row["login_identifier"]),
		"display_name":        text(row["display_name"]),
		"credentials":         credentials,
		"credential_previews": previews,
		"metadata":            core.ParseJSONObject(text(row["metadata_json"])),
	}
}

func serializeProviderResourceRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	return map[string]any{
		"id":                  intOrZero(row["id"]),
		"provider_type":       text(row["provider_type"]),
		"provider_name":       text(row["provider_name"]),
		"resource_type":       text(row["resource_type"]),
		"resource_identifier": text(row["resource_identifier"]),
		"handle":              text(row["handle"]),
		"display_name":        text(row["display_name"]),
		"metadata":            core.ParseJSONObject(text(row["metadata_json"])),
	}
}

func canonicalMailboxes(q querier, accountIDs []int) map[int]map[string]any {
	result := map[int]map[string]any{}
	if len(accountIDs) == 0 {
		return result
	}
	args := intArgs(accountIDs)
	links := queryRows(q, "SELECT account_id, resource_id FROM mailbox_account_links WHERE account_id IN ("+placeholders(len(accountIDs))+")", args...)
	if len(links) == 0 {
		return result
	}
	resourceIDs := []int{}
	for _, link := range links {
		if link["account_id"] == nil {
			continue
		}
		rid := intOrZero(link["resource_id"])
		if rid > 0 {
			resourceIDs = append(resourceIDs, rid)
		}
	}
	if len(resourceIDs) == 0 {
		return result
	}
	resources := map[int]map[string]any{}
	for _, item := range queryRows(q, "SELECT id, provider_name, resource_identifier, address FROM mailbox_resources WHERE id IN ("+placeholders(len(resourceIDs))+")", intArgs(resourceIDs)...) {
		resources[intOrZero(item["id"])] = item
	}
	for _, link := range links {
		if link["account_id"] == nil {
			continue
		}
		resource := resources[intOrZero(link["resource_id"])]
		accountID := intOrZero(link["account_id"])
		if resource == nil || accountID <= 0 {
			continue
		}
		result[accountID] = map[string]any{
			"provider_type":       "mailbox",
			"provider_name":       text(resource["provider_name"]),
			"resource_type":       "mailbox",
			"resource_identifier": text(resource["resource_identifier"]),
			"handle":              text(resource["address"]),
			"display_name":        text(resource["address"]),
			"metadata": map[string]any{
				"account_id": text(resource["resource_identifier"]),
				"email":      text(resource["address"]),
			},
		}
	}
	return result
}

func loadAccountGraphs(q querier, accountIDs []int, forFiltering bool) map[int]map[string]any {
	seen := map[int]bool{}
	ids := []int{}
	for _, id := range accountIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return map[int]map[string]any{}
	}
	graphs := map[int]map[string]any{}
	for _, id := range ids {
		graphs[id] = map[string]any{
			"status": map[string]any{}, "subscription": map[string]any{},
			"security": map[string]any{}, "usage": map[string]any{}, "codex": map[string]any{},
			"overview": map[string]any{}, "credentials": []any{},
			"provider_accounts": []any{}, "provider_resources": []any{},
		}
	}
	in := placeholders(len(ids))
	args := intArgs(ids)
	for _, row := range queryRows(q, "SELECT * FROM account_status WHERE account_id IN ("+in+")", args...) {
		if g := graphs[intOrZero(row["account_id"])]; g != nil {
			g["status"] = serializeStatusRow(row)
		}
	}
	for _, row := range queryRows(q, "SELECT * FROM account_subscription WHERE account_id IN ("+in+")", args...) {
		if g := graphs[intOrZero(row["account_id"])]; g != nil {
			g["subscription"] = serializeSubscriptionRow(row)
		}
	}
	for _, row := range queryRows(q, "SELECT * FROM account_security_profile WHERE account_id IN ("+in+")", args...) {
		if g := graphs[intOrZero(row["account_id"])]; g != nil {
			g["security"] = serializeSecurityRow(row)
		}
	}
	if !forFiltering {
		for _, row := range queryRows(q, "SELECT * FROM account_usage_snapshot WHERE account_id IN ("+in+") ORDER BY checked_at DESC, id DESC", args...) {
			g := graphs[intOrZero(row["account_id"])]
			if g != nil && len(safeDict(g["usage"])) == 0 {
				g["usage"] = serializeUsageRow(row)
			}
		}
		for _, row := range queryRows(q, "SELECT * FROM provider_accounts WHERE account_id IN ("+in+") ORDER BY id", args...) {
			g := graphs[intOrZero(row["account_id"])]
			if g != nil {
				g["provider_accounts"] = append(g["provider_accounts"].([]any), serializeProviderAccountRow(row))
			}
		}
	}
	for _, row := range queryRows(q, "SELECT * FROM account_codex_auth WHERE account_id IN ("+in+")", args...) {
		if g := graphs[intOrZero(row["account_id"])]; g != nil {
			g["codex"] = serializeCodexRow(row)
		}
	}
	credQuery := "SELECT * FROM account_auth_credentials WHERE account_id IN (" + in + ")"
	if forFiltering {
		credQuery += " AND scope='platform' AND credential_type='identifier'"
	}
	credQuery += " ORDER BY id"
	for _, row := range queryRows(q, credQuery, args...) {
		g := graphs[intOrZero(row["account_id"])]
		if g != nil {
			g["credentials"] = append(g["credentials"].([]any), serializeCredentialRow(row))
		}
	}
	resQuery := "SELECT * FROM provider_resources WHERE account_id IN (" + in + ")"
	if forFiltering {
		resQuery += " AND resource_type='mailbox'"
	}
	resQuery += " ORDER BY id"
	for _, row := range queryRows(q, resQuery, args...) {
		g := graphs[intOrZero(row["account_id"])]
		if g != nil {
			g["provider_resources"] = append(g["provider_resources"].([]any), serializeProviderResourceRow(row))
		}
	}
	canonical := canonicalMailboxes(q, ids)
	for _, id := range ids {
		graph := graphs[id]
		status := safeDict(graph["status"])
		subscription := safeDict(graph["subscription"])
		lifecycle := text(status["lifecycle_status"])
		if lifecycle == "" {
			lifecycle = "registered"
		}
		validity := text(status["validity_status"])
		if validity == "" {
			validity = "unknown"
		}
		planState := text(subscription["plan_state"])
		if planState == "" {
			planState = "unknown"
		}
		planName := text(subscription["plan_type"])
		if planState == "unknown" || planName == "" {
			securityRaw := safeDict(safeDict(graph["security"])["raw"])
			profilePlan := profilePlanType(securityRaw["profile"])
			if profilePlan != "" {
				planName = canonicalPlanType("", profilePlan)
				if ns := normalizePlanState(planName); ns != "" {
					planState = ns
				}
			}
		}
		display := text(status["display_status"])
		if display == "" {
			display = lifecycle
		}
		graph["lifecycle_status"] = lifecycle
		graph["validity_status"] = validity
		graph["plan_state"] = planState
		graph["plan_name"] = planName
		graph["display_status"] = display
		var verificationMailbox any
		if mb, ok := canonical[id]; ok {
			verificationMailbox = mb
		} else {
			for _, item := range graph["provider_resources"].([]any) {
				m := safeDict(item)
				if text(m["resource_type"]) == "mailbox" {
					verificationMailbox = m
					break
				}
			}
		}
		graph["verification_mailbox"] = verificationMailbox
		if forFiltering {
			graph["overview"] = map[string]any{
				"region":         text(status["region"]),
				"trial_end_time": intOrZero(subscription["trial_end_time"]),
			}
		} else {
			graph["overview"] = synthesizeOverview(graph)
		}
	}
	return graphs
}

func pyTitle(s string) string {
	var b strings.Builder
	prevCased := false
	for _, r := range s {
		if unicode.IsLetter(r) {
			if prevCased {
				b.WriteRune(unicode.ToLower(r))
			} else {
				b.WriteRune(unicode.ToUpper(r))
			}
			prevCased = true
		} else {
			b.WriteRune(r)
			prevCased = false
		}
	}
	return b.String()
}

func dedupeChips(groups ...[]any) []any {
	seen := map[string]bool{}
	result := []any{}
	for _, group := range groups {
		for _, item := range group {
			chip := text(item)
			if chip == "" || chip == "本地未切换" || seen[chip] {
				continue
			}
			seen[chip] = true
			result = append(result, chip)
		}
	}
	return result
}

func synthesizeOverview(graph map[string]any) map[string]any {
	status := safeDict(graph["status"])
	subscription := safeDict(graph["subscription"])
	security := safeDict(graph["security"])
	usage := safeDict(graph["usage"])
	codex := safeDict(graph["codex"])
	lifecycle := text(status["lifecycle_status"])
	if lifecycle == "" {
		lifecycle = "registered"
	}
	validity := text(status["validity_status"])
	if validity == "" {
		validity = "unknown"
	}
	display := text(status["display_status"])
	if display == "" {
		display = "registered"
	}
	planState := text(subscription["plan_state"])
	if planState == "" {
		planState = "unknown"
	}
	overview := map[string]any{
		"lifecycle_status":    lifecycle,
		"validity_status":     validity,
		"display_status":      display,
		"remote_email":        text(status["remote_email"]),
		"region":              text(status["region"]),
		"checked_at":          status["checked_at"],
		"check_error":         text(status["last_error"]),
		"invalid_check_count": intOrZero(status["invalid_check_count"]),
		"plan_type":           text(subscription["plan_type"]),
		"plan":                text(subscription["plan_type"]),
		"plan_name":           text(subscription["plan_type"]),
		"plan_state":          planState,
		"subscription_source": text(subscription["source"]),
		"trial_end_time":      intOrZero(subscription["trial_end_time"]),
		"cashier_url":         text(subscription["cashier_url"]),
	}
	if validity == "valid" || validity == "invalid" || validity == "deactivated" {
		overview["valid"] = validity == "valid"
	}
	if len(security) > 0 {
		overview["phone_bound"] = pyTruthy(security["phone_bound"])
		overview["phone_number_masked"] = maskPhone(security["phone_number_masked"])
		overview["mfa_enabled"] = pyTruthy(security["mfa_enabled"])
		overview["amr"] = safeList(security["amr"])
		securityRaw := safeDict(security["raw"])
		if profile, ok := securityRaw["profile"].(map[string]any); ok {
			overview["profile"] = sanitizePhoneData(profile, "")
			if text(overview["plan_state"]) == "unknown" || text(overview["plan_type"]) == "" {
				profilePlan := profilePlanType(profile)
				if profilePlan != "" {
					canonical := canonicalPlanType("", profilePlan)
					state := normalizePlanState(canonical)
					if canonical != "" && state != "" {
						overview["plan_type"] = canonical
						overview["plan"] = canonical
						overview["plan_name"] = canonical
						overview["plan_state"] = state
					}
				}
			}
		}
		for _, key := range derivedOverviewSecurityKeys {
			if v := securityRaw[key]; !isNilOrEmpty(v) {
				overview[key] = v
			}
		}
	}
	if len(usage) > 0 {
		raw := safeDict(usage["raw"])
		if text(usage["provider"]) == "chatgpt" {
			overview["chatgpt_usage"] = raw
		} else {
			overview["usage_summary"] = raw
		}
		for _, key := range genericUsageKeys {
			if v, ok := raw[key]; ok {
				overview[key] = v
			}
		}
	}
	if len(codex) > 0 {
		overview["codex_email"] = text(codex["codex_email"])
		overview["codex_account_id"] = text(codex["codex_account_id"])
		overview["codex_plan_type"] = text(codex["codex_plan_type"])
		overview["codex_auth_path"] = text(codex["auth_path"])
		overview["codex_expires_at"] = codex["expires_at"]
		overview["codex_last_refresh"] = codex["last_refresh"]
	}
	chips := []any{}
	if planName := text(overview["plan_name"]); planName != "" {
		chips = append(chips, pyTitle(planName))
	}
	if pyTruthy(overview["phone_bound"]) {
		chips = append(chips, "已绑手机")
	}
	overview["chips"] = dedupeChips(chips)
	return overview
}

func remoteAccountID(userID string, graph map[string]any) string {
	for _, key := range []string{"account_id", "chatgpt_account_id", "accountId"} {
		for _, raw := range safeList(graph["credentials"]) {
			item := safeDict(raw)
			if item["scope"] == "platform" && item["key"] == key && item["credential_type"] == "identifier" {
				return text(item["value"])
			}
		}
	}
	return text(userID)
}

func buildAccountView(row *Account, graph map[string]any, includeDisplay bool) map[string]any {
	if graph == nil {
		graph = map[string]any{}
	}
	status := safeDict(graph["status"])
	subscription := safeDict(graph["subscription"])
	security := safeDict(graph["security"])
	securityRaw := safeDict(security["raw"])
	usage := safeDict(graph["usage"])
	codex := safeDict(graph["codex"])

	platformCredentials := []map[string]any{}
	for _, raw := range safeList(graph["credentials"]) {
		cred := safeDict(raw)
		if cred["scope"] == "platform" && !isNilOrEmpty(cred["value"]) {
			platformCredentials = append(platformCredentials, cred)
		}
	}
	keys := map[string]bool{}
	types := map[string]bool{}
	hasPrimary := false
	for _, item := range platformCredentials {
		keys[text(item["key"])] = true
		types[text(item["credential_type"])] = true
		if pyTruthy(item["is_primary"]) {
			hasPrimary = true
		}
	}
	anyKey := func(candidates ...string) bool {
		for _, c := range candidates {
			if keys[c] {
				return true
			}
		}
		return false
	}
	totpEnabled := keys["totp_secret"]
	totpPending := keys["totp_pending_enrollment"]
	platformAuth := map[string]any{
		"has_primary_credential": hasPrimary,
		"has_access_token":       anyKey("access_token", "accessToken", "auth_token", "authToken"),
		"has_refresh_token":      anyKey("refresh_token", "refreshToken", "firebase_refresh_token"),
		"has_session_token":      anyKey("session_token", "sessionToken", "wos_session"),
		"has_cookie":             types["cookie"] || anyKey("cookie", "cookies", "sso", "sso_rw"),
	}
	var mailbox any
	if resource := safeDict(graph["verification_mailbox"]); len(resource) > 0 {
		metadata := safeDict(resource["metadata"])
		mailbox = map[string]any{
			"provider":   text(resource["provider_name"]),
			"email":      firstText(resource["handle"], resource["display_name"], metadata["email"]),
			"account_id": firstText(resource["resource_identifier"], metadata["account_id"]),
		}
	}
	lifecycle := text(status["lifecycle_status"])
	if lifecycle == "" {
		lifecycle = "registered"
	}
	validity := text(status["validity_status"])
	if validity == "" {
		validity = "unknown"
	}
	display := text(status["display_status"])
	if display == "" {
		display = "registered"
	}
	planState := text(subscription["plan_state"])
	if planState == "" {
		planState = "unknown"
	}
	totpSetupStatus := text(securityRaw["totp_setup_status"])
	if totpSetupStatus == "" {
		if totpEnabled {
			totpSetupStatus = "enabled"
		} else if totpPending {
			totpSetupStatus = "pending"
		}
	}
	observed := pyTruthy(security["checked_at"]) || pyTruthy(securityRaw["_mfa_observed"]) ||
		pyTruthy(securityRaw["_phone_observed"]) || pyTruthy(securityRaw["profile"]) ||
		pyTruthy(security["amr"]) || pyTruthy(security["phone_number_masked"]) || totpEnabled || totpPending
	view := map[string]any{
		"identity": map[string]any{
			"id":           row.ID,
			"platform":     row.Platform,
			"email":        row.Email,
			"remote_email": text(status["remote_email"]),
			"account_id":   remoteAccountID(row.UserID, graph),
			"user_id":      row.UserID,
		},
		"status": map[string]any{
			"lifecycle":  lifecycle,
			"validity":   validity,
			"display":    display,
			"checked_at": status["checked_at"],
		},
		"subscription": map[string]any{
			"plan":           text(subscription["plan_type"]),
			"state":          planState,
			"source":         text(subscription["source"]),
			"trial_end_time": intOrZero(subscription["trial_end_time"]),
			"cashier_url":    text(subscription["cashier_url"]),
		},
		"security": map[string]any{
			"phone_bound":                pyTruthy(security["phone_bound"]),
			"phone_number_masked":        maskPhone(security["phone_number_masked"]),
			"mfa_enabled":                pyTruthy(security["mfa_enabled"]) || totpEnabled,
			"totp_enabled":               totpEnabled,
			"totp_pending":               totpPending,
			"totp_setup_status":          totpSetupStatus,
			"totp_setup_error":           text(securityRaw["totp_setup_error"]),
			"amr":                        safeList(security["amr"]),
			"checked_at":                 security["checked_at"],
			"observed":                   observed,
			"account_source":             text(securityRaw["account_source"]),
			"import_method":              text(securityRaw["import_method"]),
			"registration_executor":      text(securityRaw["registration_executor"]),
			"last_login_at":              text(securityRaw["last_login_at"]),
			"last_login_status":          text(securityRaw["last_login_status"]),
			"last_login_auth_mode":       text(securityRaw["last_login_auth_mode"]),
			"last_login_failure_code":    text(securityRaw["last_login_failure_code"]),
			"totp_enabled_at":            text(securityRaw["totp_enabled_at"]),
			"password_reset_status":      text(securityRaw["password_reset_status"]),
			"password_reset_error":       text(securityRaw["password_reset_error"]),
			"password_reset_required":    pyTruthy(securityRaw["password_reset_required"]),
			"password_reset_at":          text(securityRaw["password_reset_at"]),
			"email_verification_warning": text(securityRaw["email_verification_warning"]),
			"deactivation_reason":        text(securityRaw["deactivation_reason"]),
			"deactivation_error":         text(securityRaw["deactivation_error"]),
			"deactivation_detected_at":   text(securityRaw["deactivation_detected_at"]),
			"platform_auth":              platformAuth,
		},
		"usage": map[string]any{
			"plan_type":     text(usage["plan_type"]),
			"used_percent":  usage["used_percent"],
			"limit_reached": pyTruthy(usage["limit_reached"]),
			"reset_at":      intOrZero(usage["reset_at"]),
			"credits":       sanitizeMapOrEmpty(safeDict(usage["credits"])),
		},
		"codex": map[string]any{
			"authorized":        pyTruthy(codex["has_access_token"]) || pyTruthy(codex["has_refresh_token"]),
			"email":             text(codex["codex_email"]),
			"account_id":        text(codex["codex_account_id"]),
			"plan_type":         text(codex["codex_plan_type"]),
			"expires_at":        serializeDTValue(codex["expires_at"]),
			"last_refresh":      serializeDTValue(codex["last_refresh"]),
			"auth_path":         text(codex["auth_path"]),
			"has_access_token":  pyTruthy(codex["has_access_token"]),
			"has_refresh_token": pyTruthy(codex["has_refresh_token"]),
		},
		"verification": map[string]any{"mailbox": mailbox},
	}
	if !includeDisplay {
		return view
	}
	usageForDisplay := map[string]any{}
	for k, v := range safeDict(view["usage"]) {
		usageForDisplay[k] = v
	}
	usageForDisplay["raw"] = safeDict(usage["raw"])
	view["display"] = buildAccountViewDisplay(
		safeDict(view["status"]),
		safeDict(view["subscription"]),
		safeDict(view["security"]),
		usageForDisplay,
		safeDict(view["codex"]),
		safeDict(view["verification"]),
		text(status["last_error"]),
	)
	return view
}
