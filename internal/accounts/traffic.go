package accounts

import (
	"sort"
	"strings"

	"fuckgpt-go/internal/core"
)

var registrationStages = map[string]bool{"register": true}
var twoFAStages = map[string]bool{"two_fa_auto": true, "enable_2fa": true}

func safeIntNonNeg(v any) int {
	n := intOrZero(v)
	if n < 0 {
		return 0
	}
	return n
}

// RecordTrafficEvents persists measured traffic events for one account.
// events items mirror build_traffic_event dicts.
func RecordTrafficEvents(events []any, accountID int, taskID string) int {
	if len(events) == 0 {
		return 0
	}
	now := nowDB()
	tx, err := core.DB().Begin()
	if err != nil {
		return 0
	}
	defer tx.Rollback()
	inserted := 0
	for _, raw := range events {
		event, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		upload := safeIntNonNeg(event["bytes_upload"])
		download := safeIntNonNeg(event["bytes_download"])
		connections := safeIntNonNeg(event["connections"])
		if upload+download <= 0 && connections <= 0 {
			continue
		}
		taskIDValue := text(event["task_id"])
		if taskIDValue == "" {
			taskIDValue = text(taskID)
		}
		stage := text(event["stage"])
		if stage == "" {
			stage = "register"
		}
		egress := text(event["egress_mode"])
		if egress == "" {
			egress = "direct"
		}
		errMsg := truncateRunes(strOf(event["error"]), 500)
		detail := safeDict(event["detail"])
		created := now
		if v := event["created_at"]; v != nil {
			if t, ok := parseFlexibleTime(v); ok {
				created = formatDBTime(t)
			} else if s := text(v); s != "" && isAllDigits(s) {
				created = s
			}
		}
		var accountArg any
		if accountID > 0 {
			accountArg = accountID
		}
		_, err := tx.Exec(`INSERT INTO account_traffic_events(account_id, task_id, stage, egress_mode, via_front_proxy, bytes_upload, bytes_download, connections, success, error, duration_ms, detail_json, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			accountArg, taskIDValue, stage, egress, boolInt(pyTruthy(event["via_front_proxy"])),
			upload, download, connections, boolInt(pyTruthy(event["success"])), errMsg,
			safeIntNonNeg(event["duration_ms"]), compactJSON(detail), created)
		if err == nil {
			inserted++
		}
	}
	if inserted == 0 {
		_ = tx.Rollback()
		return 0
	}
	if err := tx.Commit(); err != nil {
		return 0
	}
	return inserted
}

// RecordTrafficEvent records a single stage traffic event.
func RecordTrafficEvent(accountID int, stage, egressMode string, viaFrontProxy bool, snapshot map[string]any, success bool, errMsg string, durationMs int, detail map[string]any, taskID string) int {
	event := map[string]any{
		"task_id": taskID, "stage": stage, "egress_mode": egressMode,
		"via_front_proxy": viaFrontProxy,
		"bytes_upload":    snapshot["upload_bytes"],
		"bytes_download":  snapshot["download_bytes"],
		"connections":     snapshot["connections"],
		"success":         success, "error": truncateRunes(errMsg, 500),
		"duration_ms": durationMs, "detail": detail,
	}
	return RecordTrafficEvents([]any{event}, accountID, taskID)
}

func trafficEventToDict(row map[string]any) map[string]any {
	var accountID any
	if row["account_id"] != nil {
		accountID = intOrZero(row["account_id"])
	}
	upload := safeIntNonNeg(row["bytes_upload"])
	download := safeIntNonNeg(row["bytes_download"])
	egress := text(row["egress_mode"])
	if egress == "" {
		egress = "direct"
	}
	return map[string]any{
		"id":              intOrZero(row["id"]),
		"account_id":      accountID,
		"task_id":         text(row["task_id"]),
		"stage":           text(row["stage"]),
		"egress_mode":     egress,
		"via_front_proxy": pyTruthy(row["via_front_proxy"]),
		"bytes_upload":    upload,
		"bytes_download":  download,
		"bytes_total":     upload + download,
		"connections":     safeIntNonNeg(row["connections"]),
		"success":         pyTruthy(row["success"]),
		"error":           text(row["error"]),
		"duration_ms":     safeIntNonNeg(row["duration_ms"]),
		"created_at":      serializeDTValue(row["created_at"]),
		"detail":          core.ParseJSONObject(text(row["detail_json"])),
	}
}

func summarizeTrafficEvents(events []map[string]any) map[string]any {
	summary := map[string]any{
		"has_data":              false,
		"upload_bytes":          0,
		"download_bytes":        0,
		"total_bytes":           0,
		"connections":           0,
		"proxy_service_bytes":   0,
		"front_proxy_bytes":     0,
		"direct_bytes":          0,
		"manual_bytes":          0,
		"other_bytes":           0,
		"via_front_proxy_bytes": 0,
		"registration_bytes":    0,
		"two_fa_bytes":          0,
		"other_stage_bytes":     0,
		"failed_bytes":          0,
		"stages":                []any{},
		"events":                []any{},
		"updated_at":            "",
	}
	if len(events) == 0 {
		return summary
	}
	normalized := make([]map[string]any, 0, len(events))
	for _, event := range events {
		normalized = append(normalized, event)
	}
	sort.SliceStable(normalized, func(i, j int) bool {
		ci, cj := text(normalized[i]["created_at"]), text(normalized[j]["created_at"])
		if ci != cj {
			return ci < cj
		}
		return intOrZero(normalized[i]["id"]) < intOrZero(normalized[j]["id"])
	})
	type groupKey struct {
		stage, egress string
		viaFront      bool
	}
	stageGroups := map[groupKey]map[string]any{}
	groupOrder := []groupKey{}
	for _, event := range normalized {
		upload := safeIntNonNeg(event["bytes_upload"])
		download := safeIntNonNeg(event["bytes_download"])
		total := upload + download
		connections := safeIntNonNeg(event["connections"])
		egress := text(event["egress_mode"])
		if egress == "" {
			egress = "manual"
		}
		stage := text(event["stage"])
		viaFront := pyTruthy(event["via_front_proxy"])
		summary["has_data"] = true
		summary["upload_bytes"] = summary["upload_bytes"].(int) + upload
		summary["download_bytes"] = summary["download_bytes"].(int) + download
		summary["total_bytes"] = summary["total_bytes"].(int) + total
		summary["connections"] = summary["connections"].(int) + connections
		switch egress {
		case "proxy_service":
			summary["proxy_service_bytes"] = summary["proxy_service_bytes"].(int) + total
		case "front_proxy":
			summary["front_proxy_bytes"] = summary["front_proxy_bytes"].(int) + total
		case "direct":
			summary["direct_bytes"] = summary["direct_bytes"].(int) + total
		case "manual":
			summary["manual_bytes"] = summary["manual_bytes"].(int) + total
		default:
			summary["other_bytes"] = summary["other_bytes"].(int) + total
		}
		if viaFront {
			summary["via_front_proxy_bytes"] = summary["via_front_proxy_bytes"].(int) + total
		}
		if registrationStages[stage] {
			summary["registration_bytes"] = summary["registration_bytes"].(int) + total
		} else if twoFAStages[stage] {
			summary["two_fa_bytes"] = summary["two_fa_bytes"].(int) + total
		} else {
			summary["other_stage_bytes"] = summary["other_stage_bytes"].(int) + total
		}
		success := pyTruthy(event["success"])
		if !success {
			summary["failed_bytes"] = summary["failed_bytes"].(int) + total
		}
		createdAt := text(event["created_at"])
		if createdAt != "" && createdAt > text(summary["updated_at"]) {
			summary["updated_at"] = createdAt
		}
		key := groupKey{stage: stage, egress: egress, viaFront: viaFront}
		group := stageGroups[key]
		if group == nil {
			group = map[string]any{
				"stage": stage, "egress_mode": egress, "via_front_proxy": viaFront,
				"upload_bytes": 0, "download_bytes": 0, "total_bytes": 0, "connections": 0,
				"events": 0, "failed_events": 0, "failed_bytes": 0,
				"first_at": createdAt, "last_at": createdAt,
				"last_success": success, "last_error": text(event["error"]),
			}
			stageGroups[key] = group
			groupOrder = append(groupOrder, key)
		}
		group["upload_bytes"] = group["upload_bytes"].(int) + upload
		group["download_bytes"] = group["download_bytes"].(int) + download
		group["total_bytes"] = group["total_bytes"].(int) + total
		group["connections"] = group["connections"].(int) + connections
		group["events"] = group["events"].(int) + 1
		if !success {
			group["failed_events"] = group["failed_events"].(int) + 1
			group["failed_bytes"] = group["failed_bytes"].(int) + total
		}
		firstAt := text(group["first_at"])
		if firstAt == "" || (createdAt != "" && createdAt < firstAt) {
			group["first_at"] = createdAt
		}
		if createdAt != "" && createdAt >= text(group["last_at"]) {
			group["last_at"] = createdAt
			group["last_success"] = success
			group["last_error"] = text(event["error"])
		}
	}
	stageRank := func(stage string) int {
		if registrationStages[stage] {
			return 0
		}
		if twoFAStages[stage] {
			return 1
		}
		return 2
	}
	sort.SliceStable(groupOrder, func(i, j int) bool {
		gi, gj := stageGroups[groupOrder[i]], stageGroups[groupOrder[j]]
		ri, rj := stageRank(text(gi["stage"])), stageRank(text(gj["stage"]))
		if ri != rj {
			return ri < rj
		}
		return text(gi["last_at"]) < text(gj["last_at"])
	})
	stages := []any{}
	for _, key := range groupOrder {
		stages = append(stages, stageGroups[key])
	}
	summary["stages"] = stages
	start := 0
	if len(normalized) > 50 {
		start = len(normalized) - 50
	}
	tail := normalized[start:]
	eventsOut := make([]any, 0, len(tail))
	for i := len(tail) - 1; i >= 0; i-- {
		eventsOut = append(eventsOut, tail[i])
	}
	summary["events"] = eventsOut
	return summary
}

func loadTrafficSummaries(q querier, accountIDs []int) map[int]map[string]any {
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
	rows := queryRows(q, "SELECT * FROM account_traffic_events WHERE account_id IN ("+placeholders(len(ids))+") ORDER BY created_at, id", intArgs(ids)...)
	grouped := map[int][]map[string]any{}
	for _, row := range rows {
		if row["account_id"] == nil {
			continue
		}
		id := intOrZero(row["account_id"])
		grouped[id] = append(grouped[id], trafficEventToDict(row))
	}
	out := map[int]map[string]any{}
	for id, items := range grouped {
		if len(items) > 0 {
			out[id] = summarizeTrafficEvents(items)
		}
	}
	return out
}

// StageForAction mirrors core.account_traffic.stage_for_action.
func StageForAction(actionID string) string {
	switch strings.ToLower(strings.TrimSpace(actionID)) {
	case "enable_2fa":
		return "enable_2fa"
	case "relogin":
		return "relogin"
	case "reset_password":
		return "reset_password"
	case "codex_oauth_authorize":
		return "codex_oauth"
	}
	return ""
}
