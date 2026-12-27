package kakaopipe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CustomerApiProblem mirrors features.kakao_pipeline.client.CustomerApiProblem.
type CustomerApiProblem struct {
	StatusCode int
	Code       string
	Message    string
	Details    any
}

func (e *CustomerApiProblem) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

// AsCustomerApiProblem extracts a *CustomerApiProblem from err.
func AsCustomerApiProblem(err error) (*CustomerApiProblem, bool) {
	var problem *CustomerApiProblem
	if errors.As(err, &problem) && problem != nil {
		return problem, true
	}
	return nil, false
}

// NormalizeBaseURL mirrors client.normalize_base_url.
func NormalizeBaseURL(value string) (string, error) {
	text := strings.TrimRight(strings.TrimSpace(value), "/")
	parsed, err := url.Parse(text)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("接口地址必须是有效的 HTTP/HTTPS URL")
	}
	return text, nil
}

func resolveRelativeURL(baseURL, path string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	baseRef := *base
	if !strings.HasSuffix(baseRef.Path, "/") {
		baseRef.Path = baseRef.Path + "/"
	}
	baseRef.RawPath = ""
	ref, err := url.Parse(strings.TrimLeft(path, "/"))
	if err != nil {
		return "", err
	}
	return baseRef.ResolveReference(ref).String(), nil
}

func defaultPort(scheme string) int {
	if strings.EqualFold(scheme, "https") {
		return 443
	}
	return 80
}

func originParts(u *url.URL) (string, string, int) {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := defaultPort(scheme)
	if raw := u.Port(); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			port = n
		}
	}
	return scheme, host, port
}

func sameOrigin(baseURL, target string) bool {
	base, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	resolved, err := url.Parse(target)
	if err != nil {
		return false
	}
	bs, bh, bp := originParts(base)
	rs, rh, rp := originParts(resolved)
	return bs == rs && bh == rh && bp == rp
}

// quoteSegment mirrors Python urllib.parse.quote(value, safe="").
func quoteSegment(value string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0F])
	}
	return b.String()
}

func newVendorHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &http.Client{
		Timeout:   35 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func readResponseBody(resp *http.Response) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	return data
}

func decodeJSONMap(data []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return nil, false
	}
	obj, ok := parsed.(map[string]any)
	return obj, ok
}

func encodeJSONBody(body any) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func truncateRunes(value string, limit int) string {
	if limit < 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// CustomerAPIClient mirrors client.CustomerApiClient.
type CustomerAPIClient struct {
	BaseURL string
	CDKKey  string
	HTTP    *http.Client
}

// NewCustomerAPIClient constructs the compatible customer API client.
func NewCustomerAPIClient(baseURL, cdkKey string) (*CustomerAPIClient, error) {
	normalized, err := NormalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(cdkKey)
	if key == "" {
		return nil, errors.New("X-CDK-Key 未配置")
	}
	return &CustomerAPIClient{BaseURL: normalized, CDKKey: key, HTTP: newVendorHTTPClient()}, nil
}

func (c *CustomerAPIClient) urlFor(path string) (string, error) {
	target, err := resolveRelativeURL(c.BaseURL, path)
	if err != nil {
		return "", err
	}
	if !sameOrigin(c.BaseURL, target) {
		return "", errors.New("订单 pollUrl 必须与已配置接口地址同源")
	}
	return target, nil
}

func (c *CustomerAPIClient) problemFromResponse(status int, body []byte) *CustomerApiProblem {
	payload, _ := decodeJSONMap(body)
	errorObj := map[string]any{}
	if payload != nil {
		if m, ok := payload["error"].(map[string]any); ok {
			errorObj = m
		}
	}
	code := ""
	if payload != nil {
		code = coreStr(errorObj["code"])
		if code == "" {
			code = coreStr(payload["code"])
		}
	}
	if code == "" {
		code = fmt.Sprintf("http_%d", status)
	}
	message := ""
	if payload != nil {
		message = coreStr(errorObj["message"])
		if message == "" {
			message = coreStr(payload["message"])
		}
	}
	if message == "" {
		message = string(body)
	}
	if message == "" {
		message = fmt.Sprintf("HTTP %d", status)
	}
	return &CustomerApiProblem{
		StatusCode: status,
		Code:       code,
		Message:    truncateRunes(message, 1000),
		Details:    errorObj["details"],
	}
}

func (c *CustomerAPIClient) request(method, path string, customerToken string, jsonBody map[string]any, useCDKHeader bool) (map[string]any, error) {
	target, err := c.urlFor(path)
	if err != nil {
		return nil, err
	}
	bodyBytes, err := encodeJSONBody(jsonBody)
	if err != nil {
		return nil, &CustomerApiProblem{StatusCode: 503, Code: "network_error", Message: "连接接口失败: " + err.Error()}
	}
	var reader io.Reader
	if bodyBytes != nil {
		reader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, target, reader)
	if err != nil {
		return nil, &CustomerApiProblem{StatusCode: 503, Code: "network_error", Message: "连接接口失败: " + err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	if bodyBytes != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if customerToken != "" {
		req.Header.Set("Authorization", "Bearer "+customerToken)
	} else if useCDKHeader && c.CDKKey != "" {
		req.Header.Set("X-CDK-Key", c.CDKKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &CustomerApiProblem{StatusCode: 503, Code: "network_error", Message: "连接接口失败: " + err.Error()}
	}
	raw := readResponseBody(resp)
	status := resp.StatusCode
	if status >= 300 && status < 400 {
		return nil, &CustomerApiProblem{StatusCode: status, Code: "unexpected_redirect", Message: "接口返回了未允许的重定向"}
	}
	if status >= 400 {
		return nil, c.problemFromResponse(status, raw)
	}
	payload, ok := decodeJSONMap(raw)
	if !ok {
		// Distinguish invalid JSON from valid non-object JSON like Python.
		var anyValue any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&anyValue); err != nil {
			return nil, &CustomerApiProblem{StatusCode: status, Code: "invalid_json", Message: "接口返回的不是有效 JSON"}
		}
		return nil, &CustomerApiProblem{StatusCode: status, Code: "invalid_response", Message: "接口返回格式无效"}
	}
	return payload, nil
}

// TestConnection mirrors CustomerApiClient.test_connection.
func (c *CustomerAPIClient) TestConnection() (map[string]any, error) {
	return c.request(http.MethodGet, "/api/v1/customer/orders?page=1&pageSize=1", "", nil, true)
}

// CheckCDK mirrors CustomerApiClient.check_cdk.
func (c *CustomerAPIClient) CheckCDK() (map[string]any, error) {
	payload, err := c.request(http.MethodPost, "/api/customer/cdk/check", "", map[string]any{"code": c.CDKKey}, false)
	if err != nil {
		return nil, err
	}
	data, _ := payload["data"].(map[string]any)
	if len(data) == 0 {
		return nil, &CustomerApiProblem{StatusCode: 502, Code: "invalid_cdk_check_response", Message: "CDK 校验接口返回格式无效"}
	}
	return data, nil
}

// CreateExtraction mirrors CustomerApiClient.create_extraction.
func (c *CustomerAPIClient) CreateExtraction(accessToken string, paymentMethod string) (map[string]any, error) {
	if paymentMethod == "" {
		paymentMethod = "kakao_pay"
	}
	return c.request(http.MethodPost, "/api/v1/customer/orders", "", map[string]any{
		"channel":        "KAKAO_KK",
		"mode":           "EXTRACT",
		"access_token":   accessToken,
		"payment_method": paymentMethod,
	}, true)
}

// CreateScanner mirrors CustomerApiClient.create_scanner.
func (c *CustomerAPIClient) CreateScanner(accessToken, paymentURL, paymentMethod, sessionCookie string) (map[string]any, error) {
	if paymentMethod == "" {
		paymentMethod = "kakao_pay"
	}
	credential := strings.TrimSpace(sessionCookie)
	body := map[string]any{
		"channel":        "KAKAO_KK",
		"mode":           "READY_LINK",
		"payment_url":    paymentURL,
		"payment_method": paymentMethod,
	}
	if credential != "" {
		body["session_cookie"] = credential
	} else {
		if strings.TrimSpace(accessToken) == "" {
			return nil, errors.New("账号缺少 session_cookie 和 access_token")
		}
		body["access_token"] = accessToken
	}
	return c.request(http.MethodPost, "/api/v1/customer/orders", "", body, true)
}

// GetOrder mirrors CustomerApiClient.get_order.
func (c *CustomerAPIClient) GetOrder(pollURL, customerToken string) (map[string]any, error) {
	if strings.TrimSpace(pollURL) == "" {
		return nil, errors.New("订单 pollUrl 为空")
	}
	if strings.TrimSpace(customerToken) == "" {
		return nil, errors.New("订单 customerToken 为空")
	}
	return c.request(http.MethodGet, pollURL, customerToken, nil, true)
}
