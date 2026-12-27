package kakaopipe

import (
	"fmt"
	"strings"

	"fuckgpt-go/internal/providers"
)

// SaveSetting mirrors KakaoPipelineService.save_setting.
func (s *Service) SaveSetting(kind string, payload map[string]any) (map[string]any, error) {
	if _, ok := settingDefaultsByKind[kind]; !ok {
		return nil, fmt.Errorf("未知 Kakao 配置类型")
	}
	ensureProviderDefinitions()
	current, currentPayload, err := settingPayloadForKind(kind)
	if err != nil {
		return nil, err
	}
	rawBase := ""
	if v, exists := payload["base_url"]; exists && pyTruthy(v) {
		rawBase = coreStr(v)
	} else {
		rawBase = currentPayload.baseURL
	}
	baseURL, err := NormalizeBaseURL(strings.TrimSpace(rawBase))
	if err != nil {
		return nil, err
	}
	cdkKeys := parseCDKKeys(payload["cdk_keys"])
	if len(cdkKeys) == 0 && text(payload["cdk_key"]) != "" {
		cdkKeys = parseCDKKeys(payload["cdk_key"])
	}
	metadata := map[string]any{}
	if current != nil {
		metadata = copyMap(current.Metadata)
	}
	metadata["temporary_feature"] = true
	displayName := text(payload["display_name"])
	if displayName == "" {
		displayName = currentPayload.displayName
	}
	settingID := 0
	if current != nil {
		settingID = current.ID
	}
	item, err := providers.SaveSetting(settingID, kakaoProviderType, kind, displayName, "apikey", true, true,
		map[string]any{"base_url": baseURL},
		map[string]any{"cdk_keys": toAnySlice(cdkKeys)},
		metadata)
	if err != nil {
		return nil, err
	}
	settings := s.ListSettings()
	return map[string]any{"ok": true, "item": settings[kind], "id": item.ID}, nil
}

// TestSetting mirrors KakaoPipelineService.test_setting.
func (s *Service) TestSetting(kind string, payload map[string]any) (map[string]any, error) {
	_, current, err := settingPayloadForKind(kind)
	if err != nil {
		return nil, err
	}
	baseURL := current.baseURL
	if v, exists := payload["base_url"]; exists && pyTruthy(v) {
		baseURL = text(v)
	}
	cdkKeys := parseCDKKeys(payload["cdk_keys"])
	if len(cdkKeys) == 0 {
		cdkKeys = parseCDKKeys(payload["cdk_key"])
	}
	if len(cdkKeys) == 0 {
		cdkKeys = current.cdkKeys
	}
	cdkKey := ""
	if len(cdkKeys) > 0 {
		cdkKey = cdkKeys[0]
	}
	if kind == "scanner_546789" {
		client, err := NewWorkstationScannerClient(baseURL, cdkKey)
		if err != nil {
			return nil, err
		}
		if _, err := client.TestConnection(); err != nil {
			return nil, err
		}
	} else {
		client, err := NewCustomerAPIClient(baseURL, cdkKey)
		if err != nil {
			return nil, err
		}
		if _, err := client.TestConnection(); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": true, "message": settingDefaultsByKind[kind].displayName + "连接成功"}, nil
}

func compactAlnum(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r >= 0x4e00 && r <= 0x9fff) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isCDKDepleted(code, message string) bool {
	raw := strings.ToLower(code + " " + message)
	textVal := strings.ReplaceAll(raw, "-", "_")
	compact := compactAlnum(textVal)
	for _, token := range []string{"insufficient_cdk", "cdk_insufficient", "cdk_quota_exhausted", "cdk_uses_exhausted"} {
		if strings.Contains(textVal, token) {
			return true
		}
	}
	if strings.Contains(compact, "cdk") {
		for _, token := range []string{"insufficient", "nouses", "exhausted", "quota"} {
			if strings.Contains(compact, token) {
				return true
			}
		}
	}
	for _, token := range []string{"cdk可用次数不足", "cdk次数不足", "cdk额度不足", "cdk已用完"} {
		if strings.Contains(compact, token) {
			return true
		}
	}
	return false
}

func isWorkstationCDKDepleted(code, message string) bool {
	if isCDKDepleted(code, message) {
		return true
	}
	compact := compactAlnum(strings.ToLower(code + " " + message))
	for _, token := range []string{"额度不足", "余额不足", "次数不足", "quotaexhausted", "insufficientquota"} {
		if strings.Contains(compact, token) {
			return true
		}
	}
	return false
}

func strictBoolTrue(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func cdkErrorItem(key string, err error) (map[string]any, bool) {
	if cae, ok := AsCustomerApiProblem(err); ok {
		exhausted := isCDKDepleted(cae.Code, cae.Message)
		status := "invalid"
		if exhausted {
			status = "depleted"
		}
		return map[string]any{"cdk_key": key, "status": status, "message": cae.Message}, exhausted
	}
	return map[string]any{"cdk_key": key, "status": "invalid", "message": err.Error()}, false
}

// CheckCDKs mirrors KakaoPipelineService.check_cdks.
func (s *Service) CheckCDKs(kind string, payload map[string]any) (map[string]any, error) {
	if _, ok := settingDefaultsByKind[kind]; !ok {
		return nil, fmt.Errorf("未知 Kakao 配置类型")
	}
	_, current, err := settingPayloadForKind(kind)
	if err != nil {
		return nil, err
	}
	baseURL := current.baseURL
	if v, exists := payload["base_url"]; exists && pyTruthy(v) {
		baseURL = text(v)
	}
	cdkKeys := parseCDKKeys(payload["cdk_keys"])
	if len(cdkKeys) == 0 {
		cdkKeys = parseCDKKeys(payload["cdk_key"])
	}
	if len(cdkKeys) == 0 {
		cdkKeys = current.cdkKeys
	}
	if len(cdkKeys) == 0 {
		return nil, fmt.Errorf("没有可校验的 CDK")
	}
	results := make([]any, 0, len(cdkKeys))
	depleted := make([]string, 0)
	for _, key := range cdkKeys {
		var item map[string]any
		switch kind {
		case "scanner":
			client, err := NewCustomerAPIClient(baseURL, key)
			if err == nil {
				quota, qerr := client.CheckCDK()
				err = qerr
				if err == nil {
					totalCount := pyInt(quota["totalCount"])
					usedCount := pyInt(quota["usedCount"])
					frozenCount := pyInt(quota["frozenCount"])
					availableCount := pyInt(quota["availableCount"])
					cdkStatus := strings.ToUpper(text(quota["status"]))
					if cdkStatus == "" {
						cdkStatus = "UNKNOWN"
					}
					exhausted := availableCount <= 0 || cdkStatus == "EXHAUSTED" || cdkStatus == "USED" || cdkStatus == "DEPLETED"
					status := "invalid"
					if exhausted {
						status = "depleted"
						depleted = append(depleted, key)
					} else if cdkStatus == "ACTIVE" {
						status = "valid"
					}
					var expiresAt any
					if v, exists := quota["expiresAt"]; exists {
						expiresAt = v
					}
					item = map[string]any{
						"cdk_key":         key,
						"status":          status,
						"message":         fmt.Sprintf("可用 %d / 总计 %d，已用 %d，冻结 %d", availableCount, totalCount, usedCount, frozenCount),
						"product_type":    text(quota["productType"]),
						"cdk_status":      cdkStatus,
						"total_count":     totalCount,
						"used_count":      usedCount,
						"frozen_count":    frozenCount,
						"available_count": availableCount,
						"expires_at":      expiresAt,
						"remark":          text(quota["remark"]),
					}
				}
			}
			if err != nil {
				var exhausted bool
				item, exhausted = cdkErrorItem(key, err)
				if exhausted {
					depleted = append(depleted, key)
				}
			}
		case "scanner_546789":
			client, err := NewWorkstationScannerClient(baseURL, key)
			if err == nil {
				quota, qerr := client.CheckCDK()
				err = qerr
				if err == nil {
					unlimited := strictBoolTrue(quota["unlimited"])
					remaining := pyInt(quota["remaining"])
					limit := pyInt(quota["limit"])
					exhausted := !unlimited && remaining <= 0
					status := "valid"
					if exhausted {
						status = "depleted"
						depleted = append(depleted, key)
					}
					message := "无限额度"
					if !unlimited {
						message = fmt.Sprintf("剩余 %d / %d", remaining, limit)
					}
					cdkStatus := "ACTIVE"
					if unlimited {
						cdkStatus = "UNLIMITED"
					} else if exhausted {
						cdkStatus = "DEPLETED"
					}
					used := limit - remaining
					if used < 0 {
						used = 0
					}
					item = map[string]any{
						"cdk_key":         key,
						"status":          status,
						"message":         message,
						"cdk_status":      cdkStatus,
						"total_count":     limit,
						"used_count":      used,
						"frozen_count":    0,
						"available_count": remaining,
						"unlimited":       unlimited,
					}
				}
			}
			if err != nil {
				var exhausted bool
				item, exhausted = cdkErrorItem(key, err)
				if exhausted {
					depleted = append(depleted, key)
				}
			}
		default:
			client, err := NewCustomerAPIClient(baseURL, key)
			if err == nil {
				_, err = client.TestConnection()
			}
			if err == nil {
				item = map[string]any{"cdk_key": key, "status": "valid", "message": "鉴权有效；提链接口未提供精确剩余额度"}
			} else {
				var exhausted bool
				item, exhausted = cdkErrorItem(key, err)
				if exhausted {
					depleted = append(depleted, key)
				}
			}
		}
		results = append(results, item)
	}
	if len(depleted) > 0 {
		s.removeCDKs(kind, depleted)
	}
	quotaSupported := kind == "scanner" || kind == "scanner_546789"
	return map[string]any{"ok": true, "items": results, "removed": depleted, "quota_supported": quotaSupported}, nil
}

func (s *Service) removeCDKs(kind string, keys []string) []string {
	remove := parseCDKKeys(keys)
	if len(remove) == 0 {
		return []string{}
	}
	cdkPoolMutex.Lock()
	defer cdkPoolMutex.Unlock()
	item, current, err := settingPayloadForKind(kind)
	if err != nil || item == nil {
		return []string{}
	}
	removeSet := map[string]bool{}
	for _, key := range remove {
		removeSet[key] = true
	}
	remaining := make([]string, 0, len(current.cdkKeys))
	removed := make([]string, 0)
	for _, key := range current.cdkKeys {
		if removeSet[key] {
			removed = append(removed, key)
		} else {
			remaining = append(remaining, key)
		}
	}
	if len(removed) == 0 {
		return []string{}
	}
	metadata := copyMap(item.Metadata)
	metadata["temporary_feature"] = true
	ensureProviderDefinitions()
	_, _ = providers.SaveSetting(item.ID, kakaoProviderType, kind, current.displayName, "apikey", true, true,
		map[string]any{"base_url": current.baseURL},
		map[string]any{"cdk_keys": toAnySlice(remaining)},
		metadata)
	return removed
}
