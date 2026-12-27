package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"fuckgpt-go/internal/bg"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/kaikaimail"
	"fuckgpt-go/internal/providers"
)

var (
	kaikaiRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	kaikaiStrictIntPattern = regexp.MustCompile(`^-?[0-9]+$`)
)

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterKaikaiMail)
	bg.Register(nil, func() {
		kaikaimail.AutoRunInstance().Stop(true)
	})
}

func kaikaiConfig() map[string]any {
	_ = providers.GetSettingByKey("mailbox_connection", "kaikaimai")
	return providers.ResolveRuntimeSettings("mailbox_connection", "kaikaimai", nil)
}

func writeKaikaiError(w http.ResponseWriter, err error) {
	var ke *kaikaimail.Error
	if errors.As(err, &ke) {
		status := ke.Status
		if status == 0 {
			status = 502
		}
		fail(w, status, ke.Message)
		return
	}
	handleErr(w, err)
}

func writePoolPathError(w http.ResponseWriter, err error) {
	var ie *kaikaimail.InputError
	if errors.As(err, &ie) {
		fail(w, 400, ie.Message)
		return
	}
	fail(w, 400, "无法访问邮箱池文件路径")
}

func decodeBodyAny(r *http.Request) (any, bool, error) {
	if r.Body == nil {
		return nil, false, nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, false, core.Err(http.StatusBadRequest, "请求体不是合法 JSON")
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, true, core.Err(http.StatusBadRequest, "请求体不是合法 JSON")
	}
	return out, true, nil
}

func pydErr(errType string, loc []any, msg string, input any) map[string]any {
	return map[string]any{"type": errType, "loc": loc, "msg": msg, "input": input}
}

func strictJSONInt(v any) (int, bool) {
	num, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	s := num.String()
	if !kaikaiStrictIntPattern.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return int(n), true
}

// addIntConstraintErrors uses -1 to mean "no bound" for min/max/gt.
func addIntConstraintErrors(errs *[]map[string]any, loc []any, input any, value int, min, max, gt int) {
	if min >= 0 && value < min {
		*errs = append(*errs, pydErr("greater_than_equal", loc, fmt.Sprintf("Input should be greater than or equal to %d", min), input))
	}
	if max >= 0 && value > max {
		*errs = append(*errs, pydErr("less_than_equal", loc, fmt.Sprintf("Input should be less than or equal to %d", max), input))
	}
	if gt >= 0 && value <= gt {
		*errs = append(*errs, pydErr("greater_than", loc, fmt.Sprintf("Input should be greater than %d", gt), input))
	}
}

func validateStrictIntField(obj map[string]any, key string, loc []any, errs *[]map[string]any, required bool, min, max, gt int) (int, bool) {
	value, exists := obj[key]
	if !exists {
		if required {
			*errs = append(*errs, pydErr("missing", loc, "Field required", nil))
			return 0, false
		}
		return 0, true
	}
	n, ok := strictJSONInt(value)
	if !ok {
		*errs = append(*errs, pydErr("int_type", loc, "Input should be a valid integer", value))
		return 0, false
	}
	before := len(*errs)
	addIntConstraintErrors(errs, loc, value, n, min, max, gt)
	return n, len(*errs) == before
}

func validateBoolField(obj map[string]any, key string, loc []any, errs *[]map[string]any, def bool) bool {
	value, exists := obj[key]
	if !exists {
		return def
	}
	b, ok := value.(bool)
	if !ok {
		*errs = append(*errs, pydErr("bool_type", loc, "Input should be a valid boolean", value))
		return def
	}
	return b
}

func validateBatch(raw any, key string, errs *[]map[string]any) (kaikaimail.Batch, bool) {
	var batch kaikaimail.Batch
	baseLoc := []any{"body", key}
	obj, ok := raw.(map[string]any)
	if !ok {
		*errs = append(*errs, pydErr("model_attributes_type", baseLoc, "Input should be a valid dictionary or object to extract fields from", raw))
		return batch, false
	}
	before := len(*errs)
	batch.Batch, _ = validateStrictIntField(obj, "batch", append(append([]any{}, baseLoc...), "batch"), errs, true, 1, 20000, -1)
	batch.Limit, _ = validateStrictIntField(obj, "limit", append(append([]any{}, baseLoc...), "limit"), errs, true, 0, -1, -1)
	batch.CostCents, _ = validateStrictIntField(obj, "cost_cents", append(append([]any{}, baseLoc...), "cost_cents"), errs, true, -1, -1, 0)
	return batch, len(*errs) == before
}

func validateAutoPlan(raw any) (kaikaimail.AutoPlan, []map[string]any) {
	var plan kaikaimail.AutoPlan
	errs := []map[string]any{}
	obj, ok := raw.(map[string]any)
	if !ok {
		errs = append(errs, pydErr("model_attributes_type", []any{"body"}, "Input should be a valid dictionary or object to extract fields from", raw))
		return plan, errs
	}
	plan.Interval, _ = validateStrictIntField(obj, "interval", []any{"body", "interval"}, &errs, true, 1, 86400, -1)
	childRaw, hasChild := obj["child"]
	if !hasChild {
		errs = append(errs, pydErr("missing", []any{"body", "child"}, "Field required", nil))
	} else {
		plan.Child, _ = validateBatch(childRaw, "child", &errs)
	}
	motherRaw, hasMother := obj["mother"]
	if !hasMother {
		errs = append(errs, pydErr("missing", []any{"body", "mother"}, "Field required", nil))
	} else {
		plan.Mother, _ = validateBatch(motherRaw, "mother", &errs)
	}
	plan.SplitAlias = validateBoolField(obj, "split_alias", []any{"body", "split_alias"}, &errs, false)
	if len(errs) == 0 && plan.Child.Limit == 0 && plan.Mother.Limit == 0 {
		errs = append(errs, pydErr("value_error", []any{"body"}, "Value error, 请至少开启一种邮箱", raw))
	}
	return plan, errs
}

func validateExportRequest(raw any) (string, int, string, bool, []map[string]any) {
	errs := []map[string]any{}
	obj, ok := raw.(map[string]any)
	if !ok {
		errs = append(errs, pydErr("model_attributes_type", []any{"body"}, "Input should be a valid dictionary or object to extract fields from", raw))
		return "", 0, "", false, errs
	}
	accountType := ""
	if value, exists := obj["account_type"]; !exists {
		errs = append(errs, pydErr("missing", []any{"body", "account_type"}, "Field required", nil))
	} else if s, isStr := value.(string); !isStr {
		errs = append(errs, pydErr("string_type", []any{"body", "account_type"}, "Input should be a valid string", value))
	} else if s != "child" && s != "mother" {
		errs = append(errs, map[string]any{
			"type": "literal_error", "loc": []any{"body", "account_type"},
			"msg": "Input should be 'child' or 'mother'", "input": value,
			"ctx": map[string]any{"expected": "'child' or 'mother'"},
		})
	} else {
		accountType = s
	}
	count, _ := validateStrictIntField(obj, "count", []any{"body", "count"}, &errs, true, 1, 20000, -1)
	requestID := ""
	if value, exists := obj["request_id"]; !exists {
		errs = append(errs, pydErr("missing", []any{"body", "request_id"}, "Field required", nil))
	} else if s, isStr := value.(string); !isStr {
		errs = append(errs, pydErr("string_type", []any{"body", "request_id"}, "Input should be a valid string", value))
	} else if !kaikaiRequestIDPattern.MatchString(s) {
		errs = append(errs, map[string]any{
			"type": "string_pattern_mismatch", "loc": []any{"body", "request_id"},
			"msg": "String should match pattern '^[A-Za-z0-9._-]{1,128}$'", "input": value,
			"ctx": map[string]any{"pattern": "^[A-Za-z0-9._-]{1,128}$"},
		})
	} else {
		requestID = s
	}
	splitAlias := validateBoolField(obj, "split_alias", []any{"body", "split_alias"}, &errs, false)
	return accountType, count, requestID, splitAlias, errs
}

func validateSaveExportBody(raw any, present bool) (bool, []map[string]any) {
	errs := []map[string]any{}
	if !present || raw == nil {
		return false, errs
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		errs = append(errs, pydErr("model_attributes_type", []any{"body"}, "Input should be a valid dictionary or object to extract fields from", raw))
		return false, errs
	}
	return validateBoolField(obj, "split_alias", []any{"body", "split_alias"}, &errs, false), errs
}

func validateExportIDParam(w http.ResponseWriter, id string) bool {
	if kaikaimail.ExportIDPattern.MatchString(id) {
		return true
	}
	detail := []map[string]any{{
		"type":  "string_pattern_mismatch",
		"loc":   []any{"path", "export_id"},
		"msg":   "String should match pattern '^uex_[A-Za-z0-9_-]{1,100}$'",
		"input": id,
		"ctx":   map[string]any{"pattern": "^uex_[A-Za-z0-9_-]{1,100}$"},
	}}
	fail(w, http.StatusUnprocessableEntity, detail)
	return false
}

// RegisterKaikaiMail registers /api/kaikaimail routes.
func RegisterKaikaiMail(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kaikaimail/overview", func(w http.ResponseWriter, r *http.Request) {
		data, err := kaikaimail.PlatformOverview(kaikaiConfig(), nil, nil)
		if err != nil {
			writeKaikaiError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		ok(w, data)
	})

	mux.HandleFunc("GET /api/kaikaimail/auto", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ok(w, kaikaimail.AutoRunInstance().Snapshot())
	})

	mux.HandleFunc("POST /api/kaikaimail/auto/start", func(w http.ResponseWriter, r *http.Request) {
		raw, _, err := decodeBodyAny(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		plan, verrs := validateAutoPlan(raw)
		if len(verrs) > 0 {
			fail(w, http.StatusUnprocessableEntity, verrs)
			return
		}
		run := kaikaimail.AutoRunInstance()
		if err := run.Start(plan, func() map[string]any { return kaikaiConfig() }); err != nil {
			writeKaikaiError(w, err)
			return
		}
		ok(w, run.Snapshot())
	})

	mux.HandleFunc("POST /api/kaikaimail/auto/stop", func(w http.ResponseWriter, r *http.Request) {
		run := kaikaimail.AutoRunInstance()
		run.Stop(false)
		ok(w, run.Snapshot())
	})

	mux.HandleFunc("GET /api/kaikaimail/inventory", func(w http.ResponseWriter, r *http.Request) {
		config := kaikaiConfig()
		resp, err := kaikaimail.Request(config, "GET", "/inventory", kaikaimail.RequestOptions{})
		if err != nil {
			writeKaikaiError(w, err)
			return
		}
		inventory, err := kaikaimail.ReadJSONStrict(resp, "inventory")
		if err != nil {
			writeKaikaiError(w, err)
			return
		}
		counts := map[string]int{}
		for _, key := range []string{"child", "mother"} {
			n, okInt := kaikaimail.StrictInt(inventory[key])
			if !okInt || n < 0 {
				fail(w, 502, "KaikaiMail 未返回有效的子号和母号库存")
				return
			}
			counts[key] = n
		}
		w.Header().Set("Cache-Control", "no-store")
		ok(w, counts)
	})

	mux.HandleFunc("POST /api/kaikaimail/exports", func(w http.ResponseWriter, r *http.Request) {
		raw, _, err := decodeBodyAny(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		accountType, count, requestID, splitAlias, verrs := validateExportRequest(raw)
		if len(verrs) > 0 {
			fail(w, http.StatusUnprocessableEntity, verrs)
			return
		}
		config := kaikaiConfig()
		poolFile := strings.TrimSpace(core.Str(config["kaikaimai_pool_file"]))
		if splitAlias && poolFile == "" {
			fail(w, 400, "请先设置邮箱池文件路径")
			return
		}
		if poolFile != "" {
			if _, perr := kaikaimail.KaikaiMailPoolPath(poolFile); perr != nil {
				writePoolPathError(w, perr)
				return
			}
		}
		resp, err := kaikaimail.Request(config, "POST", "/exports", kaikaimail.RequestOptions{
			Headers: map[string]string{"Idempotency-Key": requestID},
			JSON:    map[string]any{"account_type": accountType, "count": count},
		})
		if err != nil {
			writeKaikaiError(w, err)
			return
		}
		summary, err := kaikaimail.ExportSummary(resp)
		if err != nil {
			writeKaikaiError(w, err)
			return
		}
		ok(w, summary)
	})

	mux.HandleFunc("GET /api/kaikaimail/exports/{export_id}", func(w http.ResponseWriter, r *http.Request) {
		exportID := pathValue(r, "export_id")
		if !validateExportIDParam(w, exportID) {
			return
		}
		resp, err := kaikaimail.Request(kaikaiConfig(), "GET", "/exports/"+exportID, kaikaimail.RequestOptions{})
		if err != nil {
			writeKaikaiError(w, err)
			return
		}
		summary, err := kaikaimail.ExportSummary(resp)
		if err != nil {
			writeKaikaiError(w, err)
			return
		}
		ok(w, summary)
	})

	mux.HandleFunc("GET /api/kaikaimail/exports/{export_id}/download", func(w http.ResponseWriter, r *http.Request) {
		exportID := pathValue(r, "export_id")
		if !validateExportIDParam(w, exportID) {
			return
		}
		content, err := kaikaimail.DownloadExportContent(kaikaiConfig(), exportID, nil)
		if err != nil {
			writeKaikaiError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="kaikaimail-%s.txt"`, exportID))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content)
	})

	mux.HandleFunc("POST /api/kaikaimail/exports/{export_id}/save", func(w http.ResponseWriter, r *http.Request) {
		exportID := pathValue(r, "export_id")
		if !validateExportIDParam(w, exportID) {
			return
		}
		raw, present, err := decodeBodyAny(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		splitAlias, verrs := validateSaveExportBody(raw, present)
		if len(verrs) > 0 {
			fail(w, http.StatusUnprocessableEntity, verrs)
			return
		}
		config := kaikaiConfig()
		poolFile := strings.TrimSpace(core.Str(config["kaikaimai_pool_file"]))
		if poolFile == "" {
			fail(w, 400, "请先保存 KaikaiMail 邮箱池文件路径")
			return
		}
		destination, perr := kaikaimail.KaikaiMailPoolPath(poolFile)
		if perr != nil {
			writePoolPathError(w, perr)
			return
		}
		if splitAlias {
			resp, rerr := kaikaimail.Request(config, "GET", "/exports/"+exportID, kaikaimail.RequestOptions{})
			if rerr != nil {
				writeKaikaiError(w, rerr)
				return
			}
			result, rerr := kaikaimail.ReadJSON(resp, "export")
			if rerr != nil {
				writeKaikaiError(w, rerr)
				return
			}
			accountType := core.Str(result["account_type"])
			status := core.Str(result["status"])
			if (accountType != "child" && accountType != "mother") || status != "completed" {
				fail(w, 400, "只有已完成的子号或母号提取任务支持邮箱分裂")
				return
			}
		}
		content, derr := kaikaimail.DownloadExportContent(config, exportID, nil)
		if derr != nil {
			writeKaikaiError(w, derr)
			return
		}
		added, aliasesAdded, aerr := kaikaimail.AppendKaikaiMailPool(destination, content, splitAlias)
		if aerr != nil {
			var encErr *kaikaimail.EncodingError
			var inputErr *kaikaimail.InputError
			switch {
			case errors.As(aerr, &encErr):
				fail(w, 400, "邮箱池或提取文件编码有误，请使用 UTF-8")
			case errors.As(aerr, &inputErr):
				fail(w, 400, inputErr.Message)
			default:
				fail(w, 500, "无法写入邮箱池文件，请检查路径和权限")
			}
			return
		}
		result := map[string]any{"added": added}
		if splitAlias {
			result["aliases_added"] = aliasesAdded
		}
		ok(w, result)
	})
}
