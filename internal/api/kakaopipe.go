package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"fuckgpt-go/internal/kakaopipe"
)

var kakaoPipelineService = kakaopipe.NewService()

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterKakaoPipeline)
}

func kakaoNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

func writeKakaoErr(w http.ResponseWriter, err error) {
	if cae, ok := kakaopipe.AsCustomerApiProblem(err); ok {
		status := 400
		if cae.StatusCode >= 500 {
			status = 502
		}
		fail(w, status, map[string]any{"code": cae.Code, "message": cae.Message})
		return
	}
	fail(w, 400, err.Error())
}

func readKakaoBodyOrFail(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	body, err := coreReadMap(r)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return nil, false
	}
	return body, true
}

func readKakaoRequiredBodyOrFail(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	if r.ContentLength == 0 {
		fail(w, http.StatusUnprocessableEntity, "请求体必填")
		return nil, false
	}
	return readKakaoBodyOrFail(w, r)
}

func kakaoAccountIDFromPath(w http.ResponseWriter, r *http.Request) (int, bool) {
	raw := strings.TrimSpace(pathValue(r, "account_id"))
	n, err := strconv.Atoi(raw)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "account_id 必须为整数")
		return 0, false
	}
	return n, true
}

func kakaoOptionalIntField(body map[string]any, key string) (*int, bool) {
	raw, exists := body[key]
	if !exists || raw == nil {
		return nil, true
	}
	n, ok := kakaoJSONIntValue(raw)
	if !ok {
		return nil, false
	}
	return &n, true
}

func kakaoJSONIntValue(v any) (int, bool) {
	switch value := v.(type) {
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return int(n), true
		}
		return 0, false
	case float64:
		if value != float64(int64(value)) {
			return 0, false
		}
		return int(value), true
	case bool:
		return 0, false
	case string:
		s := strings.TrimSpace(value)
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, false
		}
		return n, true
	case int:
		return value, true
	}
	return 0, false
}

func parseKakaoIDList(body map[string]any) ([]int, string) {
	raw, exists := body["account_ids"]
	if !exists || raw == nil {
		return nil, "account_ids 字段必填"
	}
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case []int:
		items = make([]any, len(v))
		for i, n := range v {
			items[i] = n
		}
	default:
		return nil, "account_ids 必须为整数列表"
	}
	if len(items) < 1 || len(items) > 500 {
		return nil, "account_ids 长度必须为 1 至 500"
	}
	ids := make([]int, 0, len(items))
	for _, item := range items {
		n, ok := kakaoJSONIntValue(item)
		if !ok {
			return nil, "account_ids 必须为整数列表"
		}
		ids = append(ids, n)
	}
	return ids, ""
}

func validateKakaoSettingBody(w http.ResponseWriter, body map[string]any) bool {
	raw, exists := body["base_url"]
	if !exists || raw == nil {
		fail(w, http.StatusUnprocessableEntity, "base_url 字段必填")
		return false
	}
	if _, ok := raw.(string); !ok {
		fail(w, http.StatusUnprocessableEntity, "base_url 必须为字符串")
		return false
	}
	if v, exists := body["cdk_keys"]; exists && v != nil {
		switch v.(type) {
		case string, []any, []string:
		default:
			fail(w, http.StatusUnprocessableEntity, "cdk_keys 必须为字符串或字符串列表")
			return false
		}
	}
	return true
}

func RegisterKakaoPipeline(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kakao-pipeline/settings", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		ok(w, kakaoPipelineService.ListSettings())
	})
	mux.HandleFunc("PUT /api/kakao-pipeline/settings/default-scanner/select", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody {
			return
		}
		raw, exists := body["scanner_kind"]
		if !exists || raw == nil {
			fail(w, http.StatusUnprocessableEntity, "scanner_kind 字段必填")
			return
		}
		result, err := kakaoPipelineService.SetDefaultScanner(str(raw))
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("PUT /api/kakao-pipeline/settings/options/auto-upload", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody {
			return
		}
		raw, exists := body["enabled"]
		if !exists || raw == nil {
			fail(w, http.StatusUnprocessableEntity, "enabled 字段必填")
			return
		}
		result, err := kakaoPipelineService.SetAutoUpload(parseBool(raw))
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("PUT /api/kakao-pipeline/settings/options/account-proxy", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody {
			return
		}
		mode := "direct"
		if v, exists := body["mode"]; exists && v != nil {
			mode = str(v)
		}
		value := ""
		if v, exists := body["value"]; exists && v != nil {
			value = str(v)
		}
		result, err := kakaoPipelineService.SetAccountProxy(mode, value)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("PUT /api/kakao-pipeline/settings/{kind}", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody || !validateKakaoSettingBody(w, body) {
			return
		}
		result, err := kakaoPipelineService.SaveSetting(pathValue(r, "kind"), body)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/settings/{kind}/test", func(w http.ResponseWriter, r *http.Request) {
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody || !validateKakaoSettingBody(w, body) {
			return
		}
		result, err := kakaoPipelineService.TestSetting(pathValue(r, "kind"), body)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/settings/{kind}/check-cdks", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody || !validateKakaoSettingBody(w, body) {
			return
		}
		result, err := kakaoPipelineService.CheckCDKs(pathValue(r, "kind"), body)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("GET /api/kakao-pipeline/accounts", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		page := 1
		if queryHas(r, "page") {
			raw := strings.TrimSpace(queryStr(r, "page", ""))
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > 10_000_000 {
				fail(w, http.StatusUnprocessableEntity, "page 必须为 1 至 10000000 之间的整数")
				return
			}
			page = n
		}
		pageSize := 20
		if queryHas(r, "pageSize") {
			raw := strings.TrimSpace(queryStr(r, "pageSize", ""))
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > 100 {
				fail(w, http.StatusUnprocessableEntity, "pageSize 必须为 1 至 100 之间的整数")
				return
			}
			pageSize = n
		}
		view := "workspace"
		if queryHas(r, "view") {
			view = queryStr(r, "view", "")
		}
		switch view {
		case "workspace", "completed", "archived", "all":
		default:
			fail(w, http.StatusUnprocessableEntity, "view 必须为 workspace/completed/archived/all 之一")
			return
		}
		result, err := kakaoPipelineService.ListAccounts(queryStr(r, "search", ""), page, pageSize, view)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/archive", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody {
			return
		}
		ids, msg := parseKakaoIDList(body)
		if msg != "" {
			fail(w, http.StatusUnprocessableEntity, msg)
			return
		}
		reason := ""
		if v, exists := body["reason"]; exists && v != nil {
			reason = str(v)
		}
		disposition := "auto"
		if v, exists := body["disposition"]; exists && v != nil {
			s, isStr := v.(string)
			if !isStr {
				fail(w, http.StatusUnprocessableEntity, "disposition 必须为 auto/completed/abandoned 之一")
				return
			}
			disposition = s
		}
		if disposition != "auto" && disposition != "completed" && disposition != "abandoned" {
			fail(w, http.StatusUnprocessableEntity, "disposition 必须为 auto/completed/abandoned 之一")
			return
		}
		force := false
		if v, exists := body["force"]; exists && v != nil {
			force = parseBool(v)
		}
		result, err := kakaoPipelineService.ArchiveAccounts(ids, reason, disposition, force)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/archive/restore", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody {
			return
		}
		ids, msg := parseKakaoIDList(body)
		if msg != "" {
			fail(w, http.StatusUnprocessableEntity, msg)
			return
		}
		result, err := kakaoPipelineService.RestoreAccounts(ids)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/archive/purge", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody {
			return
		}
		ids, msg := parseKakaoIDList(body)
		if msg != "" {
			fail(w, http.StatusUnprocessableEntity, msg)
			return
		}
		result, err := kakaoPipelineService.PurgeArchivedAccounts(ids)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("GET /api/kakao-pipeline/accounts/{account_id}", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		accountID, valid := kakaoAccountIDFromPath(w, r)
		if !valid {
			return
		}
		result, err := kakaoPipelineService.GetAccountPipeline(accountID)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/accounts/{account_id}/extract", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		accountID, valid := kakaoAccountIDFromPath(w, r)
		if !valid {
			return
		}
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody {
			return
		}
		settingID, validID := kakaoOptionalIntField(body, "supplier_setting_id")
		if !validID {
			fail(w, http.StatusUnprocessableEntity, "supplier_setting_id 必须为整数或 null")
			return
		}
		paymentMethod := "kakao_pay"
		if v, exists := body["payment_method"]; exists && v != nil {
			paymentMethod = str(v)
		}
		result, err := kakaoPipelineService.StartExtraction(accountID, settingID, paymentMethod, true)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/accounts/{account_id}/supplier/poll", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		accountID, valid := kakaoAccountIDFromPath(w, r)
		if !valid {
			return
		}
		result, err := kakaoPipelineService.PollSupplier(accountID)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/accounts/{account_id}/scanner", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		accountID, valid := kakaoAccountIDFromPath(w, r)
		if !valid {
			return
		}
		body, okBody := readKakaoRequiredBodyOrFail(w, r)
		if !okBody {
			return
		}
		settingID, validID := kakaoOptionalIntField(body, "scanner_setting_id")
		if !validID {
			fail(w, http.StatusUnprocessableEntity, "scanner_setting_id 必须为整数或 null")
			return
		}
		scannerKind := ""
		if v, exists := body["scanner_kind"]; exists && v != nil {
			scannerKind = str(v)
		}
		result, err := kakaoPipelineService.SubmitScanner(accountID, settingID, scannerKind)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/accounts/{account_id}/scanner/poll", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		accountID, valid := kakaoAccountIDFromPath(w, r)
		if !valid {
			return
		}
		result, err := kakaoPipelineService.PollScanner(accountID)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/accounts/{account_id}/plus/check", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		accountID, valid := kakaoAccountIDFromPath(w, r)
		if !valid {
			return
		}
		body, okBody := readKakaoBodyOrFail(w, r)
		if !okBody {
			return
		}
		advance := false
		if v, exists := body["advance_pipeline"]; exists && v != nil {
			advance = parseBool(v)
		}
		var enablePostActions *bool
		if advance {
			value := true
			enablePostActions = &value
		}
		result, err := kakaoPipelineService.CheckPlus(accountID, advance, enablePostActions)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/accounts/{account_id}/codex", func(w http.ResponseWriter, r *http.Request) {
		kakaoNoStore(w)
		accountID, valid := kakaoAccountIDFromPath(w, r)
		if !valid {
			return
		}
		result, err := kakaoPipelineService.StartCodex(accountID)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
	mux.HandleFunc("POST /api/kakao-pipeline/accounts/{account_id}/reset", func(w http.ResponseWriter, r *http.Request) {
		accountID, valid := kakaoAccountIDFromPath(w, r)
		if !valid {
			return
		}
		body, okBody := readKakaoBodyOrFail(w, r)
		if !okBody {
			return
		}
		force := false
		if v, exists := body["force"]; exists && v != nil {
			force = parseBool(v)
		}
		result, err := kakaoPipelineService.Reset(accountID, force)
		if err != nil {
			writeKakaoErr(w, err)
			return
		}
		ok(w, result)
	})
}
