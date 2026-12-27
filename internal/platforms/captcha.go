package platforms

import (
	"fmt"
	"strings"

	"fuckgpt-go/internal/providers"
)

func hasConfiguredCaptcha(solverName string) bool {
	key := strings.ToLower(strings.TrimSpace(solverName))
	if key == "" {
		return false
	}
	setting := providers.GetSettingByKey("captcha", key)
	return setting != nil && setting.Enabled
}

func isBrowserExecutor(executorType string) bool {
	switch strings.ToLower(strings.TrimSpace(executorType)) {
	case "browser_protocol", "browser", "headless", "headed":
		return true
	}
	return false
}

// captchaCandidates mirrors BasePlatform._get_captcha_solver_candidates.
func captchaCandidates(requested, executorType string, protocolOrder []string) ([]string, error) {
	requested = strings.ToLower(strings.TrimSpace(requested))
	if requested != "" && requested != "auto" {
		if requested == "manual" {
			return nil, nil
		}
		if !hasConfiguredCaptcha(requested) {
			return nil, fmt.Errorf("%s 未配置，无法创建验证码解决器", requested)
		}
		return []string{requested}, nil
	}
	if isBrowserExecutor(executorType) {
		key := providers.DefaultProviderKey("captcha", true)
		if key != "" && hasConfiguredCaptcha(key) {
			return []string{key}, nil
		}
		return []string{}, nil
	}
	candidates := []string{}
	appendCandidate := func(key string) {
		normalized := strings.ToLower(strings.TrimSpace(key))
		if normalized == "" || normalized == "manual" || normalized == "auto" {
			return
		}
		for _, existing := range candidates {
			if existing == normalized {
				return
			}
		}
		if hasConfiguredCaptcha(normalized) {
			candidates = append(candidates, normalized)
		}
	}
	for _, setting := range providers.ListEnabledSettings("captcha") {
		if setting != nil {
			appendCandidate(setting.ProviderKey)
		}
	}
	for _, name := range protocolOrder {
		appendCandidate(name)
	}
	return candidates, nil
}

func resolveCaptchaSolverKey(requested, executorType string, protocolOrder []string) (string, error) {
	candidates, err := captchaCandidates(requested, executorType, protocolOrder)
	if err != nil {
		return "", err
	}
	if len(candidates) > 0 {
		return candidates[0], nil
	}
	if isBrowserExecutor(executorType) {
		return "", fmt.Errorf("浏览器模式未配置默认验证码 provider，请先在设置页启用并设为默认")
	}
	return "", fmt.Errorf("协议模式未配置可用的验证码 provider，请先启用并配置至少一个验证码 provider")
}

func createCaptchaSolverByKey(providerKey string, extra map[string]any) (providers.CaptchaSolver, error) {
	key := strings.ToLower(strings.TrimSpace(providerKey))
	if key == "" {
		return nil, fmt.Errorf("未配置验证码 provider")
	}
	definition, _ := providers.GetDefinition("captcha", key)
	driver := key
	if definition != nil && strings.TrimSpace(definition.DriverType) != "" {
		driver = definition.DriverType
	}
	merged := providers.ResolveRuntimeSettings("captcha", key, extra)
	return providers.CreateCaptchaSolver(driver, merged)
}

func makeCaptchaSolver(requested, executorType string, extra map[string]any, protocolOrder []string) (providers.CaptchaSolver, error) {
	key, err := resolveCaptchaSolverKey(requested, executorType, protocolOrder)
	if err != nil {
		return nil, err
	}
	return createCaptchaSolverByKey(key, extra)
}

func solveTurnstileWithFallback(pageURL, siteKey, requested, executorType string, extra map[string]any, protocolOrder []string, logFn func(string)) (string, error) {
	if logFn == nil {
		logFn = func(string) {}
	}
	candidates, err := captchaCandidates(requested, executorType, protocolOrder)
	if err != nil {
		return "", err
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("未找到可用的 Turnstile 验证码 provider")
	}
	errorsList := []string{}
	for _, key := range candidates {
		logFn(fmt.Sprintf("尝试 Turnstile provider: %s", key))
		solver, err := createCaptchaSolverByKey(key, extra)
		if err != nil {
			errorsList = append(errorsList, fmt.Sprintf("%s: %v", key, err))
			logFn(fmt.Sprintf("Turnstile provider 失败: %s -> %v", key, err))
			continue
		}
		token, err := solver.SolveTurnstile(pageURL, siteKey)
		if err == nil && strings.TrimSpace(token) != "" {
			return strings.TrimSpace(token), nil
		}
		if err == nil {
			err = fmt.Errorf("未返回有效 token")
		}
		errorsList = append(errorsList, fmt.Sprintf("%s: %v", key, err))
		logFn(fmt.Sprintf("Turnstile provider 失败: %s -> %v", key, err))
	}
	return "", fmt.Errorf("%s", strings.Join(errorsList, "；"))
}
