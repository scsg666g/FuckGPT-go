package kakaopipe

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"

	"fuckgpt-go/internal/providers"
)

const (
	kakaoProviderType = "kakao_pipeline"
	scannerBaseURL    = "https://customer.i7wap.xyz"
)

var scannerKinds = []string{"scanner", "scanner_546789"}

var legacyScannerBaseURLs = map[string]bool{"https://upi.i7wap.xyz": true}

type settingDefaults struct {
	displayName string
	baseURL     string
	envURL      string
	envKey      string
	driverType  string
}

var settingDefaultsByKind = map[string]settingDefaults{
	"supplier": {
		displayName: "Kakao 提链供应商",
		baseURL:     "http://127.0.0.1:8788",
		envURL:      "KAKAO_SUPPLIER_BASE_URL",
		envKey:      "KAKAO_SUPPLIER_CDK_KEY",
		driverType:  "customer_api",
	},
	"scanner": {
		displayName: "I7wap 扫码平台",
		baseURL:     scannerBaseURL,
		envURL:      "KAKAO_SCANNER_BASE_URL",
		envKey:      "KAKAO_SCANNER_CDK_KEY",
		driverType:  "customer_api",
	},
	"scanner_546789": {
		displayName: "546789 扫码平台",
		baseURL:     "https://kakao.546789.shop",
		envURL:      "KAKAO_546789_BASE_URL",
		envKey:      "KAKAO_546789_CDK_KEY",
		driverType:  "payment_submission",
	},
}

type settingPayload struct {
	baseURL     string
	cdkKey      string
	cdkKeys     []string
	displayName string
	driverType  string
}

var (
	cdkSplitRegex = regexp.MustCompile("[\r\n,]+")
	cdkPoolMutex  sync.Mutex
	seedOnce      sync.Once
)

func ensureProviderDefinitions() {
	seedOnce.Do(func() {
		_ = providers.EnsureSeeded()
	})
}

func parseCDKKeys(value any) []string {
	raw := []any{}
	switch v := value.(type) {
	case nil:
	case string:
		for _, part := range cdkSplitRegex.Split(v, -1) {
			raw = append(raw, part)
		}
	case []string:
		for _, item := range v {
			raw = append(raw, item)
		}
	case []any:
		raw = v
	default:
		raw = []any{fmt.Sprint(v)}
	}
	result := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, item := range raw {
		key := text(item)
		if key != "" && !seen[key] {
			seen[key] = true
			result = append(result, key)
		}
	}
	return result
}

func maskSecret(value string) string {
	if value == "" {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= 8 {
		return strings.Repeat("*", len(runes))
	}
	stars := len(runes) - 6
	if stars > 12 {
		stars = 12
	}
	return string(runes[:3]) + strings.Repeat("*", stars) + string(runes[len(runes)-3:])
}

func toAnySlice(items []string) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

func settingPayloadForKind(kind string) (*providers.Setting, settingPayload, error) {
	defaults, ok := settingDefaultsByKind[kind]
	if !ok {
		return nil, settingPayload{}, fmt.Errorf("未知 Kakao 配置类型")
	}
	item := providers.GetSettingByKey(kakaoProviderType, kind)
	config := map[string]any{}
	auth := map[string]any{}
	if item != nil {
		if item.Config != nil {
			config = item.Config
		}
		if item.Auth != nil {
			auth = item.Auth
		}
	}
	rawBase := ""
	if v, exists := config["base_url"]; exists && pyTruthy(v) {
		rawBase = coreStr(v)
	} else if env := os.Getenv(defaults.envURL); env != "" {
		rawBase = env
	} else {
		rawBase = defaults.baseURL
	}
	baseURL := strings.TrimSpace(rawBase)
	if kind == "scanner" && legacyScannerBaseURLs[strings.TrimRight(baseURL, "/")] {
		baseURL = scannerBaseURL
	}
	_, hasSavedPool := auth["cdk_keys"]
	cdkKeys := parseCDKKeys(auth["cdk_keys"])
	if !hasSavedPool && len(cdkKeys) == 0 {
		rawKey := ""
		if v, exists := auth["cdk_key"]; exists && pyTruthy(v) {
			rawKey = coreStr(v)
		} else if env := os.Getenv(defaults.envKey); env != "" {
			rawKey = env
		}
		cdkKeys = parseCDKKeys(rawKey)
	}
	cdkKey := ""
	if len(cdkKeys) > 0 {
		cdkKey = cdkKeys[0]
	}
	displayName := defaults.displayName
	if item != nil {
		displayName = text(item.DisplayName)
	}
	driverType := defaults.driverType
	if driverType == "" {
		driverType = "customer_api"
	}
	return item, settingPayload{
		baseURL:     baseURL,
		cdkKey:      cdkKey,
		cdkKeys:     cdkKeys,
		displayName: displayName,
		driverType:  driverType,
	}, nil
}

// ListSettings mirrors KakaoPipelineService.list_settings.
func (s *Service) ListSettings() map[string]any {
	result := map[string]any{}
	for _, kind := range []string{"supplier", "scanner", "scanner_546789"} {
		item, payload, _ := settingPayloadForKind(kind)
		var id any
		if item != nil {
			id = item.ID
		}
		result[kind] = map[string]any{
			"id":           id,
			"kind":         kind,
			"display_name": payload.displayName,
			"base_url":     payload.baseURL,
			"has_cdk":      len(payload.cdkKeys) > 0,
			"cdk_count":    len(payload.cdkKeys),
			"cdk_keys":     payload.cdkKeys,
			"cdk_preview":  maskSecret(payload.cdkKey),
			"driver_type":  payload.driverType,
		}
	}
	result["default_scanner_kind"] = s.defaultScannerKind()
	result["auto_upload_after_extract"] = s.autoUploadAfterExtract()
	result["account_proxy"] = s.accountProxyOptions()
	return result
}

func metadataIsTrue(item *providers.Setting, key string) bool {
	if item == nil || item.Metadata == nil {
		return false
	}
	v, ok := item.Metadata[key]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

func (s *Service) defaultScannerKind() string {
	for _, kind := range scannerKinds {
		item := providers.GetSettingByKey(kakaoProviderType, kind)
		if metadataIsTrue(item, "pipeline_default") {
			return kind
		}
	}
	return "scanner"
}

func (s *Service) autoUploadAfterExtract() bool {
	for _, kind := range scannerKinds {
		item := providers.GetSettingByKey(kakaoProviderType, kind)
		if metadataIsTrue(item, "auto_upload_after_extract") {
			return true
		}
	}
	return false
}

func copyMap(source map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range source {
		out[k] = v
	}
	return out
}

// SetDefaultScanner mirrors KakaoPipelineService.set_default_scanner.
func (s *Service) SetDefaultScanner(kind string) (map[string]any, error) {
	ensureProviderDefinitions()
	selected := strings.TrimSpace(kind)
	if selected != "scanner" && selected != "scanner_546789" {
		return nil, fmt.Errorf("未知扫码供应商")
	}
	for _, scannerKind := range scannerKinds {
		item, current, err := settingPayloadForKind(scannerKind)
		if err != nil {
			return nil, err
		}
		if item == nil && scannerKind != selected {
			continue
		}
		metadata := map[string]any{}
		if item != nil {
			metadata = copyMap(item.Metadata)
		}
		metadata["temporary_feature"] = true
		metadata["pipeline_default"] = scannerKind == selected
		settingID := 0
		if item != nil {
			settingID = item.ID
		}
		if _, err := providers.SaveSetting(settingID, kakaoProviderType, scannerKind, current.displayName, "apikey", true, true,
			map[string]any{"base_url": current.baseURL},
			map[string]any{"cdk_keys": toAnySlice(current.cdkKeys)},
			metadata); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": true, "default_scanner_kind": selected, "settings": s.ListSettings()}, nil
}

// SetAutoUpload mirrors KakaoPipelineService.set_auto_upload.
func (s *Service) SetAutoUpload(enabled bool) (map[string]any, error) {
	ensureProviderDefinitions()
	selected := s.defaultScannerKind()
	for _, kind := range scannerKinds {
		item, current, err := settingPayloadForKind(kind)
		if err != nil {
			return nil, err
		}
		if item == nil && kind != selected {
			continue
		}
		metadata := map[string]any{}
		if item != nil {
			metadata = copyMap(item.Metadata)
		}
		metadata["temporary_feature"] = true
		metadata["auto_upload_after_extract"] = enabled
		settingID := 0
		if item != nil {
			settingID = item.ID
		}
		if _, err := providers.SaveSetting(settingID, kakaoProviderType, kind, current.displayName, "apikey", true, true,
			map[string]any{"base_url": current.baseURL},
			map[string]any{"cdk_keys": toAnySlice(current.cdkKeys)},
			metadata); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": true, "auto_upload_after_extract": enabled, "settings": s.ListSettings()}, nil
}

func normalizeProxyMode(value string, def string) string {
	mode := strings.TrimSpace(strings.ToLower(value))
	switch mode {
	case "direct", "manual", "proxy_service", "follow_platform":
		return mode
	}
	return def
}

func (s *Service) accountProxyOptions() map[string]any {
	for _, kind := range scannerKinds {
		item := providers.GetSettingByKey(kakaoProviderType, kind)
		if item == nil {
			continue
		}
		metadata := item.Metadata
		if metadata == nil {
			continue
		}
		rawMode, exists := metadata["account_proxy_mode"]
		if !exists {
			continue
		}
		mode := normalizeProxyMode(text(rawMode), "direct")
		if mode != "direct" && mode != "manual" && mode != "proxy_service" {
			mode = "direct"
		}
		value := ""
		if mode == "manual" {
			value = text(metadata["account_proxy_value"])
		}
		return map[string]any{
			"mode":    mode,
			"value":   value,
			"preview": providers.MaskProxyURL(value),
		}
	}
	return map[string]any{"mode": "direct", "value": "", "preview": ""}
}

// SetAccountProxy mirrors KakaoPipelineService.set_account_proxy.
func (s *Service) SetAccountProxy(mode string, value string) (map[string]any, error) {
	requestedMode := strings.ToLower(strings.TrimSpace(mode))
	if requestedMode != "direct" && requestedMode != "manual" && requestedMode != "proxy_service" {
		return nil, fmt.Errorf("未知账号检查代理模式")
	}
	proxyValue := strings.TrimSpace(value)
	if requestedMode == "manual" {
		if proxyValue == "" {
			return nil, fmt.Errorf("手动代理模式需要填写代理 URL")
		}
		parsed, err := url.Parse(proxyValue)
		if err != nil {
			return nil, fmt.Errorf("手动代理 URL 格式无效")
		}
		scheme := strings.ToLower(parsed.Scheme)
		okScheme := scheme == "http" || scheme == "https" || scheme == "socks4" || scheme == "socks5" || scheme == "socks5h"
		if !okScheme || parsed.Hostname() == "" {
			return nil, fmt.Errorf("手动代理 URL 格式无效")
		}
	} else {
		proxyValue = ""
	}
	ensureProviderDefinitions()
	selected := s.defaultScannerKind()
	for _, kind := range scannerKinds {
		item, current, err := settingPayloadForKind(kind)
		if err != nil {
			return nil, err
		}
		if item == nil && kind != selected {
			continue
		}
		metadata := map[string]any{}
		if item != nil {
			metadata = copyMap(item.Metadata)
		}
		metadata["temporary_feature"] = true
		metadata["account_proxy_mode"] = requestedMode
		metadata["account_proxy_value"] = proxyValue
		settingID := 0
		if item != nil {
			settingID = item.ID
		}
		if _, err := providers.SaveSetting(settingID, kakaoProviderType, kind, current.displayName, "apikey", true, true,
			map[string]any{"base_url": current.baseURL},
			map[string]any{"cdk_keys": toAnySlice(current.cdkKeys)},
			metadata); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": true, "account_proxy": s.accountProxyOptions(), "settings": s.ListSettings()}, nil
}
