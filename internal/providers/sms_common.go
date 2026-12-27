package providers

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"fuckgpt-go/internal/core"
)

// ---------- Python-like value helpers ----------

// pyStr mirrors Python str(value) for config/JSON values.
func pyStr(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	case json.Number:
		return value.String()
	case bool:
		if value {
			return "True"
		}
		return "False"
	case float64:
		if value == math.Trunc(value) && !math.IsInf(value, 0) && !math.IsNaN(value) {
			return strconv.FormatInt(int64(value), 10)
		}
		return strconv.FormatFloat(value, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(value), 'f', -1, 32)
	case int:
		return strconv.Itoa(value)
	case int64:
		return strconv.FormatInt(value, 10)
	case []byte:
		return string(value)
	}
	return fmt.Sprint(v)
}

// pyText mirrors `_string` / `_text`: str(value).strip(), None -> "".
func pyText(v any) string { return strings.TrimSpace(pyStr(v)) }

// pyTruthyValue reports Python truthiness for common JSON/config values.
func pyTruthyValue(v any) bool {
	switch value := v.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != ""
	case json.Number:
		f, err := value.Float64()
		return err != nil || f != 0
	case float64:
		return value != 0
	case int:
		return value != 0
	case int64:
		return value != 0
	case []any:
		return len(value) > 0
	case map[string]any:
		return len(value) > 0
	}
	return true
}

// pyOr returns the first truthy value (Python `a or b or ...`).
func pyOr(values ...any) any {
	for _, v := range values {
		if pyTruthyValue(v) {
			return v
		}
	}
	return nil
}

func cfgStr(config map[string]any, key string) string {
	if config == nil {
		return ""
	}
	v, ok := config[key]
	if !ok {
		return ""
	}
	return pyText(v)
}

func cfgStrDefault(config map[string]any, key, def string) string {
	if config == nil {
		return def
	}
	v, ok := config[key]
	if !ok {
		return def
	}
	return pyText(v)
}

func cfgRawStr(config map[string]any, key, def string) string {
	if config == nil {
		return def
	}
	v, ok := config[key]
	if !ok || v == nil {
		return def
	}
	s := pyStr(v)
	if s == "" {
		return def
	}
	return s
}

func pyFloat(v any, def float64) float64 {
	switch value := v.(type) {
	case nil:
		return def
	case json.Number:
		if f, err := value.Float64(); err == nil {
			return f
		}
		return def
	case float64:
		return value
	case float32:
		return float64(value)
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case bool:
		if value {
			return 1
		}
		return 0
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return def
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
		return def
	}
	return def
}

func pyInt(v any, def int) int {
	switch value := v.(type) {
	case nil:
		return def
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return int(n)
		}
		if f, err := value.Float64(); err == nil {
			return int(f)
		}
		return def
	case float64:
		return int(value)
	case float32:
		return int(value)
	case int:
		return value
	case int64:
		return int(value)
	case bool:
		if value {
			return 1
		}
		return 0
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return def
		}
		if n, err := strconv.Atoi(s); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f)
		}
		return def
	}
	return def
}

func cfgFloatDefault(config map[string]any, key string, def, minimum float64) float64 {
	var raw any
	if config != nil {
		if v, ok := config[key]; ok && v != nil && pyStr(v) != "" {
			raw = v
		}
	}
	result := def
	if raw != nil {
		result = pyFloat(raw, def)
	}
	if result < minimum {
		result = minimum
	}
	return result
}

func cfgIntDefault(config map[string]any, key string, def, minimum int) int {
	var raw any
	if config != nil {
		if v, ok := config[key]; ok && v != nil && pyStr(v) != "" {
			raw = v
		}
	}
	result := def
	if raw != nil {
		result = pyInt(raw, def)
	}
	if result < minimum {
		result = minimum
	}
	return result
}

func cfgLogFn(config map[string]any) func(string) {
	if config == nil {
		return nil
	}
	if fn, ok := config["_log_fn"].(func(string)); ok {
		return fn
	}
	return nil
}

func cfgSMSProxy(config map[string]any) string {
	if config == nil {
		return ""
	}
	v := pyOr(config["proxy"], config["sms_proxy"])
	if !pyTruthyValue(v) {
		return ""
	}
	return pyText(v)
}

// ---------- JSON helpers ----------

// pyJSONDumps serializes JSON like Python json.dumps(ensure_ascii=False).
func pyJSONDumps(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	return strings.TrimRight(buf.String(), "\n")
}

// decodeJSONAnyNumber decodes JSON preserving numbers as json.Number.
func decodeJSONAnyNumber(raw string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func decodeJSONMapNumber(raw string) (map[string]any, error) {
	v, err := decodeJSONAnyNumber(raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not an object")
	}
	return m, nil
}

// ---------- HTTP / retry helpers ----------

type httpStatusError struct {
	StatusCode int
	URL        string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("%d Error for url: %s", e.StatusCode, e.URL)
}

var retryableHTTPStatus = map[int]bool{408: true, 425: true, 429: true, 500: true, 502: true, 503: true, 504: true, 509: true}

var retryableMessageTokens = []string{
	"proxyerror", "proxy error", "unable to connect to proxy", "cannot connect to proxy",
	"proxy connection failed", "connect tunnel failed", "curl: (56)", "response 509",
	"err_proxy_connection_failed", "err_tunnel_connection_failed", "err_connection_reset",
	"err_connection_closed", "err_connection_refused", "err_timed_out", "socks connection failed",
	"connectionreseterror", "connection reset", "connection aborted", "connection refused",
	"remotedisconnected", "remote end closed connection", "broken pipe", "temporarily unavailable",
	"connect timeout", "read timeout", "timed out", "sslerror", "ssleoferror", "unexpected_eof",
	"eof occurred", "network is unreachable", "name resolution", "getaddrinfo failed",
	"max retries exceeded", "远程主机强迫关闭", "连接超时", "代理连接失败",
}

func isRetryableNetworkError(err error) bool {
	if err == nil {
		return false
	}
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) {
		if retryableHTTPStatus[statusErr.StatusCode] {
			return true
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	for _, target := range []error{syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.ETIMEDOUT, syscall.EPIPE, io.EOF, io.ErrUnexpectedEOF} {
		if errors.Is(err, target) {
			return true
		}
	}
	lowered := strings.ToLower(err.Error())
	for _, token := range retryableMessageTokens {
		if strings.Contains(lowered, token) {
			return true
		}
	}
	return false
}

func newSMSHTTPClient(proxy string, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		DisableKeepAlives: true,
		Proxy:             http.ProxyFromEnvironment,
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
	}
	if proxy != "" {
		parsed, err := url.Parse(proxy)
		if err != nil {
			transport.Proxy = func(*http.Request) (*url.URL, error) {
				return nil, fmt.Errorf("代理地址无效: %s", proxy)
			}
		} else {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

func smsHTTPGet(client *http.Client, endpoint string, params url.Values, headers map[string]string) (string, error) {
	fullURL := endpoint
	if len(params) > 0 {
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		fullURL = endpoint + sep + params.Encode()
	}
	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if rerr != nil {
		return "", rerr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return string(body), &httpStatusError{StatusCode: resp.StatusCode, URL: fullURL}
	}
	return string(body), nil
}

func sleepSeconds(seconds float64) {
	if seconds > 0 {
		time.Sleep(time.Duration(seconds * float64(time.Second)))
	}
}

// retrySMSNetworkCall mirrors core.network_retry.retry_network_call.
func retrySMSNetworkCall(operation func() (string, error), maxAttempts int, baseDelay, maxDelay float64, onRetry func(attempt, attempts int, delay float64, err error)) (string, error) {
	attempts := maxAttempts
	if attempts < 1 {
		attempts = 1
	}
	initialDelay := baseDelay
	if initialDelay < 0 {
		initialDelay = 0
	}
	delayCap := maxDelay
	if delayCap < initialDelay {
		delayCap = initialDelay
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		value, err := operation()
		if err == nil {
			return value, nil
		}
		lastErr = err
		if attempt >= attempts || !isRetryableNetworkError(err) {
			return "", err
		}
		delay := initialDelay * math.Pow(2, float64(attempt-1))
		if delay > delayCap {
			delay = delayCap
		}
		if onRetry != nil {
			onRetry(attempt, attempts, delay, err)
		}
		sleepSeconds(delay)
	}
	return "", lastErr
}

// ---------- redaction / parsing helpers ----------

func redactSMSBower(text, apiKey string) string {
	value := text
	if apiKey != "" {
		value = strings.ReplaceAll(value, apiKey, "***")
	}
	re := regexp.MustCompile(`(?i)(api_key=)[^&\s]+`)
	return re.ReplaceAllString(value, "${1}***")
}

func redactSMSPool(text, apiKey string) string {
	value := text
	if apiKey != "" {
		value = strings.ReplaceAll(value, apiKey, "***")
	}
	re := regexp.MustCompile(`(?i)([?&]key=)[^&\s]+`)
	return re.ReplaceAllString(value, "${1}***")
}

func redactPlain(text, secret string) string {
	if secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "***")
}

// findDigitCode mirrors regex (?<!\d)(\d{4,8})(?!\d): first maximal digit run of length 4..8.
func findDigitCode(source string) string {
	runes := []rune(source)
	for i := 0; i < len(runes); {
		if runes[i] < '0' || runes[i] > '9' {
			i++
			continue
		}
		j := i
		for j < len(runes) && runes[j] >= '0' && runes[j] <= '9' {
			j++
		}
		if n := j - i; n >= 4 && n <= 8 {
			return string(runes[i:j])
		}
		i = j
	}
	return ""
}

// findSeparatedCode mirrors (?<!\d)(\d(?:[\s-]*\d){3,7})(?!\d) and returns digits only.
func findSeparatedCode(source string) string {
	runes := []rune(source)
	for i := 0; i < len(runes); i++ {
		if runes[i] < '0' || runes[i] > '9' {
			continue
		}
		if i > 0 && runes[i-1] >= '0' && runes[i-1] <= '9' {
			continue
		}
		// collect digits separated by optional spaces/hyphens
		var digits []rune
		digits = append(digits, runes[i])
		pos := i + 1
		for pos < len(runes) && len(digits) < 8 {
			p := pos
			for p < len(runes) && (runes[p] == ' ' || runes[p] == '-' || runes[p] == '\t' || runes[p] == '\n' || runes[p] == '\r' || runes[p] == '\u00a0') {
				p++
			}
			if p < len(runes) && runes[p] >= '0' && runes[p] <= '9' {
				digits = append(digits, runes[p])
				pos = p + 1
				continue
			}
			break
		}
		if len(digits) >= 4 && len(digits) <= 8 {
			// ensure previous/following char is not digit
			next := pos
			if next >= len(runes) || !(runes[next] >= '0' && runes[next] <= '9') {
				return string(digits)
			}
		}
	}
	return ""
}

// smsPyQuote mirrors urllib.parse.quote(value, safe="/").
func smsPyQuote(value string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

// floatG mirrors Python f"{value:g}" (6 significant digits by default).
func floatG(value float64) string {
	return strconv.FormatFloat(value, 'g', 6, 64)
}

var _ = core.Str
