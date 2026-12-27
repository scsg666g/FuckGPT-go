package providers

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
)

func init() {
	RegisterProxyFactory("api_extract", func(config map[string]any) (ProxyProvider, error) {
		return newAPIExtractProvider(config)
	})
	RegisterProxyFactory("rotating_gateway", func(config map[string]any) (ProxyProvider, error) {
		gateway := pyStr(config["proxy_gateway_url"])
		if gateway == "" {
			return nil, errors.New("旋转代理未配置网关地址")
		}
		return &rotatingGatewayProvider{gatewayURL: gateway}, nil
	})
}

// ---------- api_extract ----------

var proxyLineRe = regexp.MustCompile(`^[\w.\-]+:\d+`)

type apiExtractProvider struct {
	apiURL   string
	protocol string
	username string
	password string
	timeout  int

	mu    sync.Mutex
	cache []string
}

func newAPIExtractProvider(config map[string]any) (*apiExtractProvider, error) {
	apiURL := pyStr(config["proxy_api_url"])
	if apiURL == "" {
		return nil, errors.New("动态代理未配置 API URL")
	}
	protocol := pyStr(config["proxy_protocol"])
	if protocol == "" {
		protocol = "http"
	}
	return &apiExtractProvider{
		apiURL:   apiURL,
		protocol: protocol,
		username: pyStr(config["proxy_username"]),
		password: pyStr(config["proxy_password"]),
		timeout:  10,
	}, nil
}

func (p *apiExtractProvider) fetch() []string {
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true}
	if front := FrontProxyURL(); front != "" {
		if parsed, err := url.Parse(front); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	client := &http.Client{Transport: transport, Timeout: time.Duration(p.timeout) * time.Second}
	req, err := http.NewRequest(http.MethodGet, p.apiURL, nil)
	if err != nil {
		log.Printf("[ProxyProvider] API 请求失败: %v", err)
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[ProxyProvider] API 请求失败: %v", err)
		return nil
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if rerr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("[ProxyProvider] API 请求失败: HTTP %d", resp.StatusCode)
		return nil
	}
	text := strings.TrimSpace(string(body))
	normalizeList := func(items []any) []string {
		out := []string{}
		for _, item := range items {
			if !pyTruthyValue(item) {
				continue
			}
			out = append(out, p.normalize(pyStr(item)))
		}
		return out
	}
	if payload, perr := decodeJSONAnyNumber(text); perr == nil {
		switch data := payload.(type) {
		case []any:
			return normalizeList(data)
		case map[string]any:
			for _, key := range []string{"data", "proxies", "list", "proxy_list", "result"} {
				if items, ok := data[key].([]any); ok {
					return normalizeList(items)
				}
			}
		}
	}
	lines := strings.Split(text, "\n")
	result := []string{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || !p.looksLikeProxy(line) {
			continue
		}
		result = append(result, p.normalize(line))
	}
	return result
}

func (p *apiExtractProvider) looksLikeProxy(line string) bool {
	if strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://") ||
		strings.HasPrefix(line, "socks5://") || strings.HasPrefix(line, "socks4://") {
		return true
	}
	return proxyLineRe.MatchString(line)
}

func (p *apiExtractProvider) normalize(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") ||
		strings.HasPrefix(raw, "socks5://") || strings.HasPrefix(raw, "socks4://") {
		return raw
	}
	if p.username != "" && p.password != "" {
		return fmt.Sprintf("%s://%s:%s@%s", p.protocol, p.username, p.password, raw)
	}
	return fmt.Sprintf("%s://%s", p.protocol, raw)
}

func (p *apiExtractProvider) GetProxy() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.cache) == 0 {
		p.cache = p.fetch()
	}
	if len(p.cache) > 0 {
		item := p.cache[0]
		p.cache = p.cache[1:]
		return item, nil
	}
	return "", nil
}

// ---------- rotating_gateway ----------

type rotatingGatewayProvider struct {
	gatewayURL string
}

func (p *rotatingGatewayProvider) GetProxy() (string, error) {
	if p.gatewayURL == "" {
		return "", nil
	}
	return p.gatewayURL, nil
}

// ---------- dynamic proxy facade ----------

// GetDynamicProxy mirrors core.proxy_providers.get_dynamic_proxy.
func GetDynamicProxy(extra map[string]any) string {
	settings := ListEnabledSettings("proxy")
	for _, setting := range settings {
		if !setting.Enabled {
			continue
		}
		merged := map[string]any{}
		for k, v := range setting.Config {
			merged[k] = v
		}
		for k, v := range setting.Auth {
			merged[k] = v
		}
		for k, v := range extra {
			merged[k] = v
		}
		provider, err := CreateProxyProvider(setting.ProviderKey, merged)
		if err != nil {
			continue
		}
		proxy, err := provider.GetProxy()
		if err == nil && proxy != "" {
			return proxy
		}
	}
	return ""
}

// ---------- static proxy pool ----------

type staticProxy struct {
	URL          string
	Region       string
	SuccessCount int
	FailCount    int
}

// ProxyPool mirrors core.proxy_pool.ProxyPool.
type ProxyPool struct {
	mu    sync.Mutex
	index int
}

func NewProxyPool() *ProxyPool { return &ProxyPool{} }

var defaultProxyPool = NewProxyPool()

// ProxyPoolInstance returns the process proxy pool singleton.
func ProxyPoolInstance() *ProxyPool { return defaultProxyPool }

// GetNext selects the next proxy: dynamic provider first, then static pool ordered by success rate.
func (p *ProxyPool) GetNext(region string) string {
	if dynamic := GetDynamicProxy(nil); dynamic != "" {
		return dynamic
	}
	rows, err := core.QueryAll("SELECT url, region, success_count, fail_count FROM proxies WHERE is_active=1")
	if err != nil || len(rows) == 0 {
		return ""
	}
	all := make([]staticProxy, 0, len(rows))
	for _, row := range rows {
		all = append(all, staticProxy{
			URL:          core.Str(row["url"]),
			Region:       core.Str(row["region"]),
			SuccessCount: core.ToInt(row["success_count"], 0),
			FailCount:    core.ToInt(row["fail_count"], 0),
		})
	}
	pool := make([]staticProxy, 0, len(all))
	if region != "" {
		for _, item := range all {
			if item.Region == region {
				pool = append(pool, item)
			}
		}
	}
	if len(pool) == 0 {
		pool = all
	}
	ratio := func(item staticProxy) float64 {
		denom := item.SuccessCount + item.FailCount
		if denom < 1 {
			denom = 1
		}
		return float64(item.SuccessCount) / float64(denom)
	}
	// stable insertion sort descending by success ratio to mirror Python sorted(reverse=True)
	for i := 1; i < len(pool); i++ {
		for j := i; j > 0 && ratio(pool[j]) > ratio(pool[j-1]); j-- {
			pool[j], pool[j-1] = pool[j-1], pool[j]
		}
	}
	p.mu.Lock()
	idx := p.index % len(pool)
	p.index++
	p.mu.Unlock()
	return pool[idx].URL
}

func (p *ProxyPool) ReportSuccess(url string) {
	_, _ = core.DB().Exec("UPDATE proxies SET success_count = success_count + 1, last_checked = ? WHERE url = ?", core.NowDB(), url)
}

func (p *ProxyPool) ReportFail(url string) {
	_, _ = core.DB().Exec("UPDATE proxies SET fail_count = fail_count + 1, last_checked = ? WHERE url = ?", core.NowDB(), url)
	_, _ = core.DB().Exec("UPDATE proxies SET is_active = 0 WHERE url = ? AND fail_count > 0 AND success_count = 0 AND fail_count >= 5", url)
}

func (p *ProxyPool) CheckAll() map[string]int {
	rows, err := core.QueryAll("SELECT url FROM proxies")
	if err != nil {
		return map[string]int{"ok": 0, "fail": 0}
	}
	results := map[string]int{"ok": 0, "fail": 0}
	for _, row := range rows {
		proxyURL := core.Str(row["url"])
		ok := false
		if parsed, perr := url.Parse(proxyURL); perr == nil {
			transport := &http.Transport{Proxy: http.ProxyURL(parsed), DisableKeepAlives: true}
			client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
			resp, rerr := client.Get("https://httpbin.org/ip")
			if rerr == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				ok = resp.StatusCode == 200
			}
			transport.CloseIdleConnections()
		}
		if ok {
			p.ReportSuccess(proxyURL)
			results["ok"]++
		} else {
			p.ReportFail(proxyURL)
			results["fail"]++
		}
	}
	return results
}
