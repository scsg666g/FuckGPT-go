package tasks

import (
	"strconv"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

// AutoRegisterDefaults mirrors core.auto_register_settings.DEFAULTS.
var AutoRegisterDefaults = map[string]string{
	"auto_register_enabled":                      "false",
	"auto_register_executor":                     "protocol",
	"auto_register_proxy_mode":                   "direct",
	"auto_register_proxy_value":                  "",
	"auto_register_mail_provider":                "",
	"auto_register_concurrency":                  "1",
	"auto_register_poll_seconds":                 "15",
	"auto_register_enable_2fa":                   "true",
	"auto_register_2fa_proxy_mode":               "follow_platform",
	"auto_register_codex_oauth":                  "false",
	"auto_register_failure_queue_mode":           "tail",
	"auto_register_failure_cooldown_seconds":     "300",
	"auto_register_failure_max_retries":          "3",
	"auto_register_recovery_enabled":             "false",
	"auto_register_recovery_proxy_mode":          "follow_platform",
	"auto_register_recovery_proxy_value":         "",
	"auto_register_recovery_otp_timeout_seconds": "180",
	"auto_register_recovery_enable_2fa":          "true",
	"auto_register_recovery_concurrency":         "2",
	"auto_register_recovery_max_attempts":        "2",
	"auto_register_recovery_cooldown_seconds":    "600",
}

func isAutoRegisterSettingKey(key string) bool {
	_, ok := AutoRegisterDefaults[key]
	return ok
}

func pythonTruthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	}
	s := strings.ToLower(strings.TrimSpace(core.Str(value)))
	switch s {
	case "1", "true", "yes", "on", "是", "开启", "启用":
		return true
	}
	return false
}

// pyStrOrEmpty mirrors Python str(value or "").
func pyStrOrEmpty(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case bool:
		if !v {
			return ""
		}
		return "True"
	case int:
		if v == 0 {
			return ""
		}
		return strconv.Itoa(v)
	case int64:
		if v == 0 {
			return ""
		}
		return strconv.FormatInt(v, 10)
	case float64:
		if v == 0 {
			return ""
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case string:
		return v
	}
	return core.Str(value)
}

func pyBoundedInt(value any, def, minimum, maximum int) int {
	raw := ""
	if value != nil {
		switch v := value.(type) {
		case string:
			raw = strings.TrimSpace(v)
		default:
			raw = strings.TrimSpace(pyStrOrEmpty(v))
		}
	}
	if raw == "" {
		raw = strconv.Itoa(def)
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		parsed = def
	}
	if parsed < minimum {
		parsed = minimum
	}
	if parsed > maximum {
		parsed = maximum
	}
	return parsed
}

// NormalizeAutoRegisterConfig mirrors core.auto_register_settings.normalize_auto_register_config.
func NormalizeAutoRegisterConfig(values map[string]any) map[string]any {
	merged := map[string]string{}
	for k, v := range AutoRegisterDefaults {
		merged[k] = v
	}
	for k, v := range values {
		if isAutoRegisterSettingKey(k) {
			merged[k] = pyStrOrEmpty(v)
		}
	}
	pickStr := func(key, def string) string {
		value := strings.TrimSpace(merged[key])
		if value == "" {
			return def
		}
		return value
	}
	enabled := pythonTruthy(merged["auto_register_enabled"])
	executor := strings.ToLower(strings.TrimSpace(pickStr("auto_register_executor", "protocol")))
	switch executor {
	case "protocol", "browser_protocol", "browser", "headless", "headed":
	default:
		executor = "protocol"
	}
	proxyMode := strings.ToLower(strings.TrimSpace(pickStr("auto_register_proxy_mode", "direct")))
	switch proxyMode {
	case "direct", "proxy_service", "manual", "front_proxy":
	default:
		proxyMode = "direct"
	}
	twoFAMode := strings.ToLower(strings.TrimSpace(pickStr("auto_register_2fa_proxy_mode", "follow_platform")))
	switch twoFAMode {
	case "follow_platform", "direct", "front_proxy":
	default:
		twoFAMode = "follow_platform"
	}
	queueMode := strings.ToLower(strings.TrimSpace(pickStr("auto_register_failure_queue_mode", "tail")))
	switch queueMode {
	case "tail", "fallback":
	default:
		queueMode = "tail"
	}
	recoveryProxyMode := strings.ToLower(strings.TrimSpace(pickStr("auto_register_recovery_proxy_mode", "follow_platform")))
	switch recoveryProxyMode {
	case "follow_platform", "direct", "front_proxy", "manual", "proxy_service":
	default:
		recoveryProxyMode = "follow_platform"
	}
	return map[string]any{
		"auto_register_enabled":                      enabled,
		"auto_register_executor":                     executor,
		"auto_register_proxy_mode":                   proxyMode,
		"auto_register_proxy_value":                  strings.TrimSpace(pyStrOrEmpty(merged["auto_register_proxy_value"])),
		"auto_register_mail_provider":                strings.TrimSpace(pyStrOrEmpty(merged["auto_register_mail_provider"])),
		"auto_register_concurrency":                  pyBoundedInt(merged["auto_register_concurrency"], 1, 1, 10),
		"auto_register_poll_seconds":                 pyBoundedInt(merged["auto_register_poll_seconds"], 15, 2, 3600),
		"auto_register_enable_2fa":                   pythonTruthy(merged["auto_register_enable_2fa"]),
		"auto_register_2fa_proxy_mode":               twoFAMode,
		"auto_register_codex_oauth":                  pythonTruthy(merged["auto_register_codex_oauth"]),
		"auto_register_failure_queue_mode":           queueMode,
		"auto_register_failure_cooldown_seconds":     pyBoundedInt(merged["auto_register_failure_cooldown_seconds"], 300, 0, 86400),
		"auto_register_failure_max_retries":          pyBoundedInt(merged["auto_register_failure_max_retries"], 3, 1, 20),
		"auto_register_recovery_enabled":             pythonTruthy(merged["auto_register_recovery_enabled"]),
		"auto_register_recovery_proxy_mode":          recoveryProxyMode,
		"auto_register_recovery_proxy_value":         strings.TrimSpace(pyStrOrEmpty(merged["auto_register_recovery_proxy_value"])),
		"auto_register_recovery_otp_timeout_seconds": pyBoundedInt(merged["auto_register_recovery_otp_timeout_seconds"], 180, 30, 1800),
		"auto_register_recovery_enable_2fa":          pythonTruthy(merged["auto_register_recovery_enable_2fa"]),
		"auto_register_recovery_concurrency":         pyBoundedInt(merged["auto_register_recovery_concurrency"], 2, 1, 10),
		"auto_register_recovery_max_attempts":        pyBoundedInt(merged["auto_register_recovery_max_attempts"], 2, 1, 10),
		"auto_register_recovery_cooldown_seconds":    pyBoundedInt(merged["auto_register_recovery_cooldown_seconds"], 600, 0, 86400),
	}
}

// GetAutoRegisterConfig mirrors core.auto_register_settings.get_auto_register_config.
func GetAutoRegisterConfig() map[string]any {
	stored := core.ConfigGetAll()
	values := map[string]any{}
	for k, v := range stored {
		values[k] = v
	}
	return NormalizeAutoRegisterConfig(values)
}

// SaveAutoRegisterConfig mirrors core.auto_register_settings.save_auto_register_config.
func SaveAutoRegisterConfig(updates map[string]any) map[string]any {
	current := GetAutoRegisterConfig()
	payload := map[string]any{}
	for k, v := range current {
		payload[k] = v
	}
	for k, v := range updates {
		if isAutoRegisterSettingKey(k) {
			payload[k] = v
		}
	}
	normalized := NormalizeAutoRegisterConfig(payload)
	store := map[string]string{}
	for k, v := range normalized {
		switch val := v.(type) {
		case bool:
			if val {
				store[k] = "true"
			} else {
				store[k] = "false"
			}
		case int:
			store[k] = strconv.Itoa(val)
		default:
			store[k] = core.Str(val)
		}
	}
	_ = core.ConfigSetMany(store)
	return normalized
}

// accountCheckSettings mirrors core.account_check_settings.AccountCheckSettings.
type accountCheckSettings struct {
	Enabled               bool
	StartupDelaySeconds   int
	IntervalMinutes       int
	BatchLimit            int
	Concurrency           int
	RequestTimeoutSeconds int
	ProxyMode             string
	ProxyURL              string
	InvalidCheckLimit     int
}

const invalidCheckLimit = 2

func getAccountCheckSettings() accountCheckSettings {
	stored := core.ConfigGetAll()
	data := map[string]string{}
	for k, v := range providers.AccountCheckDefaults {
		data[k] = v
	}
	for k, v := range stored {
		if _, ok := providers.AccountCheckDefaults[k]; ok {
			data[k] = pyStrOrEmpty(v)
		}
	}
	parse := func(v string) int {
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0
		}
		return int(parsed)
	}
	bounded := func(key string, def, min, max int) int {
		parsed, err := strconv.Atoi(strings.TrimSpace(data[key]))
		if err != nil {
			if f, ferr := strconv.ParseFloat(strings.TrimSpace(data[key]), 64); ferr == nil {
				parsed = int(f)
			} else {
				parsed = def
			}
		}
		if parsed < min {
			parsed = min
		}
		if parsed > max {
			parsed = max
		}
		return parsed
	}
	_ = parse
	proxyMode := normalizeProxyMode(data["account_validity_proxy_mode"], proxyModeDirect)
	if proxyMode != proxyModeDirect && proxyMode != proxyModeManual && proxyMode != proxyModeProxyService {
		proxyMode = proxyModeDirect
	}
	truthy := strings.ToLower(strings.TrimSpace(data["account_validity_auto_enabled"]))
	enabled := truthy == "1" || truthy == "true" || truthy == "yes" || truthy == "on"
	return accountCheckSettings{
		Enabled:               enabled,
		StartupDelaySeconds:   bounded("account_validity_startup_delay_seconds", 300, 0, 86400),
		IntervalMinutes:       bounded("account_validity_interval_minutes", 360, 5, 43200),
		BatchLimit:            bounded("account_validity_batch_limit", 100, 1, 1000),
		Concurrency:           bounded("account_validity_concurrency", 2, 1, 20),
		RequestTimeoutSeconds: bounded("account_validity_request_timeout_seconds", 20, 5, 300),
		ProxyMode:             proxyMode,
		ProxyURL:              strings.TrimSpace(data["account_validity_proxy_url"]),
		InvalidCheckLimit:     invalidCheckLimit,
	}
}

type mailboxRetrySettings struct {
	RetryLimit      int
	CooldownSeconds int
}

func getMailboxRetrySettings() mailboxRetrySettings {
	stored := core.ConfigGetAll()
	data := map[string]string{"mailbox_retry_limit": "3", "mailbox_failure_cooldown_seconds": "10"}
	for k := range data {
		if v, ok := stored[k]; ok {
			data[k] = pyStrOrEmpty(v)
		}
	}
	bounded := func(key string, def, min, max int) int {
		raw := strings.TrimSpace(data[key])
		if raw == "" {
			raw = strconv.Itoa(def)
		}
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			parsed = def
		}
		if parsed < min {
			parsed = min
		}
		if parsed > max {
			parsed = max
		}
		return parsed
	}
	return mailboxRetrySettings{
		RetryLimit:      bounded("mailbox_retry_limit", 3, 1, 100),
		CooldownSeconds: bounded("mailbox_failure_cooldown_seconds", 10, 0, 86400),
	}
}
