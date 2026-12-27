package providers

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var captchaSleep = time.Sleep

// PermanentCaptchaError mirrors providers.captcha.yescaptcha.PermanentCaptchaError.
type PermanentCaptchaError struct {
	Message   string
	ErrorCode string
}

func (e *PermanentCaptchaError) Error() string { return e.Message }

var permanentCaptchaErrorCodes = map[string]bool{
	"ERROR_DOMAIN_NOT_ALLOWED": true,
	"ERROR_KEY_DOES_NOT_EXIST": true,
	"ERROR_ZERO_BALANCE":       true,
	"ERROR_IP_BLOCKED":         true,
	"ERROR_IP_BLOCKED_5MIN":    true,
	"ERROR_IP_BLOCKED_10MIN":   true,
	"ERROR_IP_BLOCKED_60MIN":   true,
	"ERROR_ACCOUNT_SUSPENDED":  true,
	"ERROR_TASK_NOT_SUPPORTED": true,
}

func isPermanentErrorCode(code string) bool {
	if code == "" {
		return false
	}
	upper := strings.ToUpper(strings.TrimSpace(code))
	if permanentCaptchaErrorCodes[upper] {
		return true
	}
	return strings.HasPrefix(upper, "ERROR_IP_BLOCKED") || strings.HasPrefix(upper, "ERROR_ACCOUNT_")
}

func insecureCaptchaClient(timeout time.Duration) *http.Client {
	transport := &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

func postJSONRaw(client *http.Client, endpoint string, payload any) (string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return string(raw), nil
}

func postFormRaw(client *http.Client, endpoint string, form map[string]string) (int, string, error) {
	values := make([]string, 0, len(form))
	for k, v := range form {
		values = append(values, k+"="+pyQuoteNoSlashEscape(v))
	}
	body := strings.Join(values, "&")
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, string(raw), nil
}

// pyQuoteNoSlashEscape encodes a form component like urlencode (space -> +).
func pyQuoteNoSlashEscape(value string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else if c == ' ' {
			b.WriteByte('+')
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

func decodeCaptchaMap(raw string) (map[string]any, error) {
	m, err := decodeJSONMapNumber(raw)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func captchaErrorID(body map[string]any) float64 {
	value, ok := body["errorId"]
	if !ok || value == nil {
		return 0
	}
	f, ok := valueAsFloat(value)
	if !ok {
		return 0
	}
	return f
}

func pyReprLike(v any) string {
	switch value := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + strings.ReplaceAll(value, "'", "\\'") + "'"
	case bool:
		if value {
			return "True"
		}
		return "False"
	default:
		return pyStr(value)
	}
}

func init() {
	RegisterCaptchaFactory("yescaptcha_api", func(config map[string]any) (CaptchaSolver, error) {
		key := pyText(config["yescaptcha_key"])
		if key == "" {
			return nil, errors.New("YesCaptcha Key 未配置")
		}
		return &yesCaptchaSolver{clientKey: key, api: "https://api.yescaptcha.com", client: insecureCaptchaClient(30 * time.Second)}, nil
	})
}

type yesCaptchaSolver struct {
	clientKey string
	api       string
	client    *http.Client
}

func (s *yesCaptchaSolver) httpClient() *http.Client {
	return s.client
}

func (s *yesCaptchaSolver) SolveTurnstile(pageURL, siteKey string) (string, error) {
	raw, err := postJSONRaw(s.httpClient(), s.api+"/createTask", map[string]any{
		"clientKey": s.clientKey,
		"task": map[string]any{
			"type": "TurnstileTaskProxyless", "websiteURL": pageURL, "websiteKey": siteKey,
		},
	})
	if err != nil {
		return "", err
	}
	createBody, err := decodeCaptchaMap(raw)
	if err != nil {
		return "", err
	}
	taskID := createBody["taskId"]
	if !pyTruthyValue(taskID) {
		return "", errors.New("YesCaptcha 创建任务失败: " + raw)
	}
	for range 60 {
		captchaSleep(3 * time.Second)
		resultRaw, rerr := postJSONRaw(s.httpClient(), s.api+"/getTaskResult", map[string]any{
			"clientKey": s.clientKey, "taskId": taskID,
		})
		if rerr != nil {
			return "", rerr
		}
		d, derr := decodeCaptchaMap(resultRaw)
		if derr != nil {
			return "", derr
		}
		if pyStr(d["status"]) == "ready" {
			if solution, ok := d["solution"].(map[string]any); ok {
				token := pyStr(solution["token"])
				if token != "" {
					return token, nil
				}
			}
			return "", errors.New("YesCaptcha Turnstile 返回结果缺少 token: " + resultRaw)
		}
		if captchaErrorID(d) != 0 {
			return "", errors.New("YesCaptcha 错误: " + resultRaw)
		}
	}
	return "", errors.New("YesCaptcha Turnstile 超时")
}

func (s *yesCaptchaSolver) SolveRecaptchaV2(pageURL, siteKey string) (string, error) {
	raw, err := postJSONRaw(s.httpClient(), s.api+"/createTask", map[string]any{
		"clientKey": s.clientKey,
		"task": map[string]any{
			"type": "RecaptchaV2TaskProxyless", "websiteURL": pageURL, "websiteKey": siteKey,
		},
	})
	if err != nil {
		return "", err
	}
	createBody, err := decodeCaptchaMap(raw)
	if err != nil {
		return "", err
	}
	taskID := createBody["taskId"]
	if !pyTruthyValue(taskID) {
		return "", errors.New("YesCaptcha 创建 reCAPTCHA 任务失败: " + raw)
	}
	for range 60 {
		captchaSleep(3 * time.Second)
		resultRaw, rerr := postJSONRaw(s.httpClient(), s.api+"/getTaskResult", map[string]any{
			"clientKey": s.clientKey, "taskId": taskID,
		})
		if rerr != nil {
			return "", rerr
		}
		d, derr := decodeCaptchaMap(resultRaw)
		if derr != nil {
			return "", derr
		}
		if pyStr(d["status"]) == "ready" {
			solution, _ := d["solution"].(map[string]any)
			token := pyOr(solution["gRecaptchaResponse"], solution["token"], solution["response"])
			if pyTruthyValue(token) {
				return pyStr(token), nil
			}
			return "", errors.New("YesCaptcha reCAPTCHA 返回结果缺少 token: " + resultRaw)
		}
		if captchaErrorID(d) != 0 {
			return "", errors.New("YesCaptcha reCAPTCHA 错误: " + resultRaw)
		}
	}
	return "", errors.New("YesCaptcha reCAPTCHA 超时")
}

func (s *yesCaptchaSolver) SolveHCaptcha(pageURL, siteKey string) (string, error) {
	lastError := ""
	lastPermCode := ""
	for _, taskType := range []string{"HCaptchaEnterpriseTaskProxyless", "HCaptchaTaskProxyless"} {
		token, err := s.submitHCaptchaTask(taskType, pageURL, siteKey)
		if err == nil {
			if token != "" {
				return token, nil
			}
			continue
		}
		var perm *PermanentCaptchaError
		if errors.As(err, &perm) {
			if perm.ErrorCode != "" {
				lastPermCode = perm.ErrorCode
			}
			lastError = fmt.Sprintf("[%s] %s", taskType, perm.Error())
			upper := strings.ToUpper(perm.ErrorCode)
			if strings.HasPrefix(upper, "ERROR_IP_BLOCKED") || strings.HasPrefix(upper, "ERROR_ACCOUNT_") || strings.HasPrefix(upper, "ERROR_ZERO_BALANCE") {
				return "", &PermanentCaptchaError{
					Message:   fmt.Sprintf("YesCaptcha hCaptcha 永久错误（%s），停止本轮自动重试: %s", perm.ErrorCode, lastError),
					ErrorCode: perm.ErrorCode,
				}
			}
			continue
		}
		lastError = fmt.Sprintf("[%s] %s", taskType, err.Error())
	}
	if lastPermCode != "" {
		return "", &PermanentCaptchaError{
			Message:   fmt.Sprintf("YesCaptcha hCaptcha 永久错误（%s），enterprise+basic 都失败: %s", lastPermCode, lastError),
			ErrorCode: lastPermCode,
		}
	}
	return "", errors.New("YesCaptcha hCaptcha 创建任务失败（已尝试 enterprise + basic）: " + lastError)
}

func (s *yesCaptchaSolver) submitHCaptchaTask(taskType, pageURL, siteKey string) (string, error) {
	raw, err := postJSONRaw(s.httpClient(), s.api+"/createTask", map[string]any{
		"clientKey": s.clientKey,
		"task": map[string]any{
			"type": taskType, "websiteURL": pageURL, "websiteKey": siteKey,
		},
	})
	if err != nil {
		return "", err
	}
	body, derr := decodeCaptchaMap(raw)
	if derr != nil {
		return "", derr
	}
	if captchaErrorID(body) != 0 {
		errCode := pyStr(body["errorCode"])
		errDesc := pyStr(body["errorDescription"])
		msg := fmt.Sprintf("创建任务失败: errorCode=%s errorDescription=%s", pyReprLike(errCode), pyReprLike(errDesc))
		if isPermanentErrorCode(errCode) {
			return "", &PermanentCaptchaError{Message: msg, ErrorCode: errCode}
		}
		return "", errors.New(msg)
	}
	taskID := body["taskId"]
	if !pyTruthyValue(taskID) {
		return "", errors.New("创建任务失败: 无 taskId, body=" + raw)
	}
	for range 60 {
		captchaSleep(3 * time.Second)
		resultRaw, rerr := postJSONRaw(s.httpClient(), s.api+"/getTaskResult", map[string]any{
			"clientKey": s.clientKey, "taskId": taskID,
		})
		if rerr != nil {
			return "", rerr
		}
		d, derr := decodeCaptchaMap(resultRaw)
		if derr != nil {
			return "", derr
		}
		if pyStr(d["status"]) == "ready" {
			solution, _ := d["solution"].(map[string]any)
			token := pyOr(solution["gRecaptchaResponse"], solution["token"], solution["response"])
			if pyTruthyValue(token) {
				return pyStr(token), nil
			}
			return "", errors.New("返回结果缺少 token: " + resultRaw)
		}
		if captchaErrorID(d) != 0 {
			errCode := pyStr(d["errorCode"])
			errDesc := pyStr(d["errorDescription"])
			msg := fmt.Sprintf("task 错误: errorCode=%s errorDescription=%s", pyReprLike(errCode), pyReprLike(errDesc))
			if isPermanentErrorCode(errCode) {
				return "", &PermanentCaptchaError{Message: msg, ErrorCode: errCode}
			}
			return "", errors.New(msg)
		}
	}
	return "", errors.New(taskType + " 求解超时")
}

func (s *yesCaptchaSolver) SolveImage(imageB64 string) (string, error) {
	return "", errors.New("当前验证码 provider 不支持图片验证码")
}
