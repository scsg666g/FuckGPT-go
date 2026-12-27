package accounts

import (
	"encoding/csv"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"fuckgpt-go/internal/core"
)

var importLineRe = regexp.MustCompile(`^\s*((?:"(?:[^"\\]|\\.)*")|(?:'(?:[^'\\]|\\.)*')|(?:\S+))\s+((?:"(?:[^"\\]|\\.)*")|(?:'(?:[^'\\]|\\.)*')|(?:\S+))(?:\s+(.*))?\s*$`)

func normalizedDebugKey(key any) string {
	s := strings.TrimSpace(pyString(key))
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		isLowerDigit := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		isUpper := r >= 'A' && r <= 'Z'
		if i > 0 {
			prev := runes[i-1]
			if (prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9') && isUpper {
				b.WriteByte('_')
			} else if prev >= 'A' && prev <= 'Z' && isUpper && i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z' {
				b.WriteByte('_')
			}
		}
		_ = isLowerDigit
		b.WriteRune(unicode.ToLower(r))
	}
	lower := b.String()
	var out strings.Builder
	lastUnderscore := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			out.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore {
			out.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.Trim(out.String(), "_")
}

func isSensitiveDebugKey(key any) bool {
	normalized := normalizedDebugKey(key)
	compact := strings.ReplaceAll(normalized, "_", "")
	switch normalized {
	case "token", "authorization", "api_key", "client_secret", "password", "secret", "cookie", "cookies", "sso", "sso_rw", "wos_session", "private_key", "bearer", "csrf":
		return true
	}
	switch compact {
	case "accesstoken", "refreshtoken", "idtoken", "sessiontoken", "authtoken", "bearertoken", "apikey", "clientsecret", "privatekey":
		return true
	}
	for _, name := range []string{"token_count", "token_counts", "token_used", "token_usage", "token_limit", "token_remaining", "token_total"} {
		if normalized == name || strings.HasSuffix(normalized, "_"+name) {
			return false
		}
	}
	parts := strings.Split(normalized, "_")
	partSet := map[string]bool{}
	for _, p := range parts {
		partSet[p] = true
	}
	return strings.HasSuffix(compact, "token") || strings.HasSuffix(compact, "apikey") ||
		strings.HasSuffix(compact, "clientsecret") || strings.HasSuffix(compact, "privatekey") ||
		strings.Contains(compact, "authorization") ||
		partSet["token"] || partSet["cookie"] || partSet["cookies"] || partSet["password"] || partSet["secret"] || partSet["bearer"] ||
		strings.HasSuffix(normalized, "_token") || strings.Contains(normalized, "_token_") ||
		strings.Contains(normalized, "cookie") || strings.Contains(normalized, "password") ||
		strings.Contains(normalized, "client_secret") || strings.Contains(normalized, "api_key") ||
		strings.Contains(normalized, "private_key") || strings.HasSuffix(normalized, "_secret") ||
		strings.HasPrefix(normalized, "authorization_")
}

func isPhoneDebugKey(key any) bool {
	normalized := normalizedDebugKey(key)
	compact := strings.ReplaceAll(normalized, "_", "")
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

func dictDescribesSensitiveCredential(value map[string]any) bool {
	for _, descriptorKey := range []string{"key", "name", "credential_key", "credential_name"} {
		if descriptor, ok := value[descriptorKey].(string); ok && isSensitiveDebugKey(descriptor) {
			return true
		}
	}
	credType := strings.ToLower(strings.TrimSpace(text(value["credential_type"])))
	switch credType {
	case "token", "cookie", "password", "secret", "api_key":
		return true
	}
	return false
}

func sanitizeDebugValue(value any, key any, credentialContext bool) any {
	phoneContext := isPhoneDebugKey(key)
	switch v := value.(type) {
	case map[string]any:
		credentialContext = credentialContext || dictDescribesSensitiveCredential(v)
		out := map[string]any{}
		for childKey, childValue := range v {
			childKeyText := pyString(childKey)
			normalized := normalizedDebugKey(childKeyText)
			if isSensitiveDebugKey(childKeyText) {
				continue
			}
			compact := strings.ReplaceAll(normalized, "_", "")
			if strings.HasSuffix(compact, "credentials") || strings.HasSuffix(compact, "credentialpreviews") {
				continue
			}
			if credentialContext && (normalized == "value" || normalized == "preview" || normalized == "value_preview" || normalized == "secret_value") {
				continue
			}
			childContext := any(childKeyText)
			if phoneContext && !isPhoneDebugKey(childKeyText) {
				childContext = key
			}
			out[childKeyText] = sanitizeDebugValue(childValue, childContext, credentialContext || strings.Contains(normalized, "credential"))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeDebugValue(item, key, credentialContext)
		}
		return out
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeDebugValue(item, key, credentialContext)
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeDebugValue(item, key, credentialContext)
		}
		return out
	}
	if phoneContext {
		if _, isBool := value.(bool); !isBool {
			return maskDebugPhone(value)
		}
	}
	return value
}

func maskDebugPhone(value any) string {
	return maskPhone(strOf(value))
}

func sanitizeList(items []any, credentialContext bool) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, sanitizeDebugValue(m, "", credentialContext))
		}
	}
	return out
}

// SerializeRecord mirrors AccountsService._serialize.
func SerializeRecord(item *AccountRecord) map[string]any {
	if item == nil {
		return nil
	}
	safeCredentials := []any{}
	for _, raw := range item.Credentials {
		if cred, ok := raw.(map[string]any); ok {
			safeCredentials = append(safeCredentials, sanitizeDebugValue(cred, "", true))
		}
	}
	safeProviderAccounts := []any{}
	for _, raw := range item.ProviderAccounts {
		if provider, ok := raw.(map[string]any); ok {
			safeProviderAccounts = append(safeProviderAccounts, sanitizeDebugValue(provider, "", false))
		}
	}
	return map[string]any{
		"id":                 item.ID,
		"platform":           item.Platform,
		"email":              item.Email,
		"password":           item.Password,
		"user_id":            item.UserID,
		"trial_end_time":     item.TrialEndTime,
		"cashier_url":        item.CashierURL,
		"lifecycle_status":   item.LifecycleStatus,
		"validity_status":    item.ValidityStatus,
		"plan_state":         item.PlanState,
		"plan_name":          item.PlanName,
		"display_status":     item.DisplayStatus,
		"overview":           sanitizeDebugValue(item.Overview, "", false),
		"display_summary":    sanitizeDebugValue(item.DisplaySummary, "", false),
		"account_view":       item.AccountView,
		"credentials":        safeCredentials,
		"provider_accounts":  safeProviderAccounts,
		"provider_resources": sanitizeDebugValue(item.ProviderResources, "", false),
		"push_deliveries":    item.PushDeliveries,
		"traffic":            item.Traffic,
		"created_at":         serializeDTValue(item.CreatedAt),
		"updated_at":         serializeDTValue(item.UpdatedAt),
	}
}

// GetAccountCredentials mirrors AccountsService.get_credentials.
func GetAccountCredentials(accountID int, scope string, hasScope bool) map[string]any {
	item := GetRecord(accountID)
	if item == nil {
		return nil
	}
	credentials := []map[string]any{}
	for _, raw := range item.Credentials {
		cred, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		credScope := text(cred["scope"])
		if hasScope && scope != "" && credScope != scope {
			continue
		}
		credentials = append(credentials, map[string]any{
			"scope":           credScope,
			"provider_name":   text(cred["provider_name"]),
			"credential_type": text(cred["credential_type"]),
			"key":             text(cred["key"]),
			"value":           text(cred["value"]),
			"is_primary":      pyTruthy(cred["is_primary"]),
			"source":          text(cred["source"]),
		})
	}
	sort.SliceStable(credentials, func(i, j int) bool {
		a, b := credentials[i], credentials[j]
		if a["scope"].(string) != b["scope"].(string) {
			return a["scope"].(string) < b["scope"].(string)
		}
		ap, bp := a["is_primary"].(bool), b["is_primary"].(bool)
		if ap != bp {
			return ap
		}
		if a["provider_name"].(string) != b["provider_name"].(string) {
			return a["provider_name"].(string) < b["provider_name"].(string)
		}
		return a["key"].(string) < b["key"].(string)
	})
	items := make([]any, len(credentials))
	for i, c := range credentials {
		items[i] = c
	}
	return map[string]any{"items": items}
}

// UpdateCommand mirrors domain.accounts.AccountUpdateCommand / AccountUpdateRequest.
type UpdateCommand struct {
	Password                 *string
	UserID                   *string
	LifecycleStatus          *string
	Overview                 map[string]any
	HasOverview              bool
	Credentials              map[string]any
	HasCredentials           bool
	ProviderAccounts         []any
	HasProviderAccounts      bool
	ProviderResources        []any
	HasProviderResources     bool
	ReplaceProviderAccounts  bool
	ReplaceProviderResources bool
	PrimaryToken             *string
	CashierURL               *string
	Region                   *string
	TrialEndTime             *int
}

func updateAccount(accountID int, cmd UpdateCommand) map[string]any {
	db := core.DB()
	tx, err := db.Begin()
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	model := queryOneRow(tx, "SELECT * FROM accounts WHERE id=?", accountID)
	if model == nil {
		return nil
	}
	password := text(model["password"])
	userID := text(model["user_id"])
	if cmd.Password != nil {
		password = *cmd.Password
	}
	if cmd.UserID != nil {
		userID = *cmd.UserID
	}
	now := nowDB()
	if _, err := tx.Exec("UPDATE accounts SET password=?, user_id=?, updated_at=? WHERE id=?", password, userID, now, accountID); err != nil {
		return nil
	}
	patch := graphPatch{}
	summary := map[string]any{}
	if cmd.HasOverview && cmd.Overview != nil {
		summary = safeDict(cmd.Overview)
	}
	if cmd.CashierURL != nil {
		summary["cashier_url"] = *cmd.CashierURL
		patch.HasCashierURL = true
		patch.CashierURL = *cmd.CashierURL
	}
	if cmd.Region != nil {
		summary["region"] = *cmd.Region
		patch.HasRegion = true
		patch.Region = *cmd.Region
	}
	if cmd.TrialEndTime != nil {
		summary["trial_end_time"] = *cmd.TrialEndTime
		patch.HasTrialEndTime = true
		patch.TrialEndTime = *cmd.TrialEndTime
	}
	if len(summary) > 0 {
		patch.HasSummaryUpdates = true
		patch.SummaryUpdates = summary
	}
	if cmd.HasCredentials && len(cmd.Credentials) > 0 {
		patch.HasCredentialUpdates = true
		patch.CredentialUpdates = cmd.Credentials
	}
	if cmd.LifecycleStatus != nil {
		patch.HasLifecycleStatus = true
		patch.LifecycleStatus = *cmd.LifecycleStatus
	}
	if cmd.PrimaryToken != nil {
		patch.HasPrimaryToken = true
		patch.PrimaryToken = *cmd.PrimaryToken
	}
	if cmd.HasProviderAccounts && cmd.ProviderAccounts != nil {
		patch.HasProviderAccounts = true
		patch.ProviderAccounts = cmd.ProviderAccounts
	}
	if cmd.HasProviderResources && cmd.ProviderResources != nil {
		patch.HasProviderResources = true
		patch.ProviderResources = cmd.ProviderResources
	}
	patch.ReplaceProviderAccounts = cmd.ReplaceProviderAccounts
	patch.ReplaceProviderResources = cmd.ReplaceProviderResources
	platform := text(model["platform"])
	if err := patchAccountGraphTx(tx, accountID, platform, patch); err != nil {
		return nil
	}
	if err := tx.Commit(); err != nil {
		return nil
	}
	record := GetRecord(accountID)
	if record == nil {
		return nil
	}
	return SerializeRecord(record)
}

func decodeImportToken(value string) string {
	s := strings.TrimSpace(value)
	if len(s) >= 2 && s[0] == s[len(s)-1] && (s[0] == '\'' || s[0] == '"') {
		if s[0] == '"' {
			var decoded string
			if err := json.Unmarshal([]byte(s), &decoded); err == nil {
				return decoded
			}
			return s[1 : len(s)-1]
		}
		// single quoted: handle common backslash escapes
		inner := s[1 : len(s)-1]
		inner = strings.ReplaceAll(inner, `\\`, `\`)
		inner = strings.ReplaceAll(inner, `\'`, `'`)
		inner = strings.ReplaceAll(inner, `\"`, `"`)
		return inner
	}
	return s
}

func parseCSVRow(raw string) []string {
	r := csv.NewReader(strings.NewReader(raw))
	r.FieldsPerRecord = -1
	record, err := r.Read()
	if err != nil {
		return nil
	}
	return record
}

// ImportAccounts mirrors AccountsService.import_accounts.
func ImportAccounts(platform string, lines []string) map[string]any {
	parsed := []ImportLine{}
	var csvHeader []string
	for _, line := range lines {
		raw := strings.TrimSpace(line)
		if raw == "" {
			continue
		}
		if csvHeader == nil && strings.Contains(raw, ",") {
			headerCandidate := []string{}
			if row := parseCSVRow(raw); row != nil {
				for _, item := range row {
					headerCandidate = append(headerCandidate, strings.ToLower(strings.TrimSpace(item)))
				}
			}
			hasEmail, hasPassword := false, false
			for _, h := range headerCandidate {
				if h == "email" {
					hasEmail = true
				}
				if h == "password" {
					hasPassword = true
				}
			}
			if hasEmail && hasPassword {
				csvHeader = headerCandidate
				continue
			}
		}
		if csvHeader != nil {
			values := parseCSVRow(raw)
			if len(values) > 0 {
				row := map[string]string{}
				for i := 0; i < len(csvHeader) && i < len(values); i++ {
					row[csvHeader[i]] = values[i]
				}
				email := strings.TrimSpace(row["email"])
				password := row["password"]
				if email != "" && password != "" && strings.Contains(email, "@") && !strings.Contains(email, " ") {
					extra := map[string]any{"account_source": "import", "import_method": "csv"}
					if cashier := strings.TrimSpace(row["cashier_url"]); cashier != "" {
						extra["cashier_url"] = cashier
					}
					parsed = append(parsed, ImportLine{Email: email, Password: password, Extra: extra})
					continue
				}
			}
		}
		match := importLineRe.FindStringSubmatch(raw)
		if match == nil {
			continue
		}
		email := decodeImportToken(match[1])
		password := decodeImportToken(match[2])
		extra := map[string]any{"account_source": "import", "import_method": "text"}
		payload := strings.TrimSpace(match[3])
		if payload != "" {
			dec := json.NewDecoder(strings.NewReader(payload))
			dec.UseNumber()
			var decoded any
			if err := dec.Decode(&decoded); err == nil {
				switch val := decoded.(type) {
				case map[string]any:
					newExtra := map[string]any{}
					for k, v := range val {
						newExtra[k] = v
					}
					newExtra["account_source"] = "import"
					newExtra["import_method"] = "text"
					extra = newExtra
				case nil:
					// keep defaults
				case string:
					if val != "" {
						extra["cashier_url"] = val
					}
				default:
					extra["cashier_url"] = pyString(val)
				}
			} else {
				extra["cashier_url"] = decodeImportToken(payload)
			}
		}
		parsed = append(parsed, ImportLine{Email: email, Password: password, Extra: extra})
	}
	return map[string]any{"created": importLines(platform, parsed)}
}

// ImportLine mirrors domain.accounts.AccountImportLine.
type ImportLine struct {
	Email    string
	Password string
	Extra    map[string]any
}

func importLines(platform string, lines []ImportLine) int {
	if len(lines) == 0 {
		return 0
	}
	db := core.DB()
	tx, err := db.Begin()
	if err != nil {
		return 0
	}
	defer tx.Rollback()
	created := 0
	modelsByEmail := map[string]int{}
	summaryKeys := []string{
		"valid", "validity_status", "checked_at", "check_source", "subscription_source", "remote_email",
		"region", "plan", "plan_name", "plan_type", "plan_state", "trial_end_time", "cashier_url",
		"phone_bound", "phone_number_masked", "mfa_enabled", "amr", "chatgpt_usage", "wham_usage",
		"usage", "usage_summary", "subscription", "security", "profile", "registration_auth_mode",
		"account_source", "import_method", "registration_executor", "totp_enabled",
		"totp_setup_status", "totp_setup_error",
	}
	credentialKeys := []string{
		"access_token", "refresh_token", "session_token", "id_token",
		"accessToken", "refreshToken", "sessionToken", "idToken",
		"cookies", "cookie", "api_key", "wos_session", "sso", "sso_rw",
		"codex_access_token", "codex_refresh_token", "codex_id_token", "codex_account_id",
		"codex_email", "codex_plan_type", "codex_expires_at", "codex_last_refresh",
		"codex_auth_path", "totp_secret", "totp_pending_enrollment",
	}
	for _, line := range lines {
		now := nowDB()
		id, exists := modelsByEmail[line.Email]
		isNew := false
		if !exists {
			row := queryOneRow(tx, "SELECT id FROM accounts WHERE platform=? AND email=? LIMIT 1", platform, line.Email)
			if row != nil {
				id = intOrZero(row["id"])
			}
		}
		if id == 0 {
			res, err := tx.Exec("INSERT INTO accounts(platform, email, password, user_id, created_at, updated_at) VALUES(?,?,?,?,?,?)",
				platform, line.Email, line.Password, "", now, now)
			if err != nil {
				return created
			}
			newID, _ := res.LastInsertId()
			id = int(newID)
			isNew = true
			created++
		} else {
			_, _ = tx.Exec("UPDATE accounts SET password=?, updated_at=? WHERE id=?", line.Password, now, id)
		}
		modelsByEmail[line.Email] = id

		extra := map[string]any{}
		for k, v := range line.Extra {
			extra[k] = v
		}
		summaryUpdates := map[string]any{}
		if v, ok := extra["overview"].(map[string]any); ok && len(v) > 0 {
			summaryUpdates = safeDict(v)
		} else if v, ok := extra["summary"].(map[string]any); ok && len(v) > 0 {
			summaryUpdates = safeDict(v)
		}
		for _, key := range summaryKeys {
			if v, ok := extra[key]; ok {
				if _, exists := summaryUpdates[key]; !exists {
					summaryUpdates[key] = v
				}
			}
		}
		credentialUpdates := map[string]any{}
		if v, ok := extra["credentials"].(map[string]any); ok {
			credentialUpdates = safeDict(v)
		}
		for _, key := range credentialKeys {
			if v, ok := extra[key]; ok {
				if _, exists := credentialUpdates[key]; !exists {
					credentialUpdates[key] = v
				}
			}
		}
		if text(credentialUpdates["totp_secret"]) != "" {
			summaryUpdates["mfa_enabled"] = true
		}
		primaryToken := extra["primary_token"]
		if isNilOrEmpty(primaryToken) {
			primaryToken = extra["token"]
		}
		lifecycleStatus := extra["lifecycle_status"]
		if isNilOrEmpty(lifecycleStatus) {
			lifecycleStatus = extra["status"]
		}
		if isNilOrEmpty(lifecycleStatus) && isNew {
			lifecycleStatus = "registered"
		}
		patch := graphPatch{}
		if s := text(lifecycleStatus); s != "" {
			patch.HasLifecycleStatus = true
			patch.LifecycleStatus = s
		}
		if s := text(primaryToken); s != "" {
			patch.HasPrimaryToken = true
			patch.PrimaryToken = s
		}
		if s := text(extra["cashier_url"]); s != "" {
			patch.HasCashierURL = true
			patch.CashierURL = s
		}
		if len(summaryUpdates) > 0 {
			patch.HasSummaryUpdates = true
			patch.SummaryUpdates = summaryUpdates
		}
		if len(credentialUpdates) > 0 {
			patch.HasCredentialUpdates = true
			patch.CredentialUpdates = credentialUpdates
		}
		if pa := safeList(extra["provider_accounts"]); len(pa) > 0 {
			patch.HasProviderAccounts = true
			patch.ProviderAccounts = pa
			patch.ReplaceProviderAccounts = pyTruthy(extra["provider_accounts"])
		}
		if pr := safeList(extra["provider_resources"]); len(pr) > 0 {
			patch.HasProviderResources = true
			patch.ProviderResources = pr
			patch.ReplaceProviderResources = pyTruthy(extra["provider_resources"])
		}
		if err := patchAccountGraphTx(tx, id, platform, patch); err != nil {
			return created
		}
	}
	if err := tx.Commit(); err != nil {
		return created
	}
	return created
}
