package api

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/tasks"
)

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterAccounts)
}

func badRequest(w http.ResponseWriter, msg string) {
	fail(w, 422, msg)
}

func jsonIntValue(v any) (int, bool) {
	switch value := v.(type) {
	case json.Number:
		s := string(value)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		n, err := value.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	case int:
		return value, true
	case int64:
		return int(value), true
	case float64:
		if math.Trunc(value) == value {
			return int(value), true
		}
		return 0, false
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func pydanticBool(v any) (bool, bool) {
	switch value := v.(type) {
	case bool:
		return value, true
	case json.Number:
		f, err := value.Float64()
		if err != nil {
			return false, false
		}
		return f != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off":
			return false, true
		}
	}
	return false, false
}

func parseSelection(body map[string]any) (accounts.ExportSelection, error) {
	sel := accounts.ExportSelection{Filters: accounts.DefaultAccountFilters()}
	sel.Platform = "chatgpt"
	if v, ok := body["platform"]; ok && v != nil {
		s, isStr := v.(string)
		if !isStr {
			return sel, core.Err(422, "platform 须为字符串")
		}
		if s != "" {
			sel.Platform = s
		}
	}
	if v, ok := body["ids"]; ok && v != nil {
		list, isList := v.([]any)
		if !isList {
			return sel, core.Err(422, "ids 须为整数列表")
		}
		for _, item := range list {
			n, okInt := jsonIntValue(item)
			if !okInt {
				return sel, core.Err(422, "ids 须为整数列表")
			}
			sel.IDs = append(sel.IDs, n)
		}
	}
	if v, ok := body["select_all"]; ok && v != nil {
		b, known := pydanticBool(v)
		if !known {
			return sel, core.Err(422, "select_all 须为布尔值")
		}
		sel.SelectAll = b
	}
	if v, ok := body["status_filter"]; ok && v != nil {
		s, isStr := v.(string)
		if !isStr {
			return sel, core.Err(422, "status_filter 须为字符串")
		}
		sel.StatusFilter = s
	}
	if v, ok := body["search_filter"]; ok && v != nil {
		s, isStr := v.(string)
		if !isStr {
			return sel, core.Err(422, "search_filter 须为字符串")
		}
		sel.SearchFilter = s
	}
	if v, ok := body["filters"]; ok && v != nil {
		m, isMap := v.(map[string]any)
		if !isMap {
			return sel, core.Err(422, "filters 须为对象")
		}
		sel.Filters = accounts.AccountFiltersFromMap(m)
	}
	return sel, nil
}

func writeArtifact(w http.ResponseWriter, artifact accounts.ExportArtifact) {
	contentType := artifact.MediaType
	if strings.HasPrefix(contentType, "text/") && !strings.Contains(contentType, "charset=") {
		contentType += "; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", "attachment; filename="+artifact.Filename)
	w.WriteHeader(http.StatusOK)
	if len(artifact.Content) > 0 {
		_, _ = w.Write(artifact.Content)
	}
}

func parseParamsField(body map[string]any) (map[string]any, error) {
	if v, ok := body["params"]; ok && v != nil {
		m, isMap := v.(map[string]any)
		if !isMap {
			return nil, core.Err(422, "params 须为对象")
		}
		return m, nil
	}
	return map[string]any{}, nil
}

func parseConcurrencyField(body map[string]any) (int, error) {
	if v, ok := body["concurrency"]; ok && v != nil {
		n, okInt := jsonIntValue(v)
		if !okInt {
			return 0, core.Err(422, "concurrency 须为整数")
		}
		return n, nil
	}
	return 1, nil
}

func RegisterAccounts(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/accounts", func(w http.ResponseWriter, r *http.Request) {
		platform := queryStr(r, "platform", "")
		status := queryStr(r, "status", "")
		email := queryStr(r, "email", "")
		search := queryStr(r, "search", "")
		page := intParam(r, "page", 1)
		pageSize := intParam(r, "page_size", 20)
		filters := accounts.AccountFilters{
			Search:             search,
			Status:             status,
			MailboxBound:       queryStr(r, "mailbox_bound", ""),
			MailboxProvider:    queryStr(r, "mailbox_provider", ""),
			MailboxEmailMatch:  queryStr(r, "mailbox_email_match", ""),
			PhoneState:         queryStr(r, "phone_state", ""),
			CheckedState:       queryStr(r, "checked_state", ""),
			MFAState:           queryStr(r, "mfa_state", ""),
			CodexAuthState:     queryStr(r, "codex_auth_state", ""),
			PushStatus:         queryStr(r, "push_status", ""),
			PushTarget:         queryStr(r, "push_target", ""),
			PushedFrom:         queryStr(r, "pushed_from", ""),
			PushedTo:           queryStr(r, "pushed_to", ""),
			CodexRefreshedFrom: queryStr(r, "codex_refreshed_from", ""),
			CodexRefreshedTo:   queryStr(r, "codex_refreshed_to", ""),
			TimeField:          queryStr(r, "time_field", ""),
			TimeFrom:           queryStr(r, "time_from", ""),
			TimeTo:             queryStr(r, "time_to", ""),
			Source:             queryStr(r, "source", ""),
			ImportMethod:       queryStr(r, "import_method", ""),
			Region:             queryStr(r, "region", ""),
			SortBy:             queryStr(r, "sort_by", "created_at"),
			SortOrder:          queryStr(r, "sort_order", "desc"),
		}
		if filters.Search == "" {
			filters.Search = email
		}
		if core.QueryBool(r, "ids_only") {
			ok(w, map[string]any{"ids": accounts.ListIDs(platform, filters)})
			return
		}
		total, records := accounts.ListAccountsPage(platform, filters, page, pageSize)
		items := make([]any, 0, len(records))
		for _, record := range records {
			items = append(items, accounts.SerializeRecord(record))
		}
		ok(w, map[string]any{"total": total, "page": page, "items": items})
	})

	mux.HandleFunc("GET /api/accounts/stats", func(w http.ResponseWriter, r *http.Request) {
		platform := queryStr(r, "platform", "")
		filterStats := accounts.FilterStats(platform)
		if core.QueryBool(r, "filter_only") {
			ok(w, filterStats)
			return
		}
		out := accounts.StatsAll()
		for k, v := range filterStats {
			out[k] = v
		}
		ok(w, out)
	})

	mux.HandleFunc("GET /api/accounts/push-targets", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"items": accounts.ListPushTargets()})
	})

	mux.HandleFunc("POST /api/accounts/push", func(w http.ResponseWriter, r *http.Request) {
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		sel, err := parseSelection(body)
		if err != nil {
			handleErr(w, err)
			return
		}
		targetKey := ""
		if v, ok := body["target_key"]; ok && v != nil {
			s, isStr := v.(string)
			if !isStr {
				badRequest(w, "target_key 须为字符串")
				return
			}
			targetKey = s
		}
		payloadFormat := ""
		if v, ok := body["payload_format"]; ok && v != nil {
			s, isStr := v.(string)
			if !isStr || (s != "codex" && s != "sub2api") {
				badRequest(w, "payload_format 须为 codex 或 sub2api")
				return
			}
			payloadFormat = s
		}
		result, err := accounts.PushAccounts(sel, targetKey, payloadFormat)
		if err != nil {
			handleErr(w, err)
			return
		}
		ok(w, result)
	})

	exportHandler := func(exportFn func(accounts.ExportSelection) (accounts.ExportArtifact, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			body, err := core.ReadJSONMap(r)
			if err != nil {
				handleErr(w, err)
				return
			}
			sel, err := parseSelection(body)
			if err != nil {
				handleErr(w, err)
				return
			}
			artifact, err := exportFn(sel)
			if err != nil {
				handleErr(w, err)
				return
			}
			writeArtifact(w, artifact)
		}
	}
	mux.HandleFunc("POST /api/accounts/export/json", exportHandler(accounts.ExportChatGPTJSON))
	mux.HandleFunc("POST /api/accounts/export/csv", exportHandler(accounts.ExportChatGPTCSV))
	mux.HandleFunc("POST /api/accounts/export/sub2api", exportHandler(accounts.ExportChatGPTSub2API))
	mux.HandleFunc("POST /api/accounts/export/cpa", exportHandler(accounts.ExportChatGPTCpa))
	mux.HandleFunc("POST /api/accounts/export/codex", exportHandler(accounts.ExportChatGPTCodex))
	mux.HandleFunc("POST /api/accounts/export/any2api", exportHandler(accounts.ExportAny2API))

	selectedIDs := func(sel accounts.ExportSelection) []int {
		records := accounts.SelectForExport(sel.Platform, sel.IDs, sel.SelectAll, sel.StatusFilter, sel.SearchFilter, sel.Filters)
		ids := make([]int, 0, len(records))
		for _, record := range records {
			ids = append(ids, record.ID)
		}
		return ids
	}

	mux.HandleFunc("POST /api/accounts/codex-oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		sel, err := parseSelection(body)
		if err != nil {
			handleErr(w, err)
			return
		}
		params, err := parseParamsField(body)
		if err != nil {
			handleErr(w, err)
			return
		}
		concurrency, err := parseConcurrencyField(body)
		if err != nil {
			handleErr(w, err)
			return
		}
		ids := selectedIDs(sel)
		task := tasks.CreateCodexOAuthBatchTask(sel.Platform, ids, params, concurrency, "", "manual", nil)
		tasks.WakeUpTaskRuntime()
		ok(w, task)
	})

	reloginLikeHandler := func(actionID string, forceEnable2FA bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			body, err := core.ReadJSONMap(r)
			if err != nil {
				handleErr(w, err)
				return
			}
			sel, err := parseSelection(body)
			if err != nil {
				handleErr(w, err)
				return
			}
			params, err := parseParamsField(body)
			if err != nil {
				handleErr(w, err)
				return
			}
			concurrency, err := parseConcurrencyField(body)
			if err != nil {
				handleErr(w, err)
				return
			}
			newParams := map[string]any{}
			for k, v := range params {
				newParams[k] = v
			}
			if forceEnable2FA {
				newParams["enable_2fa"] = true
			}
			ids := selectedIDs(sel)
			task := tasks.CreateReloginBatchTask(sel.Platform, ids, newParams, concurrency, actionID)
			tasks.WakeUpTaskRuntime()
			ok(w, task)
		}
	}
	mux.HandleFunc("POST /api/accounts/relogin/batch", reloginLikeHandler("relogin", false))
	mux.HandleFunc("POST /api/accounts/enable-2fa/batch", reloginLikeHandler("enable_2fa", true))
	mux.HandleFunc("POST /api/accounts/reset-password/batch", reloginLikeHandler("reset_password", false))

	mux.HandleFunc("POST /api/accounts/import", func(w http.ResponseWriter, r *http.Request) {
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		platformVal, hasPlatform := body["platform"]
		platform, isStr := platformVal.(string)
		if !hasPlatform || !isStr {
			badRequest(w, "platform 须为字符串")
			return
		}
		linesVal, hasLines := body["lines"]
		linesList, isList := linesVal.([]any)
		if !hasLines || !isList {
			badRequest(w, "lines 须为字符串列表")
			return
		}
		lines := make([]string, 0, len(linesList))
		for _, item := range linesList {
			s, isStr := item.(string)
			if !isStr {
				badRequest(w, "lines 须为字符串列表")
				return
			}
			lines = append(lines, s)
		}
		ok(w, accounts.ImportAccounts(platform, lines))
	})

	mux.HandleFunc("GET /api/accounts/{account_id}/credentials", func(w http.ResponseWriter, r *http.Request) {
		accountID, okID := jsonIntValue(pathValue(r, "account_id"))
		if !okID {
			badRequest(w, "account_id 须为整数")
			return
		}
		scope := ""
		hasScope := queryHas(r, "scope")
		if hasScope {
			scope = queryStr(r, "scope", "")
			if scope != "platform" && scope != "codex" {
				badRequest(w, "scope 须为 platform 或 codex")
				return
			}
		}
		result := accounts.GetAccountCredentials(accountID, scope, hasScope && scope != "")
		if result == nil {
			fail(w, 404, "账号不存在")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		ok(w, result)
	})

	mux.HandleFunc("GET /api/accounts/{account_id}", func(w http.ResponseWriter, r *http.Request) {
		accountID, okID := jsonIntValue(pathValue(r, "account_id"))
		if !okID {
			badRequest(w, "account_id 须为整数")
			return
		}
		item := accounts.Get(accountID)
		if item == nil {
			fail(w, 404, "账号不存在")
			return
		}
		ok(w, item)
	})

	mux.HandleFunc("PATCH /api/accounts/{account_id}", func(w http.ResponseWriter, r *http.Request) {
		accountID, okID := jsonIntValue(pathValue(r, "account_id"))
		if !okID {
			badRequest(w, "account_id 须为整数")
			return
		}
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		cmd := accounts.UpdateCommand{}
		strPtr := func(key string) (*string, bool) {
			v, has := body[key]
			if !has || v == nil {
				return nil, true
			}
			s, isStr := v.(string)
			if !isStr {
				return nil, false
			}
			return &s, true
		}
		var okField bool
		if cmd.Password, okField = strPtr("password"); !okField {
			badRequest(w, "password 须为字符串")
			return
		}
		if cmd.UserID, okField = strPtr("user_id"); !okField {
			badRequest(w, "user_id 须为字符串")
			return
		}
		if cmd.LifecycleStatus, okField = strPtr("lifecycle_status"); !okField {
			badRequest(w, "lifecycle_status 须为字符串")
			return
		}
		if cmd.PrimaryToken, okField = strPtr("primary_token"); !okField {
			badRequest(w, "primary_token 须为字符串")
			return
		}
		if cmd.CashierURL, okField = strPtr("cashier_url"); !okField {
			badRequest(w, "cashier_url 须为字符串")
			return
		}
		if cmd.Region, okField = strPtr("region"); !okField {
			badRequest(w, "region 须为字符串")
			return
		}
		if v, has := body["overview"]; has && v != nil {
			m, isMap := v.(map[string]any)
			if !isMap {
				badRequest(w, "overview 须为对象")
				return
			}
			cmd.Overview = m
			cmd.HasOverview = true
		}
		if v, has := body["credentials"]; has && v != nil {
			m, isMap := v.(map[string]any)
			if !isMap {
				badRequest(w, "credentials 须为对象")
				return
			}
			cmd.Credentials = m
			cmd.HasCredentials = true
		}
		parseDictList := func(key string) ([]any, bool, bool) {
			v, has := body[key]
			if !has || v == nil {
				return nil, false, true
			}
			list, isList := v.([]any)
			if !isList {
				return nil, false, false
			}
			for _, item := range list {
				if _, isMap := item.(map[string]any); !isMap {
					return nil, false, false
				}
			}
			return list, true, true
		}
		var hasPA, hasPR bool
		var valid bool
		if cmd.ProviderAccounts, hasPA, valid = parseDictList("provider_accounts"); !valid {
			badRequest(w, "provider_accounts 须为对象列表")
			return
		}
		cmd.HasProviderAccounts = hasPA
		if cmd.ProviderResources, hasPR, valid = parseDictList("provider_resources"); !valid {
			badRequest(w, "provider_resources 须为对象列表")
			return
		}
		cmd.HasProviderResources = hasPR
		for _, pair := range []struct {
			key string
			dst *bool
		}{
			{"replace_provider_accounts", &cmd.ReplaceProviderAccounts},
			{"replace_provider_resources", &cmd.ReplaceProviderResources},
		} {
			if v, has := body[pair.key]; has && v != nil {
				b, known := pydanticBool(v)
				if !known {
					badRequest(w, pair.key+" 须为布尔值")
					return
				}
				*pair.dst = b
			}
		}
		if v, has := body["trial_end_time"]; has && v != nil {
			n, okInt := jsonIntValue(v)
			if !okInt {
				badRequest(w, "trial_end_time 须为整数")
				return
			}
			cmd.TrialEndTime = &n
		}
		item := accounts.UpdateAccount(accountID, cmd)
		if item == nil {
			fail(w, 404, "账号不存在")
			return
		}
		ok(w, item)
	})

	mux.HandleFunc("POST /api/accounts/batch-delete", func(w http.ResponseWriter, r *http.Request) {
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		rawIDs, has := body["ids"]
		list, isList := rawIDs.([]any)
		if !has || !isList || len(list) == 0 {
			badRequest(w, "ids 不能为空")
			return
		}
		ids := make([]int, 0, len(list))
		for _, item := range list {
			num, isNum := item.(json.Number)
			if !isNum {
				badRequest(w, "ids 须为正整数列表")
				return
			}
			s := string(num)
			if strings.ContainsAny(s, ".eE") {
				badRequest(w, "ids 须为正整数列表")
				return
			}
			n, err := num.Int64()
			if err != nil || n <= 0 {
				badRequest(w, "ids 须为正整数列表")
				return
			}
			ids = append(ids, int(n))
		}
		result := accounts.DeleteAccounts(ids)
		ok(w, map[string]any{
			"deleted": result.Deleted, "missing_ids": result.MissingIDs,
			"failed_ids": result.FailedIDs, "error": result.Error,
		})
	})

	mux.HandleFunc("DELETE /api/accounts/{account_id}", func(w http.ResponseWriter, r *http.Request) {
		accountID, okID := jsonIntValue(pathValue(r, "account_id"))
		if !okID {
			badRequest(w, "account_id 须为整数")
			return
		}
		if !accounts.DeleteAccount(accountID) {
			fail(w, 404, "账号不存在")
			return
		}
		ok(w, map[string]any{"ok": true})
	})
}
