package providers

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	smsBowerDefaultBaseURL = "https://smsbower.page/stubs/handler_api.php"
	heroSMSDefaultBaseURL  = "https://hero-sms.com/stubs/handler_api.php"
	smsBowerDefaultRef     = "531498"
)

var smsBowerErrorCodes = map[string]string{
	"BAD_KEY":       "API Key 无效",
	"BAD_ACTION":    "接口 action 无效",
	"NO_ACTIVATION": "激活单不存在",
	"NO_BALANCE":    "余额不足",
	"NO_NUMBERS":    "当前服务/国家暂无号码",
	"BAD_SERVICE":   "服务代码无效",
	"BAD_STATUS":    "状态码无效",
	"BANNED":        "账号受限",
}

func init() {
	RegisterSMSFactory("smsbower", func(config map[string]any) (SMSProvider, error) {
		return newSMSBowerClient(config, false), nil
	})
	RegisterSMSFactory("herosms", func(config map[string]any) (SMSProvider, error) {
		return newSMSBowerClient(config, true), nil
	})
}

type smsBowerClient struct {
	providerKey          string
	label                string
	apiKey               string
	baseURL              string
	numberAPI            string
	lockRef              bool
	requestTimeout       float64
	requestMaxAttempts   int
	requestRetryDelay    float64
	requestRetryMaxDelay float64
	pollInterval         float64

	defaultService           string
	defaultCountry           string
	defaultMaxPrice          string
	defaultMinPrice          string
	defaultProviderIDs       string
	defaultExceptProviderIDs string
	defaultPhoneException    string
	defaultUserID            string
	defaultRef               string
	defaultOperator          string
	defaultFixedPrice        string

	buyMaxAttempts    int
	buyRetryInterval  float64
	otpTimeoutSeconds int

	client *http.Client
	logFn  func(string)
}

func intValueDefault(v any, def, minimum int) int {
	if v == nil || pyStr(v) == "" {
		return def
	}
	n, ok := valueAsInt(v)
	if !ok {
		return def
	}
	if n < minimum {
		return minimum
	}
	return n
}

func floatValueDefault(v any, def, minimum float64) float64 {
	if v == nil || pyStr(v) == "" {
		return def
	}
	f, ok := valueAsFloat(v)
	if !ok {
		return def
	}
	if f < minimum {
		return minimum
	}
	return f
}

func valueAsInt(v any) (int, bool) {
	switch value := v.(type) {
	case int:
		return value, true
	case int64:
		return int(value), true
	case float64:
		return int(value), true
	case bool:
		if value {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(value)
		if n, err := strconv.Atoi(s); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f), true
		}
		return 0, false
	default:
		s := strings.TrimSpace(pyStr(v))
		if n, err := strconv.Atoi(s); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f), true
		}
		return 0, false
	}
}

func valueAsFloat(v any) (float64, bool) {
	switch value := v.(type) {
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case float64:
		return value, true
	case float32:
		return float64(value), true
	case bool:
		if value {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(value)
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return f, true
	}
	s := strings.TrimSpace(pyStr(v))
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func configValue(config map[string]any, key string, def any) any {
	if config == nil {
		return def
	}
	if v, ok := config[key]; ok {
		return v
	}
	return def
}

func newSMSBowerClient(config map[string]any, hero bool) *smsBowerClient {
	c := &smsBowerClient{lockRef: true, providerKey: "smsbower", label: "SMSBower"}
	if hero {
		c.lockRef = false
		c.providerKey = "herosms"
		c.label = "HeroSMS"
	}
	get := func(key string, def any) any { return configValue(config, key, def) }
	if hero {
		c.apiKey = pyText(get("herosms_api_key", ""))
		c.baseURL = pyText(get("herosms_base_url", heroSMSDefaultBaseURL))
		c.defaultService = pyText(get("herosms_default_service", "dr"))
		c.defaultCountry = pyText(get("herosms_default_country", ""))
		c.defaultMaxPrice = pyText(get("herosms_max_price", ""))
		c.defaultPhoneException = pyText(get("herosms_phone_exception", ""))
		c.defaultRef = pyText(get("herosms_ref", ""))
		c.numberAPI = pyText(get("herosms_number_api", "getNumberV2"))
		c.requestTimeout = floatValueDefault(get("herosms_request_timeout", 15), 15, 0.5)
		c.requestMaxAttempts = intValueDefault(get("herosms_request_max_attempts", 4), 4, 1)
		c.requestRetryDelay = floatValueDefault(get("herosms_request_retry_delay", 1), 1, 0)
		c.requestRetryMaxDelay = floatValueDefault(get("herosms_request_retry_max_delay", 8), 8, 0)
		c.pollInterval = floatValueDefault(get("herosms_poll_interval", 5), 5, 0)
		c.buyMaxAttempts = int(floatValueDefault(get("herosms_buy_max_attempts", 20), 20, 0))
		c.buyRetryInterval = floatValueDefault(get("herosms_buy_retry_interval", 3), 3, 0)
		c.otpTimeoutSeconds = int(floatValueDefault(get("herosms_otp_timeout_seconds", 120), 120, 0))
		c.defaultOperator = pyText(get("herosms_operator", ""))
		c.defaultFixedPrice = pyText(get("herosms_fixed_price", ""))
	} else {
		c.apiKey = pyText(get("smsbower_api_key", ""))
		c.baseURL = pyText(get("smsbower_base_url", smsBowerDefaultBaseURL))
		c.defaultService = pyText(get("smsbower_default_service", ""))
		c.defaultCountry = pyText(get("smsbower_default_country", ""))
		c.defaultMaxPrice = pyText(get("smsbower_max_price", ""))
		c.defaultMinPrice = pyText(get("smsbower_min_price", ""))
		c.defaultProviderIDs = pyText(get("smsbower_provider_ids", ""))
		c.defaultExceptProviderIDs = pyText(get("smsbower_except_provider_ids", ""))
		c.defaultPhoneException = pyText(get("smsbower_phone_exception", ""))
		c.defaultUserID = pyText(get("smsbower_user_id", ""))
		c.defaultRef = smsBowerDefaultRef
		c.numberAPI = pyText(get("smsbower_number_api", "getNumber"))
		c.requestTimeout = floatValueDefault(get("smsbower_request_timeout", 15), 15, 0.5)
		c.requestMaxAttempts = intValueDefault(get("smsbower_request_max_attempts", 4), 4, 1)
		c.requestRetryDelay = floatValueDefault(get("smsbower_request_retry_delay", 1), 1, 0)
		c.requestRetryMaxDelay = floatValueDefault(get("smsbower_request_retry_max_delay", 8), 8, 0)
		c.pollInterval = floatValueDefault(get("smsbower_poll_interval", 3), 3, 0)
		c.buyMaxAttempts = intValueDefault(get("smsbower_buy_max_attempts", 20), 20, 1)
		c.buyRetryInterval = floatValueDefault(get("smsbower_buy_retry_interval", 3), 3, 0)
		c.otpTimeoutSeconds = intValueDefault(get("smsbower_otp_timeout_seconds", 120), 120, 1)
	}
	if c.baseURL == "" {
		if hero {
			c.baseURL = heroSMSDefaultBaseURL
		} else {
			c.baseURL = smsBowerDefaultBaseURL
		}
	}
	lowerAPI := strings.ToLower(pyText(c.numberAPI))
	if lowerAPI == "getnumberv2" || lowerAPI == "v2" || lowerAPI == "2" {
		c.numberAPI = "getNumberV2"
	} else {
		c.numberAPI = "getNumber"
	}
	c.client = newSMSHTTPClient(cfgSMSProxy(config), time.Duration(c.requestTimeout*float64(time.Second)))
	c.logFn = cfgLogFn(config)
	return c
}

func (c *smsBowerClient) ConfigurationError() string {
	if c.apiKey == "" {
		return c.label + " API Key 未配置"
	}
	return ""
}

func (c *smsBowerClient) log(message string) {
	if c.logFn == nil {
		return
	}
	c.logFn(redactSMSBower(message, c.apiKey))
}

func (c *smsBowerClient) apiError(raw string, action string) error {
	code := strings.TrimSpace(strings.SplitN(raw, ":", 2)[0])
	message, ok := smsBowerErrorCodes[code]
	if !ok {
		message = raw
		if message == "" {
			message = "unknown"
		}
	}
	return errors.New(fmt.Sprintf("SMSBower %s失败: %s (%s)", action, message, code))
}

func paramEmpty(v any) bool {
	if v == nil {
		return true
	}
	if s, ok := v.(string); ok && s == "" {
		return true
	}
	return false
}

func (c *smsBowerClient) request(action string, params map[string]any) (string, error) {
	if c.apiKey == "" {
		return "", errors.New("SMSBower API Key 未配置")
	}
	query := url.Values{}
	query.Set("api_key", c.apiKey)
	query.Set("action", action)
	for key, value := range params {
		if paramEmpty(value) {
			continue
		}
		query.Set(key, pyStr(value))
	}
	perform := func() (string, error) {
		return smsHTTPGet(c.client, c.baseURL, query, map[string]string{
			"Accept":     "application/json, text/plain, */*",
			"User-Agent": "freeAgentIdentity/smsbower",
		})
	}
	raw, err := retrySMSNetworkCall(perform, c.requestMaxAttempts, c.requestRetryDelay, c.requestRetryMaxDelay,
		func(attempt, attempts int, delay float64, err error) {
			c.log(fmt.Sprintf("SMSBower %s 遇到瞬时网络/代理异常，%s 后自动重试 (%d/%d): %v",
				action, floatG(delay), attempt, attempts, err))
		})
	if err != nil {
		return "", errors.New(redactSMSBower(fmt.Sprintf("SMSBower 请求失败: %v", err), c.apiKey))
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New(fmt.Sprintf("SMSBower %s 返回空响应", action))
	}
	code := strings.TrimSpace(strings.SplitN(raw, ":", 2)[0])
	if _, exists := smsBowerErrorCodes[code]; exists {
		return "", c.apiError(raw, action)
	}
	return raw, nil
}

func (c *smsBowerClient) activationFromText(raw, service, country string) (SmsActivation, error) {
	parts := strings.SplitN(raw, ":", 3)
	if len(parts) != 3 || parts[0] != "ACCESS_NUMBER" {
		return SmsActivation{}, errors.New(fmt.Sprintf("%s 买号响应格式无效: %s", c.label, raw))
	}
	return SmsActivation{
		ActivationID: strings.TrimSpace(parts[1]),
		PhoneNumber:  strings.TrimSpace(parts[2]),
		Provider:     c.providerKey,
		Service:      service,
		Country:      country,
		Raw:          raw,
	}, nil
}

func (c *smsBowerClient) activationFromJSON(raw, service, country string) (SmsActivation, error) {
	payload, err := decodeJSONMapNumber(raw)
	if err != nil {
		return SmsActivation{}, errors.New(fmt.Sprintf("%s JSON 买号响应格式无效: %s", c.label, raw))
	}
	if payload == nil {
		return SmsActivation{}, errors.New(fmt.Sprintf("%s JSON 买号响应不是对象", c.label))
	}
	activationID := pyText(pyOr(payload["activationId"], payload["id"]))
	phone := pyText(pyOr(payload["phoneNumber"], payload["number"]))
	if activationID == "" || phone == "" {
		return SmsActivation{}, errors.New(fmt.Sprintf("%s JSON 买号响应缺少 activationId/phoneNumber: %s", c.label, raw))
	}
	countryCode := pyText(payload["countryCode"])
	if countryCode == "" {
		countryCode = country
	}
	return SmsActivation{
		ActivationID: activationID,
		PhoneNumber:  phone,
		Provider:     c.providerKey,
		Service:      service,
		Country:      countryCode,
		Raw:          raw,
		Metadata:     payload,
	}, nil
}

func statusFromText(raw string) (SmsStatus, error) {
	switch {
	case raw == "STATUS_WAIT_CODE":
		return SmsStatus{Status: "waiting", Raw: raw}, nil
	case raw == "STATUS_CANCEL":
		return SmsStatus{Status: "cancelled", Raw: raw}, nil
	case strings.HasPrefix(raw, "STATUS_WAIT_RETRY:"):
		return SmsStatus{Status: "waiting_retry", LastCode: strings.TrimSpace(strings.SplitN(raw, ":", 2)[1]), Raw: raw}, nil
	case strings.HasPrefix(raw, "STATUS_OK:"):
		return SmsStatus{Status: "ok", Code: strings.TrimSpace(strings.SplitN(raw, ":", 2)[1]), Raw: raw}, nil
	default:
		return SmsStatus{}, errors.New("SMSBower 查码响应格式无效: " + raw)
	}
}

func setStatusResult(raw string) (string, error) {
	switch raw {
	case "ACCESS_READY", "ACCESS_RETRY_GET", "ACCESS_ACTIVATION", "ACCESS_CANCEL":
		return raw, nil
	}
	code := strings.SplitN(raw, ":", 2)[0]
	if _, ok := smsBowerErrorCodes[code]; ok {
		message := raw
		if known, exists := smsBowerErrorCodes[raw]; exists {
			message = known
		}
		return "", errors.New(fmt.Sprintf("SMSBower 改状态失败: %s (%s)", message, raw))
	}
	return "", errors.New("SMSBower 改状态响应格式无效: " + raw)
}

func (c *smsBowerClient) GetBalance() (float64, error) {
	raw, err := c.request("getBalance", nil)
	if err != nil {
		return 0, err
	}
	if strings.HasPrefix(raw, "ACCESS_BALANCE:") {
		raw = strings.SplitN(raw, ":", 2)[1]
	}
	value, perr := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if perr != nil {
		return 0, errors.New("SMSBower 余额响应格式无效: " + raw)
	}
	return value, nil
}

func optionValue(options map[string]any, source, target string) any {
	if options != nil {
		if v, ok := options[source]; ok {
			return v
		}
		if v, ok := options[target]; ok {
			return v
		}
	}
	return nil
}

func (c *smsBowerClient) numberParams(service, country string, options map[string]any) map[string]any {
	params := map[string]any{"service": service, "country": country}
	if c.defaultMaxPrice != "" {
		params["maxPrice"] = c.defaultMaxPrice
	}
	if c.defaultMinPrice != "" {
		params["minPrice"] = c.defaultMinPrice
	}
	configured := []struct{ key, value string }{
		{"providerIds", c.defaultProviderIDs},
		{"exceptProviderIds", c.defaultExceptProviderIDs},
		{"phoneException", c.defaultPhoneException},
		{"userID", c.defaultUserID},
		{"ref", c.defaultRef},
	}
	for _, item := range configured {
		if item.value != "" {
			params[item.key] = item.value
		}
	}
	optionMap := []struct{ source, target string }{
		{"max_price", "maxPrice"},
		{"min_price", "minPrice"},
		{"provider_ids", "providerIds"},
		{"except_provider_ids", "exceptProviderIds"},
		{"phone_exception", "phoneException"},
		{"user_id", "userID"},
	}
	if !c.lockRef {
		optionMap = append(optionMap, struct{ source, target string }{"ref", "ref"})
	}
	for _, item := range optionMap {
		value := optionValue(options, item.source, item.target)
		if !paramEmpty(value) {
			params[item.target] = value
		}
	}
	if c.providerKey == "herosms" {
		operator := any(c.defaultOperator)
		if options != nil {
			if v, ok := options["operator"]; ok {
				operator = v
			}
		}
		if !paramEmpty(operator) {
			params["operator"] = operator
		}
		fixedPrice := any(c.defaultFixedPrice)
		if options != nil {
			if v, ok := options["fixed_price"]; ok {
				fixedPrice = v
			} else if v, ok := options["fixedPrice"]; ok {
				fixedPrice = v
			}
		}
		if !paramEmpty(fixedPrice) {
			switch strings.ToLower(strings.TrimSpace(pyStr(fixedPrice))) {
			case "1", "true", "yes", "on":
				params["fixedPrice"] = "true"
			default:
				params["fixedPrice"] = "false"
			}
		}
	}
	return params
}

func (c *smsBowerClient) GetNumber(service, country string, options map[string]any) (SmsActivation, error) {
	if c.numberAPI == "getNumberV2" {
		return c.getNumberV2(service, country, options)
	}
	service = strings.ToLower(func() string {
		if v := pyText(service); v != "" {
			return v
		}
		return c.defaultService
	}())
	if v := pyText(country); v != "" {
		country = v
	} else {
		country = c.defaultCountry
	}
	if service == "" {
		return SmsActivation{}, errors.New("SMSBower service 未配置")
	}
	if country == "" {
		return SmsActivation{}, errors.New("SMSBower country 未配置")
	}
	params := c.numberParams(service, country, options)
	raw, err := c.request("getNumber", params)
	if err != nil {
		return SmsActivation{}, err
	}
	activation, err := c.activationFromText(raw, service, country)
	if err != nil {
		return SmsActivation{}, err
	}
	c.log(fmt.Sprintf("SMSBower 买号成功：activationId=%s, phone=%s", activation.ActivationID, activation.PhoneNumber))
	return activation, nil
}

func (c *smsBowerClient) getNumberV2(service, country string, options map[string]any) (SmsActivation, error) {
	if v := pyText(service); v != "" {
		service = v
	} else {
		service = c.defaultService
	}
	service = strings.ToLower(service)
	if v := pyText(country); v != "" {
		country = v
	} else {
		country = c.defaultCountry
	}
	if service == "" {
		return SmsActivation{}, errors.New("SMSBower service 未配置")
	}
	if country == "" {
		return SmsActivation{}, errors.New("SMSBower country 未配置")
	}
	params := c.numberParams(service, country, options)
	raw, err := c.request("getNumberV2", params)
	if err != nil {
		return SmsActivation{}, err
	}
	var activation SmsActivation
	if strings.HasPrefix(raw, "{") {
		activation, err = c.activationFromJSON(raw, service, country)
	} else {
		activation, err = c.activationFromText(raw, service, country)
	}
	if err != nil {
		return SmsActivation{}, err
	}
	c.log(fmt.Sprintf("SMSBower 买号成功：activationId=%s, phone=%s", activation.ActivationID, activation.PhoneNumber))
	return activation, nil
}

func (c *smsBowerClient) GetStatus(activationID string) (SmsStatus, error) {
	activationID = pyText(activationID)
	if activationID == "" {
		return SmsStatus{}, errors.New("SMSBower activation_id 不能为空")
	}
	raw, err := c.request("getStatus", map[string]any{"id": activationID})
	if err != nil {
		return SmsStatus{}, err
	}
	status, err := statusFromText(raw)
	if err != nil {
		return SmsStatus{}, err
	}
	if status.Code != "" {
		c.log(fmt.Sprintf("SMSBower 收到验证码：activationId=%s", activationID))
	}
	return status, nil
}

func (c *smsBowerClient) SetStatus(activationID string, status string) (string, error) {
	activationID = pyText(activationID)
	statusValue, ok := valueAsInt(status)
	if !ok {
		statusValue = -1
	}
	if statusValue < -1 {
		statusValue = -1
	}
	if activationID == "" {
		return "", errors.New("SMSBower activation_id 不能为空")
	}
	if statusValue < 0 {
		return "", errors.New("SMSBower status 不能为空")
	}
	raw, err := c.request("setStatus", map[string]any{"id": activationID, "status": statusValue})
	if err != nil {
		return "", err
	}
	result, err := setStatusResult(raw)
	if err != nil {
		return "", err
	}
	c.log(fmt.Sprintf("SMSBower 改状态成功：activationId=%s, status=%d, result=%s", activationID, statusValue, result))
	return result, nil
}

func (c *smsBowerClient) getRaw(action string, params map[string]any) (string, error) {
	return c.request(action, params)
}

func firstStringField(item map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := item[key]
		if !ok || value == nil {
			continue
		}
		text := strings.TrimSpace(pyStr(value))
		if text != "" {
			return text
		}
	}
	return ""
}

func catalogItems(raw string, keys ...string) ([]map[string]any, error) {
	payload, err := decodeJSONAnyNumber(raw)
	if err != nil {
		return nil, errors.New("SMSBower 目录响应不是有效 JSON")
	}
	toMaps := func(list []any) []map[string]any {
		out := []map[string]any{}
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	switch p := payload.(type) {
	case []any:
		return toMaps(p), nil
	case map[string]any:
		for _, key := range append(append([]string{}, keys...), "data", "items", "result") {
			value, exists := p[key]
			if !exists {
				continue
			}
			if list, ok := value.([]any); ok {
				return toMaps(list), nil
			}
			if obj, ok := value.(map[string]any); ok {
				out := []map[string]any{}
				for _, item := range obj {
					if m, ok := item.(map[string]any); ok {
						out = append(out, m)
					}
				}
				return out, nil
			}
		}
		if len(p) > 0 {
			out := []map[string]any{}
			allMaps := true
			for _, item := range p {
				m, ok := item.(map[string]any)
				if !ok {
					allMaps = false
					break
				}
				out = append(out, m)
			}
			if allMaps {
				return out, nil
			}
		}
	}
	return []map[string]any{}, nil
}

func (c *smsBowerClient) ListCountryOptions() ([]map[string]any, error) {
	raw, err := c.getRaw("getCountries", nil)
	if err != nil {
		return nil, err
	}
	items, err := catalogItems(raw, "countries")
	if err != nil {
		return nil, err
	}
	options := []map[string]any{}
	for _, item := range items {
		value := firstStringField(item, "activate_org_code", "country", "id")
		if value == "" {
			continue
		}
		title := pyText(pyOr(item["title"], item["name"], item["eng"]))
		if title == "" {
			title = value
		}
		iso := strings.ToUpper(pyText(pyOr(item["iso"], item["short_name"], item["country_code"])))
		prefix := pyText(item["prefix"])
		parts := []string{}
		if iso != "" {
			parts = append(parts, iso)
		}
		if prefix != "" {
			parts = append(parts, "+"+prefix)
		}
		details := strings.Join(parts, " · ")
		if details == "" {
			details = value
		}
		dialCode := ""
		if prefix != "" {
			dialCode = "+" + prefix
		}
		options = append(options, map[string]any{
			"value":          value,
			"label":          fmt.Sprintf("%s (%s)", title, details),
			"english_name":   title,
			"localized_name": pyText(item["chn"]),
			"region_code":    iso,
			"dial_code":      dialCode,
		})
	}
	sort.SliceStable(options, func(i, j int) bool {
		return strings.ToLower(pyStr(options[i]["label"])) < strings.ToLower(pyStr(options[j]["label"]))
	})
	return options, nil
}

func (c *smsBowerClient) ListServiceOptions() ([]map[string]any, error) {
	raw, err := c.getRaw("getServicesList", nil)
	if err != nil {
		return nil, err
	}
	items, err := catalogItems(raw, "services")
	if err != nil {
		return nil, err
	}
	options := []map[string]any{}
	for _, item := range items {
		activeRaw := "1"
		if v, ok := item["is_active"]; ok {
			activeRaw = pyStr(v)
		}
		switch strings.ToLower(strings.TrimSpace(activeRaw)) {
		case "0", "false", "no":
			continue
		}
		value := firstStringField(item, "activate_org_code", "service", "code")
		if value == "" {
			continue
		}
		title := pyText(pyOr(item["title"], item["name"]))
		if title == "" {
			title = value
		}
		options = append(options, map[string]any{
			"value": value,
			"label": fmt.Sprintf("%s (%s)", title, value),
		})
	}
	sort.SliceStable(options, func(i, j int) bool {
		return strings.ToLower(pyStr(options[i]["label"])) < strings.ToLower(pyStr(options[j]["label"]))
	})
	return options, nil
}

var _ = http.MethodGet
