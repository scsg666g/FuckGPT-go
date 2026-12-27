package providers

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	smsPoolDefaultBaseURL = "https://api.smspool.net"
	smsPoolDefaultService = "671"
)

func init() {
	RegisterSMSFactory("smspool", func(config map[string]any) (SMSProvider, error) {
		return newSMSPoolClient(config), nil
	})
}

type smsPoolClient struct {
	apiKey         string
	baseURL        string
	defaultCountry string
	defaultService string
	maxPrice       string
	pricingOption  string
	requestTimeout float64
	pollInterval   float64

	buyMaxAttempts    int
	buyRetryInterval  float64
	otpTimeoutSeconds int

	client *http.Client
	logFn  func(string)
}

func newSMSPoolClient(config map[string]any) *smsPoolClient {
	get := func(key string, def any) any { return configValue(config, key, def) }
	c := &smsPoolClient{}
	c.apiKey = pyText(get("smspool_api_key", ""))
	c.baseURL = strings.TrimRight(pyText(get("smspool_base_url", smsPoolDefaultBaseURL)), "/")
	if c.baseURL == "" {
		c.baseURL = smsPoolDefaultBaseURL
	}
	c.defaultCountry = pyText(get("smspool_default_country", "9"))
	c.defaultService = pyText(get("smspool_default_service", smsPoolDefaultService))
	if c.defaultService == "" {
		c.defaultService = smsPoolDefaultService
	}
	c.maxPrice = pyText(get("smspool_max_price", ""))
	c.pricingOption = pyText(get("smspool_pricing_option", "0"))
	if c.pricingOption == "" {
		c.pricingOption = "0"
	}
	c.requestTimeout = floatValueDefault(get("smspool_request_timeout", 15), 15, 0)
	if c.requestTimeout < 0.5 {
		c.requestTimeout = 0.5
	}
	c.pollInterval = floatValueDefault(get("smspool_poll_interval", 5), 5, 0)
	c.buyMaxAttempts = int(floatValueDefault(get("smspool_buy_max_attempts", 20), 20, 0))
	if c.buyMaxAttempts < 1 {
		c.buyMaxAttempts = 1
	}
	c.buyRetryInterval = floatValueDefault(get("smspool_buy_retry_interval", 3), 3, 0)
	c.otpTimeoutSeconds = int(floatValueDefault(get("smspool_otp_timeout_seconds", 120), 120, 0))
	if c.otpTimeoutSeconds < 1 {
		c.otpTimeoutSeconds = 1
	}
	c.client = newSMSHTTPClient(cfgSMSProxy(config), time.Duration(c.requestTimeout*float64(time.Second)))
	c.logFn = cfgLogFn(config)
	return c
}

func (c *smsPoolClient) ConfigurationError() string {
	if c.apiKey == "" {
		return "SMSPool API Key 未配置"
	}
	return ""
}

func (c *smsPoolClient) request(path string, params map[string]string, requireKey bool) (any, error) {
	if requireKey && c.apiKey == "" {
		return nil, errors.New("SMSPool API Key 未配置")
	}
	query := url.Values{}
	for k, v := range params {
		query.Set(k, v)
	}
	if requireKey {
		if _, exists := params["key"]; !exists {
			query.Set("key", c.apiKey)
		}
	}
	endpoint := strings.TrimRight(c.baseURL, "/") + "/" + strings.TrimLeft(path, "/")
	raw, err := smsHTTPGet(c.client, endpoint, query, map[string]string{
		"Accept":     "application/json",
		"User-Agent": "freeAgentIdentity/smspool",
	})
	if err != nil {
		return nil, errors.New(redactSMSPool(fmt.Sprintf("SMSPool 请求失败: %v", err), c.apiKey))
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("SMSPool 返回空响应")
	}
	payload, perr := decodeJSONAnyNumber(raw)
	if perr != nil {
		return nil, errors.New("SMSPool 返回无效 JSON: " + redactSMSPool(raw, c.apiKey))
	}
	if obj, ok := payload.(map[string]any); ok {
		success := "1"
		if v, exists := obj["success"]; exists && v != nil {
			success = strings.ToLower(pyStr(v))
		}
		if success == "0" || success == "false" {
			message := pyText(pyOr(obj["message"], obj["error"], obj["status"]))
			if message == "" {
				message = "unknown"
			}
			return nil, errors.New("SMSPool 请求失败: " + message)
		}
	}
	return payload, nil
}

func (c *smsPoolClient) GetBalance() (float64, error) {
	payload, err := c.request("/request/balance", nil, true)
	if err != nil {
		return 0, err
	}
	var raw any = payload
	if obj, ok := payload.(map[string]any); ok {
		raw = obj["balance"]
	}
	value, ok := valueAsFloat(raw)
	if !ok || raw == nil {
		return 0, errors.New(fmt.Sprintf("SMSPool 余额响应格式无效: %s", pyJSONDumps(payload)))
	}
	return value, nil
}

func optionStr(options map[string]any, key string, fallback string) string {
	if options != nil {
		if v, ok := options[key]; ok {
			return pyStr(v)
		}
	}
	return fallback
}

func (c *smsPoolClient) GetNumber(service, country string, options map[string]any) (SmsActivation, error) {
	service = pyText(service)
	if service == "" {
		service = c.defaultService
	}
	country = pyText(country)
	if country == "" {
		country = c.defaultCountry
	}
	if service == "" || country == "" {
		return SmsActivation{}, errors.New("SMSPool service/country 未配置")
	}
	params := map[string]string{
		"country":        country,
		"service":        service,
		"max_price":      optionStr(options, "max_price", c.maxPrice),
		"pricing_option": optionStr(options, "pricing_option", c.pricingOption),
	}
	payload, err := c.request("/purchase/sms", params, true)
	if err != nil {
		return SmsActivation{}, err
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return SmsActivation{}, errors.New(fmt.Sprintf("SMSPool 买号响应格式无效: %s", pyJSONDumps(payload)))
	}
	activationID := pyText(pyOr(obj["orderid"], obj["order_id"], obj["id"]))
	phone := pyText(pyOr(obj["phonenumber"], obj["phone"], obj["number"]))
	if activationID == "" || phone == "" {
		return SmsActivation{}, errors.New(fmt.Sprintf("SMSPool 买号响应缺少 orderid/phonenumber: %s", pyJSONDumps(payload)))
	}
	if c.logFn != nil {
		c.logFn("SMSPool 买号成功：orderId=" + activationID)
	}
	return SmsActivation{
		ActivationID: activationID,
		PhoneNumber:  phone,
		Provider:     "smspool",
		Service:      service,
		Country:      country,
		Raw:          pyJSONDumps(payload),
		Metadata:     obj,
	}, nil
}

func (c *smsPoolClient) GetStatus(activationID string) (SmsStatus, error) {
	activationID = pyText(activationID)
	if activationID == "" {
		return SmsStatus{}, errors.New("SMSPool orderid 不能为空")
	}
	payload, err := c.request("/sms/check", map[string]string{"orderid": activationID}, true)
	if err != nil {
		return SmsStatus{}, err
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return SmsStatus{}, errors.New(fmt.Sprintf("SMSPool 查码响应格式无效: %s", pyJSONDumps(payload)))
	}
	code := pyText(pyOr(obj["sms"], obj["code"], obj["otp"]))
	raw := pyJSONDumps(payload)
	if code != "" {
		lower := strings.ToLower(code)
		if lower != "null" && lower != "none" && lower != "pending" {
			parsed := findDigitCode(code)
			if parsed == "" {
				parsed = code
			}
			return SmsStatus{Status: "ok", Code: parsed, Raw: raw, Metadata: obj}, nil
		}
	}
	state := strings.ToLower(pyText(pyOr(obj["status"], obj["message"])))
	for _, word := range []string{"cancel", "refund", "expired"} {
		if strings.Contains(state, word) {
			return SmsStatus{Status: "cancelled", Raw: raw, Metadata: obj}, nil
		}
	}
	return SmsStatus{Status: "waiting", Raw: raw, Metadata: obj}, nil
}

func (c *smsPoolClient) SetStatus(activationID string, status string) (string, error) {
	value := strings.TrimSpace(status)
	if value == "8" {
		payload, err := c.request("/sms/cancel", map[string]string{"orderid": pyText(activationID)}, true)
		if err != nil {
			return "", err
		}
		if s, ok := payload.(string); ok {
			return s, nil
		}
		return pyJSONDumps(payload), nil
	}
	if value == "1" || value == "3" || value == "6" {
		return "ACKNOWLEDGED", nil
	}
	return "", errors.New("SMSPool 不支持状态码: " + status)
}

func (c *smsPoolClient) ListCountryOptions() ([]map[string]any, error) {
	payload, err := c.request("/country/retrieve_all", nil, false)
	if err != nil {
		return nil, err
	}
	var items []any
	switch p := payload.(type) {
	case []any:
		items = p
	case map[string]any:
		if data, ok := p["data"].([]any); ok {
			items = data
		}
	}
	options := []map[string]any{}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		value := pyText(pyOr(item["ID"], item["id"]))
		if value == "" {
			continue
		}
		name := pyText(item["name"])
		if name == "" {
			name = value
		}
		short := strings.ToUpper(pyText(pyOr(item["short_name"], item["cc"])))
		dialCode := pyText(item["cc"])
		if dialCode != "" && !strings.HasPrefix(dialCode, "+") {
			dialCode = "+" + dialCode
		}
		shortOrValue := short
		if shortOrValue == "" {
			shortOrValue = value
		}
		region := ""
		if len(short) == 2 {
			region = short
		}
		options = append(options, map[string]any{
			"value":          value,
			"label":          fmt.Sprintf("%s (%s)", name, shortOrValue),
			"english_name":   name,
			"localized_name": "",
			"region_code":    region,
			"dial_code":      dialCode,
		})
	}
	sort.SliceStable(options, func(i, j int) bool {
		return strings.ToLower(pyStr(options[i]["label"])) < strings.ToLower(pyStr(options[j]["label"]))
	})
	return options, nil
}

func (c *smsPoolClient) ListServiceOptions() ([]map[string]any, error) {
	payload, err := c.request("/service/retrieve_all", nil, false)
	if err != nil {
		return nil, err
	}
	var items []any
	switch p := payload.(type) {
	case []any:
		items = p
	case map[string]any:
		if data, ok := p["data"].([]any); ok {
			items = data
		}
	}
	options := []map[string]any{}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		value := pyText(pyOr(item["ID"], item["id"]))
		if value == "" {
			continue
		}
		name := pyText(item["name"])
		if name == "" {
			name = value
		}
		options = append(options, map[string]any{
			"value": value,
			"label": fmt.Sprintf("%s (%s)", name, value),
		})
	}
	sort.SliceStable(options, func(i, j int) bool {
		return strings.ToLower(pyStr(options[i]["label"])) < strings.ToLower(pyStr(options[j]["label"]))
	})
	return options, nil
}
