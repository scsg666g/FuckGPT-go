package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/platforms"
	"fuckgpt-go/internal/providers"
)

// coreReadMap decodes a request body to map[string]any.
func coreReadMap(r *http.Request) (map[string]any, error) {
	return core.ReadJSONMap(r)
}

func RegisterConfig(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		ok(w, providers.GetFlatConfig())
	})
	mux.HandleFunc("GET /api/config/options", func(w http.ResponseWriter, r *http.Request) {
		defs := func(ptype string, enabledOnly bool) []map[string]any {
			items, _ := providers.ListDefinitions(ptype, enabledOnly)
			out := make([]map[string]any, 0, len(items))
			for _, d := range items {
				out = append(out, providers.SerializeDefinition(d))
			}
			return out
		}
		settings := func(ptype string) []map[string]any {
			return providers.ListSettingsSerialized(ptype)
		}
		var chatgpt []*platforms.Descriptor
		for _, p := range platforms.ListPlatforms() {
			if p.Name == "chatgpt" {
				chatgpt = append(chatgpt, p)
			}
		}
		payload := map[string]any{
			"mailbox_providers":            defs("mailbox", true),
			"mailbox_connection_providers": defs("mailbox_connection", true),
			"captcha_providers":            defs("captcha", true),
			"sms_providers":                defs("sms", true),
			"proxy_providers":              defs("proxy", false),
			"push_providers":               defs("push", true),
			"mailbox_drivers":              providers.ListDriverTemplates("mailbox"),
			"captcha_drivers":              providers.ListDriverTemplates("captcha"),
			"sms_drivers":                  providers.ListDriverTemplates("sms"),
			"proxy_drivers":                providers.ListDriverTemplates("proxy"),
			"push_drivers":                 providers.ListDriverTemplates("push"),
			"captcha_policy":               map[string]any{"browser_mode": providers.DefaultProviderKey("captcha", true)},
			"mailbox_settings":             settings("mailbox"),
			"mailbox_connection_settings":  settings("mailbox_connection"),
			"captcha_settings":             settings("captcha"),
			"sms_settings":                 settings("sms"),
			"proxy_settings":               settings("proxy"),
			"push_settings":                settings("push"),
		}
		for k, v := range platforms.CollectPlatformChoiceOptions(chatgpt) {
			payload[k] = v
		}
		ok(w, payload)
	})
	mux.HandleFunc("PUT /api/config", func(w http.ResponseWriter, r *http.Request) {
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil {
			handleErr(w, err)
			return
		}
		body, err := decodeRawJSONMap(rawBody)
		if err != nil {
			handleErr(w, err)
			return
		}
		rawData := mapOf(body["data"])
		dataOrder := jsonObjectKeyOrder(rawBody, "data")
		data := map[string]string{}
		for k, v := range rawData {
			data[k] = str(v)
		}
		for key := range providers.BrowserResourceDefaults {
			if v, exists := data[key]; exists {
				normalized, ok := providers.NormalizeBrowserResourceValue(v)
				if !ok {
					fail(w, 422, "浏览器资源拦截开关值无效: "+key)
					return
				}
				data[key] = normalized
			}
		}
		if v, exists := data["registration_mail_code_timeout_seconds"]; exists {
			value := strings.TrimSpace(v)
			if value != "" {
				n := core.ToInt(value, -1)
				if n <= 0 || strings.ContainsAny(value, ".+-") && !isAllDigits(value) {
					fail(w, 422, "邮箱验证码等待时间须为正整数秒，或留空使用默认值")
					return
				}
				data["registration_mail_code_timeout_seconds"] = itoa(n)
			} else {
				data["registration_mail_code_timeout_seconds"] = ""
			}
		}
		if v, exists := data["mailbox_retry_limit"]; exists {
			raw := strings.TrimSpace(v)
			if !isAllDigits(raw) || core.ToInt(raw, 0) < 1 || core.ToInt(raw, 0) > 100 {
				fail(w, 422, "邮箱重试次数须为 1 至 100 之间的整数")
				return
			}
			data["mailbox_retry_limit"] = itoa(core.ToInt(raw, 0))
		}
		if v, exists := data["mailbox_failure_cooldown_seconds"]; exists {
			raw := strings.TrimSpace(v)
			if !isAllDigits(raw) || core.ToInt(raw, 0) < 0 || core.ToInt(raw, 0) > 86400 {
				fail(w, 422, "失败冷却间隔须为 0 至 86400 秒之间的整数")
				return
			}
			data["mailbox_failure_cooldown_seconds"] = itoa(core.ToInt(raw, 0))
		}
		if v, exists := data["front_proxy_url"]; exists {
			normalized, err := providers.ValidateFrontProxyURL(v)
			if err != nil {
				handleErr(w, err)
				return
			}
			data["front_proxy_url"] = normalized
		}
		updated, err := providers.UpdateFlatConfigOrdered(dataOrder, data)
		if err != nil {
			handleErr(w, err)
			return
		}
		ok(w, map[string]any{"ok": true, "updated": updated})
	})
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func itoa(n int) string { return strconvItoa(n) }

func decodeRawJSONMap(raw []byte) (map[string]any, error) {
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return out, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, core.Err(http.StatusBadRequest, "请求体不是合法 JSON")
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// jsonObjectKeyOrder returns the key order of a nested JSON object field.
func jsonObjectKeyOrder(raw []byte, field string) []string {
	keys := []string{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return keys
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return keys
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return keys
		}
		key, _ := keyTok.(string)
		if key != field {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return keys
			}
			continue
		}
		inner, err := dec.Token()
		if err != nil {
			return keys
		}
		if d, ok := inner.(json.Delim); ok && d == '{' {
			for dec.More() {
				kTok, err := dec.Token()
				if err != nil {
					return keys
				}
				if ks, ok := kTok.(string); ok {
					keys = append(keys, ks)
				}
				var skip json.RawMessage
				if err := dec.Decode(&skip); err != nil {
					return keys
				}
			}
			_, _ = dec.Token() // closing }
		} else {
			return keys
		}
	}
	return keys
}
