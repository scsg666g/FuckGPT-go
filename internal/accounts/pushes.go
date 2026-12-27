package accounts

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

var cpaPushMu sync.Mutex

// ListPushTargets mirrors AccountPushService.list_targets.
func ListPushTargets() []map[string]any {
	settings := providers.ListEnabledSettings("push")
	targets := make([]map[string]any, 0, len(settings))
	for _, setting := range settings {
		runtime := providers.ResolveRuntimeSettings("push", setting.ProviderKey, nil)
		format := "codex"
		if setting.ProviderKey != "cpa" {
			if v := text(runtime[setting.ProviderKey+"_payload_format"]); v != "" {
				format = v
			}
		}
		label := setting.DisplayName
		if label == "" {
			label = setting.ProviderKey
		}
		targets = append(targets, map[string]any{
			"key":            setting.ProviderKey,
			"label":          label,
			"is_default":     setting.IsDefault,
			"payload_format": format,
		})
	}
	return targets
}

// ListUnpushedIDs mirrors AccountsRepository.list_unpushed_ids.
// limit <= 0 means no limit.
func ListUnpushedIDs(platform string, limit int, excludeTaskIDs map[string]bool) []int {
	db := core.DB()
	query := `SELECT a.id FROM accounts a WHERE a.platform=? AND NOT EXISTS (SELECT 1 FROM account_push_deliveries d WHERE d.account_id = a.id)`
	args := []any{platform}
	active := map[string]bool{}
	for id := range excludeTaskIDs {
		if strings.TrimSpace(id) != "" {
			active[strings.TrimSpace(id)] = true
		}
	}
	if len(active) > 0 {
		held := []int{}
		for _, row := range queryRows(db, "SELECT account_id, raw_json FROM account_security_profile") {
			raw := core.ParseJSONObject(text(row["raw_json"]))
			taskID := text(raw["registration_task_id"])
			if taskID != "" && active[taskID] {
				held = append(held, intOrZero(row["account_id"]))
			}
		}
		if len(held) > 0 {
			query += " AND a.id NOT IN (" + placeholders(len(held)) + ")"
			for _, id := range held {
				args = append(args, id)
			}
		}
	}
	query += " ORDER BY a.id"
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows := queryRows(db, query, args...)
	out := make([]int, 0, len(rows))
	for _, row := range rows {
		out = append(out, intOrZero(row["id"]))
	}
	return out
}

type cpaPushSchedule struct {
	Interval   int
	BatchSize  int
	BatchDelay int
}

func parseCPAPushNumber(config map[string]any, key string) (int, error) {
	raw, ok := config[key]
	if !ok || raw == nil {
		return 0, nil
	}
	textVal := strings.TrimSpace(pyString(raw))
	if textVal == "" {
		return 0, nil
	}
	for _, r := range textVal {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid")
		}
	}
	digits := strings.TrimLeft(textVal, "0")
	if len(digits) > 16 {
		return 0, fmt.Errorf("invalid")
	}
	if digits == "" {
		return 0, nil
	}
	var n int64
	_, err := fmt.Sscanf(digits, "%d", &n)
	if err != nil || n > (1<<53)-1 {
		return 0, fmt.Errorf("invalid")
	}
	return int(n), nil
}

func getCPAPushSchedule() cpaPushSchedule {
	setting := providers.GetSettingByKey("push", "cpa")
	if setting == nil || !setting.Enabled {
		return cpaPushSchedule{}
	}
	config := setting.Config
	interval, err1 := parseCPAPushNumber(config, "cpa_push_interval_seconds")
	batchSize, err2 := parseCPAPushNumber(config, "cpa_push_batch_size")
	batchDelay, err3 := parseCPAPushNumber(config, "cpa_push_batch_delay_seconds")
	if err1 != nil || err2 != nil || err3 != nil {
		return cpaPushSchedule{}
	}
	return cpaPushSchedule{Interval: interval, BatchSize: batchSize, BatchDelay: batchDelay}
}

func markPendingDeliveries(accountIDs []int, targetKey, targetLabel, payloadFormat string) {
	if len(accountIDs) == 0 {
		return
	}
	db := core.DB()
	tx, err := db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	now := nowDB()
	for _, accountID := range accountIDs {
		row := queryOneRow(tx, "SELECT id, attempt_count FROM account_push_deliveries WHERE account_id=? AND target_key=?", accountID, targetKey)
		if row == nil {
			_, _ = tx.Exec(`INSERT INTO account_push_deliveries(account_id, target_key, target_label, payload_format, status, attempt_count, http_status, last_error, last_attempt_at, pushed_at, created_at, updated_at)
				VALUES(?,?,?,?,?,?,?,?,?,NULL,?,?)`,
				accountID, targetKey, targetLabel, payloadFormat, "pending", 1, 0, "", now, now, now)
		} else {
			attempt := intOrZero(row["attempt_count"]) + 1
			_, _ = tx.Exec(`UPDATE account_push_deliveries SET target_label=?, payload_format=?, status='pending', attempt_count=?, http_status=0, last_error='', last_attempt_at=?, updated_at=? WHERE id=?`,
				targetLabel, payloadFormat, attempt, now, now, intOrZero(row["id"]))
		}
	}
	_ = tx.Commit()
}

func recordDeliveryResults(results []map[string]any, targetKey string) {
	if len(results) == 0 {
		return
	}
	db := core.DB()
	tx, err := db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	now := nowDB()
	for _, result := range results {
		accountID := intOrZero(result["account_id"])
		row := queryOneRow(tx, "SELECT id FROM account_push_deliveries WHERE account_id=? AND target_key=?", accountID, targetKey)
		if row == nil {
			continue
		}
		status := "failed"
		if pyTruthy(result["ok"]) {
			status = "success"
		}
		httpStatus := intOrZero(result["http_status"])
		lastError := truncateRunes(pyString(result["error"]), 500)
		if status == "success" {
			_, _ = tx.Exec("UPDATE account_push_deliveries SET status=?, http_status=?, last_error=?, pushed_at=?, updated_at=? WHERE id=?",
				status, httpStatus, lastError, now, now, intOrZero(row["id"]))
		} else {
			_, _ = tx.Exec("UPDATE account_push_deliveries SET status=?, http_status=?, last_error=?, updated_at=? WHERE id=?",
				status, httpStatus, lastError, now, intOrZero(row["id"]))
		}
	}
	_ = tx.Commit()
}

func emptyPushReport(resolvedKey, label, format string) map[string]any {
	return makePushReport(resolvedKey, label, format, []map[string]any{})
}

func makePushReport(resolvedKey, label, format string, results []map[string]any) map[string]any {
	succeeded := 0
	items := make([]any, 0, len(results))
	for _, result := range results {
		if pyTruthy(result["ok"]) {
			succeeded++
		}
		items = append(items, result)
	}
	return map[string]any{
		"ok":             succeeded == len(results),
		"target_key":     resolvedKey,
		"target_label":   label,
		"payload_format": format,
		"total":          len(results),
		"succeeded":      succeeded,
		"failed":         len(results) - succeeded,
		"results":        items,
	}
}

func pushAccountsInternal(selection ExportSelection, targetKey, payloadFormat string, onlyUnpushed bool) (map[string]any, error) {
	resolvedKey := targetKey
	if resolvedKey == "" {
		resolvedKey = providers.DefaultProviderKey("push", true)
	}
	if resolvedKey == "" {
		return nil, core.Err(400, "未配置已启用的推送目标，请先到设置 → 推送目标中配置")
	}
	if resolvedKey == "cpa" {
		cpaPushMu.Lock()
		defer cpaPushMu.Unlock()
	}
	var schedule *cpaPushSchedule
	if onlyUnpushed {
		s := getCPAPushSchedule()
		schedule = &s
		if resolvedKey != "cpa" || s.Interval == 0 {
			return emptyPushReport(resolvedKey, "CPA（CLIProxyAPI）", "codex"), nil
		}
	}
	setting := providers.GetSettingByKey("push", resolvedKey)
	if setting == nil || !setting.Enabled {
		return nil, core.Err(400, "推送目标不存在或未启用")
	}
	definition, _ := providers.GetDefinition("push", resolvedKey)
	if definition == nil {
		return nil, core.Err(400, fmt.Sprintf("未找到推送目标定义: %s", resolvedKey))
	}
	runtime := providers.ResolveRuntimeSettings("push", resolvedKey, nil)
	selectedFormat := ""
	if resolvedKey == "cpa" {
		selectedFormat = "codex"
	} else {
		selectedFormat = payloadFormat
		if selectedFormat == "" {
			selectedFormat = text(runtime[resolvedKey+"_payload_format"])
		}
		if selectedFormat == "" {
			selectedFormat = "codex"
		}
		if selectedFormat != "codex" && selectedFormat != "sub2api" {
			return nil, core.Err(400, "不支持的推送格式: "+selectedFormat)
		}
	}
	if onlyUnpushed {
		filters := selection.Filters
		if filters.SortBy == "" {
			filters.SortBy = "created_at"
		}
		if filters.SortOrder == "" {
			filters.SortOrder = "desc"
		}
		filters.PushStatus = "not_pushed"
		filters.PushTarget = ""
		selection.Filters = filters
	}
	records := SelectForExport(selection.Platform, selection.IDs, selection.SelectAll, selection.StatusFilter, selection.SearchFilter, selection.normalizedFilters())
	if schedule != nil && schedule.BatchSize > 0 {
		sort.SliceStable(records, func(i, j int) bool { return records[i].ID < records[j].ID })
		if len(records) > schedule.BatchSize {
			records = records[:schedule.BatchSize]
		}
	}
	label := firstText(setting.DisplayName, definition.Label, resolvedKey)
	if len(records) == 0 {
		if onlyUnpushed {
			return emptyPushReport(resolvedKey, label, selectedFormat), nil
		}
		return nil, core.Err(400, "没有可推送的账号")
	}
	providers.LoadAll()
	driver := text(definition.DriverType)
	if driver == "" {
		driver = resolvedKey
	}
	provider, err := providers.CreatePushProvider(driver, runtime)
	if err != nil {
		return nil, core.Err(400, err.Error())
	}
	if provider == nil {
		return nil, core.Err(400, fmt.Sprintf("未注册的 provider: push/%s", driver))
	}
	if cfgErr := provider.ConfigurationError(); cfgErr != "" {
		return nil, core.Err(400, cfgErr)
	}
	accountIDs := make([]int, 0, len(records))
	for _, record := range records {
		accountIDs = append(accountIDs, record.ID)
	}
	markPendingDeliveries(accountIDs, resolvedKey, label, selectedFormat)

	results := make([]map[string]any, 0, len(records))
	for _, record := range records {
		var payload map[string]any
		var buildErr error
		if resolvedKey == "cpa" {
			payload = MakeCPAPayload(record)
		} else if selectedFormat == "codex" {
			payload, buildErr = MakeCodexInventoryPayload(record)
		} else {
			payload = MakeSub2apiPayload(record)
		}
		if buildErr != nil {
			msg := buildErr.Error()
			if he, ok := buildErr.(*core.HTTPError); ok {
				msg = pyString(he.Detail)
			}
			results = append(results, map[string]any{
				"account_id": record.ID, "email": record.Email, "ok": false,
				"http_status": 0, "error": msg,
			})
			continue
		}
		resp, pushErr := provider.Push(payload)
		if pushErr != nil {
			results = append(results, map[string]any{
				"account_id": record.ID, "email": record.Email, "ok": false,
				"http_status": 0, "error": "推送失败：" + pushErr.Error(),
			})
			continue
		}
		results = append(results, map[string]any{
			"account_id": record.ID, "email": record.Email, "ok": resp.OK,
			"http_status": resp.HTTPStatus, "error": resp.Error,
		})
	}
	sort.SliceStable(results, func(i, j int) bool {
		return intOrZero(results[i]["account_id"]) < intOrZero(results[j]["account_id"])
	})
	recordDeliveryResults(results, resolvedKey)
	return makePushReport(resolvedKey, label, selectedFormat, results), nil
}

// PushAccounts mirrors AccountPushService.push_accounts for an explicit selection.
func PushAccounts(selection ExportSelection, targetKey, payloadFormat string) (map[string]any, error) {
	return pushAccountsInternal(selection, targetKey, payloadFormat, false)
}

// PushAccountsForTask pushes the given account ids to one target and records
// account_push_deliveries. Returned keys: pushed, failed, error, items.
func PushAccountsForTask(platform string, accountIDs []int, targetKey, payloadFormat, source string) map[string]any {
	if platform == "" {
		platform = "chatgpt"
	}
	selection := ExportSelection{
		Platform: platform, IDs: accountIDs, SelectAll: false,
		Filters: DefaultAccountFilters(),
	}
	onlyUnpushed := source == "cpa_schedule"
	result, err := pushAccountsInternal(selection, targetKey, payloadFormat, onlyUnpushed)
	if err != nil {
		msg := err.Error()
		if he, ok := err.(*core.HTTPError); ok {
			msg = pyString(he.Detail)
		}
		return map[string]any{"pushed": 0, "failed": 0, "error": msg, "items": []any{}}
	}
	items := []any{}
	if list, ok := result["results"].([]any); ok {
		items = list
	}
	pushed := core.ToInt(result["succeeded"], 0)
	failed := core.ToInt(result["failed"], 0)
	errMsg := ""
	if failed > 0 {
		for _, raw := range items {
			item := safeDict(raw)
			if !pyTruthy(item["ok"]) {
				errMsg = text(item["error"])
				if errMsg == "" {
					errMsg = "推送失败"
				}
				break
			}
		}
	}
	return map[string]any{
		"pushed": pushed, "failed": failed, "error": errMsg, "items": items,
	}
}
