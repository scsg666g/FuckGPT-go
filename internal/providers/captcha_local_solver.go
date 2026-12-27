package providers

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fuckgpt-go/internal/solver"
)

func init() {
	RegisterCaptchaFactory("local_solver", func(config map[string]any) (CaptchaSolver, error) {
		solverURL := pyText(config["solver_url"])
		return newLocalSolverCaptcha(solverURL), nil
	})
	RegisterCaptchaFactory("manual", func(config map[string]any) (CaptchaSolver, error) {
		return &manualCaptcha{}, nil
	})
}

type localSolverCaptcha struct {
	solverURL string
}

func newLocalSolverCaptcha(solverURL string) *localSolverCaptcha {
	trimmed := strings.TrimRight(solverURL, "/")
	if trimmed == "" {
		trimmed = "http://localhost:8889"
	}
	return &localSolverCaptcha{solverURL: trimmed}
}

func (s *localSolverCaptcha) maybeStart() error {
	parsed, err := url.Parse(s.solverURL)
	if err != nil {
		return nil
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return nil
	}
	port := parsed.Port()
	if port == "" {
		port = "80"
	}
	if port == "8889" {
		return solver.EnsureStarted()
	}
	return nil
}

func (s *localSolverCaptcha) SolveTurnstile(pageURL, siteKey string) (string, error) {
	if err := s.maybeStart(); err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	query := url.Values{}
	query.Set("url", pageURL)
	query.Set("sitekey", siteKey)
	resp, err := client.Get(s.solverURL + "/turnstile?" + query.Encode())
	if err != nil {
		return "", err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw := strings.TrimSpace(string(body))
	payload, perr := decodeCaptchaMap(raw)
	if perr != nil {
		return "", perr
	}
	taskID := payload["taskId"]
	if !pyTruthyValue(taskID) {
		return "", errors.New("LocalSolver 未返回 taskId: " + raw)
	}
	pollClient := &http.Client{Timeout: 10 * time.Second}
	for range 60 {
		captchaSleep(2 * time.Second)
		resQuery := url.Values{}
		resQuery.Set("id", pyStr(taskID))
		res, rerr := pollClient.Get(s.solverURL + "/result?" + resQuery.Encode())
		if rerr != nil {
			continue
		}
		resBody, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		statusCode := res.StatusCode
		res.Body.Close()
		if statusCode != 200 {
			continue
		}
		resRaw := strings.TrimSpace(string(resBody))
		data, derr := decodeCaptchaMap(resRaw)
		if derr != nil {
			continue
		}
		if errVal, exists := data["errorId"]; exists && pyTruthyValue(errVal) {
			message := pyOr(data["errorDescription"], data["errorCode"], data)
			return "", errors.New("LocalSolver Turnstile 失败: " + pyStr(message))
		}
		status := pyStr(data["status"])
		if status == "ready" {
			if solution, ok := data["solution"].(map[string]any); ok {
				if token := pyStr(solution["token"]); token != "" {
					return token, nil
				}
			}
		} else if status == "CAPTCHA_FAIL" {
			return "", errors.New("LocalSolver Turnstile 失败")
		}
	}
	return "", errors.New("LocalSolver Turnstile 超时")
}

func (s *localSolverCaptcha) SolveImage(imageB64 string) (string, error) {
	return "", errors.New("当前验证码 provider 不支持图片验证码")
}

type manualCaptcha struct{}

func (m *manualCaptcha) SolveTurnstile(pageURL, siteKey string) (string, error) {
	return "", errors.New("人工打码需要交互式输入，当前非交互环境不支持")
}

func (m *manualCaptcha) SolveImage(imageB64 string) (string, error) {
	return "", errors.New("人工打码需要交互式输入，当前非交互环境不支持")
}
