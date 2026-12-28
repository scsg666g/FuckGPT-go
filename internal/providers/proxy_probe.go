package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

// DefaultProxyProbeURLs mirrors core.worker_proxy.DEFAULT_PROXY_PROBE_URLS.
var DefaultProxyProbeURLs = []string{
	"https://www.cloudflare.com/cdn-cgi/trace",
	"https://api64.ipify.org?format=json",
}

// UnsupportedOpenAIRegions mirrors core.worker_proxy.UNSUPPORTED_OPENAI_REGIONS.
var UnsupportedOpenAIRegions = map[string]bool{
	"CN": true, "HK": true, "RU": true, "BY": true, "IR": true, "KP": true, "SY": true, "CU": true,
}

// WorkerProxyPolicy mirrors core.worker_proxy.WorkerProxyPolicy.
type WorkerProxyPolicy struct {
	AcquireMaxAttempts    int
	AcquireRetryDelay     float64
	ReplaceMaxAttempts    int
	PreflightEnabled      bool
	PreflightTimeout      float64
	PreflightMaxLatencyMs int
	PreflightURLs         []string
}

// WorkerProxyPolicyFromConfig mirrors WorkerProxyPolicy.from_config.
func WorkerProxyPolicyFromConfig(config map[string]any) WorkerProxyPolicy {
	integer := func(key string, def int) int {
		raw := core.Str(config[key])
		if raw == "" {
			return def
		}
		v := core.ToInt(raw, def)
		if v < 1 {
			v = def
		}
		return v
	}
	number := func(key string, def float64) float64 {
		raw := core.Str(config[key])
		if raw == "" {
			return def
		}
		v := core.ToFloat(raw, def)
		if v < 0 {
			v = 0
		}
		return v
	}
	enabled := func(key string, def bool) bool {
		raw := core.Str(config[key])
		if raw == "" {
			return def
		}
		return core.Truthy(raw)
	}
	custom := strings.TrimSpace(core.Str(config["proxy_preflight_url"]))
	urls := DefaultProxyProbeURLs
	if custom != "" {
		urls = []string{custom}
	}
	timeout := number("proxy_preflight_timeout", 8)
	if timeout < 0.5 {
		timeout = 0.5
	}
	return WorkerProxyPolicy{
		AcquireMaxAttempts:    integer("proxy_acquire_max_attempts", 8),
		AcquireRetryDelay:     number("proxy_acquire_retry_delay", 1),
		ReplaceMaxAttempts:    integer("proxy_replace_max_attempts", 3),
		PreflightEnabled:      enabled("proxy_preflight_enabled", true),
		PreflightTimeout:      timeout,
		PreflightMaxLatencyMs: integer("proxy_preflight_max_latency_ms", 5000),
		PreflightURLs:         urls,
	}
}

// LoadWorkerProxyPolicy loads the policy from the default enabled proxy provider.
func LoadWorkerProxyPolicy() WorkerProxyPolicy {
	enabled := ListEnabledSettings("proxy")
	if len(enabled) == 0 {
		return WorkerProxyPolicyFromConfig(nil)
	}
	return WorkerProxyPolicyFromConfig(enabled[0].Config)
}

// ProxyProbeResult mirrors core.worker_proxy.ProxyProbeResult.
type ProxyProbeResult struct {
	ExitIP    string
	LatencyMs int
	Endpoint  string
	Country   string
}

func extractExitIP(text string) (string, error) {
	candidates := []string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ip=") {
			candidates = append(candidates, strings.TrimSpace(strings.TrimPrefix(line, "ip=")))
		}
	}
	var data map[string]any
	if json.Unmarshal([]byte(text), &data) == nil {
		candidates = append(candidates, core.Str(data["ip"]), core.Str(data["origin"]))
	}
	candidates = append(candidates, strings.TrimSpace(text))
	for _, cand := range candidates {
		value := strings.TrimSpace(strings.Split(cand, ",")[0])
		if ip := net.ParseIP(value); ip != nil {
			return ip.String(), nil
		}
	}
	return "", errors.New("出口检测接口未返回有效 IP")
}

func extractCountry(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "loc=") {
			value := strings.ToUpper(strings.TrimSpace(strings.SplitN(line, "=", 2)[1]))
			if len(value) == 2 && isAlpha(value) {
				return value
			}
		}
	}
	var data map[string]any
	if json.Unmarshal([]byte(text), &data) == nil {
		for _, key := range []string{"countryCode", "country_code", "country"} {
			value := strings.ToUpper(strings.TrimSpace(core.Str(data[key])))
			if len(value) == 2 && isAlpha(value) {
				return value
			}
		}
	}
	return ""
}

func isAlpha(s string) bool {
	for _, c := range s {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return s != ""
}

// ProbeProxy mirrors core.worker_proxy.probe_proxy.
func ProbeProxy(proxyURL string, policy *WorkerProxyPolicy) (*ProxyProbeResult, error) {
	if policy == nil {
		p := LoadWorkerProxyPolicy()
		policy = &p
	}
	effective := ChainProxyURL(proxyURL)
	if effective == "" {
		effective = proxyURL
	}
	preflightURLs := policy.PreflightURLs
	if len(preflightURLs) == 0 {
		preflightURLs = DefaultProxyProbeURLs
	}
	type probeOutcome struct {
		result  *ProxyProbeResult
		failure string
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	outcomes := make(chan probeOutcome, len(preflightURLs))
	for _, endpoint := range preflightURLs {
		endpoint := endpoint
		go func() {
			started := time.Now()
			parsed, err := url.Parse(effective)
			if err != nil {
				outcomes <- probeOutcome{failure: fmt.Sprintf("%s: %v", hostOf(endpoint), err)}
				return
			}
			transport := &http.Transport{Proxy: http.ProxyURL(parsed), DisableKeepAlives: true}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: time.Duration(policy.PreflightTimeout * float64(time.Second))}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				outcomes <- probeOutcome{failure: fmt.Sprintf("%s: %v", hostOf(endpoint), err)}
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				safeMessage := sanitizeProxyError(err.Error(), proxyURL, effective)
				outcomes <- probeOutcome{failure: fmt.Sprintf("%s: %s", hostOf(endpoint), safeMessage)}
				return
			}
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				outcomes <- probeOutcome{failure: fmt.Sprintf("%s: HTTP %d", hostOf(endpoint), resp.StatusCode)}
				return
			}
			latency := int(time.Since(started).Milliseconds())
			exitIP, err := extractExitIP(string(bodyBytes))
			if err != nil {
				outcomes <- probeOutcome{failure: fmt.Sprintf("%s: %v", hostOf(endpoint), err)}
				return
			}
			if policy.PreflightMaxLatencyMs > 0 && latency > policy.PreflightMaxLatencyMs {
				outcomes <- probeOutcome{failure: fmt.Sprintf("%s: 延迟 %dms 超过上限 %dms", hostOf(endpoint), latency, policy.PreflightMaxLatencyMs)}
				return
			}
			outcomes <- probeOutcome{result: &ProxyProbeResult{ExitIP: exitIP, LatencyMs: latency, Endpoint: endpoint, Country: extractCountry(string(bodyBytes))}}
		}()
	}
	var failures []string
	for range preflightURLs {
		outcome := <-outcomes
		if outcome.result != nil {
			cancel()
			return outcome.result, nil
		}
		failures = append(failures, outcome.failure)
	}
	if len(failures) == 0 {
		return nil, errors.New("代理预检失败")
	}
	return nil, errors.New(strings.Join(failures, "；"))
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return raw
}

// ChainProxyURL relays an upstream proxy through the configured front proxy.
// When no front proxy is configured the upstream URL is returned unchanged.
func ChainProxyURL(proxy string) string {
	front := strings.TrimSpace(FrontProxyURL())
	if front == "" || strings.TrimSpace(proxy) == "" {
		return proxy
	}
	return chainThroughFront(front, proxy)
}

func sanitizeProxyError(message, rawProxy, effectiveProxy string) string {
	secrets := []string{}
	for _, raw := range []string{rawProxy, effectiveProxy} {
		if raw == "" {
			continue
		}
		masked := raw
		if u, err := url.Parse(raw); err == nil && u.User != nil {
			host := u.Hostname()
			if port := u.Port(); port != "" {
				host = host + ":" + port
			}
			masked = u.Scheme + "://***:***@" + host + u.EscapedPath()
			if pass, ok := u.User.Password(); ok && pass != "" {
				secrets = append(secrets, pass)
			}
			if user := u.User.Username(); user != "" {
				secrets = append(secrets, user)
			}
		}
		message = strings.ReplaceAll(message, raw, masked)
		secrets = append(secrets, raw)
	}
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "***")
		}
	}
	return message
}

// MaskProxyURL masks credentials in a proxy URL.
func MaskProxyURL(proxyURL string) string {
	text := strings.TrimSpace(proxyURL)
	if text == "" {
		return ""
	}
	if described := DescribeChainProxyURL(text); described != "" {
		return described
	}
	u, err := url.Parse(text)
	if err != nil || u.User == nil {
		return text
	}
	host := u.Hostname()
	port := u.Port()
	if port != "" {
		host = host + ":" + port
	}
	return u.Scheme + "://***:***@" + host + u.EscapedPath()
}
