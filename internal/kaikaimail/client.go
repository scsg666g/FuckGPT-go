package kaikaimail

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

// ExportIDPattern mirrors core.kaikaimail.EXPORT_ID_PATTERN.
var ExportIDPattern = regexp.MustCompile(`^uex_[A-Za-z0-9_-]{1,100}$`)

var ExportStatuses = map[string]bool{
	"queued": true, "running": true, "writing": true, "completed": true, "failed": true, "reversed": true,
}

var Routes = map[string]string{"system": "跟随系统", "direct": "直连", "custom": "自定义代理"}

// Error mirrors KaikaiMailError with HTTP status.
type Error struct {
	Message string
	Status  int
	Temp    bool
}

func (e *Error) Error() string { return e.Message }

func NewError(message string, status int) *Error { return &Error{Message: message, Status: status} }

// ConnectionOptions validates kaikaimai proxy/retry config.
func ConnectionOptions(config map[string]any) (mode, proxy string, retries, delay int, err error) {
	if config != nil {
		if raw, ok := config["kaikaimai_proxy_mode"]; ok {
			mode = core.Str(raw)
		} else {
			mode = "system"
		}
	} else {
		mode = "system"
	}
	if _, ok := Routes[mode]; !ok {
		return "", "", 0, 0, NewError("请选择有效的 KaikaiMail 连接方式", 400)
	}
	if mode == "custom" {
		proxy = strings.TrimSpace(core.Str(config["kaikaimai_proxy_url"]))
		u, perr := url.Parse(proxy)
		bad := perr != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") || u.Hostname() == "" || u.Port() == "" ||
			u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.ContainsAny(proxy, " \t\r\n\\")
		if bad {
			return "", "", 0, 0, NewError("请输入带协议和端口的 HTTP、HTTPS 或 SOCKS5 代理地址", 400)
		}
	}
	integer := func(key, label string, def, low, high int) (int, error) {
		raw := fmt.Sprint(def)
		if config != nil {
			if value, ok := config[key]; ok {
				if value == nil {
					raw = "None"
				} else {
					raw = strings.TrimSpace(core.Str(value))
				}
			}
		}
		if !regexp.MustCompile(`^[0-9]{1,3}$`).MatchString(raw) {
			return 0, NewError(fmt.Sprintf("%s须为 %d 到 %d 的整数", label, low, high), 400)
		}
		n := core.ToInt(raw, -1)
		if n < low || n > high {
			return 0, NewError(fmt.Sprintf("%s须为 %d 到 %d 的整数", label, low, high), 400)
		}
		return n, nil
	}
	retries, err = integer("kaikaimai_retries", "查询重试次数", 2, 0, 5)
	if err != nil {
		return "", "", 0, 0, err
	}
	delay, err = integer("kaikaimai_retry_seconds", "重试间隔", 3, 1, 60)
	if err != nil {
		return "", "", 0, 0, err
	}
	return mode, proxy, retries, delay, nil
}

func buildHTTPClient(mode, proxy string, timeout time.Duration) (*http.Client, error) {
	transport := &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   false,
		TLSHandshakeTimeout: timeout,
	}
	if mode == "system" {
		transport.Proxy = http.ProxyFromEnvironment
	}
	if mode == "custom" {
		u, err := url.Parse(proxy)
		if err != nil {
			return nil, err
		}
		if u.Scheme == "socks5" {
			transport.Proxy = func(req *http.Request) (*url.URL, error) { return u, nil }
		} else {
			transport.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}, nil
}

// Response wraps http response plus kaikai_info extension.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	Info       string
}

func (r *Response) IsSuccess() bool { return r.StatusCode >= 200 && r.StatusCode < 300 }

func classifyFailure(err error) (reason string, transient bool) {
	msg := strings.ToUpper(err.Error())
	var unknownCA x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	if errors.As(err, &unknownCA) || errors.As(err, &hostnameErr) || errors.As(err, &certInvalid) ||
		strings.Contains(msg, "CERTIFICATE_VERIFY_FAILED") || strings.Contains(msg, "X509") {
		return "TLS 证书校验失败，请检查证书和系统时间", false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) || strings.Contains(msg, "GETADDRINFO") || strings.Contains(msg, "NO SUCH HOST") {
		return "DNS 域名解析失败", true
	}
	if strings.Contains(msg, "407") {
		return "代理鉴权失败", false
	}
	if strings.Contains(msg, "PROXYCONNECT") || strings.Contains(msg, "PROXY AUTH") || strings.Contains(msg, "CONNECT TUNNEL") || strings.Contains(msg, "PROXY TUNNEL") {
		return "代理隧道连接失败", true
	}
	var netErr net.Error
	if (errors.As(err, &netErr) && netErr.Timeout()) || strings.Contains(msg, "TIMEOUT") || strings.Contains(msg, "DEADLINE EXCEEDED") {
		if strings.Contains(msg, "DIAL") || strings.Contains(msg, "TLS HANDSHAKE") || strings.Contains(msg, "CONNECT TIMEOUT") {
			return "建立连接超时", true
		}
		return "请求读写超时", true
	}
	if strings.Contains(msg, "UNEXPECTED_EOF") {
		return "TLS 握手时连接被关闭", true
	}
	if strings.Contains(msg, "TLS") || strings.Contains(msg, "SSL") || strings.Contains(msg, "HANDSHAKE") {
		return "TLS 握手失败", true
	}
	if strings.Contains(msg, "EOF") || strings.Contains(msg, "RESET") || strings.Contains(msg, "ABORTED") || strings.Contains(msg, "BROKEN PIPE") || strings.Contains(msg, "CONNECTION CLOSED") {
		return "连接中断或响应不完整", true
	}
	if strings.Contains(msg, "CONNECT") || strings.Contains(msg, "REFUSED") {
		return "建立网络连接失败", true
	}
	return "请求配置或协议错误，请检查地址、密钥和代理", false
}

// RequestOptions carries optional request settings.
type RequestOptions struct {
	Client  *http.Client
	Headers map[string]string
	JSON    map[string]any
	Log     func(string)
	Stop    <-chan struct{}
}

// Request mirrors request_kaikaimail.
func Request(config map[string]any, method, path string, opts RequestOptions) (*Response, error) {
	apiKey := strings.TrimSpace(core.Str(config["kaikaimai_api_key"]))
	if apiKey == "" {
		return nil, NewError("请填写 KaikaiMail API Key", 400)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(core.Str(config["kaikaimai_base_url"])), "/")
	const apiPrefix = "/user/api/v1"
	u, perr := url.Parse(baseURL)
	bad := perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(u.Host, " \t\r\n\\") || (u.Path != "" && u.Path != apiPrefix)
	if bad {
		return nil, NewError("请输入有效的 KaikaiMail API 地址", 400)
	}
	address := fmt.Sprintf("%s://%s%s%s", u.Scheme, u.Host, apiPrefix, path)
	mode, proxy, retries, delay, err := ConnectionOptions(config)
	if err != nil {
		return nil, err
	}
	action := "订单查询"
	switch path {
	case "/balance":
		action = "余额查询"
	case "/inventory":
		action = "库存查询"
	case "/exports":
		action = "提交订单"
	default:
		if strings.HasSuffix(path, "/download") {
			action = "文件下载"
		}
	}
	attempts := 1
	if method == "GET" {
		attempts += retries
	}
	client := opts.Client
	if client == nil {
		client, err = buildHTTPClient(mode, proxy, 15*time.Second)
		if err != nil {
			return nil, NewError("无法初始化 KaikaiMail 连接，请检查代理和证书配置", 400)
		}
	}
	started := time.Now()
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if opts.Stop != nil {
			select {
			case <-opts.Stop:
				return nil, &Error{Message: "查询已取消", Status: 502, Temp: true}
			default:
			}
		}
		var bodyReader io.Reader
		if opts.JSON != nil {
			bodyReader = strings.NewReader(core.DumpJSON(opts.JSON))
		}
		req, rerr := http.NewRequest(method, address, bodyReader)
		if rerr == nil {
			req.Header.Set("Authorization", "Bearer "+apiKey)
			if opts.JSON != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			for k, v := range opts.Headers {
				req.Header.Set(k, v)
			}
			resp, derr := client.Do(req)
			if derr == nil {
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				r := &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: body}
				r.Info = fmt.Sprintf("%s，第 %d 次请求，耗时 %.1f 秒", Routes[mode], attempt, time.Since(started).Seconds())
				transientStatus := map[int]bool{408: true, 500: true, 502: true, 503: true, 504: true}
				if !transientStatus[resp.StatusCode] {
					if opts.Log != nil && r.IsSuccess() && (attempt > 1 || method == "POST") {
						opts.Log(action + "成功（" + r.Info + "）")
					}
					return r, nil
				}
				lastErr = &Error{
					Message: fmt.Sprintf("KaikaiMail %s失败，平台返回 HTTP %d（%s，第 %d 次请求，耗时 %.1f 秒）", action, resp.StatusCode, Routes[mode], attempt, time.Since(started).Seconds()),
					Status:  502, Temp: method == "GET",
				}
				if method != "GET" {
					return nil, lastErr
				}
			} else {
				reason, transient := classifyFailure(derr)
				status := 502
				var timeoutErr net.Error
				if (errors.As(derr, &timeoutErr) && timeoutErr.Timeout()) || strings.Contains(strings.ToLower(derr.Error()), "timeout") || strings.Contains(strings.ToLower(derr.Error()), "deadline exceeded") {
					status = 504
				}
				lastErr = &Error{
					Message: fmt.Sprintf("KaikaiMail %s失败，%s（%s，第 %d 次请求，耗时 %.1f 秒）", action, reason, Routes[mode], attempt, time.Since(started).Seconds()),
					Status:  status, Temp: transient && method == "GET",
				}
				if !transient || method != "GET" {
					return nil, lastErr
				}
			}
		} else {
			lastErr = NewError("KaikaiMail "+action+"失败，请求配置错误", 502)
		}
		if attempt == attempts {
			if e, ok := lastErr.(*Error); ok && e.Temp {
				return nil, &Error{Message: e.Message, Status: e.Status, Temp: true}
			}
			return nil, lastErr
		}
		if opts.Log != nil {
			if e, ok := lastErr.(*Error); ok {
				opts.Log(fmt.Sprintf("%s，%d 秒后重试", e.Message, delay))
			}
		}
		if opts.Stop != nil {
			timer := time.NewTimer(time.Duration(delay) * time.Second)
			select {
			case <-opts.Stop:
				timer.Stop()
				return nil, &Error{Message: "查询已取消", Status: 502, Temp: true}
			case <-timer.C:
			}
		} else {
			time.Sleep(time.Duration(delay) * time.Second)
		}
	}
	return nil, lastErr
}

func checkJSONStatus(resp *Response, field string) error {
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return NewError("KaikaiMail 拒绝鉴权，请检查 API Key", 400)
	}
	if resp.StatusCode == 409 && field == "export" {
		return NewError("KaikaiMail 可用积分不足", 409)
	}
	if resp.StatusCode == 404 && field == "export" {
		return NewError("找不到提取任务，或文件已过期", 404)
	}
	if !resp.IsSuccess() {
		return NewError(fmt.Sprintf("KaikaiMail 返回 HTTP %d", resp.StatusCode), 502)
	}
	return nil
}

// ReadJSON mirrors read_kaikaimail_json (numbers decoded as float64 for legacy callers).
func ReadJSON(resp *Response, field string) (map[string]any, error) {
	if err := checkJSONStatus(resp, field); err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(resp.Body, &data); err != nil {
		return nil, NewError("无法读取 KaikaiMail 响应", 502)
	}
	inner, ok := data[field].(map[string]any)
	if data["ok"] != true || !ok || inner == nil {
		return nil, NewError("KaikaiMail 返回的数据格式有误", 502)
	}
	return inner, nil
}

// ReadJSONStrict mirrors read_kaikaimail_json while preserving JSON numbers as json.Number.
func ReadJSONStrict(resp *Response, field string) (map[string]any, error) {
	if err := checkJSONStatus(resp, field); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(string(resp.Body)))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil {
		return nil, NewError("无法读取 KaikaiMail 响应", 502)
	}
	inner, ok := data[field].(map[string]any)
	if data["ok"] != true || !ok || inner == nil {
		return nil, NewError("KaikaiMail 返回的数据格式有误", 502)
	}
	return inner, nil
}

var strictIntPattern = regexp.MustCompile(`^-?[0-9]+$`)

// StrictInt reports whether value is a JSON integer (bool and non-integral numbers rejected).
func StrictInt(v any) (int, bool) {
	switch value := v.(type) {
	case int:
		return value, true
	case int64:
		return int(value), true
	case json.Number:
		s := value.String()
		if !strictIntPattern.MatchString(s) {
			return 0, false
		}
		n, err := value.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

// ExportSummary mirrors export_summary.
func ExportSummary(resp *Response) (map[string]any, error) {
	result, err := ReadJSONStrict(resp, "export")
	if err != nil {
		return nil, err
	}
	id, _ := result["id"].(string)
	status, _ := result["status"].(string)
	if !ExportIDPattern.MatchString(id) {
		return nil, NewError("KaikaiMail 未返回有效的提取任务编号", 502)
	}
	if !ExportStatuses[status] {
		return nil, NewError("KaikaiMail 未返回有效的任务状态", 502)
	}
	return map[string]any{
		"id": result["id"], "status": result["status"],
		"actual_count": result["actual_count"], "charged_cents": result["charged_cents"],
	}, nil
}

// DownloadExportContent mirrors download_export_content.
func DownloadExportContent(config map[string]any, exportID string, log func(string)) ([]byte, error) {
	resp, err := Request(config, "GET", "/exports/"+exportID+"/download", RequestOptions{Log: log})
	if err != nil {
		return nil, err
	}
	if !resp.IsSuccess() {
		if _, rerr := ReadJSON(resp, "export"); rerr != nil {
			return nil, rerr
		}
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if ct != "text/plain" && ct != "application/octet-stream" {
		return nil, NewError("KaikaiMail 未返回 TXT 文件", 502)
	}
	return resp.Body, nil
}

// PlatformOverview mirrors platform_overview.
func PlatformOverview(config map[string]any, log func(string), stop <-chan struct{}) (map[string]any, error) {
	mode, proxy, _, _, err := ConnectionOptions(config)
	if err != nil {
		return nil, err
	}
	client, err := buildHTTPClient(mode, proxy, 15*time.Second)
	if err != nil {
		return nil, NewError("无法初始化 KaikaiMail 连接，请检查代理和证书配置", 400)
	}
	get := func(field string) (map[string]any, error) {
		resp, err := Request(config, "GET", "/"+field, RequestOptions{Client: client, Log: log, Stop: stop})
		if err != nil {
			return nil, err
		}
		return ReadJSONStrict(resp, field)
	}
	balance, err := get("balance")
	if err != nil {
		return nil, err
	}
	inventory, err := get("inventory")
	if err != nil {
		return nil, err
	}
	values := map[string]any{}
	for _, key := range []string{"balance_cents", "held_points_cents", "available_points_cents"} {
		values[key] = balance[key]
	}
	for _, key := range []string{"child", "mother", "child_cost_cents", "mother_cost_cents"} {
		values[key] = inventory[key]
	}
	for key, v := range values {
		n, ok := StrictInt(v)
		if !ok || n < 0 {
			return nil, NewError("KaikaiMail 返回的积分或库存数据无效", 502)
		}
		values[key] = n
	}
	if core.ToInt(values["child_cost_cents"], 0) == 0 || core.ToInt(values["mother_cost_cents"], 0) == 0 {
		return nil, NewError("KaikaiMail 返回的邮箱单价无效", 502)
	}
	return values, nil
}
