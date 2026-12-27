package platforms

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

func kiroFillOtpJS(code string) string {
	codeJSON, _ := json.Marshal(code)
	return fmt.Sprintf(`(() => {
  const code = %s;
  const boxes = Array.from(document.querySelectorAll('input[placeholder*="6"], input[name="otp"], input[name="code"], input[autocomplete="one-time-code"], input[inputmode="numeric"], input[maxlength="6"], input[maxlength="1"]'))
    .filter(el => { const r = el.getBoundingClientRect(); const s = getComputedStyle(el); return r.width > 0 && r.height > 0 && s.display !== 'none' && s.visibility !== 'hidden'; });
  const setVal = (el, v) => {
    const proto = Object.getPrototypeOf(el);
    const desc = Object.getOwnPropertyDescriptor(proto, 'value');
    if (desc && desc.set) { desc.set.call(el, v); } else { el.value = v; }
    el.dispatchEvent(new Event('input', {bubbles: true}));
    el.dispatchEvent(new Event('change', {bubbles: true}));
  };
  if (boxes.length === 0) return false;
  if (boxes.length >= 4 && boxes[0].maxLength === 1) {
    const digits = String(code).replace(/\D/g, '');
    for (let i = 0; i < boxes.length && i < digits.length; i++) { boxes[i].focus(); setVal(boxes[i], digits[i]); }
    return true;
  }
  boxes[0].focus(); setVal(boxes[0], code);
  return true;
})()`, string(codeJSON))
}

func kiroClickSubmit(page *browserPage) bool {
	for _, text := range []string{"Continue", "Next", "Verify", "Create account", "Sign in", "Submit"} {
		if page.clickText([]string{text}) {
			return true
		}
	}
	return page.clickFirst([]string{`button[type="submit"]:not([disabled])`, `button[type="submit"]`, `input[type="submit"]`})
}

func kiroFillByNameFallback(page *browserPage, name string) bool {
	nameJSON, _ := json.Marshal(name)
	expr := fmt.Sprintf(`(() => {
  const name = %s;
  const inputs = document.querySelectorAll('input[type="text"], input:not([type])');
  for (const inp of inputs) {
    const r = inp.getBoundingClientRect();
    if (!(r.width > 0 && r.height > 0)) continue;
    const ph = inp.placeholder || '';
    if (ph.includes('Maria') || inp.closest('[class*="name"]') || inp.closest('[class*="Name"]')) {
      inp.focus();
      const desc = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(inp), 'value');
      if (desc && desc.set) { desc.set.call(inp, name); } else { inp.value = name; }
      inp.dispatchEvent(new Event('input', {bubbles: true}));
      inp.dispatchEvent(new Event('change', {bubbles: true}));
      return true;
    }
  }
  return false;
})()`, string(nameJSON))
	var ok bool
	_ = page.evalValue(expr, &ok)
	return ok
}

func kiroRandomName() string {
	first := strings.ToUpper(randomCharset(1, "abcdefghijklmnopqrstuvwxyz")) + randomCharset(randIntRange(3, 6), "abcdefghijklmnopqrstuvwxyz")
	last := strings.ToUpper(randomCharset(1, "abcdefghijklmnopqrstuvwxyz")) + randomCharset(randIntRange(3, 6), "abcdefghijklmnopqrstuvwxyz")
	return first + " " + last
}

func kiroAggressiveClickByText(page *browserPage, texts ...string) bool {
	if page.clickText(texts) {
		return true
	}
	textsJSON, _ := json.Marshal(texts)
	expr := fmt.Sprintf(`(() => {
  const texts = %s;
  const walker = document.createTreeWalker(document.body || document.documentElement, NodeFilter.SHOW_TEXT, null);
  let node;
  while ((node = walker.nextNode())) {
    const text = (node.textContent || '').trim().toLowerCase();
    for (const wanted of texts) {
      if (text === wanted.toLowerCase() || text.includes(wanted.toLowerCase())) {
        const el = node.parentElement;
        if (el) { el.click(); return true; }
      }
    }
  }
  return false;
})()`, string(textsJSON))
	var ok bool
	_ = page.evalValue(expr, &ok)
	return ok
}

func kiroLocalStorage(page *browserPage) map[string]string {
	out := map[string]string{}
	var raw map[string]any
	expr := `(() => {
	  const out = {};
	  try { for (const k of Object.keys(localStorage)) { out[k] = localStorage.getItem(k); } } catch (e) {}
	  return out;
	})()`
	if err := page.evalValue(expr, &raw); err == nil {
		for k, v := range raw {
			out[k] = strVal(v)
		}
	}
	return out
}

func kiroBrowserRegister(ctx *registerContext) (map[string]any, error) {
	if ctx.cancelled() {
		return nil, fmt.Errorf("任务已取消")
	}
	email := strings.TrimSpace(ctx.Email)
	if email == "" {
		return nil, fmt.Errorf("Kiro 浏览器模式需要邮箱地址")
	}
	headed := ctx.ExecutorType == "headed" || (ctx.ExecutorType == "browser" && ctx.extraTruthy("browser_visible"))
	headless := !headed
	userDataDir := ctx.extraString("chrome_user_data_dir", "")
	cdpURL := ctx.extraString("chrome_cdp_url", "")
	password := ctx.Password
	if password == "" {
		password = generateKiroPassword()
	}
	name := ctx.extraString("name", kiroRandomName())
	var result map[string]any
	err := withBrowser(ctx.Proxy, headless, userDataDir, cdpURL, kiroUA()["user-agent"], func(bctx context.Context) error {
		page := &browserPage{ctx: bctx}
		ctx.log("打开 Kiro 登录页")
		if err := page.navigate(kiroAppURL+"/signin", 45*time.Second); err != nil {
			return fmt.Errorf("Kiro 登录页打开失败: %v", err)
		}
		time.Sleep(2 * time.Second)
		if !kiroAggressiveClickByText(page, "AWS Builder ID", "Builder ID", "Sign in with AWS Builder ID") {
			// Try generic button containing Builder ID
			kiroAggressiveClickByText(page, "Builder ID")
		}
		deadline := time.Now().Add(60 * time.Second)
		entered := false
		for time.Now().Before(deadline) {
			current := strings.ToLower(page.location())
			if strings.Contains(current, "signin.aws") || strings.Contains(current, "profile.aws") {
				entered = true
				break
			}
			if ctx.cancelled() {
				return fmt.Errorf("任务已取消")
			}
			time.Sleep(time.Second)
		}
		if !entered {
			return fmt.Errorf("Kiro 未跳转到 AWS Builder ID 登录页: %s", page.location())
		}
		// Handle profile.aws multi-step SPA
		spaDeadline := time.Now().Add(300 * time.Second)
		handled := map[string]bool{}
		enterEmailRetries := 0
		prevHash := ""
		var hashStuckSince time.Time
		emailSelectors := []string{`input[placeholder*="username@example.com"]`, `input[type="email"]`, `input[name="email"]`, `input[name="username"]`}
		nameSelectors := []string{`input[placeholder*="Maria"]`, `input[placeholder*="name" i]`, `input[name="name"]`, `input[name="fullName"]`}
		otpSelectors := []string{`input[placeholder*="6"]`, `input[name="otp"]`, `input[name="code"]`, `input[autocomplete="one-time-code"]`, `input[inputmode="numeric"]`, `input[maxlength="6"]`}
		pwdSelectors := []string{`input[type="password"]`, `input[name="password"]`}
		for time.Now().Before(spaDeadline) {
			if ctx.cancelled() {
				return fmt.Errorf("任务已取消")
			}
			currentURL := page.location()
			if strings.Contains(currentURL, "kiro.dev") && !strings.Contains(currentURL, "profile.aws") && !strings.Contains(currentURL, "signin.aws") {
				// Possibly back on kiro.dev; wait briefly to see if tokens appear, otherwise continue if step was done.
				tokens := kiroLocalStorage(page)
				hasToken := false
				for k, v := range tokens {
					if strings.Contains(strings.ToLower(k), "accesstoken") && v != "" {
						hasToken = true
					}
				}
				if hasToken || len(handled) > 0 {
					break
				}
				// If still signin page before starting, wait
				time.Sleep(500 * time.Millisecond)
				continue
			}
			hashPart := ""
			if idx := strings.Index(currentURL, "#"); idx >= 0 {
				hashPart = currentURL[idx+1:]
			}
			if hashPart == prevHash {
				if hashStuckSince.IsZero() {
					hashStuckSince = time.Now()
				} else if time.Since(hashStuckSince) > 20*time.Second {
					stepKey := hashPart
					if i := strings.LastIndex(stepKey, "/"); i >= 0 {
						stepKey = stepKey[i+1:]
					}
					if handled[stepKey] {
						ctx.log(fmt.Sprintf("⚠️ 步骤 %s 卡住 20 秒，移除标记以重试", stepKey))
						delete(handled, stepKey)
						hashStuckSince = time.Time{}
					}
				}
			} else {
				prevHash = hashPart
				hashStuckSince = time.Time{}
			}
			// Determine active step from URL hash or visible inputs
			step := ""
			switch {
			case strings.Contains(hashPart, "enter-email"):
				step = "enter-email"
			case strings.Contains(hashPart, "enter-name"):
				step = "enter-name"
			case strings.Contains(hashPart, "verify-email"):
				step = "verify-email"
			case strings.Contains(hashPart, "create-password"):
				step = "create-password"
			}
			if step == "" {
				if page.waitFor(`Boolean(document.querySelector('input[type="password"]'))`, 300*time.Millisecond) {
					step = "create-password"
				} else if page.waitFor(`Boolean(document.querySelector('input[name="otp"], input[name="code"], input[autocomplete="one-time-code"], input[inputmode="numeric"]'))`, 300*time.Millisecond) {
					step = "verify-email"
				} else if page.waitFor(`Boolean(document.querySelector('input[type="email"], input[name="email"], input[name="username"]'))`, 300*time.Millisecond) {
					step = "enter-email"
				}
			}
			if step == "" || handled[step] {
				time.Sleep(500 * time.Millisecond)
				continue
			}
			switch step {
			case "enter-email":
				enterEmailRetries++
				if enterEmailRetries > 5 {
					return fmt.Errorf("AWS enter-email 步骤重试超 5 次仍无法前进 — 邮箱域名可能被 AWS 拒绝 (url=%s)", currentURL)
				}
				ctx.log(fmt.Sprintf("AWS 步骤: 确认邮箱 + 填写姓名 (第%d次)", enterEmailRetries))
				time.Sleep(1500 * time.Millisecond)
				// Fill email only if empty
				currentVal := ""
				_ = page.evalValue(fmt.Sprintf(`(() => { const el = document.querySelector(%q); return el ? (el.value || '') : ''; })()`, emailSelectors[0]), &currentVal)
				if strings.TrimSpace(currentVal) == "" {
					page.fillFirst(emailSelectors, email)
				}
				time.Sleep(300 * time.Millisecond)
				filledName := false
				nameDeadline := time.Now().Add(15 * time.Second)
				for time.Now().Before(nameDeadline) && !filledName {
					for _, sel := range nameSelectors {
						if page.fillFirst([]string{sel}, name) {
							filledName = true
							ctx.log(fmt.Sprintf("填写姓名: %s", name))
							break
						}
					}
					if !filledName {
						if kiroFillByNameFallback(page, name) {
							filledName = true
						}
					}
					if !filledName {
						time.Sleep(400 * time.Millisecond)
					}
				}
				time.Sleep(500 * time.Millisecond)
				kiroClickSubmit(page)
				handled["enter-email"] = true
				startWait := time.Now()
				changed := false
				for time.Since(startWait) < 12*time.Second {
					time.Sleep(500 * time.Millisecond)
					newURL := page.location()
					newHash := ""
					if idx := strings.Index(newURL, "#"); idx >= 0 {
						newHash = newURL[idx+1:]
					}
					if newHash != hashPart {
						changed = true
						break
					}
				}
				if !changed {
					ctx.log("⚠️ enter-email 提交后 URL 未变化，将重试")
					delete(handled, "enter-email")
					hashStuckSince = time.Now()
				}
			case "enter-name":
				ctx.log("AWS 步骤: 填写姓名")
				time.Sleep(1500 * time.Millisecond)
				filled := false
				nameDeadline := time.Now().Add(15 * time.Second)
				for time.Now().Before(nameDeadline) && !filled {
					for _, sel := range nameSelectors {
						if page.fillFirst([]string{sel}, name) {
							filled = true
							break
						}
					}
					if !filled {
						filled = kiroFillByNameFallback(page, name)
					}
					if !filled {
						time.Sleep(400 * time.Millisecond)
					}
				}
				kiroClickSubmit(page)
				handled["enter-name"] = true
			case "verify-email":
				ctx.log("AWS 步骤: 填写验证码")
				time.Sleep(1000 * time.Millisecond)
				ctx.log("等待验证码...")
				code, err := ctx.OTP()
				if err != nil {
					return err
				}
				code = strings.TrimSpace(code)
				if code == "" {
					return fmt.Errorf("未获取到验证码")
				}
				if !page.fillFirst(otpSelectors, code) {
					_ = page.evalValue(kiroFillOtpJS(code), nil)
				}
				time.Sleep(500 * time.Millisecond)
				kiroClickSubmit(page)
				handled["verify-email"] = true
			case "create-password":
				ctx.log("AWS 步骤: 设置密码")
				time.Sleep(1000 * time.Millisecond)
				page.fillFirst(pwdSelectors, password)
				time.Sleep(500 * time.Millisecond)
				kiroClickSubmit(page)
				handled["create-password"] = true
			}
			time.Sleep(700 * time.Millisecond)
		}
		tokens := kiroLocalStorage(page)
		access := ""
		refresh := ""
		idToken := ""
		for k, v := range tokens {
			kl := strings.ToLower(k)
			if strings.Contains(kl, "accesstoken") && access == "" {
				access = v
			}
			if strings.Contains(kl, "refreshtoken") && refresh == "" {
				refresh = v
			}
			if strings.Contains(kl, "idtoken") && idToken == "" {
				idToken = v
			}
		}
		if access == "" {
			// Wait a little longer if we returned to kiro.dev with tokens pending.
			dl := time.Now().Add(30 * time.Second)
			for time.Now().Before(dl) && access == "" {
				time.Sleep(2 * time.Second)
				tokens = kiroLocalStorage(page)
				for k, v := range tokens {
					kl := strings.ToLower(k)
					if strings.Contains(kl, "accesstoken") && access == "" {
						access = v
					}
					if strings.Contains(kl, "refreshtoken") && refresh == "" {
						refresh = v
					}
					if strings.Contains(kl, "idtoken") && idToken == "" {
						idToken = v
					}
				}
			}
		}
		if access == "" {
			return fmt.Errorf("Kiro 浏览器注册未获取到 accessToken (url=%s)", page.location())
		}
		sessionToken := page.cookieValue("__Secure-authjs.session-token")
		ctx.log("Kiro 浏览器注册完成")
		result = map[string]any{
			"email": email, "password": password, "name": "",
			"accessToken": access, "refreshToken": refresh,
			"idToken": idToken, "sessionToken": "",
			"clientId": "", "clientSecret": "",
		}
		_ = sessionToken
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func kiroExchangeCallbackTokens(reg *kiroRegister, callbackURL string) (map[string]any, error) {
	parsed, err := url.Parse(callbackURL)
	if err != nil {
		return nil, fmt.Errorf("Kiro OAuth 回调 URL 无效")
	}
	q := parsed.Query()
	authCode := q.Get("code")
	redirectState := q.Get("state")
	if authCode == "" {
		return nil, fmt.Errorf("Kiro OAuth 回调里缺少 code")
	}
	if redirectState != "" && redirectState != reg.state {
		return nil, fmt.Errorf("Kiro OAuth state 不匹配")
	}
	state := redirectState
	if state == "" {
		state = reg.state
	}
	body, err := cborMarshal(map[string]any{
		"code": authCode, "codeVerifier": reg.cv, "idp": "BuilderId",
		"redirectUri": kiroAppURL + "/signin/oauth", "state": state,
	})
	if err != nil {
		return nil, err
	}
	headers := mergeHeaders(kiroUA(), map[string]string{
		"accept": "application/cbor", "content-type": "application/cbor",
		"smithy-protocol": "rpc-v2-cbor", "origin": kiroAppURL,
		"referer": kiroAppURL + "/signin", "x-kiro-visitorid": reg.vid,
		"amz-sdk-invocation-id": uuidV4(), "amz-sdk-request": "attempt=1; max=1",
		"x-amz-user-agent": "aws-sdk-js/1.0.0 ua/2.1 os/macOS lang/js md/browser#Chromium_131 m/N,M,E",
	})
	reg.client.jar.set("kiro-visitor-id", reg.vid, "app.kiro.dev", "/")
	resp, err := reg.client.postRaw(kiroAppURL+"/service/KiroWebPortalService/operation/ExchangeToken", body, "", headers, true)
	if err != nil {
		return nil, fmt.Errorf("Kiro ExchangeToken 异常: %v", err)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Kiro ExchangeToken 失败: HTTP %d", resp.StatusCode)
	}
	decoded, err := cborUnmarshal(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("Kiro ExchangeToken CBOR 解析失败: %v", err)
	}
	data := mapVal(decoded)
	accessToken := strVal(data["accessToken"])
	if accessToken == "" {
		return nil, fmt.Errorf("Kiro ExchangeToken 响应里缺少 accessToken")
	}
	return map[string]any{
		"accessToken": accessToken,
		"csrfToken":   strVal(data["csrfToken"]),
		"expiresIn":   data["expiresIn"],
	}, nil
}

func kiroOAuthBrowserRegister(ctx *registerContext) (map[string]any, error) {
	timeout := ctx.extraInt("browser_oauth_timeout", ctx.extraInt("manual_oauth_timeout", 300))
	if timeout <= 0 {
		timeout = 300
	}
	headless := ctx.ExecutorType == "headless"
	userDataDir := ctx.extraString("chrome_user_data_dir", "")
	cdpURL := ctx.extraString("chrome_cdp_url", "")
	oauthProvider := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(ctx.Extra["oauth_provider"], ctx.Extra["oauth_provider_name"])))
	reg := newKiroRegister(ctx.Proxy, "KIRO-OAUTH", ctx.log)
	redirectURL := reg.step1KiroInit()
	if redirectURL == "" {
		return nil, fmt.Errorf("Kiro InitiateLogin 失败")
	}
	var result map[string]any
	err := withBrowser(ctx.Proxy, headless, userDataDir, cdpURL, kiroUA()["user-agent"], func(bctx context.Context) error {
		page := &browserPage{ctx: bctx}
		if err := page.navigate(redirectURL, 45*time.Second); err != nil {
			return fmt.Errorf("Kiro OAuth 打开登录页失败: %v", err)
		}
		time.Sleep(2 * time.Second)
		if oauthProvider != "" {
			labels := map[string][]string{
				"google":    {"Continue with Google", "Google", "Sign in with Google"},
				"github":    {"Continue with GitHub", "GitHub", "Sign in with GitHub"},
				"apple":     {"Continue with Apple", "Apple", "Sign in with Apple"},
				"microsoft": {"Continue with Microsoft", "Microsoft", "Sign in with Microsoft"},
			}
			texts := labels[oauthProvider]
			if len(texts) == 0 {
				texts = []string{oauthProvider}
			}
			kiroAggressiveClickByText(page, texts...)
		}
		if userDataDir == "" && cdpURL == "" {
			ctx.log(fmt.Sprintf("请在浏览器中完成登录，可使用 %s，最长等待 %d 秒", oauthProvider, timeout))
			if strings.TrimSpace(ctx.Email) != "" {
				ctx.log(fmt.Sprintf("请确认最终登录账号邮箱为: %s", ctx.Email))
			}
		}
		deadline := time.Now().Add(time.Duration(timeout) * time.Second)
		callbackURL := ""
		for time.Now().Before(deadline) {
			if ctx.cancelled() {
				return fmt.Errorf("任务已取消")
			}
			current := page.location()
			if strings.HasPrefix(current, kiroAppURL+"/signin/oauth") && strings.Contains(current, "code=") {
				callbackURL = current
				break
			}
			time.Sleep(time.Second)
		}
		if callbackURL == "" {
			return fmt.Errorf("Kiro 浏览器登录未在 %d 秒内完成", timeout)
		}
		tokenInfo, err := kiroExchangeCallbackTokens(reg, callbackURL)
		if err != nil {
			return err
		}
		sessionToken := ""
		for _, ck := range page.allCookies() {
			if ck.Name == "__Secure-authjs.session-token" && strings.Contains(ck.Domain, "kiro.dev") {
				sessionToken = ck.Value
			}
		}
		resolvedEmail := strings.TrimSpace(ctx.Email)
		result = map[string]any{
			"email":        resolvedEmail,
			"accessToken":  tokenInfo["accessToken"],
			"sessionToken": sessionToken,
			"csrfToken":    tokenInfo["csrfToken"],
			"expiresIn":    tokenInfo["expiresIn"],
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
