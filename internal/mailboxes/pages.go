package mailboxes

import (
	"fmt"
	"sort"
	"strings"

	"fuckgpt-go/internal/core"
)

// SummaryFields mirrors infrastructure.mailbox_pages.SUMMARY_FIELDS.
var SummaryFields = []string{
	"id", "mailbox_account_id", "mailbox_address_id", "address", "address_type", "provider",
	"parent_email", "login_account", "status", "chatgpt_account_id", "chatgpt_account_email",
	"created_at", "updated_at", "allocation_id",
	"review_category", "failure_code", "failure_stage", "recoverable", "recover_action",
	"review_reason",
}

// SummaryOrderNote: order is used when projecting summary maps.
func reviewMeta(row map[string]any, status string) map[string]any {
	metadata := map[string]any{}
	if m, ok := row["metadata"].(map[string]any); ok {
		metadata = m
	}
	category := firstNonEmpty(row["review_category"], metadata["review_category"])
	failureCode := firstNonEmpty(row["failure_code"], metadata["failure_code"])
	stage := firstNonEmpty(row["failure_stage"], metadata["failure_stage"])
	reason := firstNonEmpty(row["review_reason"], metadata["review_reason"], metadata["last_failure_reason"])
	recoverable := row["recoverable"]
	action := firstNonEmpty(row["recover_action"], metadata["recover_action"])
	if category == "" && (status == resourcePendingReview || status == resourceArchived) && reason != "" {
		review := ClassifyFailure(reason)
		category = textValue(review["review_category"])
		if failureCode == "" {
			failureCode = textValue(review["failure_code"])
		}
		if stage == "" {
			stage = textValue(review["failure_stage"])
		}
		if recoverable == nil {
			recoverable = review["recoverable"]
		}
		if action == "" {
			action = textValue(review["recover_action"])
		}
	}
	return map[string]any{
		"review_category": category,
		"failure_code":    failureCode,
		"failure_stage":   stage,
		"recoverable":     recoverable,
		"recover_action":  action,
		"review_reason":   reason,
	}
}

func pageStatus(value string) string {
	if value == "registered" {
		return "bound"
	}
	return value
}

func projectSummary(row map[string]any) map[string]any {
	out := make(map[string]any, len(SummaryFields))
	for _, k := range SummaryFields {
		if v, ok := row[k]; ok {
			out[k] = v
		} else {
			out[k] = nil
		}
	}
	return out
}

func sortedProviders(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// MailboxPage mirrors infrastructure.mailbox_pages.mailbox_page.
// poolKeys nil means unavailable/invalid pool; empty non-nil means no entries.
// limit <= 0 means no page limit.
func MailboxPage(store *Store, status, provider, search string, poolKeys map[string]bool, offset, limit int, category string) map[string]any {
	search = strings.ToLower(strings.TrimSpace(search))
	if len(store.ListAddresses()) > 0 {
		return mixedPage(store, status, provider, search, poolKeys, offset, limit, category)
	}
	return sqlPage(store, status, provider, search, poolKeys, offset, limit, category)
}

func mixedPage(store *Store, status, provider, search string, poolKeys map[string]bool, offset, limit int, category string) map[string]any {
	rows := store.ListResources()
	counts := map[string]int{}
	providerSet := map[string]bool{}
	reviewCounts := map[string]int{}
	for _, row := range rows {
		counts[pageStatus(core.Str(row["status"]))]++
		if p := core.Str(row["provider"]); p != "" {
			providerSet[p] = true
		}
	}
	for _, row := range rows {
		rowStatus := core.Str(row["status"])
		if rowStatus == resourcePendingReview || rowStatus == resourceArchived {
			meta := reviewMeta(row, pageStatus(rowStatus))
			if cat := textValue(meta["review_category"]); cat != "" {
				reviewCounts[cat]++
				for k, v := range meta {
					if summaryFieldSet[k] {
						row[k] = v
					}
				}
			}
		}
	}
	matches := []map[string]any{}
	for _, row := range rows {
		rowStatus := core.Str(row["status"])
		rowProvider := core.Str(row["provider"])
		if provider != "all" && rowProvider != provider {
			continue
		}
		if category != "all" && core.Str(row["review_category"]) != category {
			continue
		}
		if status == "outside_api_pool" {
			address := strings.ToLower(strings.TrimSpace(core.Str(row["address"])))
			if rowStatus != resourceAvailable || rowProvider != "api_mailbox" || poolKeys == nil || poolKeys[address] {
				continue
			}
		} else if status == "all" {
			if rowStatus == resourceArchived && category == "all" {
				continue
			}
		} else if status != "any" && pageStatus(rowStatus) != status {
			continue
		}
		if search != "" {
			matched := false
			for _, k := range []string{"address", "parent_email", "login_account", "provider", "chatgpt_account_email", "chatgpt_account_id"} {
				if strings.Contains(strings.ToLower(core.Str(row[k])), search) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		matches = append(matches, row)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		ai := core.Str(matches[i]["status"]) != resourceAvailable
		aj := core.Str(matches[j]["status"]) != resourceAvailable
		if ai == aj {
			return false
		}
		return !ai
	})
	page := matches
	if limit > 0 {
		if offset >= len(matches) {
			page = []map[string]any{}
		} else {
			end := offset + limit
			if end > len(matches) {
				end = len(matches)
			}
			page = matches[offset:end]
		}
	}
	items := make([]map[string]any, 0, len(page))
	for _, row := range page {
		items = append(items, projectSummary(row))
	}
	return map[string]any{
		"items":         items,
		"total":         len(matches),
		"counts":        counts,
		"providers":     sortedProviders(providerSet),
		"review_counts": reviewCounts,
	}
}

var summaryFieldSet = func() map[string]bool {
	out := map[string]bool{}
	for _, k := range SummaryFields {
		out[k] = true
	}
	return out
}()

func sqlPage(store *Store, status, provider, search string, poolKeys map[string]bool, offset, limit int, category string) map[string]any {
	counts := map[string]int{}
	providerSet := map[string]bool{}
	reviewCounts := map[string]int{}
	if rows, err := core.QueryAll(`SELECT status, provider_name, COUNT(*) AS count FROM mailbox_resources GROUP BY status, provider_name`); err == nil {
		for _, row := range rows {
			counts[pageStatus(core.Str(row["status"]))] += core.ToInt(row["count"], 0)
			if name := core.Str(row["provider_name"]); name != "" {
				providerSet[name] = true
			}
		}
	}
	if rows, err := core.QueryAll(`SELECT status, metadata_json FROM mailbox_resources WHERE status IN (?,?)`,
		resourcePendingReview, resourceArchived); err == nil {
		for _, row := range rows {
			metadata := core.ParseJSONObject(core.Str(row["metadata_json"]))
			cat := textValue(metadata["review_category"])
			if cat == "" {
				reason := firstNonEmpty(metadata["review_reason"], metadata["last_failure_reason"])
				if reason != "" {
					cat = textValue(ClassifyFailure(reason)["review_category"])
				}
			}
			if cat != "" {
				reviewCounts[cat]++
			}
		}
	}

	where := []string{"1=1"}
	args := []any{}
	if provider != "all" {
		where = append(where, "r.provider_name = ?")
		args = append(args, provider)
	}
	if category != "all" {
		spaced := fmt.Sprintf(`"review_category": "%s"`, category)
		compact := fmt.Sprintf(`"review_category":"%s"`, category)
		where = append(where, "(instr(r.metadata_json, ?) > 0 OR instr(r.metadata_json, ?) > 0)")
		args = append(args, spaced, compact)
	}
	switch status {
	case "all":
		if category == "all" {
			where = append(where, "r.status != 'archived'")
		}
	case "bound":
		where = append(where, "r.status IN ('bound','registered')")
	case "outside_api_pool":
		available, err := core.QueryAll(`SELECT id, address FROM mailbox_resources WHERE provider_name='api_mailbox' AND status='available'`)
		if err != nil {
			available = nil
		}
		outside := []any{}
		if poolKeys != nil {
			for _, row := range available {
				address := strings.ToLower(strings.TrimSpace(core.Str(row["address"])))
				if !poolKeys[address] {
					outside = append(outside, core.ToInt(row["id"], 0))
				}
			}
		}
		if len(outside) == 0 {
			where = append(where, "1=0")
		} else {
			ph := strings.TrimSuffix(strings.Repeat("?,", len(outside)), ",")
			where = append(where, fmt.Sprintf("r.id IN (%s)", ph))
			args = append(args, outside...)
		}
	case "any":
	default:
		where = append(where, "r.status = ?")
		args = append(args, status)
	}
	if search != "" {
		searchArg := "%" + escapeLike(search) + "%"
		where = append(where, `(lower(r.address) LIKE ? ESCAPE '\' OR lower(r.parent_address) LIKE ? ESCAPE '\' OR
			lower(r.provider_name) LIKE ? ESCAPE '\' OR lower(l.account_email) LIKE ? ESCAPE '\' OR
			CAST(l.account_id AS TEXT) LIKE ? ESCAPE '\')`)
		args = append(args, searchArg, searchArg, searchArg, searchArg, "%"+escapeLike(search)+"%")
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	_ = core.DB().QueryRow(`SELECT COUNT(*) FROM mailbox_resources r
		LEFT JOIN mailbox_account_links l ON l.resource_id = r.id WHERE `+whereSQL, args...).Scan(&total)

	orderSQL := "r.updated_at DESC, r.id DESC"
	if status == "all" || status == "any" {
		orderSQL = "CASE WHEN r.status = 'available' THEN 0 ELSE 1 END ASC, r.updated_at DESC, r.id DESC"
	}
	query := `SELECT r.id, r.address, r.parent_address, r.provider_name, r.status, r.created_at, r.updated_at,
		r.metadata_json, l.account_id AS link_account_id, l.account_email AS link_account_email,
		(SELECT a.id FROM mailbox_allocations a WHERE a.resource_id = r.id ORDER BY a.started_at DESC, a.id DESC LIMIT 1) AS allocation_id
		FROM mailbox_resources r
		LEFT JOIN mailbox_account_links l ON l.resource_id = r.id
		WHERE ` + whereSQL + ` ORDER BY ` + orderSQL
	queryArgs := append([]any{}, args...)
	if limit > 0 {
		query += " LIMIT ? OFFSET ?"
		queryArgs = append(queryArgs, limit, offset)
	}
	rows, err := core.QueryAll(query, queryArgs...)
	if err != nil {
		rows = []map[string]any{}
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		id := core.ToInt(row["id"], 0)
		publicID := publicResourceIDImpl(id)
		parent := core.Str(row["parent_address"])
		address := core.Str(row["address"])
		addressType := "primary"
		if parent != "" && strings.ToLower(parent) != strings.ToLower(address) {
			addressType = "alias"
		}
		metadata := core.ParseJSONObject(core.Str(row["metadata_json"]))
		meta := reviewMeta(metadata, core.Str(row["status"]))
		var accountID any = nil
		if v := row["link_account_id"]; v != nil && core.Str(v) != "" {
			accountID = core.ToInt(v, 0)
		}
		createdAt := core.SerializeTime(row["created_at"])
		updatedAt := core.SerializeTime(row["updated_at"])
		item := map[string]any{
			"id":                    publicID,
			"mailbox_account_id":    publicID,
			"mailbox_address_id":    publicID,
			"address":               address,
			"provider":              core.Str(row["provider_name"]),
			"status":                core.Str(row["status"]),
			"address_type":          addressType,
			"parent_email":          parent,
			"login_account":         parent,
			"chatgpt_account_id":    accountID,
			"chatgpt_account_email": core.Str(row["link_account_email"]),
			"created_at":            createdAt,
			"updated_at":            updatedAt,
			"allocation_id":         core.Str(row["allocation_id"]),
			"review_category":       meta["review_category"],
			"failure_code":          meta["failure_code"],
			"failure_stage":         meta["failure_stage"],
			"recoverable":           meta["recoverable"],
			"recover_action":        meta["recover_action"],
			"review_reason":         meta["review_reason"],
		}
		items = append(items, item)
	}
	return map[string]any{
		"items":         items,
		"total":         total,
		"counts":        counts,
		"providers":     sortedProviders(providerSet),
		"review_counts": reviewCounts,
	}
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}
