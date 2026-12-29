package providers

import (
	"net/url"
	"strings"

	"fuckgpt-go/internal/core"
)

// MailboxRetryDefaults mirrors core.mailbox_retry_settings.DEFAULTS.
var MailboxRetryDefaults = map[string]string{
	"mailbox_retry_limit":              "3",
	"mailbox_failure_cooldown_seconds": "10",
}

// AccountCheckDefaults mirrors core.account_check_settings.DEFAULTS.
var AccountCheckDefaults = map[string]string{
	"account_validity_auto_enabled":            "false",
	"account_validity_startup_delay_seconds":   "300",
	"account_validity_interval_minutes":        "360",
	"account_validity_batch_limit":             "100",
	"account_validity_concurrency":             "2",
	"account_validity_request_timeout_seconds": "20",
	"account_validity_proxy_mode":              "direct",
	"account_validity_proxy_url":               "",
}

// Browser resource blocking keys. Images, fonts and media default to off to
// preserve rendering and anti-bot behavior; analytics and telemetry default to
// on because they are pure traffic overhead.
const (
	BrowserBlockImagesKey    = "browser_block_images"
	BrowserBlockFontsKey     = "browser_block_fonts"
	BrowserBlockMediaKey     = "browser_block_media"
	BrowserBlockTelemetryKey = "browser_block_telemetry"
	BrowserBlockAdsKey       = "browser_block_ads"
)

var BrowserResourceDefaults = map[string]string{
	BrowserBlockImagesKey:    "false",
	BrowserBlockFontsKey:     "false",
	BrowserBlockMediaKey:     "false",
	BrowserBlockTelemetryKey: "true",
	BrowserBlockAdsKey:       "true",
}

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

// BaseConfigKeys mirrors ConfigRepository.BASE_KEYS.
func BaseConfigKeys() map[string]bool {
	keys := map[string]bool{
		"default_executor":                       true,
		"default_identity_provider":              true,
		"review_mailbox_on_code_timeout":         true,
		"registration_mail_code_timeout_seconds": true,
		"front_proxy_url":                        true,
		"cpa_api_url":                            true,
		"cpa_api_key":                            true,
		"team_manager_url":                       true,
		"team_manager_key":                       true,
	}
	for k := range MailboxRetryDefaults {
		keys[k] = true
	}
	for k := range AutoRegisterDefaults {
		keys[k] = true
	}
	for k := range AccountCheckDefaults {
		keys[k] = true
	}
	for k := range BrowserResourceDefaults {
		keys[k] = true
	}
	return keys
}

// AllowedConfigKeys adds provider definition field keys for mailbox and captcha.
func AllowedConfigKeys() map[string]bool {
	keys := BaseConfigKeys()
	for _, ptype := range []string{"mailbox", "captcha"} {
		defs, _ := ListDefinitions(ptype, false)
		for _, def := range defs {
			for _, field := range def.Fields {
				if key := strings.TrimSpace(core.Str(field["key"])); key != "" {
					keys[key] = true
				}
			}
		}
	}
	return keys
}

// GetFlatConfig merges defaults, stored config and filters to allowed keys.
func GetFlatConfig() map[string]string {
	data := map[string]string{}
	for k, v := range MailboxRetryDefaults {
		data[k] = v
	}
	for k, v := range AccountCheckDefaults {
		data[k] = v
	}
	for k, v := range BrowserResourceDefaults {
		data[k] = v
	}
	for k, v := range AutoRegisterDefaults {
		data[k] = v
	}
	for k, v := range core.ConfigGetAll() {
		data[k] = v
	}
	allowed := AllowedConfigKeys()
	out := map[string]string{}
	for k, v := range data {
		if allowed[k] {
			out[k] = v
		}
	}
	return out
}

// UpdateFlatConfig stores only allowed keys and returns the updated key list.
func UpdateFlatConfig(data map[string]string) ([]string, error) {
	allowed := AllowedConfigKeys()
	safe := map[string]string{}
	for k, v := range data {
		if allowed[k] {
			safe[k] = v
		}
	}
	if err := core.ConfigSetMany(safe); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(safe))
	for k := range safe {
		keys = append(keys, k)
	}
	return keys, nil
}

// UpdateFlatConfigOrdered stores allowed keys in the caller-provided order,
// mirroring Python dict insertion order in update_flat().
func UpdateFlatConfigOrdered(order []string, data map[string]string) ([]string, error) {
	allowed := AllowedConfigKeys()
	safe := map[string]string{}
	ordered := []string{}
	for _, k := range order {
		if _, exists := data[k]; exists && allowed[k] {
			if _, dup := safe[k]; !dup {
				safe[k] = data[k]
				ordered = append(ordered, k)
			}
		}
	}
	if err := core.ConfigSetMany(safe); err != nil {
		return nil, err
	}
	return ordered, nil
}

// ValidateFrontProxyURL mirrors core.proxy_chain.validate_front_proxy_url.
func ValidateFrontProxyURL(value string) (string, error) {
	text := strings.TrimSpace(value)
	if text == "" {
		return "", nil
	}
	u, err := url.Parse(text)
	if err != nil {
		return "", core.Err(422, "前置代理地址无效，请填写 http://host:port 或 socks5://user:pass@host:port")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
		return "", core.Err(422, "前置代理地址无效，请填写 http://host:port 或 socks5://user:pass@host:port")
	}
	host := u.Hostname()
	port := u.Port()
	if host == "" || port == "" {
		return "", core.Err(422, "前置代理地址无效，请填写 http://host:port 或 socks5://user:pass@host:port")
	}
	if core.ToInt(port, 0) < 1 || core.ToInt(port, 0) > 65535 {
		return "", core.Err(422, "前置代理地址无效，请填写 http://host:port 或 socks5://user:pass@host:port")
	}
	return text, nil
}

// FrontProxyURL returns the configured front proxy URL.
func FrontProxyURL() string {
	return strings.TrimSpace(core.ConfigGet("front_proxy_url", ""))
}

// BrowserResourceSettings returns the effective blocking switches, merging
// stored values with defaults.
func BrowserResourceSettings() map[string]bool {
	stored := core.ConfigGetAll()
	out := make(map[string]bool, len(BrowserResourceDefaults))
	for key, def := range BrowserResourceDefaults {
		raw, ok := stored[key]
		if !ok {
			raw = def
		}
		out[key] = core.Truthy(raw)
	}
	return out
}

// NormalizeBrowserResourceValue validates and normalizes a switch value.
func NormalizeBrowserResourceValue(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return "true", true
	case "false", "0", "no", "off", "":
		return "false", true
	default:
		return "", false
	}
}
