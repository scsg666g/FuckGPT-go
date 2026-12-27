package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

func init() {
	RegisterPushFactory("cpa", func(config map[string]any) (PushProvider, error) {
		return newCPAPushProvider(config), nil
	})
}

type cpaPushProvider struct {
	apiURL  string
	apiKey  string
	timeout float64
}

func pushTimeout(config map[string]any, key string, def float64) float64 {
	value := def
	if config != nil {
		if v, ok := config[key]; ok && pyTruthyValue(v) {
			value = pyFloat(v, def)
		}
	}
	if value < 1 {
		value = 1
	}
	if value > 120 {
		value = 120
	}
	return value
}

func newCPAPushProvider(config map[string]any) *cpaPushProvider {
	return &cpaPushProvider{
		apiURL:  strings.TrimRight(strings.TrimSpace(pyStr(config["cpa_api_url"])), "/"),
		apiKey:  strings.TrimSpace(pyStr(config["cpa_api_key"])),
		timeout: pushTimeout(config, "cpa_timeout", 30),
	}
}

func (p *cpaPushProvider) ConfigurationError() string {
	if p.apiURL == "" {
		return "请先配置 CPA API URL"
	}
	if p.apiKey == "" {
		return "请先配置 CPA 管理 API 密钥"
	}
	parsed, err := url.Parse(p.apiURL)
	if err != nil {
		return "CPA API URL 无效"
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return "CPA API URL 必须是有效的 HTTP(S) 地址"
	}
	return ""
}

func cpaFilename(email string) string {
	var b strings.Builder
	for _, ch := range email {
		if unicode.IsLetter(ch) || unicode.IsDigit(ch) ||
			ch == '.' || ch == '@' || ch == '-' || ch == '_' {
			b.WriteRune(ch)
		} else {
			b.WriteByte('_')
		}
	}
	safe := b.String()
	if safe == "" {
		safe = "codex-account"
	}
	return safe + "_codex.json"
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "timeout") || strings.Contains(strings.ToLower(err.Error()), "deadline exceeded")
}

func pushHTTPErrorName(err error) string {
	if err == nil {
		return "HTTPError"
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "connection refused"), strings.Contains(lower, "dial tcp"):
		return "ConnectError"
	case strings.Contains(lower, "eof"), strings.Contains(lower, "connection reset"), strings.Contains(lower, "broken pipe"):
		return "RemoteProtocolError"
	default:
		return "ConnectError"
	}
}

func doPushRequest(method, endpoint string, headers map[string]string, body []byte, timeout float64) (int, error) {
	client := &http.Client{
		Timeout: time.Duration(timeout * float64(time.Second)),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, endpoint, reader)
	if err != nil {
		return 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	return resp.StatusCode, nil
}

func (p *cpaPushProvider) Push(payload map[string]any) (PushResponse, error) {
	if cfgErr := p.ConfigurationError(); cfgErr != "" {
		return PushResponse{OK: false, Error: cfgErr}, nil
	}
	email := pyText(payload["email"])
	if email == "" {
		return PushResponse{OK: false, Error: "CPA 授权文件缺少 email"}, nil
	}
	if !pyTruthyValue(payload["account_id"]) {
		return PushResponse{OK: false, Error: "CPA 授权文件缺少 account_id"}, nil
	}
	endpoint := fmt.Sprintf("%s/v0/management/auth-files?name=%s", p.apiURL, smsPyQuote(cpaFilename(email)))
	body := []byte(pyJSONDumps(payload))
	status, err := doPushRequest(http.MethodPost, endpoint, map[string]string{
		"authorization": "Bearer " + p.apiKey,
		"content-type":  "application/json",
	}, body, p.timeout)
	if err != nil {
		if isTimeoutError(err) {
			return PushResponse{OK: false, Error: fmt.Sprintf("CPA 请求超时（%s 秒）", floatG(p.timeout))}, nil
		}
		return PushResponse{OK: false, Error: "CPA 连接失败：" + pushHTTPErrorName(err)}, nil
	}
	if status >= 200 && status < 300 {
		return PushResponse{OK: true, HTTPStatus: status}, nil
	}
	return PushResponse{OK: false, HTTPStatus: status, Error: fmt.Sprintf("CPA 远端返回 HTTP %d", status)}, nil
}

func (p *cpaPushProvider) TestConnection() map[string]any {
	if cfgErr := p.ConfigurationError(); cfgErr != "" {
		return map[string]any{"ok": false, "error": cfgErr}
	}
	timeout := p.timeout
	if timeout > 10 {
		timeout = 10
	}
	status, err := doPushRequest(http.MethodOptions, p.apiURL+"/v0/management/auth-files", map[string]string{
		"authorization": "Bearer " + p.apiKey,
	}, nil, timeout)
	if err != nil {
		if isTimeoutError(err) {
			return map[string]any{"ok": false, "error": "CPA 连接测试超时"}
		}
		return map[string]any{"ok": false, "error": "CPA 连接失败：" + pushHTTPErrorName(err)}
	}
	switch status {
	case 200, 204, 405:
		return map[string]any{"ok": true, "message": "CPA 管理接口连接成功"}
	case 401, 403:
		return map[string]any{"ok": false, "error": "CPA 管理密钥无效或没有管理接口权限"}
	}
	return map[string]any{"ok": false, "error": fmt.Sprintf("CPA 管理接口返回 HTTP %d", status)}
}

var _ = json.Valid
