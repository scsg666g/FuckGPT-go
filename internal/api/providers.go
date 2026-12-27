package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

func RegisterProviderDefs(mux *http.ServeMux) {
	mux.HandleFunc("DELETE /api/provider-definitions/{definition_id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(pathValue(r, "definition_id"))
		found, err := providers.DeleteDefinition(id)
		if err != nil {
			handleErr(w, err)
			return
		}
		if !found {
			fail(w, 404, "provider definition 不存在")
			return
		}
		ok(w, map[string]any{"ok": true})
	})
}

func RegisterProviderSettings(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/provider-settings", func(w http.ResponseWriter, r *http.Request) {
		ptype := queryStr(r, "provider_type", "")
		ok(w, providers.ListSettingsSerialized(ptype))
	})
	saveHandler := func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		settingID := parseInt(body["id"], 0)
		ptype := str(body["provider_type"])
		pkey := str(body["provider_key"])
		displayName := str(body["display_name"])
		authMode := str(body["auth_mode"])
		enabled := true
		if v, exists := body["enabled"]; exists {
			enabled = parseBool(v)
		}
		isDefault := parseBool(body["is_default"])
		config := mapOf(body["config"])
		auth := mapOf(body["auth"])
		metadata := mapOf(body["metadata"])
		if ptype == "mailbox_connection" && pkey == "kaikaimai" {
			if err := providers.ValidateKaikaiMailOptions(config, auth); err != nil {
				fail(w, 400, err.Error())
				return
			}
		}
		if ptype == "push" && pkey == "cpa" {
			for _, key := range []string{"cpa_push_interval_seconds", "cpa_push_batch_size", "cpa_push_batch_delay_seconds"} {
				if v, exists := config[key]; exists {
					raw := strings.TrimSpace(str(v))
					if _, err := parseNonNegativeInt(raw); err != nil {
						fail(w, 400, cpaPushFieldLabel(key)+"须填写有效的非负整数")
						return
					}
				}
			}
		}
		item, err := providers.SaveSetting(settingID, ptype, pkey, displayName, authMode, enabled, isDefault, config, auth, metadata)
		if err != nil {
			if he, isHTTP := err.(*core.HTTPError); isHTTP && he.Status == 400 {
				fail(w, 400, he.Detail)
			} else {
				handleErr(w, err)
			}
			return
		}
		ok(w, map[string]any{"ok": true, "item": providers.SerializeSetting(item)})
	}
	mux.HandleFunc("PUT /api/provider-settings", saveHandler)
	mux.HandleFunc("POST /api/provider-settings", saveHandler)
	mux.HandleFunc("DELETE /api/provider-settings/{setting_id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(pathValue(r, "setting_id"))
		if !providers.DeleteSetting(id) {
			fail(w, 404, "provider setting 不存在")
			return
		}
		ok(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/provider-settings/options", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		ptype := str(body["provider_type"])
		pkey := str(body["provider_key"])
		fieldKey := str(body["field_key"])
		if ptype != "sms" {
			ok(w, map[string]any{"ok": false, "error": "当前 provider 不支持动态选项", "options": []any{}})
			return
		}
		def, _ := providers.GetDefinition("sms", pkey)
		if def == nil {
			ok(w, map[string]any{"ok": false, "error": "未找到 provider 定义: " + pkey, "options": []any{}})
			return
		}
		extra := map[string]any{}
		for k, v := range mapOf(body["config"]) {
			extra[k] = v
		}
		for k, v := range mapOf(body["auth"]) {
			extra[k] = v
		}
		driver := def.DriverType
		if driver == "" {
			driver = pkey
		}
		client, err := providers.CreateSMSProvider(driver, extra)
		if err != nil {
			ok(w, map[string]any{"ok": false, "error": fmt.Sprintf("%s 选项加载失败: %v", def.Label, err), "options": []any{}})
			return
		}
		var options []map[string]any
		if strings.HasSuffix(fieldKey, "_default_service") {
			options, err = client.ListServiceOptions()
		} else if strings.HasSuffix(fieldKey, "_default_country") || fieldKey == "smstome_country_slugs" {
			options, err = client.ListCountryOptions()
		} else {
			ok(w, map[string]any{"ok": false, "error": "不支持的选项字段: " + fieldKey, "options": []any{}})
			return
		}
		if err != nil {
			message := err.Error()
			if pkey == "smsbower" && strings.Contains(message, "API Key 未配置") {
				ok(w, map[string]any{"ok": false, "error": "请先填写 SMSBower API Key", "options": []any{}})
				return
			}
			ok(w, map[string]any{"ok": false, "error": fmt.Sprintf("%s 选项加载失败: %s", def.Label, message), "options": []any{}})
			return
		}
		ok(w, map[string]any{"ok": true, "options": options})
	})
	mux.HandleFunc("POST /api/provider-settings/test", func(w http.ResponseWriter, r *http.Request) {
		body, err := coreReadMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		ptype := str(body["provider_type"])
		pkey := str(body["provider_key"])
		extra := map[string]any{}
		for k, v := range mapOf(body["config"]) {
			extra[k] = v
		}
		for k, v := range mapOf(body["auth"]) {
			extra[k] = v
		}
		def, _ := providers.GetDefinition(ptype, pkey)
		if def == nil {
			ok(w, map[string]any{"ok": false, "error": "未找到 provider 定义: " + pkey})
			return
		}
		driver := def.DriverType
		if driver == "" {
			driver = pkey
		}
		ok(w, testProviderConfig(ptype, pkey, driver, def, extra))
	})
}

func parseNonNegativeInt(raw string) (int64, error) {
	if raw == "" {
		return 0, fmt.Errorf("empty")
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid")
		}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || n > (1<<53)-1 {
		return 0, fmt.Errorf("out of range")
	}
	return n, nil
}

func cpaPushFieldLabel(key string) string {
	switch key {
	case "cpa_push_interval_seconds":
		return "定时推送间隔"
	case "cpa_push_batch_size":
		return "每批推送数量"
	case "cpa_push_batch_delay_seconds":
		return "批次间隔"
	}
	return key
}

// testProviderConfig mirrors api/provider_settings.py test dispatch.
func testProviderConfig(ptype, pkey, driver string, def *providers.Definition, extra map[string]any) map[string]any {
	switch ptype {
	case "mailbox":
		return testMailboxProvider(driver, extra)
	case "mailbox_connection":
		if driver == "kaikaimai" {
			return providers.TestKaikaiMailConfig(extra)
		}
	case "captcha":
		return map[string]any{"ok": true, "message": "验证码服务暂不支持在线测试，请在注册任务中验证"}
	case "sms":
		return testSMSProvider(driver, extra, def.Label)
	case "proxy":
		return testProxyProvider(driver, extra)
	case "push":
		return testPushProvider(driver, extra, def.Label)
	}
	return map[string]any{"ok": false, "error": "不支持测试的 provider 类型: " + ptype}
}

func testMailboxProvider(driver string, extra map[string]any) map[string]any {
	factory := providers.MailboxFactoryByName(driver)
	if factory == nil {
		return map[string]any{"ok": false, "error": "未找到邮箱驱动: " + driver}
	}
	mailbox, err := factory(extra, "")
	if err != nil {
		return map[string]any{"ok": false, "error": "测试失败: " + redactSecrets(err.Error(), extra)}
	}
	if peekable, isPeek := mailbox.(providers.PeekableMailbox); isPeek {
		email, err := peekable.PeekEmail()
		if err != nil {
			return map[string]any{"ok": false, "error": "测试失败: " + redactSecrets(err.Error(), extra)}
		}
		return map[string]any{"ok": true, "message": "测试成功！可用邮箱: " + email, "email": email}
	}
	account, err := mailbox.GetEmail()
	if err != nil {
		return map[string]any{"ok": false, "error": "测试失败: " + redactSecrets(err.Error(), extra)}
	}
	return map[string]any{"ok": true, "message": "测试成功！生成邮箱: " + account.Email, "email": account.Email}
}

func redactSecrets(message string, extra map[string]any) string {
	for key, value := range extra {
		lower := strings.ToLower(key)
		match := false
		for _, marker := range []string{"key", "token", "secret", "password", "bearer", "auth"} {
			if strings.Contains(lower, marker) {
				match = true
				break
			}
		}
		if !match {
			continue
		}
		secret := str(value)
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "***")
		}
	}
	return message
}

func testSMSProvider(driver string, extra map[string]any, label string) map[string]any {
	client, err := providers.CreateSMSProvider(driver, extra)
	if err != nil {
		return map[string]any{"ok": false, "error": label + " 连接失败: " + err.Error()}
	}
	if cfgErr := client.ConfigurationError(); cfgErr != "" {
		return map[string]any{"ok": false, "error": cfgErr}
	}
	if testable, isTestable := client.(providers.TestableProvider); isTestable {
		details := testable.TestConnection()
		out := map[string]any{"ok": true}
		for k, v := range details {
			out[k] = v
		}
		if _, hasOK := out["ok"]; hasOK {
			// keep details ok flag overriding? Python: {"ok": True, **details}
			return out
		}
		return out
	}
	balance, err := client.GetBalance()
	if err != nil {
		return map[string]any{"ok": false, "error": label + " 连接失败: " + err.Error()}
	}
	return map[string]any{
		"ok": true, "message": fmt.Sprintf("%s 连接成功，账户余额：%g", label, balance), "balance": balance,
	}
}

func testProxyProvider(driver string, extra map[string]any) map[string]any {
	provider, err := providers.CreateProxyProvider(driver, extra)
	if err != nil {
		return map[string]any{"ok": false, "error": "代理配置无效: " + err.Error()}
	}
	proxy, err := provider.GetProxy()
	if err != nil {
		return map[string]any{"ok": false, "error": "代理配置无效: " + err.Error()}
	}
	if proxy == "" {
		return map[string]any{"ok": false, "error": "代理服务未返回可用代理"}
	}
	policy := providers.WorkerProxyPolicyFromConfig(extra)
	probe, err := providers.ProbeProxy(proxy, &policy)
	if err != nil {
		return map[string]any{"ok": false, "error": "代理连接失败: " + err.Error(), "proxy": providers.MaskProxyURL(proxy)}
	}
	chainNote := ""
	if providers.FrontProxyURL() != "" {
		chainNote = "，经前置代理"
	}
	masked := providers.MaskProxyURL(proxy)
	return map[string]any{
		"ok":      true,
		"message": fmt.Sprintf("代理连接成功：%s%s，出口 %s，延迟 %dms", masked, chainNote, probe.ExitIP, probe.LatencyMs),
		"proxy":   masked, "origin": probe.ExitIP, "latency_ms": probe.LatencyMs, "check_endpoint": probe.Endpoint,
	}
}

func testPushProvider(driver string, extra map[string]any, label string) map[string]any {
	provider, err := providers.CreatePushProvider(driver, extra)
	if err != nil {
		return map[string]any{"ok": false, "error": label + " 配置无效: " + err.Error()}
	}
	if cfgErr := provider.ConfigurationError(); cfgErr != "" {
		return map[string]any{"ok": false, "error": cfgErr}
	}
	if testable, isTestable := provider.(providers.TestableProvider); isTestable {
		return testable.TestConnection()
	}
	return map[string]any{"ok": true, "message": label + " 配置有效，可在账号列表选择账号后推送"}
}
