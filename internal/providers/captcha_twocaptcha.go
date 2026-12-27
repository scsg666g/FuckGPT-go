package providers

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func init() {
	RegisterCaptchaFactory("twocaptcha_api", func(config map[string]any) (CaptchaSolver, error) {
		key := pyText(config["twocaptcha_key"])
		if key == "" {
			return nil, errors.New("2Captcha Key 未配置")
		}
		return &twoCaptchaSolver{apiKey: key, api: "https://2captcha.com", client: &http.Client{Timeout: 30 * time.Second}}, nil
	})
}

type twoCaptchaSolver struct {
	apiKey string
	api    string
	client *http.Client
}

func (s *twoCaptchaSolver) createTask(form map[string]string, createErrorPrefix, missingIDPrefix string) (any, error) {
	status, raw, err := postFormRaw(s.client, s.api+"/in.php", form)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("HTTP %d", status)
	}
	payload, perr := decodeCaptchaMap(raw)
	if perr != nil {
		return nil, perr
	}
	if pyFloat(payload["status"], -1) != 1 {
		return nil, errors.New(createErrorPrefix + ": " + raw)
	}
	taskID := payload["request"]
	if !pyTruthyValue(taskID) {
		return nil, errors.New(missingIDPrefix + ": " + raw)
	}
	return taskID, nil
}

func (s *twoCaptchaSolver) poll(taskID any, errorPrefix, timeoutMessage string) (string, error) {
	for range 60 {
		captchaSleep(3 * time.Second)
		query := url.Values{}
		query.Set("key", s.apiKey)
		query.Set("action", "get")
		query.Set("id", pyStr(taskID))
		query.Set("json", "1")
		endpoint := s.api + "/res.php?" + query.Encode()
		resp, err := s.client.Get(endpoint)
		if err != nil {
			return "", err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		raw := strings.TrimSpace(string(body))
		data, derr := decodeCaptchaMap(raw)
		if derr != nil {
			return "", derr
		}
		if pyFloat(data["status"], -1) == 1 {
			value := pyOr(data["request"], "")
			return pyStr(value), nil
		}
		requestText := pyStr(data["request"])
		if requestText != "CAPCHA_NOT_READY" && requestText != "CAPTCHA_NOT_READY" {
			return "", errors.New(errorPrefix + ": " + raw)
		}
	}
	return "", errors.New(timeoutMessage)
}

func (s *twoCaptchaSolver) SolveTurnstile(pageURL, siteKey string) (string, error) {
	taskID, err := s.createTask(map[string]string{
		"key": s.apiKey, "method": "turnstile", "sitekey": siteKey, "pageurl": pageURL, "json": "1",
	}, "2Captcha 创建任务失败", "2Captcha 未返回任务 ID")
	if err != nil {
		return "", err
	}
	return s.poll(taskID, "2Captcha 错误", "2Captcha Turnstile 超时")
}

func (s *twoCaptchaSolver) SolveRecaptchaV2(pageURL, siteKey string) (string, error) {
	taskID, err := s.createTask(map[string]string{
		"key": s.apiKey, "method": "userrecaptcha", "googlekey": siteKey, "pageurl": pageURL, "json": "1",
	}, "2Captcha 创建 reCAPTCHA 任务失败", "2Captcha 未返回 reCAPTCHA 任务 ID")
	if err != nil {
		return "", err
	}
	return s.poll(taskID, "2Captcha reCAPTCHA 错误", "2Captcha reCAPTCHA 超时")
}

func (s *twoCaptchaSolver) SolveHCaptcha(pageURL, siteKey string) (string, error) {
	taskID, err := s.createTask(map[string]string{
		"key": s.apiKey, "method": "hcaptcha", "sitekey": siteKey, "pageurl": pageURL, "json": "1",
	}, "2Captcha 创建 hCaptcha 任务失败", "2Captcha 未返回 hCaptcha 任务 ID")
	if err != nil {
		return "", err
	}
	return s.poll(taskID, "2Captcha hCaptcha 错误", "2Captcha hCaptcha 超时")
}

func (s *twoCaptchaSolver) SolveImage(imageB64 string) (string, error) {
	return "", errors.New("当前验证码 provider 不支持图片验证码")
}
