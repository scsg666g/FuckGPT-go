package providers

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ProxyAcquireError mirrors core.worker_proxy.ProxyAcquireError.
type ProxyAcquireError struct {
	Message string
}

func (e *ProxyAcquireError) Error() string { return e.Message }

// WorkerProxyAcquireOptions configures WorkerProxyManager.Acquire.
type WorkerProxyAcquireOptions struct {
	Getter      func() string
	LogFn       func(string)
	CancelCheck func() bool
	Policy      *WorkerProxyPolicy
}

// ProxyLease mirrors core.worker_proxy.ProxyLease.
type ProxyLease struct {
	Manager     *WorkerProxyManager
	URL         string
	UpstreamURL string
	Key         string
	ScopeID     string
	Probe       *ProxyProbeResult

	mu       sync.Mutex
	released bool
}

func (l *ProxyLease) ReportSuccess() {
	if l != nil && l.UpstreamURL != "" {
		ProxyPoolInstance().ReportSuccess(l.UpstreamURL)
	}
}

func (l *ProxyLease) ReportFailure() {
	if l != nil && l.UpstreamURL != "" {
		ProxyPoolInstance().ReportFail(l.UpstreamURL)
	}
}

func (l *ProxyLease) Release() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return
	}
	l.released = true
	l.mu.Unlock()
	if l.Manager != nil {
		l.Manager.Release(l)
	}
}

// WorkerProxyManager mirrors core.worker_proxy.WorkerProxyManager.
type WorkerProxyManager struct {
	// ProviderKey optionally overrides the default enabled proxy provider key.
	ProviderKey string

	mu          sync.Mutex
	fetchMu     sync.Mutex
	active      map[string]bool
	usedByScope map[string]map[string]bool
}

func NewWorkerProxyManager() *WorkerProxyManager {
	return &WorkerProxyManager{
		active:      map[string]bool{},
		usedByScope: map[string]map[string]bool{},
	}
}

var defaultWorkerProxyManager = NewWorkerProxyManager()

// DefaultWorkerProxyManager is the process singleton.
var DefaultWorkerProxyManager = defaultWorkerProxyManager

// WorkerProxyManagerInstance returns the process WorkerProxyManager singleton.
func WorkerProxyManagerInstance() *WorkerProxyManager { return defaultWorkerProxyManager }

func (m *WorkerProxyManager) providerKey() string {
	if m.ProviderKey != "" {
		return m.ProviderKey
	}
	return DefaultProviderKey("proxy", true)
}

func proxyEndpointKey(rawURL string, uniqueByEndpoint bool) string {
	if !uniqueByEndpoint {
		return ""
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(rawURL))
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if host == "" {
		return strings.ToLower(strings.TrimSpace(rawURL))
	}
	if port := parsed.Port(); port != "" {
		return host + ":" + port
	}
	return host
}

func (m *WorkerProxyManager) acquireLockedKey(key string) (duplicate bool) {
	if key == "" {
		return false
	}
	if m.active[key] {
		return true
	}
	return false
}

func (m *WorkerProxyManager) Acquire(scopeID string, opts WorkerProxyAcquireOptions) (*ProxyLease, error) {
	policy := opts.Policy
	if policy == nil {
		loaded := LoadWorkerProxyPolicy()
		policy = &loaded
	}
	getter := opts.Getter
	if getter == nil {
		getter = func() string { return ProxyPoolInstance().GetNext("") }
	}
	uniqueByEndpoint := m.providerKey() != "rotating_gateway"
	scopeID = strings.TrimSpace(scopeID)
	if scopeID == "" {
		scopeID = "global"
	}
	lastReason := "代理服务未返回可用代理"
	maxAttempts := policy.AcquireMaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if opts.CancelCheck != nil && opts.CancelCheck() {
			return nil, errors.New("任务已取消")
		}
		proxy := ""
		func() {
			m.fetchMu.Lock()
			defer m.fetchMu.Unlock()
			defer func() {
				if recovered := recover(); recovered != nil {
					proxy = ""
					lastReason = fmt.Sprintf("%v", recovered)
				}
			}()
			proxy = strings.TrimSpace(getter())
		}()
		key := ""
		if proxy != "" {
			key = proxyEndpointKey(proxy, uniqueByEndpoint)
		}
		duplicate := false
		if proxy != "" {
			m.mu.Lock()
			used := m.usedByScope[scopeID]
			if used == nil {
				used = map[string]bool{}
				m.usedByScope[scopeID] = used
			}
			duplicate = key != "" && (m.active[key] || used[key])
			if !duplicate && key != "" {
				m.active[key] = true
				used[key] = true
			}
			m.mu.Unlock()
		}
		if proxy != "" && !duplicate {
			var probe *ProxyProbeResult
			var probeErr error
			if policy.PreflightEnabled {
				probe, probeErr = ProbeProxy(proxy, policy)
			}
			if probeErr != nil {
				if key != "" {
					m.mu.Lock()
					delete(m.active, key)
					m.mu.Unlock()
				}
				lastReason = fmt.Sprintf("代理预检失败 %s: %v", key, probeErr)
			} else {
				if probe != nil && UnsupportedOpenAIRegions[strings.ToUpper(probe.Country)] {
					if key != "" {
						m.mu.Lock()
						delete(m.active, key)
						m.mu.Unlock()
					}
					lastReason = fmt.Sprintf("代理出口地区不受支持 %s (%s)", probe.Country, probe.ExitIP)
					probe = nil
				} else {
					if probe != nil && opts.LogFn != nil {
						opts.LogFn(fmt.Sprintf("代理预检成功: 节点=%s，出口=%s，延迟=%dms", key, probe.ExitIP, probe.LatencyMs))
					}
					effective := ChainProxyURL(proxy)
					if effective == "" {
						effective = proxy
					}
					return &ProxyLease{
						Manager: m, URL: effective, UpstreamURL: proxy, Key: key, ScopeID: scopeID, Probe: probe,
					}, nil
				}
			}
		}
		if duplicate {
			lastReason = fmt.Sprintf("提取到重复代理节点 %s", key)
		}
		if opts.LogFn != nil {
			opts.LogFn(fmt.Sprintf("%s，%s 后重新提取 (%d/%d)", lastReason, floatG(policy.AcquireRetryDelay), attempt, maxAttempts))
		}
		if attempt < maxAttempts && policy.AcquireRetryDelay > 0 {
			time.Sleep(time.Duration(policy.AcquireRetryDelay * float64(time.Second)))
		}
	}
	return nil, &ProxyAcquireError{Message: "代理获取失败: " + lastReason}
}

func (m *WorkerProxyManager) Release(lease *ProxyLease) {
	if lease == nil || lease.Key == "" {
		return
	}
	m.mu.Lock()
	delete(m.active, lease.Key)
	m.mu.Unlock()
}

func (m *WorkerProxyManager) ClearScope(scopeID string) {
	scopeID = strings.TrimSpace(scopeID)
	if scopeID == "" {
		scopeID = "global"
	}
	m.mu.Lock()
	delete(m.usedByScope, scopeID)
	m.mu.Unlock()
}
