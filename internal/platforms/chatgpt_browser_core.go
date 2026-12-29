package platforms

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	cdpNetwork "github.com/chromedp/cdproto/network"
	cdpRuntime "github.com/chromedp/cdproto/runtime"
	cdpStorage "github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
)

func listenTCP(addr string) (net.Listener, error) {
	return net.Listen("tcp", addr)
}

func chromeExecutable() (string, error) {
	if p := strings.TrimSpace(os.Getenv("CHROME_PATH")); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	candidates := []string{}
	switch runtime.GOOS {
	case "windows":
		candidates = append(candidates,
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			filepath.Join(localAppDataDir(), "Google", "Chrome", "Application", "chrome.exe"),
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		)
	case "darwin":
		candidates = append(candidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		)
	default:
		candidates = append(candidates,
			"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable",
			"/usr/bin/chromium", "/usr/bin/chromium-browser",
			"/snap/bin/chromium",
		)
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "msedge"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("未找到可用的 Chrome/Chromium 浏览器，请安装 Chrome 或设置环境变量 CHROME_PATH")
}

var evalAwaitPromise = func(p *cdpRuntime.EvaluateParams) *cdpRuntime.EvaluateParams {
	return p.WithAwaitPromise(true)
}

// withBrowser launches Chrome (or attaches to an existing CDP endpoint) and runs fn.
func withBrowser(proxy string, headless bool, userDataDir, cdpURL, userAgent string, fn func(ctx context.Context) error) error {
	profile := browserProfileForSeed(userAgent, "", browserProfileSeed(proxy, "", "", userDataDir))
	return withBrowserProfile(proxy, headless, userDataDir, cdpURL, profile, fn)
}

// withBrowserProfile is withBrowser plus coherent timezone/locale/UA/viewport
// overrides and a stable per-account profile directory.
func withBrowserProfile(proxy string, headless bool, userDataDir, cdpURL string, profile browserProfile, fn func(ctx context.Context) error) error {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	if profile.ViewportWidth <= 0 || profile.ViewportHeight <= 0 {
		profile.ViewportWidth, profile.ViewportHeight = 1280, 800
		profile.ScreenWidth, profile.ScreenHeight = 1280, 920
	}
	if profile.DeviceScaleFactor <= 0 {
		profile.DeviceScaleFactor = 1
	}
	var profileRelease func()
	if strings.TrimSpace(userDataDir) == "" && strings.TrimSpace(cdpURL) == "" {
		if dir, release := acquirePersistentBrowserProfile(profile.Key); dir != "" {
			userDataDir = dir
			profileRelease = release
			defer profileRelease()
		}
	}
	var allocCtx context.Context
	var allocCancel context.CancelFunc
	if strings.TrimSpace(cdpURL) != "" {
		allocCtx, allocCancel = chromedp.NewRemoteAllocator(parent, strings.TrimSpace(cdpURL))
	} else {
		exe, err := chromeExecutable()
		if err != nil {
			return err
		}
		opts := []chromedp.ExecAllocatorOption{
			chromedp.ExecPath(exe),
			chromedp.NoFirstRun,
			chromedp.NoDefaultBrowserCheck,
			chromedp.Flag("disable-blink-features", "AutomationControlled"),
			chromedp.Flag("window-size", fmt.Sprintf("%d,%d", profile.ViewportWidth, profile.ViewportHeight)),
		}
		if os.Getenv("BROWSER_DISABLE_GPU") == "1" {
			opts = append(opts, chromedp.Flag("disable-gpu", true))
		}
		// Linux containers commonly run as root and need no-sandbox; desktop
		// Windows/macOS sessions should keep the normal renderer sandbox.
		if os.Getenv("BROWSER_NO_SANDBOX") == "1" || (runtime.GOOS == "linux" && os.Getenv("BROWSER_NO_SANDBOX") != "0") {
			opts = append(opts, chromedp.Flag("no-sandbox", true))
		}
		if runtime.GOOS == "linux" && os.Getenv("BROWSER_DISABLE_DEV_SHM") != "0" {
			opts = append(opts, chromedp.Flag("disable-dev-shm-usage", true))
		}
		opts = append(opts, browserOptimizationFlags()...)
		if strings.TrimSpace(userDataDir) == "" && strings.TrimSpace(cdpURL) == "" && strings.TrimSpace(os.Getenv("BROWSER_DISABLE_CACHE")) != "1" {
			cacheDir := browserCacheDir()
			if mkErr := os.MkdirAll(cacheDir, 0o755); mkErr == nil {
				opts = append(opts,
					chromedp.Flag("disk-cache-dir", cacheDir),
					chromedp.Flag("disk-cache-size", "134217728"),
				)
			}
		}
		if headless {
			opts = append(opts, chromedp.Headless)
		} else {
			opts = append(opts, chromedp.Flag("headless", false))
		}
		if strings.TrimSpace(proxy) != "" {
			opts = append(opts, chromedp.ProxyServer(strings.TrimSpace(proxy)))
		}
		if strings.TrimSpace(userDataDir) != "" {
			_ = os.MkdirAll(userDataDir, 0o755)
			opts = append(opts, chromedp.UserDataDir(userDataDir))
		}
		if strings.TrimSpace(profile.UserAgent) != "" {
			opts = append(opts, chromedp.UserAgent(profile.UserAgent))
		}
		allocCtx, allocCancel = chromedp.NewExecAllocator(parent, opts...)
	}
	defer allocCancel()
	ctx, ctxCancel := chromedp.NewContext(allocCtx)
	defer ctxCancel()
	// Do NOT pass a timeout context to the first chromedp.Run: chromedp binds
	// the allocated browser/tab lifetime to that first context. A 45s startup
	// timeout silently killed the whole browser mid-registration (OTP wait or
	// account creation), producing "context canceled" failures.
	if err := chromedp.Run(ctx); err != nil {
		return fmt.Errorf("启动 Chrome 失败: %w", err)
	}
	applyBrowserProfile(ctx, profile)
	applyBrowserNetworkBlocking(ctx)
	return fn(ctx)
}

// ---------------------------------------------------------------------------
// Browser page helpers
// ---------------------------------------------------------------------------

type browserPage struct {
	ctx           context.Context
	humanBaseline float64
	mouseX        float64
	mouseY        float64
	mouseReady    bool
}

type browserFetchResult struct {
	OK      bool
	Status  int
	URL     string
	Headers map[string]string
	Text    string
	Data    map[string]any
}

const browserFetchJS = `(async (args) => {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(new Error('fetch timeout after ' + args.timeoutMs + 'ms')), args.timeoutMs);
  try {
    const resp = await fetch(args.url, {
      method: args.method,
      headers: args.headers || {},
      body: args.body === null ? undefined : args.body,
      redirect: args.redirect,
      credentials: 'include',
      signal: controller.signal,
    });
    const respHeaders = {};
    resp.headers.forEach((v, k) => { respHeaders[k] = v; });
    let text = '';
    try { text = await resp.text(); } catch {}
    let data = null;
    try { data = JSON.parse(text); } catch {}
    return { ok: resp.ok, status: resp.status, url: resp.url || args.url, headers: respHeaders, text, data };
  } catch (e) {
    return { ok: false, status: 0, url: args.url, headers: {}, text: String(e && e.message || e), data: null };
  } finally {
    clearTimeout(timer);
  }
})(%s)`

func (p *browserPage) fetch(rawurl, method string, headers map[string]string, body string, redirect string, timeoutMs int) browserFetchResult {
	if method == "" {
		method = "GET"
	}
	if redirect == "" {
		redirect = "manual"
	}
	if timeoutMs <= 0 {
		timeoutMs = 30000
	}
	if headers == nil {
		headers = map[string]string{}
	}
	args := map[string]any{
		"url": rawurl, "method": method, "headers": headers,
		"redirect": redirect, "timeoutMs": timeoutMs,
	}
	if body != "" {
		args["body"] = body
	} else {
		args["body"] = nil
	}
	encoded, _ := json.Marshal(args)
	expr := fmt.Sprintf(browserFetchJS, string(encoded))
	ctx, cancel := context.WithTimeout(p.ctx, time.Duration(timeoutMs+15000)*time.Millisecond)
	defer cancel()
	var raw map[string]any
	if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &raw, evalAwaitPromise)); err != nil {
		return browserFetchResult{Status: 0, URL: rawurl, Headers: map[string]string{}, Text: err.Error()}
	}
	out := browserFetchResult{URL: rawurl, Headers: map[string]string{}, Data: map[string]any{}}
	out.OK = coreTruthy(raw["ok"])
	out.Status = intOf(raw["status"])
	out.URL = firstNonEmptyStr(raw["url"], rawurl)
	out.Text = strVal(raw["text"])
	if hdrs, ok := raw["headers"].(map[string]any); ok {
		for k, v := range hdrs {
			out.Headers[strings.ToLower(k)] = strVal(v)
		}
	}
	if data, ok := raw["data"].(map[string]any); ok {
		out.Data = data
	} else if out.Text != "" {
		parsed := map[string]any{}
		if err := json.Unmarshal([]byte(out.Text), &parsed); err == nil {
			out.Data = parsed
		}
	}
	return out
}

func intOf(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	}
	return 0
}

func (p *browserPage) navigate(rawurl string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(p.ctx, timeout)
	defer cancel()
	err := chromedp.Run(ctx, chromedp.Navigate(rawurl))
	if err != nil {
		return err
	}
	// Wait until document is at least interactive.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		state, _ := p.evalString("document.readyState")
		if state == "interactive" || state == "complete" {
			return nil
		}
		humanShortPause(90, 220, nil)
	}
	return nil
}

func (p *browserPage) location() string {
	var current string
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.Location(&current)); err != nil {
		return ""
	}
	return current
}

func (p *browserPage) title() string {
	var title string
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.Title(&title)); err != nil {
		return ""
	}
	return title
}

func (p *browserPage) evalString(expr string) (string, error) {
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	var out string
	err := chromedp.Run(ctx, chromedp.Evaluate(expr, &out))
	return out, err
}

func (p *browserPage) evalValue(expr string, out any) error {
	return p.evalValueWithTimeout(expr, out, 15*time.Second)
}

func (p *browserPage) evalValueWithTimeout(expr string, out any, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(p.ctx, timeout)
	defer cancel()
	return chromedp.Run(ctx, chromedp.Evaluate(expr, out, evalAwaitPromise))
}

func (p *browserPage) bodyText() string {
	text, _ := p.evalString("(() => document.body ? (document.body.innerText || document.body.textContent || '') : '')()")
	return strings.TrimSpace(text)
}

func (p *browserPage) waitFor(jsPredicate string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var ok bool
		if err := p.evalValue(jsPredicate, &ok); err == nil && ok {
			return true
		}
		humanShortPause(120, 320, nil)
	}
	return false
}

func (p *browserPage) allCookies() []cookieSnapshot {
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	var cookies []*cdpNetwork.Cookie
	err := chromedp.Run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		list, err := cdpStorage.GetCookies().Do(c)
		if err != nil {
			return err
		}
		cookies = list
		return nil
	}))
	if err != nil {
		return nil
	}
	out := make([]cookieSnapshot, 0, len(cookies))
	for _, c := range cookies {
		if c == nil {
			continue
		}
		out = append(out, cookieSnapshot{Name: c.Name, Value: c.Value, Domain: strings.TrimPrefix(c.Domain, "."), Path: c.Path, HostOnly: !strings.HasPrefix(c.Domain, ".")})
	}
	return out
}

func (p *browserPage) cookieMap() map[string]string {
	out := map[string]string{}
	for _, c := range p.allCookies() {
		out[c.Name] = c.Value
	}
	return out
}

func (p *browserPage) cookieValueForURL(name, rawurl string) string {
	if p == nil || strings.TrimSpace(rawurl) == "" {
		return p.cookieValue(name)
	}
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	var value string
	err := chromedp.Run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		list, err := cdpNetwork.GetCookies().WithURLs([]string{rawurl}).Do(c)
		if err != nil {
			return err
		}
		for _, item := range list {
			if item != nil && item.Name == name && item.Value != "" {
				value = item.Value
				break
			}
		}
		return nil
	}))
	if err != nil {
		return ""
	}
	return value
}

func (p *browserPage) cookieValue(name string) string {
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	var value string
	err := chromedp.Run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		list, err := cdpStorage.GetCookies().Do(c)
		if err != nil {
			return err
		}
		for _, item := range list {
			if item != nil && item.Name == name && item.Value != "" {
				value = item.Value
			}
		}
		return nil
	}))
	if err != nil {
		return ""
	}
	return value
}

func (p *browserPage) setCookie(name, value, domain, path string, secure bool) {
	if name == "" || domain == "" {
		return
	}
	if path == "" {
		path = "/"
	}
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	_ = chromedp.Run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		action := cdpNetwork.SetCookie(name, value).WithDomain(domain).WithPath(path).WithSecure(secure)
		return action.Do(c)
	}))
}

func (p *browserPage) setCookieFromSnapshot(s cookieSnapshot) {
	secure := strings.HasPrefix(s.Domain, "") && true
	// Snapshot domain has no leading dot; detect domain cookie by double-checking stored name.
	_ = secure
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	_ = chromedp.Run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		return cdpNetwork.SetCookie(s.Name, s.Value).WithDomain(s.Domain).WithPath(firstNonEmptyStr(s.Path, "/")).Do(c)
	}))
}

// fillFirstJS is the last-resort DOM fill used only when CDP mouse/keyboard
// dispatch fails (for example, an element with no measurable box).
func (p *browserPage) fillFirstJS(selectors []string, value string) bool {
	if len(selectors) == 0 {
		return false
	}
	selJSON, _ := json.Marshal(selectors)
	valJSON, _ := json.Marshal(value)
	expr := fmt.Sprintf(`(() => {
  const selectors = %s;
  const value = %s;
  const setVal = (el) => {
    const proto = Object.getPrototypeOf(el);
    const desc = Object.getOwnPropertyDescriptor(proto, 'value');
    if (desc && desc.set) { desc.set.call(el, value); } else { el.value = value; }
    el.dispatchEvent(new Event('input', {bubbles: true}));
    el.dispatchEvent(new Event('change', {bubbles: true}));
  };
  for (const sel of selectors) {
    let list = [];
    try { list = Array.from(document.querySelectorAll(sel)); } catch (e) { continue; }
    for (const el of list) {
      const rect = el.getBoundingClientRect();
      const style = window.getComputedStyle(el);
      if (rect.width > 0 && rect.height > 0 && style.display !== 'none' && style.visibility !== 'hidden' && !el.disabled) {
        el.focus();
        setVal(el);
        return true;
      }
    }
  }
  return false;
})()`, string(selJSON), string(valJSON))
	var ok bool
	if err := p.evalValue(expr, &ok); err != nil {
		return false
	}
	return ok
}

// clickFirstJS is the last-resort DOM click used only when CDP input fails.
func (p *browserPage) clickFirstJS(selectors []string) bool {
	if len(selectors) == 0 {
		return false
	}
	selJSON, _ := json.Marshal(selectors)
	expr := fmt.Sprintf(`(() => {
  const selectors = %s;
  for (const sel of selectors) {
    let list = [];
    try { list = Array.from(document.querySelectorAll(sel)); } catch (e) { continue; }
    for (const el of list) {
      const rect = el.getBoundingClientRect();
      const style = window.getComputedStyle(el);
      if (rect.width > 0 && rect.height > 0 && style.display !== 'none' && style.visibility !== 'hidden' && !el.disabled) {
        el.click();
        return true;
      }
    }
  }
  return false;
})()`, string(selJSON))
	var ok bool
	if err := p.evalValue(expr, &ok); err != nil {
		return false
	}
	return ok
}

// clickTextJS is the last-resort DOM click used only when CDP input fails.
func (p *browserPage) clickTextJS(texts []string) bool {
	if len(texts) == 0 {
		return false
	}
	textsJSON, _ := json.Marshal(texts)
	expr := fmt.Sprintf(`(() => {
  const texts = %s;
  const candidates = Array.from(document.querySelectorAll('button, a, [role="button"], input[type="submit"]'));
  for (const wanted of texts) {
    for (const el of candidates) {
      const rect = el.getBoundingClientRect();
      const style = window.getComputedStyle(el);
      if (!(rect.width > 0 && rect.height > 0 && style.display !== 'none' && style.visibility !== 'hidden')) continue;
      if (el.disabled) continue;
      const text = (el.innerText || el.value || el.textContent || '').trim();
      if (text === wanted || text.toLowerCase() === wanted.toLowerCase()) {
        el.click();
        return true;
      }
    }
  }
  return false;
})()`, string(textsJSON))
	var ok bool
	if err := p.evalValue(expr, &ok); err != nil {
		return false
	}
	return ok
}

func (p *browserPage) pressEnterOnJS(selector string) bool {
	selJSON, _ := json.Marshal(selector)
	expr := fmt.Sprintf(`(() => {
  const el = document.querySelector(%s);
  if (!el) return false;
  el.focus();
  const ev = new KeyboardEvent('keydown', {key: 'Enter', code: 'Enter', keyCode: 13, which: 13, bubbles: true});
  el.dispatchEvent(ev);
  const evUp = new KeyboardEvent('keyup', {key: 'Enter', code: 'Enter', keyCode: 13, which: 13, bubbles: true});
  el.dispatchEvent(evUp);
  return true;
})()`, string(selJSON))
	var ok bool
	if err := p.evalValue(expr, &ok); err != nil {
		return false
	}
	return ok
}

// ---------------------------------------------------------------------------
// Sentinel SDK token acquisition inside a real Chrome page
// ---------------------------------------------------------------------------

const sentinelSDKPredicate = `(() => {
  const root = window.wrappedJSObject || window;
  const sdk = root.SentinelSDK || window.SentinelSDK;
  return Boolean(sdk && typeof sdk.token === 'function' && (typeof sdk.sessionObserverToken === 'function' || typeof sdk.init === 'function'));
})()`

const sentinelTokenJS = `(async (flow) => {
  const root = window.wrappedJSObject || window;
  const sdk = root.SentinelSDK || window.SentinelSDK;
  const parse = (value) => {
    if (value === null || value === undefined || value === '') return null;
    if (typeof value !== 'string') return value;
    try { return JSON.parse(value); } catch { return value; }
  };
  if (!sdk || typeof sdk.token !== 'function') return { token: null, so: null, sdkMissing: true };
  const withTimeout = (promise, ms, label) => Promise.race([promise, new Promise((_, reject) => setTimeout(() => reject(new Error(label + ' timeout')), ms))]);
  let token = null;
  try {
    token = parse(await withTimeout(Promise.resolve(sdk.token(flow)), 25000, 'sentinel token'));
  } catch (error) {
    return { token: null, so: null, timeout: String(error && error.message || error) };
  }
  let so = null;
  if (typeof sdk.sessionObserverToken === 'function') {
    try {
      const rawSo = await withTimeout(Promise.resolve(sdk.sessionObserverToken(flow)), 12000, 'session observer');
      so = parse(rawSo);
    } catch {}
  }
  return { token, so };
})(%s)`

func browserSentinelHeaders(page *browserPage, flow string, logFn func(string)) (map[string]string, error) {
	if logFn == nil {
		logFn = func(string) {}
	}
	// The official SDK normally initializes in under a second after the auth
	// page finishes loading. If it is absent, don't block 35s per auth call:
	// pure-Go Sentinel fallback works and the caller caches this incapacity.
	if !page.waitFor(sentinelSDKPredicate, 10*time.Second) {
		logFn("Browser Protocol 页面未发现 Sentinel SDK，等待官方脚本初始化...")
		if !page.waitFor(sentinelSDKPredicate, 5*time.Second) {
			return nil, fmt.Errorf("Browser Protocol Sentinel SDK 初始化失败: 等待 SentinelSDK 超时")
		}
	}
	flowJSON, _ := json.Marshal(flow)
	expr := fmt.Sprintf(sentinelTokenJS, string(flowJSON))
	var result map[string]any
	var lastMissing []string
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		result = map[string]any{}
		// sentinelTokenJS enforces a 25s token timeout plus a 12s session
		// observer timeout; give the CDP evaluate enough headroom instead of
		// aborting it at the generic 15s eval timeout.
		if err := page.evalValueWithTimeout(expr, &result, 45*time.Second); err != nil {
			lastErr = fmt.Errorf("Browser Protocol Sentinel token 评估失败: %w", err)
			if attempt < 3 {
				humanShortPause(700, 1600, nil)
			}
			continue
		}
		if coreTruthy(result["sdkMissing"]) {
			lastErr = fmt.Errorf("Browser Protocol Sentinel SDK 未返回 token 对象")
			if attempt < 3 {
				page.waitFor(sentinelSDKPredicate, 2*time.Second)
			}
			continue
		}
		if msg := strings.TrimSpace(strVal(result["timeout"])); msg != "" {
			lastErr = fmt.Errorf("Browser Protocol Sentinel token 超时: %s", msg)
			logFn(fmt.Sprintf("Browser Protocol Sentinel token 超时，重试 (%d/3): %s", attempt, msg))
			humanShortPause(700, 1600, nil)
			continue
		}
		tokenMap, ok := result["token"].(map[string]any)
		if ok && len(tokenMap) > 0 {
			missing := []string{}
			for _, key := range []string{"p", "c", "id", "flow"} {
				if strings.TrimSpace(strVal(tokenMap[key])) == "" {
					missing = append(missing, key)
				}
			}
			if len(missing) == 0 {
				headers := map[string]string{"openai-sentinel-token": marshalCompact(tokenMap)}
				so := result["so"]
				switch sv := so.(type) {
				case map[string]any:
					if inner, ok := sv["so"].(map[string]any); ok && len(inner) > 0 {
						headers["openai-sentinel-so-token"] = marshalCompact(inner)
					} else if len(sv) > 0 {
						headers["openai-sentinel-so-token"] = marshalCompact(sv)
					}
				case string:
					if strings.TrimSpace(sv) != "" {
						headers["openai-sentinel-so-token"] = sv
					}
				}
				return headers, nil
			}
			lastMissing = missing
			lastErr = fmt.Errorf("Browser Protocol Sentinel token 缺少字段: %s", strings.Join(missing, ", "))
		} else {
			lastMissing = []string{"token"}
			lastErr = fmt.Errorf("Browser Protocol Sentinel SDK 未返回 token 对象")
		}
		if attempt < 3 {
			logFn(fmt.Sprintf("Browser Protocol Sentinel token 不完整，重新生成 (%d/3): %s", attempt, strings.Join(lastMissing, ", ")))
			humanShortPause(700, 1600, nil)
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("Browser Protocol Sentinel token 生成失败")
}

// ---------------------------------------------------------------------------
// Browser Fetch OAuth transport (Codex OAuth browser / browser_protocol modes)
// ---------------------------------------------------------------------------

type browserFetchOAuthTransport struct {
	page      *browserPage
	log       func(string)
	timeoutMs int
}

func (t *browserFetchOAuthTransport) kind() string { return codexOAuthModeBrowserProtocol }

func (t *browserFetchOAuthTransport) toResult(r browserFetchResult) oauthHTTPResult {
	headers := map[string]string{}
	for k, v := range r.Headers {
		headers[strings.ToLower(k)] = v
	}
	data := r.Data
	if data == nil {
		data = map[string]any{}
	}
	return oauthHTTPResult{Status: r.Status, URL: r.URL, Headers: headers, Text: r.Text, Data: data}
}

func (t *browserFetchOAuthTransport) get(rawurl string) oauthHTTPResult {
	r := t.page.fetch(rawurl, "GET", map[string]string{
		"accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
	}, "", "follow", t.timeoutMs)
	return t.toResult(r)
}

func (t *browserFetchOAuthTransport) postJSON(rawurl string, payload any, referer string, headers map[string]string) oauthHTTPResult {
	reqHeaders := map[string]string{"accept": "application/json"}
	for k, v := range headers {
		reqHeaders[k] = v
	}
	body := ""
	if payload != nil {
		reqHeaders["content-type"] = "application/json"
		body = marshalCompact(payload)
	}
	r := t.page.fetch(rawurl, "POST", reqHeaders, body, "follow", t.timeoutMs)
	res := t.toResult(r)
	if res.Headers == nil {
		res.Headers = map[string]string{}
	}
	return res
}

func (t *browserFetchOAuthTransport) sentinelHeaders(flow string) map[string]string {
	if !t.page.waitFor(sentinelSDKPredicate, 3*time.Second) {
		_ = t.page.navigate("https://auth.openai.com/log-in", 30*time.Second)
	}
	headers, err := browserSentinelHeaders(t.page, flow, t.log)
	if err != nil {
		if t.log != nil {
			t.log(fmt.Sprintf("Codex OAuth 浏览器 Sentinel token 获取失败: %s", truncateText(err.Error(), 160)))
		}
		return map[string]string{}
	}
	return headers
}

func (t *browserFetchOAuthTransport) completeExternal(rawurl string, waiter *oauthCallbackWaiter) (map[string]string, error) {
	target := strings.TrimSpace(rawurl)
	if target == "" {
		return nil, nil
	}
	// Deliver directly when the URL itself is the local callback.
	if cb := callbackFromRedirectURL(target); cb != nil {
		codexOAuthBroker.deliver(cb)
		return cb, nil
	}
	pageCtx, cancel := context.WithTimeout(t.page.ctx, 30*time.Second)
	defer cancel()
	go func() {
		_ = chromedp.Run(pageCtx, chromedp.Navigate(target))
	}()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if waiter != nil && waiter.fired() {
			cb, _ := waiter.wait(1)
			return cb, nil
		}
		current := t.page.location()
		if cb := callbackFromRedirectURL(current); cb != nil {
			codexOAuthBroker.deliver(cb)
			return cb, nil
		}
		if strings.HasPrefix(current, chatGPTApp) {
			humanShortPause(800, 1500, nil)
			if waiter != nil && waiter.fired() {
				cb, _ := waiter.wait(1)
				return cb, nil
			}
			break
		}
		humanShortPause(220, 480, nil)
	}
	return nil, fmt.Errorf("Codex OAuth 浏览器协议 external_url 未到达本地回调")
}

func (t *browserFetchOAuthTransport) prepareAuthOrigin() {
	current := t.page.location()
	if strings.HasPrefix(current, "https://auth.openai.com/") {
		return
	}
	_ = t.page.navigate("https://auth.openai.com/robots.txt", 30*time.Second)
}

func (t *browserFetchOAuthTransport) close() {}

// ---------------------------------------------------------------------------
// Codex OAuth mode runner
// ---------------------------------------------------------------------------

type codexOAuthOptions struct {
	Email                string
	Password             string
	OAuthMode            string
	RegistrationAuthMode string
	Proxy                string
	Headless             bool
	LogFn                func(string)
	OTPCallback          func() (string, error)
	PhoneCallback        codexPhoneCallback
	KeepBrowserOpen      bool
	SessionToken         string
	Cookies              any
	Timeout              int
	UserDataDir          string
	CDPURL               string
}

func isCodexProtocolRetryable(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{
		"invalid_state", "just a moment", "cloudflare", "timeout", "timed out",
		"connection reset", "connection aborted", "connect error", "sslerror",
		"tls connect error", "curl: (35)", "proxyerror", "proxy error",
		"temporarily unavailable", "sentinel token", "http 429", "http 500",
		"http 502", "http 503", "http 504",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func performCodexOAuthLoginWithMode(opts codexOAuthOptions) (map[string]any, error) {
	logFn := opts.LogFn
	if logFn == nil {
		logFn = func(string) {}
	}
	email := strings.TrimSpace(opts.Email)
	password := opts.Password
	normalizedAuthMode := strings.ToLower(strings.TrimSpace(opts.RegistrationAuthMode))
	mode := normalizeCodexOAuthMode(firstNonEmptyStr(opts.OAuthMode, codexOAuthModeBrowser))
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 300
	}
	if email == "" {
		return nil, fmt.Errorf("Codex OAuth 需要账号邮箱")
	}
	hasSession := hasCodexOAuthReusableSession(opts.SessionToken, opts.Cookies)
	if mode == codexOAuthModeProtocol {
		if password == "" && normalizedAuthMode != "email_otp" && !hasSession {
			return nil, fmt.Errorf("Codex OAuth 协议模式需要账号密码、邮箱验证码账号或可复用会话")
		}
		var lastErr error
		for attemptIndex := 1; attemptIndex <= 4; attemptIndex++ {
			attempt := newCodexOAuthAttempt()
			suffix := ""
			if attemptIndex > 1 {
				suffix = fmt.Sprintf(" (%d/4)", attemptIndex)
			}
			logFn("Codex OAuth 纯协议授权链已生成，启动完整状态机" + suffix)
			waiter := newOAuthWaiter(attempt.State, logFn)
			if err := codexOAuthBroker.register(waiter); err != nil {
				return nil, fmt.Errorf("启动 Codex OAuth 本地回调服务失败: %v", err)
			}
			transport := newCurlCodexOAuthTransport(opts.Proxy, opts.SessionToken, opts.Cookies, logFn, timeout)
			callback, err := driveCodexOAuthProtocolStateMachine(
				transport, attempt.AuthURL, email, password, normalizedAuthMode, waiter,
				logFn, opts.OTPCallback, opts.PhoneCallback,
			)
			codexOAuthBroker.unregister(waiter)
			transport.close()
			if err == nil {
				result, ferr := finalizeCodexOAuthCallback(callback, attempt.State, attempt.PKCE, email, opts.Proxy, logFn)
				if ferr == nil {
					result["codex_oauth_mode"] = codexOAuthModeProtocol
					return result, nil
				}
				err = ferr
			}
			lastErr = err
			if attemptIndex >= 4 || !isCodexProtocolRetryable(err) {
				return nil, err
			}
			logFn(fmt.Sprintf("Codex OAuth 协议模式授权失败，重新生成授权链接重试: %s", truncateText(err.Error(), 240)))
		}
		return nil, fmt.Errorf("Codex OAuth 授权失败: %v", lastErr)
	}
	// browser / browser_protocol via chromedp
	if password == "" && normalizedAuthMode != "email_otp" && !hasSession {
		if mode == codexOAuthModeBrowserProtocol {
			return nil, fmt.Errorf("Codex OAuth 浏览器协议模式需要账号密码、邮箱验证码账号或可复用会话")
		}
		return nil, fmt.Errorf("Codex OAuth 需要账号密码")
	}
	profile := browserProfileForSeed(codexAuthBrowserUA, "", browserProfileSeed(opts.Proxy, email, "codex-oauth", opts.UserDataDir))
	var result map[string]any
	err := withBrowserProfile(opts.Proxy, opts.Headless, opts.UserDataDir, opts.CDPURL, profile, func(ctx context.Context) error {
		page := &browserPage{ctx: ctx, humanBaseline: newHumanBaseline()}
		humanActionSleep(humanDelayNavigate, 1, nil)
		cookieMap := codexOAuthSessionCookieMap(opts.SessionToken, opts.Cookies)
		for name, value := range cookieMap {
			switch name {
			case "oai-did", "oaicom-stable-id":
				for _, domain := range []string{"auth.openai.com", "chatgpt.com", "chat.openai.com"} {
					page.setCookie(name, value, domain, "/", true)
				}
			case "__Secure-next-auth.session-token":
				for _, domain := range []string{"chatgpt.com", "chat.openai.com"} {
					page.setCookie(name, value, domain, "/", true)
				}
			}
		}
		if err := page.navigate("https://auth.openai.com/robots.txt", 30*time.Second); err != nil {
			logFn(fmt.Sprintf("Codex OAuth 打开 auth 页面失败（继续）: %s", truncateText(err.Error(), 120)))
		}
		page.humanWarmUp(nil)
		humanActionSleep(humanDelayRead, 1, nil)
		transport := &browserFetchOAuthTransport{page: page, log: logFn, timeoutMs: 60000}
		var lastErr error
		for attemptIndex := 1; attemptIndex <= 2; attemptIndex++ {
			attempt := newCodexOAuthAttempt()
			suffix := ""
			if attemptIndex > 1 {
				suffix = fmt.Sprintf(" (%d/2)", attemptIndex)
			}
			logFn("Codex OAuth 浏览器授权链已生成，启动本地回调服务" + suffix)
			waiter := newOAuthWaiter(attempt.State, logFn)
			if err := codexOAuthBroker.register(waiter); err != nil {
				return fmt.Errorf("启动 Codex OAuth 本地回调服务失败: %v", err)
			}
			callback, err := driveCodexBrowserOAuthStateMachine(
				transport, attempt.AuthURL, email, password, normalizedAuthMode, waiter,
				logFn, opts.OTPCallback, opts.PhoneCallback,
			)
			codexOAuthBroker.unregister(waiter)
			if err == nil {
				res, ferr := finalizeCodexOAuthCallback(callback, attempt.State, attempt.PKCE, email, opts.Proxy, logFn)
				if ferr == nil {
					res["codex_oauth_mode"] = mode
					result = res
					return nil
				}
				err = ferr
			}
			lastErr = err
			if attemptIndex >= 2 || !isCodexProtocolRetryable(err) {
				return err
			}
			logFn(fmt.Sprintf("Codex OAuth 浏览器协议链遇到瞬时异常，重新生成授权链重试: %s", truncateText(err.Error(), 240)))
			humanActionSleep(humanDelayRetry, 1, nil)
		}
		return lastErr
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// driveCodexBrowserOAuthStateMachine wraps the protocol state machine and
// handles transport-specific external URL completion (browser navigation).
func driveCodexBrowserOAuthStateMachine(
	transport *browserFetchOAuthTransport,
	authURL, email, password, registrationAuthMode string,
	waiter *oauthCallbackWaiter,
	logFn func(string),
	otpCallback func() (string, error),
	phoneCallback codexPhoneCallback,
) (map[string]string, error) {
	return driveCodexOAuthProtocolStateMachineExt(transport, authURL, email, password, registrationAuthMode, waiter, logFn, otpCallback, phoneCallback)
}

func driveCodexOAuthProtocolStateMachineExt(
	transport oauthTransport,
	authURL, email, password, registrationAuthMode string,
	waiter *oauthCallbackWaiter,
	logFn func(string),
	otpCallback func() (string, error),
	phoneCallback codexPhoneCallback,
) (map[string]string, error) {
	return driveCodexOAuthProtocolStateMachine(transport, authURL, email, password, registrationAuthMode, waiter, logFn, otpCallback, phoneCallback)
}
