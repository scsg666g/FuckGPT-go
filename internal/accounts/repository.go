package accounts

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/mailboxes"
)

// AccountRecord mirrors domain.accounts.AccountRecord.
type AccountRecord struct {
	ID                int
	Platform          string
	Email             string
	Password          string
	UserID            string
	PrimaryToken      string
	TrialEndTime      int
	CashierURL        string
	LifecycleStatus   string
	ValidityStatus    string
	PlanState         string
	PlanName          string
	DisplayStatus     string
	Overview          map[string]any
	DisplaySummary    map[string]any
	AccountView       map[string]any
	Credentials       []any
	ProviderAccounts  []any
	ProviderResources []any
	PushDeliveries    []any
	Traffic           map[string]any
	CreatedAt         any
	UpdatedAt         any
}

// AccountFilters mirrors domain.accounts.AccountFilters.
type AccountFilters struct {
	Search             string
	Status             string
	MailboxBound       string
	MailboxProvider    string
	MailboxEmailMatch  string
	PhoneState         string
	CheckedState       string
	MFAState           string
	CodexAuthState     string
	PushStatus         string
	PushTarget         string
	PushedFrom         string
	PushedTo           string
	CodexRefreshedFrom string
	CodexRefreshedTo   string
	TimeField          string
	TimeFrom           string
	TimeTo             string
	Source             string
	ImportMethod       string
	Region             string
	SortBy             string
	SortOrder          string
}

// DefaultAccountFilters returns filters with default sorting.
func DefaultAccountFilters() AccountFilters {
	return AccountFilters{SortBy: "created_at", SortOrder: "desc"}
}

// AccountFiltersFromMap builds filters from a JSON map (missing strings default empty).
func AccountFiltersFromMap(m map[string]any) AccountFilters {
	f := DefaultAccountFilters()
	if m == nil {
		return f
	}
	strField := func(key string) string {
		if v, ok := m[key]; ok && v != nil {
			return pyString(v)
		}
		return ""
	}
	f.Search = strField("search")
	f.Status = strField("status")
	f.MailboxBound = strField("mailbox_bound")
	f.MailboxProvider = strField("mailbox_provider")
	f.MailboxEmailMatch = strField("mailbox_email_match")
	f.PhoneState = strField("phone_state")
	f.CheckedState = strField("checked_state")
	f.MFAState = strField("mfa_state")
	f.CodexAuthState = strField("codex_auth_state")
	f.PushStatus = strField("push_status")
	f.PushTarget = strField("push_target")
	f.PushedFrom = strField("pushed_from")
	f.PushedTo = strField("pushed_to")
	f.CodexRefreshedFrom = strField("codex_refreshed_from")
	f.CodexRefreshedTo = strField("codex_refreshed_to")
	f.TimeField = strField("time_field")
	f.TimeFrom = strField("time_from")
	f.TimeTo = strField("time_to")
	f.Source = strField("source")
	f.ImportMethod = strField("import_method")
	f.Region = strField("region")
	if _, ok := m["sort_by"]; ok {
		f.SortBy = strField("sort_by")
	}
	if _, ok := m["sort_order"]; ok {
		f.SortOrder = strField("sort_order")
	}
	return f
}

func effectiveFilters(filters AccountFilters, status, search string) AccountFilters {
	out := filters
	if out.Status == "" {
		out.Status = status
	}
	if out.Search == "" {
		out.Search = search
	}
	return out
}

func filtersOnlySort(f AccountFilters) bool {
	return f.Search == "" && f.Status == "" && f.MailboxBound == "" && f.MailboxProvider == "" &&
		f.MailboxEmailMatch == "" && f.PhoneState == "" && f.CheckedState == "" && f.MFAState == "" &&
		f.CodexAuthState == "" && f.PushStatus == "" && f.PushTarget == "" && f.PushedFrom == "" &&
		f.PushedTo == "" && f.CodexRefreshedFrom == "" && f.CodexRefreshedTo == "" && f.TimeField == "" &&
		f.TimeFrom == "" && f.TimeTo == "" && f.Source == "" && f.ImportMethod == "" && f.Region == ""
}

func resolvePrimaryToken(platform string, graph map[string]any) string {
	platformCreds := []map[string]any{}
	for _, raw := range safeList(graph["credentials"]) {
		item := safeDict(raw)
		if item["scope"] == "platform" {
			platformCreds = append(platformCreds, item)
		}
	}
	priorityByPlatform := map[string][]string{
		"cursor":   {"session_token", "sessionToken", "legacy_token"},
		"chatgpt":  {"access_token", "accessToken", "legacy_token", "session_token", "sessionToken"},
		"kiro":     {"accessToken", "access_token", "legacy_token", "sessionToken", "session_token"},
		"trae":     {"legacy_token", "access_token", "accessToken"},
		"blink":    {"firebase_refresh_token", "legacy_token", "refresh_token", "access_token", "session_token"},
		"windsurf": {"session_token", "sessionToken", "legacy_token", "auth_token", "authToken"},
	}
	priority, ok := priorityByPlatform[platform]
	if !ok {
		priority = []string{"access_token", "accessToken", "session_token", "sessionToken", "legacy_token"}
	}
	for _, key := range priority {
		for _, item := range platformCreds {
			if text(item["key"]) == key && !isNilOrEmpty(item["value"]) {
				return text(item["value"])
			}
		}
	}
	for _, item := range platformCreds {
		if text(item["credential_type"]) == "token" && !isNilOrEmpty(item["value"]) {
			return text(item["value"])
		}
	}
	return ""
}

func buildPlatformExtra(graph map[string]any) map[string]any {
	extra := map[string]any{}
	overview := safeDict(graph["overview"])
	if len(overview) > 0 {
		extra["account_overview"] = overview
		for _, key := range []string{"cashier_url", "region", "trial_end_time"} {
			if v := overview[key]; !isNilOrEmpty(v) {
				extra[key] = v
			}
		}
	}
	if pa := safeList(graph["provider_accounts"]); len(pa) > 0 {
		extra["provider_accounts"] = pa
	}
	if pr := safeList(graph["provider_resources"]); len(pr) > 0 {
		extra["provider_resources"] = pr
	}
	for _, raw := range safeList(graph["credentials"]) {
		item := safeDict(raw)
		if item["scope"] != "platform" {
			continue
		}
		key := text(item["key"])
		value := item["value"]
		if key != "" && !isNilOrEmpty(value) {
			extra[key] = value
		}
	}
	return extra
}

func toRecord(model map[string]any, graph map[string]any, pushDeliveries []any, forFiltering bool, traffic map[string]any) *AccountRecord {
	if graph == nil {
		graph = map[string]any{}
	}
	overview := safeDict(graph["overview"])
	lifecycle := text(graph["lifecycle_status"])
	if lifecycle == "" {
		lifecycle = "registered"
	}
	validity := text(graph["validity_status"])
	if validity == "" {
		validity = "unknown"
	}
	planState := text(graph["plan_state"])
	if planState == "" {
		planState = "unknown"
	}
	planName := text(graph["plan_name"])
	display := text(graph["display_status"])
	if display == "" {
		display = "registered"
	}
	providerResources := safeList(graph["provider_resources"])
	platform := text(model["platform"])
	email := text(model["email"])
	password := text(model["password"])
	userID := text(model["user_id"])
	accountID := intOrZero(model["id"])
	primaryToken := ""
	if !forFiltering {
		primaryToken = resolvePrimaryToken(platform, graph)
	}
	displaySummary := map[string]any{}
	if !forFiltering {
		displaySummary = buildAccountDisplaySummary(platform, email, lifecycle, validity, planState, planName, display, overview, providerResources)
	}
	accountView := buildAccountView(&Account{
		ID: accountID, Platform: platform, Email: email, Password: password, UserID: userID,
	}, graph, !forFiltering)
	if pushDeliveries == nil {
		pushDeliveries = []any{}
	}
	if traffic == nil {
		traffic = map[string]any{}
	}
	return &AccountRecord{
		ID: accountID, Platform: platform, Email: email, Password: password, UserID: userID,
		PrimaryToken:    primaryToken,
		TrialEndTime:    intOrZero(overview["trial_end_time"]),
		CashierURL:      text(overview["cashier_url"]),
		LifecycleStatus: lifecycle, ValidityStatus: validity, PlanState: planState,
		PlanName: planName, DisplayStatus: display,
		Overview: overview, DisplaySummary: displaySummary, AccountView: accountView,
		Credentials:       safeList(graph["credentials"]),
		ProviderAccounts:  safeList(graph["provider_accounts"]),
		ProviderResources: providerResources,
		PushDeliveries:    pushDeliveries,
		Traffic:           traffic,
		CreatedAt:         model["created_at"],
		UpdatedAt:         model["updated_at"],
	}
}

func loadRecords(q querier, models []map[string]any, forFiltering bool) []*AccountRecord {
	const batchSize = 500
	records := []*AccountRecord{}
	for start := 0; start < len(models); start += batchSize {
		end := start + batchSize
		if end > len(models) {
			end = len(models)
		}
		records = append(records, loadRecordBatch(q, models[start:end], forFiltering)...)
	}
	return records
}

func loadRecordBatch(q querier, models []map[string]any, forFiltering bool) []*AccountRecord {
	accountIDs := []int{}
	for _, model := range models {
		if id := intOrZero(model["id"]); id > 0 {
			accountIDs = append(accountIDs, id)
		}
	}
	if backfillPlanMetadata(q, accountIDs) > 0 {
		// writes already applied on connection/transaction
	}
	graphs := loadAccountGraphs(q, accountIDs, forFiltering)
	missing := []int{}
	for _, model := range models {
		id := intOrZero(model["id"])
		graph := graphs[id]
		if graph == nil || len(safeDict(graph["status"])) == 0 {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		for _, id := range missing {
			platform := ""
			for _, model := range models {
				if intOrZero(model["id"]) == id {
					platform = text(model["platform"])
					break
				}
			}
			syncAccountGraphTx(q, id, platform)
		}
		graphs = loadAccountGraphs(q, accountIDs, forFiltering)
	}
	deliveriesByAccount := map[int][]any{}
	if len(accountIDs) > 0 {
		rows := queryRows(q, "SELECT * FROM account_push_deliveries WHERE account_id IN ("+placeholders(len(accountIDs))+") ORDER BY updated_at DESC, id DESC", intArgs(accountIDs)...)
		for _, row := range rows {
			accountID := intOrZero(row["account_id"])
			deliveriesByAccount[accountID] = append(deliveriesByAccount[accountID], map[string]any{
				"target_key":      text(row["target_key"]),
				"target_label":    text(row["target_label"]),
				"payload_format":  text(row["payload_format"]),
				"status":          text(row["status"]),
				"attempt_count":   intOrZero(row["attempt_count"]),
				"http_status":     intOrZero(row["http_status"]),
				"last_error":      text(row["last_error"]),
				"last_attempt_at": serializeDTValue(row["last_attempt_at"]),
				"pushed_at":       serializeDTValue(row["pushed_at"]),
			})
		}
	}
	trafficByAccount := map[int]map[string]any{}
	if !forFiltering {
		trafficByAccount = loadTrafficSummaries(q, accountIDs)
	}
	out := make([]*AccountRecord, 0, len(models))
	for _, model := range models {
		id := intOrZero(model["id"])
		traffic := trafficByAccount[id]
		if traffic == nil {
			traffic = map[string]any{}
		}
		out = append(out, toRecord(model, graphs[id], deliveriesByAccount[id], forFiltering, traffic))
	}
	return out
}

func recordMatches(record *AccountRecord, filters AccountFilters) bool {
	view := record.AccountView
	identity := safeDict(view["identity"])
	status := safeDict(view["status"])
	security := safeDict(view["security"])
	codex := safeDict(view["codex"])
	mailbox := safeDict(safeDict(view["verification"])["mailbox"])
	deliveries := record.PushDeliveries

	if filters.Status != "" && !matchesStatusFilter(map[string]any{
		"display_status": record.DisplayStatus, "lifecycle_status": record.LifecycleStatus,
		"plan_state": record.PlanState, "validity_status": record.ValidityStatus,
	}, filters.Status) {
		return false
	}
	search := strings.ToLower(strings.TrimSpace(filters.Search))
	if search != "" {
		searchable := []any{
			record.Email, record.UserID, identity["remote_email"], identity["account_id"],
			identity["user_id"], codex["email"], codex["account_id"], mailbox["email"], mailbox["account_id"],
		}
		found := false
		for _, value := range searchable {
			if strings.Contains(strings.ToLower(strOf(value)), search) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	mailboxBound := len(mailbox) > 0
	if filters.MailboxBound == "bound" && !mailboxBound {
		return false
	}
	if filters.MailboxBound == "unbound" && mailboxBound {
		return false
	}
	if filters.MailboxProvider != "" && strings.ToLower(text(mailbox["provider"])) != strings.ToLower(filters.MailboxProvider) {
		return false
	}
	if filters.MailboxEmailMatch != "" {
		same := pyTruthy(mailbox["email"]) && strings.ToLower(text(mailbox["email"])) == strings.ToLower(record.Email)
		if filters.MailboxEmailMatch == "same" && !same {
			return false
		}
		if filters.MailboxEmailMatch == "different" && (!mailboxBound || same) {
			return false
		}
	}
	checked := pyTruthy(status["checked_at"]) || pyTruthy(security["checked_at"])
	phoneBound := pyTruthy(security["phone_bound"])
	if filters.PhoneState == "bound" && !phoneBound {
		return false
	}
	if filters.PhoneState == "unbound" && (phoneBound || !checked) {
		return false
	}
	if filters.PhoneState == "unchecked" && checked {
		return false
	}
	if filters.CheckedState == "checked" && !checked {
		return false
	}
	if filters.CheckedState == "unchecked" && checked {
		return false
	}
	mfaObserved := pyTruthy(security["observed"]) || checked
	mfaEnabled := pyTruthy(security["mfa_enabled"])
	if filters.MFAState == "enabled" && !mfaEnabled {
		return false
	}
	if filters.MFAState == "disabled" && (mfaEnabled || !mfaObserved) {
		return false
	}
	if filters.MFAState == "unchecked" && mfaObserved {
		return false
	}
	codexAuthorized := pyTruthy(codex["authorized"])
	if filters.CodexAuthState == "authorized" && !codexAuthorized {
		return false
	}
	if filters.CodexAuthState == "unauthorized" && codexAuthorized {
		return false
	}
	var selectedDelivery map[string]any
	if filters.PushTarget != "" {
		for _, raw := range deliveries {
			d := safeDict(raw)
			if text(d["target_key"]) == filters.PushTarget {
				selectedDelivery = d
				break
			}
		}
	} else if len(deliveries) > 0 {
		selectedDelivery = safeDict(deliveries[0])
	}
	if filters.PushTarget != "" && filters.PushStatus == "" && selectedDelivery == nil {
		return false
	}
	if filters.PushStatus == "not_pushed" && selectedDelivery != nil {
		return false
	}
	if filters.PushStatus != "" && filters.PushStatus != "not_pushed" {
		if selectedDelivery == nil || text(selectedDelivery["status"]) != filters.PushStatus {
			return false
		}
	}
	if filters.PushedFrom != "" || filters.PushedTo != "" {
		pushedAt, ok := parseFlexibleTime(firstTruthy(selectedDelivery["last_attempt_at"], selectedDelivery["pushed_at"]))
		from, fromOK := parseFlexibleTime(filters.PushedFrom)
		to, toOK := parseFlexibleTime(filters.PushedTo)
		if !ok || (fromOK && pushedAt.Before(from)) || (toOK && pushedAt.After(to)) {
			return false
		}
	}
	if filters.CodexRefreshedFrom != "" || filters.CodexRefreshedTo != "" {
		refreshedAt, ok := parseFlexibleTime(codex["last_refresh"])
		from, fromOK := parseFlexibleTime(filters.CodexRefreshedFrom)
		to, toOK := parseFlexibleTime(filters.CodexRefreshedTo)
		if !ok || (fromOK && refreshedAt.Before(from)) || (toOK && refreshedAt.After(to)) {
			return false
		}
	}
	source := text(security["account_source"])
	executor := text(security["registration_executor"])
	if filters.Source != "" {
		actual := source
		if source == "registration" {
			if executor == "protocol" {
				actual = "protocol"
			} else {
				actual = "browser"
			}
		}
		if actual != filters.Source {
			return false
		}
	}
	if filters.ImportMethod != "" && text(security["import_method"]) != filters.ImportMethod {
		return false
	}
	if filters.Region != "" && strings.ToLower(text(record.Overview["region"])) != strings.ToLower(filters.Region) {
		return false
	}
	if filters.TimeFrom != "" || filters.TimeTo != "" {
		values := map[string]any{
			"created_at": record.CreatedAt,
			"updated_at": record.UpdatedAt,
			"checked_at": firstTruthy(status["checked_at"], security["checked_at"]),
		}
		if pyTruthy(codex["expires_at"]) {
			values["expires_at"] = codex["expires_at"]
		} else if record.TrialEndTime > 0 {
			values["expires_at"] = time.Unix(int64(record.TrialEndTime), 0).UTC()
		} else {
			values["expires_at"] = nil
		}
		field := filters.TimeField
		if field == "" {
			field = "created_at"
		}
		value, ok := parseFlexibleTime(values[field])
		start, startOK := parseFlexibleTime(filters.TimeFrom)
		end, endOK := parseFlexibleTime(filters.TimeTo)
		if !ok || (startOK && value.Before(start)) || (endOK && value.After(end)) {
			return false
		}
	}
	return true
}

func sortRecords(records []*AccountRecord, filters AccountFilters) []*AccountRecord {
	field := filters.SortBy
	if field != "created_at" && field != "updated_at" && field != "checked_at" && field != "expires_at" {
		field = "created_at"
	}
	type sortItem struct {
		rec *AccountRecord
		ts  time.Time
	}
	items := make([]sortItem, 0, len(records))
	for _, rec := range records {
		view := rec.AccountView
		var raw any
		switch field {
		case "checked_at":
			raw = firstTruthy(safeDict(view["status"])["checked_at"], safeDict(view["security"])["checked_at"])
		case "expires_at":
			raw = safeDict(view["codex"])["expires_at"]
			if !pyTruthy(raw) && rec.TrialEndTime > 0 {
				raw = time.Unix(int64(rec.TrialEndTime), 0).UTC()
			}
		case "updated_at":
			raw = rec.UpdatedAt
		default:
			raw = rec.CreatedAt
		}
		ts, _ := parseFlexibleTime(raw)
		items = append(items, sortItem{rec: rec, ts: ts})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].ts.Equal(items[j].ts) {
			return items[i].rec.ID < items[j].rec.ID
		}
		return items[i].ts.Before(items[j].ts)
	})
	out := make([]*AccountRecord, len(items))
	for i, item := range items {
		out[i] = item.rec
	}
	if filters.SortOrder != "asc" {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out
}

func selectFilteredIn(q querier, platform string, filters AccountFilters, forFiltering bool) []*AccountRecord {
	query := "SELECT * FROM accounts"
	args := []any{}
	if platform != "" {
		query += " WHERE platform=?"
		args = append(args, platform)
	}
	models := queryRows(q, query, args...)
	records := loadRecords(q, models, forFiltering)
	matched := make([]*AccountRecord, 0, len(records))
	for _, record := range records {
		if recordMatches(record, filters) {
			matched = append(matched, record)
		}
	}
	return sortRecords(matched, filters)
}

// SelectFiltered lists full account records matching filters for a platform.
func SelectFiltered(platform string, filters AccountFilters) []*AccountRecord {
	return selectFilteredIn(core.DB(), platform, filters, false)
}

// ListIDs returns ids for filters (filtering mode, no full detail loads).
func ListIDs(platform string, filters AccountFilters) []int {
	records := selectFilteredIn(core.DB(), platform, filters, true)
	out := make([]int, 0, len(records))
	for _, rec := range records {
		out = append(out, rec.ID)
	}
	return out
}

// ListResult is the paginated list response payload.
type ListResult struct {
	Total int
	Page  int
	Items []*AccountRecord
}

func listAccounts(platform string, filters AccountFilters, page, pageSize int) (int, []*AccountRecord) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 1
	}
	if pageSize > 200 {
		pageSize = 200
	}
	start := (page - 1) * pageSize
	db := core.DB()
	if filtersOnlySort(filters) && filters.SortBy != "checked_at" && filters.SortBy != "expires_at" {
		column := "created_at"
		if filters.SortBy == "updated_at" {
			column = "updated_at"
		}
		dir := "DESC"
		if filters.SortOrder == "asc" {
			dir = "ASC"
		}
		where := ""
		args := []any{}
		if platform != "" {
			where = " WHERE platform=?"
			args = append(args, platform)
		}
		countRow := queryOneRow(db, "SELECT COUNT(*) AS c FROM accounts"+where, args...)
		total := 0
		if countRow != nil {
			total = intOrZero(countRow["c"])
		}
		query := "SELECT * FROM accounts" + where + " ORDER BY " + column + " " + dir + ", id " + dir + " LIMIT ? OFFSET ?"
		models := queryRows(db, query, append(args, pageSize, start)...)
		return total, loadRecords(db, models, false)
	}
	matches := selectFilteredIn(db, platform, filters, true)
	pageIDs := []int{}
	for i := start; i < len(matches) && i < start+pageSize; i++ {
		pageIDs = append(pageIDs, matches[i].ID)
	}
	if len(pageIDs) == 0 {
		return len(matches), []*AccountRecord{}
	}
	args := []any{}
	for _, id := range pageIDs {
		args = append(args, id)
	}
	models := queryRows(db, "SELECT * FROM accounts WHERE id IN ("+placeholders(len(pageIDs))+")", args...)
	byID := map[int]map[string]any{}
	for _, model := range models {
		byID[intOrZero(model["id"])] = model
	}
	ordered := []map[string]any{}
	for _, id := range pageIDs {
		if model := byID[id]; model != nil {
			ordered = append(ordered, model)
		}
	}
	return len(matches), loadRecords(db, ordered, false)
}

// GetRecord loads one full AccountRecord or nil.
func GetRecord(accountID int) *AccountRecord {
	db := core.DB()
	model := queryOneRow(db, "SELECT * FROM accounts WHERE id=?", accountID)
	if model == nil {
		return nil
	}
	records := loadRecords(db, []map[string]any{model}, false)
	if len(records) == 0 {
		return nil
	}
	return records[0]
}

// SelectForExport mirrors AccountsRepository.select_for_export.
func SelectForExport(platform string, ids []int, selectAll bool, statusFilter, searchFilter string, filters AccountFilters) []*AccountRecord {
	if !selectAll && len(ids) == 0 {
		return []*AccountRecord{}
	}
	effective := effectiveFilters(filters, statusFilter, searchFilter)
	records := SelectFiltered(platform, effective)
	if !selectAll {
		selected := map[int]bool{}
		for _, id := range ids {
			selected[id] = true
		}
		out := make([]*AccountRecord, 0, len(records))
		for _, record := range records {
			if selected[record.ID] {
				out = append(out, record)
			}
		}
		return out
	}
	return records
}

// SelectForTask mirrors select_for_export and returns only account ids.
func SelectForTask(platform string, ids []int, selectAll bool, statusFilter, searchFilter string, filters map[string]any) []int {
	var f AccountFilters
	if filters == nil {
		f = DefaultAccountFilters()
	} else {
		f = AccountFiltersFromMap(filters)
	}
	records := SelectForExport(platform, ids, selectAll, statusFilter, searchFilter, f)
	out := make([]int, 0, len(records))
	for _, rec := range records {
		out = append(out, rec.ID)
	}
	return out
}

func filterStats(platform string) map[string]any {
	db := core.DB()
	query := "SELECT * FROM accounts"
	args := []any{}
	if platform != "" {
		query += " WHERE platform=?"
		args = append(args, platform)
	}
	query += " ORDER BY created_at DESC, id DESC"
	models := queryRows(db, query, args...)
	records := loadRecords(db, models, true)
	mailboxProviders := map[string]bool{}
	regions := map[string]bool{}
	pushTargetOrder := []string{}
	pushTargets := map[string]string{}
	counts := map[string]int{
		"total": len(records), "trial": 0, "subscribed": 0, "invalid": 0, "deactivated": 0,
		"mailbox_bound": 0, "phone_bound": 0, "unchecked": 0, "mfa_enabled": 0,
		"codex_authorized": 0, "codex_unauthorized": 0, "push_failed": 0, "push_not_pushed": 0,
	}
	for _, record := range records {
		view := record.AccountView
		status := safeDict(view["status"])
		security := safeDict(view["security"])
		mailbox := safeDict(safeDict(view["verification"])["mailbox"])
		codex := safeDict(view["codex"])
		statusValues := map[string]bool{record.LifecycleStatus: true, record.ValidityStatus: true, record.PlanState: true, record.DisplayStatus: true}
		if statusValues["trial"] {
			counts["trial"]++
		}
		if statusValues["subscribed"] {
			counts["subscribed"]++
		}
		if statusValues["deactivated"] {
			counts["deactivated"]++
		}
		if statusValues["invalid"] {
			counts["invalid"]++
		}
		if len(mailbox) > 0 {
			counts["mailbox_bound"]++
			if provider := text(mailbox["provider"]); provider != "" {
				mailboxProviders[provider] = true
			}
		}
		if pyTruthy(security["phone_bound"]) {
			counts["phone_bound"]++
		}
		if !pyTruthy(status["checked_at"]) && !pyTruthy(security["checked_at"]) {
			counts["unchecked"]++
		}
		if pyTruthy(security["mfa_enabled"]) {
			counts["mfa_enabled"]++
		}
		if pyTruthy(codex["authorized"]) {
			counts["codex_authorized"]++
		} else {
			counts["codex_unauthorized"]++
		}
		var latestDelivery map[string]any
		if len(record.PushDeliveries) > 0 {
			latestDelivery = safeDict(record.PushDeliveries[0])
		}
		for _, raw := range record.PushDeliveries {
			delivery := safeDict(raw)
			targetKey := strings.TrimSpace(text(delivery["target_key"]))
			if targetKey != "" {
				label := text(delivery["target_label"])
				if label == "" {
					label = targetKey
				}
				if _, exists := pushTargets[targetKey]; !exists {
					pushTargetOrder = append(pushTargetOrder, targetKey)
				}
				pushTargets[targetKey] = label
			}
		}
		if latestDelivery == nil {
			counts["push_not_pushed"]++
		} else if text(latestDelivery["status"]) == "failed" {
			counts["push_failed"]++
		}
		if region := strings.TrimSpace(text(record.Overview["region"])); region != "" {
			regions[region] = true
		}
	}
	sortedProviders := make([]string, 0, len(mailboxProviders))
	for k := range mailboxProviders {
		sortedProviders = append(sortedProviders, k)
	}
	sort.SliceStable(sortedProviders, func(i, j int) bool {
		return strings.ToLower(sortedProviders[i]) < strings.ToLower(sortedProviders[j])
	})
	providerList := make([]any, len(sortedProviders))
	for i, v := range sortedProviders {
		providerList[i] = v
	}
	sortedRegions := make([]string, 0, len(regions))
	for k := range regions {
		sortedRegions = append(sortedRegions, k)
	}
	sort.SliceStable(sortedRegions, func(i, j int) bool {
		return strings.ToLower(sortedRegions[i]) < strings.ToLower(sortedRegions[j])
	})
	regionList := make([]any, len(sortedRegions))
	for i, v := range sortedRegions {
		regionList[i] = v
	}
	sort.SliceStable(pushTargetOrder, func(i, j int) bool {
		return strings.ToLower(pushTargets[pushTargetOrder[i]]) < strings.ToLower(pushTargets[pushTargetOrder[j]])
	})
	targetList := make([]any, 0, len(pushTargetOrder))
	for _, key := range pushTargetOrder {
		targetList = append(targetList, map[string]any{"key": key, "label": pushTargets[key]})
	}
	out := map[string]any{}
	for k, v := range counts {
		out[k] = v
	}
	out["mailbox_providers"] = providerList
	out["regions"] = regionList
	out["push_targets"] = targetList
	return out
}

func globalStats() map[string]any {
	db := core.DB()
	models := queryRows(db, "SELECT * FROM accounts ORDER BY created_at DESC, id DESC")
	records := loadRecords(db, models, true)
	graphs := make([]map[string]any, 0, len(records))
	platforms := make([]string, 0, len(records))
	for _, record := range records {
		checked := safeDict(record.AccountView["status"])["checked_at"]
		graphs = append(graphs, map[string]any{
			"lifecycle_status": record.LifecycleStatus,
			"plan_state":       record.PlanState,
			"validity_status":  record.ValidityStatus,
			"display_status":   record.DisplayStatus,
			"checked_at":       checked,
		})
		platforms = append(platforms, record.Platform)
	}
	stats := computeAccountStats(graphs, platforms)
	out := map[string]any{
		"total":               len(records),
		"by_platform":         stats["by_platform"],
		"by_status":           stats["by_display_status"],
		"by_lifecycle_status": stats["by_lifecycle_status"],
		"by_plan_state":       stats["by_plan_state"],
		"by_validity_status":  stats["by_validity_status"],
		"by_display_status":   stats["by_display_status"],
	}
	return out
}

func parseIDPath(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return n, true
}

// deleteBatch deletes accounts and purges their graph rows; archives mailboxes via facade.
func deleteBatch(accountIDs []int) (map[int]bool, error) {
	found := map[int]bool{}
	if len(accountIDs) == 0 {
		return found, nil
	}
	db := core.DB()
	rows := queryRows(db, "SELECT id FROM accounts WHERE id IN ("+placeholders(len(accountIDs))+")", intArgs(accountIDs)...)
	foundIDs := []int{}
	for _, row := range rows {
		id := intOrZero(row["id"])
		if id > 0 {
			found[id] = true
			foundIDs = append(foundIDs, id)
		}
	}
	if len(foundIDs) == 0 {
		return found, nil
	}
	mailboxes.ArchiveAccountMailboxes(foundIDs)
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	purgeAccountGraphs(tx, foundIDs)
	if _, err := tx.Exec("DELETE FROM accounts WHERE id IN ("+placeholders(len(foundIDs))+")", intArgs(foundIDs)...); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return found, nil
}

// deleteOne deletes one account returning ok.
func deleteOne(accountID int) bool {
	found, err := deleteBatch([]int{accountID})
	if err != nil {
		return false
	}
	return found[accountID]
}

// DeleteBatchResult mirrors AccountsService.delete_accounts.
type DeleteBatchResult struct {
	Deleted    int
	MissingIDs []int
	FailedIDs  []int
	Error      string
}

func deleteAccounts(accountIDs []int) DeleteBatchResult {
	seen := map[int]bool{}
	ids := []int{}
	for _, id := range accountIDs {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	result := DeleteBatchResult{MissingIDs: []int{}, FailedIDs: []int{}}
	const batchSize = 400
	for offset := 0; offset < len(ids); offset += batchSize {
		end := offset + batchSize
		if end > len(ids) {
			end = len(ids)
		}
		batch := ids[offset:end]
		removed, err := deleteBatch(batch)
		if err != nil {
			result.FailedIDs = append(result.FailedIDs, ids[offset:]...)
			lower := strings.ToLower(err.Error())
			if strings.Contains(lower, "constraint") {
				result.Error = "存在关联数据约束，当前批次已回滚"
			} else {
				result.Error = "数据库操作失败，已停止删除"
			}
			break
		}
		result.Deleted += len(removed)
		for _, id := range batch {
			if !removed[id] {
				result.MissingIDs = append(result.MissingIDs, id)
			}
		}
	}
	return result
}

// ListAccountsPage lists serialized account records for the API page.
func ListAccountsPage(platform string, filters AccountFilters, page, pageSize int) (int, []*AccountRecord) {
	return listAccounts(platform, filters, page, pageSize)
}

// FilterStats returns the aggregated filter facets/counts for a platform.
func FilterStats(platform string) map[string]any { return filterStats(platform) }

// StatsAll returns aggregate stats across all accounts.
func StatsAll() map[string]any { return globalStats() }

// DeleteAccounts deletes a batch of accounts and reports deleted/missing/failed ids.
func DeleteAccounts(ids []int) DeleteBatchResult { return deleteAccounts(ids) }

// DeleteAccount deletes a single account.
func DeleteAccount(accountID int) bool { return deleteOne(accountID) }

// UpdateAccount applies a PATCH update command and returns the serialized account.
func UpdateAccount(accountID int, cmd UpdateCommand) map[string]any {
	return updateAccount(accountID, cmd)
}
