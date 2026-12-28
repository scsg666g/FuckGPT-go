package tasks

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

const (
	proxyModeDirect       = "direct"
	proxyModeManual       = "manual"
	proxyModeProxyService = "proxy_service"
	proxyModeFollow       = "follow_platform"
	proxyModeFront        = "front_proxy"
)

func normalizeProxyMode(value, defaultMode string) string {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch mode {
	case proxyModeDirect, proxyModeManual, proxyModeProxyService, proxyModeFollow, proxyModeFront:
		return mode
	case "front", "前置代理":
		return proxyModeFront
	}
	if defaultMode == "" {
		return proxyModeDirect
	}
	return defaultMode
}

func resolveProxyByMode(mode, manualProxy, followProxy string, proxyGetter func() string) string {
	resolvedMode := normalizeProxyMode(mode, proxyModeDirect)
	var proxy string
	switch resolvedMode {
	case proxyModeManual:
		proxy = strings.TrimSpace(manualProxy)
	case proxyModeProxyService:
		if proxyGetter != nil {
			proxy = strings.TrimSpace(proxyGetter())
		}
	case proxyModeFollow:
		proxy = strings.TrimSpace(followProxy)
	case proxyModeFront:
		proxy = strings.TrimSpace(providers.FrontProxyURL())
	default:
		return ""
	}
	if proxy == "" {
		return ""
	}
	return strings.TrimSpace(providers.ChainProxyURL(proxy))
}

func maskProxyURL(proxyURL string) string {
	if described := providers.DescribeChainProxyURL(strings.TrimSpace(proxyURL)); described != "" {
		return described
	}
	return providers.MaskProxyURL(proxyURL)
}

// resolveRegistrationProxyForPlatform mirrors _resolve_registration_proxy_for_platform.
func resolveRegistrationProxyForPlatform(platformName, explicitProxy string, proxyGetter func() string) string {
	normalizedExplicit := strings.TrimSpace(explicitProxy)
	if strings.ToLower(strings.TrimSpace(platformName)) == "chatgpt" {
		return normalizedExplicit
	}
	if normalizedExplicit != "" {
		return normalizedExplicit
	}
	if proxyGetter != nil {
		return proxyGetter()
	}
	return ""
}

func registrationPlatformProxy(payload map[string]any, proxyGetter func() string) (string, string) {
	explicitProxy := strings.TrimSpace(core.Str(payload["proxy"]))
	modeDefault := proxyModeDirect
	if explicitProxy != "" {
		modeDefault = proxyModeManual
	}
	mode := normalizeProxyMode(core.Str(payload["platform_proxy_mode"]), modeDefault)
	if mode == proxyModeProxyService {
		return "", mode
	}
	manualProxy := strings.TrimSpace(core.Str(payload["platform_proxy_value"]))
	if manualProxy == "" {
		manualProxy = explicitProxy
	}
	return resolveProxyByMode(mode, manualProxy, "", proxyGetter), mode
}

// ---- static/dynamic proxy pool getter mirroring core.proxy_pool ----

var (
	proxyPoolIndex uint64
	proxiesMu      sync.Mutex
)

type staticProxy struct {
	URL      string
	Region   string
	Success  int
	Fail     int
	IsActive bool
}

func defaultProxyGetter() string {
	if dynamic := strings.TrimSpace(providers.GetDynamicProxy(nil)); dynamic != "" {
		return dynamic
	}
	rows, err := core.QueryAll("SELECT url, region, success_count, fail_count, is_active FROM proxies WHERE is_active=1")
	if err != nil || len(rows) == 0 {
		return ""
	}
	pool := make([]staticProxy, 0, len(rows))
	for _, row := range rows {
		pool = append(pool, staticProxy{
			URL:      core.Str(row["url"]),
			Region:   core.Str(row["region"]),
			Success:  core.ToInt(row["success_count"], 0),
			Fail:     core.ToInt(row["fail_count"], 0),
			IsActive: core.Truthy(row["is_active"]),
		})
	}
	sort.SliceStable(pool, func(i, j int) bool {
		ti := float64(pool[i].Success) / math.Max(float64(pool[i].Success+pool[i].Fail), 1)
		tj := float64(pool[j].Success) / math.Max(float64(pool[j].Success+pool[j].Fail), 1)
		return ti > tj
	})
	proxiesMu.Lock()
	idx := int(atomic.AddUint64(&proxyPoolIndex, 1) - 1)
	proxiesMu.Unlock()
	return pool[idx%len(pool)].URL
}

func reportProxySuccess(url string) {
	if strings.TrimSpace(url) == "" {
		return
	}
	_, _ = core.DB().Exec("UPDATE proxies SET success_count=success_count+1, last_checked=? WHERE url=?", core.NowDB(), url)
}

func reportProxyFailure(url string) {
	if strings.TrimSpace(url) == "" {
		return
	}
	_, _ = core.DB().Exec("UPDATE proxies SET fail_count=fail_count+1, last_checked=? WHERE url=?", core.NowDB(), url)
	_, _ = core.DB().Exec("UPDATE proxies SET is_active=0 WHERE url=? AND success_count=0 AND fail_count>=5", url)
}

// ---- worker-owned proxy leases (providers.WorkerProxyManager) ----

type workerProxyLease struct {
	lease *providers.ProxyLease
}

func acquireWorkerProxyLease(scopeID string, logFn func(string), cancelCheck func() bool, policy providers.WorkerProxyPolicy) (*workerProxyLease, error) {
	opts := providers.WorkerProxyAcquireOptions{
		Getter:      defaultProxyGetter,
		LogFn:       logFn,
		CancelCheck: cancelCheck,
		Policy:      &policy,
	}
	lease, err := providers.WorkerProxyManagerInstance().Acquire(scopeID, opts)
	if err != nil {
		return nil, err
	}
	return &workerProxyLease{lease: lease}, nil
}

func (l *workerProxyLease) URL() string {
	if l == nil || l.lease == nil {
		return ""
	}
	return l.lease.URL
}

func (l *workerProxyLease) ReportSuccess() {
	if l == nil || l.lease == nil {
		return
	}
	l.lease.ReportSuccess()
}

func (l *workerProxyLease) ReportFailure() {
	if l == nil || l.lease == nil {
		return
	}
	l.lease.ReportFailure()
}

func (l *workerProxyLease) Release() {
	if l == nil || l.lease == nil {
		return
	}
	l.lease.Release()
}

func clearWorkerProxyScope(scopeID string) {
	providers.WorkerProxyManagerInstance().ClearScope(scopeID)
}

// ---- network retry classification ----

func isRetryableNetworkError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, token := range []string{
		"proxyerror", "proxy error", "proxy", "timed out", "timeout", "超时", "connection",
		"connectionerror", "connection reset", "connection aborted", "remote end closed",
		"eof occurred", "temporary failure", "network", "网络", "ssl", "tls", "503",
		"service unavailable", "bad gateway", "502", "504", "无法连接", "连接失败", "连接被拒绝",
		"no route to host", "name resolution", "getaddrinfo",
		// Cloudflare/WAF proxy exit rejection: retry with a fresh exit IP
		// instead of treating the account credentials as invalid.
		"http 403", "403 forbidden", "cloudflare", "just a moment",
	} {
		if strings.Contains(text, token) {
			return true
		}
	}
	return false
}

func sleepCancelable(seconds float64, cancelCheck func() bool) bool {
	deadline := time.Now().Add(time.Duration(math.Max(seconds, 0) * float64(time.Second)))
	for time.Now().Before(deadline) {
		if cancelCheck != nil && cancelCheck() {
			return true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		sleep := 200 * time.Millisecond
		if remaining < sleep {
			sleep = remaining
		}
		time.Sleep(sleep)
	}
	if cancelCheck != nil && cancelCheck() {
		return true
	}
	return false
}

func formatBytes(value int) string {
	size := math.Max(float64(value), 0)
	units := []string{"B", "KB", "MB", "GB"}
	for _, unit := range units {
		if size < 1024 || unit == "GB" {
			if unit == "B" {
				return fmt.Sprintf("%d %s", int(size), unit)
			}
			return fmt.Sprintf("%.2f %s", size, unit)
		}
		size /= 1024.0
	}
	return fmt.Sprintf("%.2f GB", size)
}

func resolvePostRegistration2FAProxy(mode, registrationProxy string) (string, string, error) {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	switch normalized {
	case "", "follow", "follow_platform", "registration", "platform":
		return registrationProxy, "follow_platform", nil
	case "direct", "none", "off":
		return "", "direct", nil
	case "front_proxy", "front", "前置代理":
		front := strings.TrimSpace(providers.FrontProxyURL())
		if front == "" {
			return "", "", fmt.Errorf("2FA 代理模式为前置代理，但系统设置中未配置前置代理")
		}
		return front, "front_proxy", nil
	}
	return "", "", fmt.Errorf("不支持的 2FA 代理模式: %s", mode)
}
