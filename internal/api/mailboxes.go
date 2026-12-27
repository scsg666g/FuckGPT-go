package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/mailboxes"
	"fuckgpt-go/internal/providers"
)

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterMailboxes)
}

func isInputError(err error) bool {
	var target *mailboxes.InputError
	return errors.As(err, &target)
}

func failInputOr500(w http.ResponseWriter, err error, status int) bool {
	if err == nil {
		return false
	}
	if isInputError(err) {
		fail(w, status, err.Error())
		return true
	}
	handleErr(w, err)
	return true
}

func requiredStringList(body map[string]any, key string) ([]string, bool) {
	raw, exists := body[key]
	if !exists {
		return nil, false
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, str(item))
	}
	return out, true
}

func RegisterMailboxes(mux *http.ServeMux) {
	store := mailboxes.NewStore()

	mux.HandleFunc("GET /api/mailboxes", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{
			"resources": store.ListResources(),
			"accounts":  store.ListAccounts(),
			"addresses": store.ListAddresses(),
			"links":     store.ListLinks(),
			"paths":     mailboxes.StorePaths(),
		})
	})

	mux.HandleFunc("GET /api/mailboxes/resources", func(w http.ResponseWriter, r *http.Request) {
		summary := core.QueryBool(r, "summary")
		hasPage := queryHas(r, "page") && strings.TrimSpace(queryStr(r, "page", "")) != ""
		page := 1
		if hasPage {
			parsed, err := strconv.Atoi(strings.TrimSpace(queryStr(r, "page", "")))
			if err != nil || parsed < 1 {
				fail(w, 422, "page 参数无效")
				return
			}
			page = parsed
		}
		pageSize := 50
		if raw := strings.TrimSpace(queryStr(r, "page_size", "")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 200 {
				fail(w, 422, "page_size 参数无效")
				return
			}
			pageSize = parsed
		}
		status := queryStr(r, "status", "all")
		provider := queryStr(r, "provider", "all")
		search := queryStr(r, "search", "")
		selectAll := core.QueryBool(r, "select_all")
		category := queryStr(r, "category", "all")

		_ = mailboxes.BackfillReviewCategories()
		config := providers.ResolveRuntimeSettings("mailbox", "api_mailbox", nil)
		pool := providers.ApiMailboxPoolFromConfig(config, "")
		var poolKeys map[string]bool
		var poolInfo map[string]any
		entries, available, err := pool.Inventory()
		if err != nil {
			var emptyErr *providers.ApiMailboxPoolEmptyError
			if errors.As(err, &emptyErr) {
				poolKeys = map[string]bool{}
				poolInfo = map[string]any{"total": 0, "allocatable": 0}
			} else {
				poolKeys = nil
				poolInfo = map[string]any{"error": "读取 API 邮箱池失败，请检查邮箱服务的池配置。"}
			}
		} else {
			poolKeys = make(map[string]bool, len(entries))
			for _, entry := range entries {
				poolKeys[entry.Key()] = true
			}
			poolInfo = map[string]any{"total": len(entries), "allocatable": len(available)}
		}

		var result map[string]any
		if hasPage {
			limit := pageSize
			if selectAll {
				limit = 0
			}
			offset := (page - 1) * pageSize
			result = mailboxes.MailboxPage(store, status, provider, search, poolKeys, offset, limit, category)
		} else {
			items := store.ListResources()
			if summary {
				projected := make([]map[string]any, 0, len(items))
				for _, item := range items {
					projected = append(projected, projectSummaryFields(item))
				}
				items = projected
			}
			result = map[string]any{"items": items}
		}
		if poolKeys != nil {
			if items, okList := result["items"].([]map[string]any); okList {
				for _, item := range items {
					if core.Str(item["provider"]) == "api_mailbox" {
						address := strings.ToLower(strings.TrimSpace(core.Str(item["address"])))
						item["in_api_pool"] = poolKeys[address]
					}
				}
			}
		}
		result["paths"] = mailboxes.StorePaths()
		result["api_mailbox_pool"] = poolInfo
		ok(w, result)
	})

	mux.HandleFunc("POST /api/mailboxes/resources/validate-dead", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		ids, exists := requiredStringList(body, "ids")
		if !exists || len(ids) == 0 {
			fail(w, 422, "ids 不能为空")
			return
		}
		config := providers.ResolveRuntimeSettings("mailbox", "api_mailbox", nil)
		pool := providers.ApiMailboxPoolFromConfig(config, "")
		entries, poolErr := pool.Entries()
		if poolErr != nil {
			fail(w, 400, "读取邮箱池失败: "+poolErr.Error())
			return
		}
		byEmail := map[string]providers.ApiMailboxEntry{}
		for _, entry := range entries {
			key := strings.ToLower(strings.TrimSpace(firstNonEmptyStrAPI(entry.Email, entry.Key())))
			if key == "" {
				continue
			}
			if _, exists := byEmail[key]; !exists {
				byEmail[key] = entry
			}
		}
		checked, valid, archived, skipped, failed := 0, 0, 0, 0, 0
		errorsList := []string{}
		for _, publicID := range ids {
			resourceID := mailboxes.ParsePublicResourceID(publicID)
			if resourceID == 0 {
				skipped++
				continue
			}
			rows := mailboxes.ListResourcesByID(resourceID)
			if len(rows) == 0 {
				skipped++
				continue
			}
			item := rows[0]
			status := core.Str(item["status"])
			if status == "bound" || status == "allocated" {
				skipped++
				continue
			}
			checked++
			address := strings.ToLower(strings.TrimSpace(core.Str(item["address"])))
			entry, found := byEmail[address]
			if !found {
				failed++
				errorsList = append(errorsList, address+": 当前邮箱池未找到配置")
				continue
			}
			_, _, reqErr := pool.RequestEntry(entry)
			if reqErr == nil {
				valid++
			} else if providers.IsMailboxInvalid(reqErr) {
				mailboxes.MarkResourceDead(resourceID, reqErr.Error())
				archived++
			} else {
				failed++
				message := reqErr.Error()
				runes := []rune(message)
				if len(runes) > 100 {
					message = string(runes[:100])
				}
				errorsList = append(errorsList, address+": "+message)
			}
		}
		if len(errorsList) > 10 {
			errorsList = errorsList[:10]
		}
		ok(w, map[string]any{
			"checked": checked, "valid": valid, "archived": archived,
			"skipped": skipped, "failed": failed, "errors": errorsList,
		})
	})

	mux.HandleFunc("POST /api/mailboxes/resources/batch-delete", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		ids, exists := requiredStringList(body, "ids")
		if !exists || len(ids) == 0 {
			fail(w, 422, "ids 不能为空")
			return
		}
		versions := map[string]string{}
		if raw, okMap := body["versions"].(map[string]any); okMap {
			for k, v := range raw {
				versions[k] = str(v)
			}
		}
		result, purr := store.PurgeResources(ids, versions)
		if purr != nil {
			fail(w, 409, "邮箱资源 ID、历史文件或邮箱池文件异常，删除已中止")
			return
		}
		ok(w, result)
	})

	mux.HandleFunc("DELETE /api/mailboxes/resources/{address_id}", func(w http.ResponseWriter, r *http.Request) {
		addressID := pathValue(r, "address_id")
		result, err := store.PurgeResources([]string{addressID}, map[string]string{})
		if err != nil {
			fail(w, 409, "邮箱资源 ID、历史文件或邮箱池文件异常，删除已中止")
			return
		}
		if protected, okList := result["protected_ids"].([]string); okList && len(protected) > 0 {
			fail(w, 409, "邮箱正在使用，不能删除")
			return
		}
		if core.ToInt(result["missing"], 0) > 0 {
			fail(w, 404, "邮箱资源不存在")
			return
		}
		ok(w, result)
	})

	mux.HandleFunc("GET /api/mailboxes/resources/{address_id}", func(w http.ResponseWriter, r *http.Request) {
		detail := store.GetResourceDetails(pathValue(r, "address_id"))
		if detail == nil {
			fail(w, 404, "邮箱资源不存在")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		ok(w, detail)
	})

	mux.HandleFunc("GET /api/mailboxes/accounts", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"items": store.ListAccounts(), "path": mailboxes.AccountsFilePath()})
	})

	mux.HandleFunc("POST /api/mailboxes/accounts", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		if _, exists := body["email"]; !exists {
			fail(w, 422, "Field required: email")
			return
		}
		data := map[string]any{
			"provider":      strOr(body["provider"], "local_ms_pool"),
			"email":         body["email"],
			"login_account": strOr(body["login_account"], ""),
			"status":        strOr(body["status"], "active"),
			"credentials":   mapOf(body["credentials"]),
			"capabilities":  mapOf(body["capabilities"]),
			"usage":         mapOf(body["usage"]),
			"metadata":      mapOf(body["metadata"]),
		}
		item, cerr := store.CreateAccount(data)
		if cerr != nil {
			if isInputError(cerr) {
				fail(w, 400, cerr.Error())
			} else {
				handleErr(w, cerr)
			}
			return
		}
		ok(w, item)
	})

	mux.HandleFunc("PATCH /api/mailboxes/accounts/{mailbox_account_id}", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		item, uerr := store.UpdateAccount(pathValue(r, "mailbox_account_id"), body)
		if uerr != nil {
			if isInputError(uerr) {
				fail(w, 400, uerr.Error())
			} else {
				handleErr(w, uerr)
			}
			return
		}
		if item == nil {
			fail(w, 404, "邮箱账号不存在")
			return
		}
		ok(w, item)
	})

	mux.HandleFunc("DELETE /api/mailboxes/accounts/{mailbox_account_id}", func(w http.ResponseWriter, r *http.Request) {
		if !store.DeleteAccount(pathValue(r, "mailbox_account_id")) {
			fail(w, 404, "邮箱账号不存在")
			return
		}
		ok(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("GET /api/mailboxes/addresses", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"items": store.ListAddresses(), "path": mailboxes.AddressesFilePath()})
	})

	mux.HandleFunc("POST /api/mailboxes/addresses/reserve", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		if _, exists := body["mailbox_account_id"]; !exists {
			fail(w, 422, "Field required: mailbox_account_id")
			return
		}
		data := map[string]any{
			"mailbox_account_id": str(body["mailbox_account_id"]),
			"address":            strOr(body["address"], ""),
			"address_type":       strOr(body["address_type"], "primary"),
			"alias_index":        parseInt(body["alias_index"], 0),
			"reserved_for":       mapOf(body["reserved_for"]),
			"metadata":           mapOf(body["metadata"]),
		}
		if v, exists := body["reserved"]; exists {
			data["reserved"] = v
		}
		item, rerr := store.ReserveAddress(data)
		if rerr != nil {
			if isInputError(rerr) {
				fail(w, 400, rerr.Error())
			} else {
				handleErr(w, rerr)
			}
			return
		}
		ok(w, item)
	})

	mux.HandleFunc("POST /api/mailboxes/addresses/{mailbox_address_id}/release", func(w http.ResponseWriter, r *http.Request) {
		item, err := store.ReleaseAddress(pathValue(r, "mailbox_address_id"))
		if err != nil {
			handleErr(w, err)
			return
		}
		if item == nil {
			fail(w, 404, "邮箱地址不存在")
			return
		}
		ok(w, item)
	})

	mux.HandleFunc("POST /api/mailboxes/addresses/{mailbox_address_id}/restore", func(w http.ResponseWriter, r *http.Request) {
		if !queryHas(r, "allocation_id") {
			fail(w, 422, "Field required: allocation_id")
			return
		}
		allocationID := queryStr(r, "allocation_id", "")
		addressID := pathValue(r, "mailbox_address_id")
		resourceID := mailboxes.ParsePublicResourceID(addressID)
		if resourceID == 0 {
			fail(w, 404, "邮箱资源不存在")
			return
		}
		if !mailboxes.RestoreReviewed(resourceID, allocationID) {
			fail(w, 409, "邮箱复核状态已变化，请刷新列表")
			return
		}
		ok(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("GET /api/mailboxes/addresses/{mailbox_address_id}/messages", func(w http.ResponseWriter, r *http.Request) {
		limit := intParam(r, "limit", 10)
		items, err := store.ListMessagesForAddress(pathValue(r, "mailbox_address_id"), limit, "", nil)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		ok(w, map[string]any{"items": items})
	})

	mux.HandleFunc("GET /api/mailboxes/links", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"items": store.ListLinks(), "path": mailboxes.LinksFilePath()})
	})

	mux.HandleFunc("GET /api/mailboxes/accounts/{account_id}/link", func(w http.ResponseWriter, r *http.Request) {
		accountID, err := strconv.Atoi(pathValue(r, "account_id"))
		if err != nil {
			fail(w, 422, "account_id 参数无效")
			return
		}
		item := store.GetLinkForAccount(queryStr(r, "platform", "chatgpt"), accountID, queryStr(r, "purpose", "verification"))
		if item == nil {
			fail(w, 404, "账号未绑定验证邮箱")
			return
		}
		ok(w, item)
	})

	mux.HandleFunc("POST /api/mailboxes/account-link", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		if _, exists := body["account_id"]; !exists {
			fail(w, 422, "Field required: account_id")
			return
		}
		if _, exists := body["mailbox_address_id"]; !exists {
			fail(w, 422, "Field required: mailbox_address_id")
			return
		}
		accountID := parseInt(body["account_id"], 0)
		link, lerr := store.LinkAccount(
			strOr(body["platform"], "chatgpt"),
			accountID,
			strOr(body["account_email"], ""),
			str(body["mailbox_address_id"]),
			strOr(body["purpose"], "verification"),
		)
		if lerr != nil {
			if isInputError(lerr) {
				fail(w, 400, lerr.Error())
			} else {
				handleErr(w, lerr)
			}
			return
		}
		ok(w, link)
	})

	mux.HandleFunc("DELETE /api/mailboxes/accounts/{account_id}/link", func(w http.ResponseWriter, r *http.Request) {
		accountID, err := strconv.Atoi(pathValue(r, "account_id"))
		if err != nil {
			fail(w, 422, "account_id 参数无效")
			return
		}
		if !store.UnlinkAccount(queryStr(r, "platform", "chatgpt"), accountID, queryStr(r, "purpose", "verification")) {
			fail(w, 404, "账号未绑定验证邮箱")
			return
		}
		ok(w, map[string]any{"ok": true})
	})
}

func strOr(v any, def string) string {
	if v == nil {
		return def
	}
	s := str(v)
	if s == "" {
		return def
	}
	return s
}

func firstNonEmptyStrAPI(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func projectSummaryFields(row map[string]any) map[string]any {
	out := make(map[string]any, len(mailboxes.SummaryFields))
	for _, key := range mailboxes.SummaryFields {
		if v, exists := row[key]; exists {
			out[key] = v
		} else {
			out[key] = nil
		}
	}
	return out
}

var _ = json.Marshal
