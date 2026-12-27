package providers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	fiveSimDefaultBaseURL = "https://5sim.net"
	fiveSimDefaultService = "openai"
	fiveSimDefaultCountry = "vietnam"
)

func init() {
	RegisterSMSFactory("fivesim", func(config map[string]any) (SMSProvider, error) {
		return newFiveSimClient(config), nil
	})
}

var fiveSimNoPhonesRe = regexp.MustCompile(`(?i)no\s+(free\s+)?phones|not\s+found`)

type fiveSimClient struct {
	apiKey         string
	baseURL        string
	defaultCountry string
	defaultService string
	operator       string
	maxPrice       string
	requestTimeout float64
	pollInterval   float64

	buyMaxAttempts    int
	buyRetryInterval  float64
	otpTimeoutSeconds int

	client *http.Client
	logFn  func(string)
}

func newFiveSimClient(config map[string]any) *fiveSimClient {
	get := func(key string, def any) any { return configValue(config, key, def) }
	c := &fiveSimClient{}
	c.apiKey = pyText(get("fivesim_api_key", ""))
	c.baseURL = strings.TrimRight(pyText(get("fivesim_base_url", fiveSimDefaultBaseURL)), "/")
	if c.baseURL == "" {
		c.baseURL = fiveSimDefaultBaseURL
	}
	c.defaultCountry = strings.ToLower(pyText(get("fivesim_default_country", fiveSimDefaultCountry)))
	if c.defaultCountry == "" {
		c.defaultCountry = fiveSimDefaultCountry
	}
	c.defaultService = strings.ToLower(pyText(get("fivesim_default_service", fiveSimDefaultService)))
	if c.defaultService == "" {
		c.defaultService = fiveSimDefaultService
	}
	c.operator = strings.ToLower(pyText(get("fivesim_operator", "any")))
	if c.operator == "" {
		c.operator = "any"
	}
	c.maxPrice = pyText(get("fivesim_max_price", ""))
	c.requestTimeout = floatValueDefault(get("fivesim_request_timeout", 15), 15, 0)
	if c.requestTimeout < 0.5 {
		c.requestTimeout = 0.5
	}
	c.pollInterval = floatValueDefault(get("fivesim_poll_interval", 5), 5, 0)
	c.buyMaxAttempts = int(floatValueDefault(get("fivesim_buy_max_attempts", 20), 20, 0))
	if c.buyMaxAttempts < 1 {
		c.buyMaxAttempts = 1
	}
	c.buyRetryInterval = floatValueDefault(get("fivesim_buy_retry_interval", 3), 3, 0)
	c.otpTimeoutSeconds = int(floatValueDefault(get("fivesim_otp_timeout_seconds", 180), 180, 0))
	if c.otpTimeoutSeconds < 1 {
		c.otpTimeoutSeconds = 1
	}
	c.client = newSMSHTTPClient(cfgSMSProxy(config), time.Duration(c.requestTimeout*float64(time.Second)))
	c.logFn = cfgLogFn(config)
	return c
}

func (c *fiveSimClient) ConfigurationError() string {
	if c.apiKey == "" {
		return "5sim API Token 未配置"
	}
	return ""
}

func quotePathPart(value string) string {
	return strings.ReplaceAll(smsPyQuote(value), "/", "%2F")
}

func (c *fiveSimClient) request(path string, params map[string]any, requireAuth bool) (any, error) {
	if requireAuth && c.apiKey == "" {
		return nil, errors.New("5sim API Token 未配置")
	}
	headers := map[string]string{
		"Accept":     "application/json",
		"User-Agent": "freeAgentIdentity/fivesim",
	}
	if requireAuth {
		headers["Authorization"] = "Bearer " + c.apiKey
	}
	query := url.Values{}
	for key, value := range params {
		if paramEmpty(value) {
			continue
		}
		query.Set(key, pyStr(value))
	}
	endpoint := strings.TrimRight(c.baseURL, "/") + "/" + strings.TrimLeft(path, "/")
	raw, err := smsHTTPGet(c.client, endpoint, query, headers)
	raw = strings.TrimSpace(raw)
	if err != nil {
		suffix := ""
		if raw != "" {
			suffix = ": " + raw
		}
		return nil, errors.New(redactPlain(fmt.Sprintf("5sim 请求失败%s: %v", suffix, err), c.apiKey))
	}
	if raw == "" {
		return nil, errors.New("5sim 返回空响应")
	}
	payload, perr := decodeJSONAnyNumber(raw)
	if perr != nil {
		if fiveSimNoPhonesRe.MatchString(raw) {
			return nil, errors.New("5sim 暂无号码 (NO_NUMBERS): " + raw)
		}
		return nil, errors.New("5sim 返回无效 JSON: " + redactPlain(raw, c.apiKey))
	}
	if obj, ok := payload.(map[string]any); ok {
		if errVal, exists := obj["error"]; exists && pyTruthyValue(errVal) {
			return nil, errors.New("5sim 请求失败: " + pyText(errVal))
		}
	}
	return payload, nil
}

func (c *fiveSimClient) GetBalance() (float64, error) {
	payload, err := c.request("/v1/user/profile", nil, true)
	if err != nil {
		return 0, err
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return 0, errors.New(fmt.Sprintf("5sim 余额响应格式无效: %s", pyJSONDumps(payload)))
	}
	value, ok := valueAsFloat(obj["balance"])
	if !ok || obj["balance"] == nil {
		return 0, errors.New(fmt.Sprintf("5sim 余额响应格式无效: %s", pyJSONDumps(payload)))
	}
	return value, nil
}

func (c *fiveSimClient) GetNumber(service, country string, options map[string]any) (SmsActivation, error) {
	service = strings.ToLower(func() string {
		if v := pyText(service); v != "" {
			return v
		}
		return c.defaultService
	}())
	country = strings.ToLower(func() string {
		if v := pyText(country); v != "" {
			return v
		}
		return c.defaultCountry
	}())
	operator := c.operator
	if options != nil {
		if v := pyText(options["operator"]); v != "" {
			operator = strings.ToLower(v)
		}
	}
	if service == "" || country == "" {
		return SmsActivation{}, errors.New("5sim service/country 未配置")
	}
	path := fmt.Sprintf("/v1/user/buy/activation/%s/%s/%s",
		quotePathPart(country), quotePathPart(operator), quotePathPart(service))
	maxPrice := any(c.maxPrice)
	if options != nil {
		if v, ok := options["max_price"]; ok {
			maxPrice = v
		}
	}
	payload, err := c.request(path, map[string]any{"maxPrice": maxPrice}, true)
	if err != nil {
		return SmsActivation{}, err
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return SmsActivation{}, errors.New(fmt.Sprintf("5sim 买号响应格式无效: %s", pyJSONDumps(payload)))
	}
	activationID := pyText(pyOr(obj["id"], obj["activationId"]))
	phone := pyText(pyOr(obj["phone"], obj["phoneNumber"]))
	if activationID == "" || phone == "" {
		return SmsActivation{}, errors.New(fmt.Sprintf("5sim 买号响应缺少 id/phone: %s", pyJSONDumps(payload)))
	}
	if c.logFn != nil {
		c.logFn("5sim 买号成功：activationId=" + activationID)
	}
	return SmsActivation{
		ActivationID: activationID,
		PhoneNumber:  phone,
		Provider:     "fivesim",
		Service:      service,
		Country:      country,
		Raw:          pyJSONDumps(payload),
		Metadata:     obj,
	}, nil
}

func (c *fiveSimClient) GetStatus(activationID string) (SmsStatus, error) {
	activationID = pyText(activationID)
	if activationID == "" {
		return SmsStatus{}, errors.New("5sim activation_id 不能为空")
	}
	payload, err := c.request("/v1/user/check/"+quotePathPart(activationID), nil, true)
	if err != nil {
		return SmsStatus{}, err
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return SmsStatus{}, errors.New(fmt.Sprintf("5sim 查码响应格式无效: %s", pyJSONDumps(payload)))
	}
	raw := pyJSONDumps(payload)
	smsList, _ := obj["sms"].([]any)
	for i := len(smsList) - 1; i >= 0; i-- {
		sms, ok := smsList[i].(map[string]any)
		if !ok {
			continue
		}
		source := pyText(pyOr(sms["code"], sms["text"]))
		if match := findDigitCode(source); match != "" {
			return SmsStatus{Status: "ok", Code: match, Raw: raw, Metadata: obj}, nil
		}
	}
	state := strings.ToUpper(pyText(obj["status"]))
	switch state {
	case "CANCELED", "BANNED", "FINISHED", "TIMEOUT":
		return SmsStatus{Status: "cancelled", Raw: raw, Metadata: obj}, nil
	}
	return SmsStatus{Status: "waiting", Raw: raw, Metadata: obj}, nil
}

func (c *fiveSimClient) SetStatus(activationID string, status string) (string, error) {
	activationID = pyText(activationID)
	value := strings.TrimSpace(status)
	var endpoint string
	switch value {
	case "6":
		endpoint = "finish"
	case "8":
		endpoint = "cancel"
	case "1", "3":
		return "ACKNOWLEDGED", nil
	default:
		return "", errors.New("5sim 不支持状态码: " + status)
	}
	payload, err := c.request("/v1/user/"+endpoint+"/"+quotePathPart(activationID), nil, true)
	if err != nil {
		return "", err
	}
	if s, ok := payload.(string); ok {
		return s, nil
	}
	return pyJSONDumps(payload), nil
}

func (c *fiveSimClient) ListCountryOptions() ([]map[string]any, error) {
	payload, err := c.request("/v1/guest/countries", nil, false)
	if err != nil {
		return nil, err
	}
	options := []map[string]any{}
	switch p := payload.(type) {
	case map[string]any:
		for slug, rawItem := range p {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			value := strings.ToLower(pyText(slug))
			name := pyText(pyOr(item["text_en"], item["name"]))
			if name == "" {
				name = value
			}
			regionCode := ""
			if isoMap, ok := item["iso"].(map[string]any); ok && len(isoMap) > 0 {
				keys := make([]string, 0, len(isoMap))
				for k := range isoMap {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				regionCode = strings.ToUpper(pyText(keys[0]))
			}
			options = append(options, map[string]any{
				"value":          value,
				"label":          fmt.Sprintf("%s (%s)", name, value),
				"english_name":   name,
				"localized_name": "",
				"region_code":    regionCode,
				"dial_code":      "",
			})
		}
	case []any:
		for _, rawItem := range p {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			value := strings.ToLower(pyText(pyOr(item["id"], item["slug"])))
			if value == "" {
				continue
			}
			name := pyText(pyOr(item["text_en"], item["name"]))
			if name == "" {
				name = value
			}
			regionCode := strings.ToUpper(pyText(pyOr(item["iso"], item["country_code"])))
			if len(regionCode) != 2 {
				regionCode = ""
			}
			options = append(options, map[string]any{
				"value":          value,
				"label":          fmt.Sprintf("%s (%s)", name, value),
				"english_name":   name,
				"localized_name": "",
				"region_code":    regionCode,
				"dial_code":      "",
			})
		}
	}
	sort.SliceStable(options, func(i, j int) bool {
		return strings.ToLower(pyStr(options[i]["label"])) < strings.ToLower(pyStr(options[j]["label"]))
	})
	return options, nil
}

func (c *fiveSimClient) ListServiceOptions() ([]map[string]any, error) {
	return []map[string]any{{"value": fiveSimDefaultService, "label": "OpenAI / ChatGPT (openai)"}}, nil
}

var _ = json.Number("")
