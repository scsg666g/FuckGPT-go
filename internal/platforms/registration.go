package platforms

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

type registerContext struct {
	Platform         string
	ExecutorType     string
	CaptchaSolver    string
	Proxy            string
	Extra            map[string]any
	Email            string
	Password         string
	PasswordProvided bool
	IdentityProvider string
	MailboxAccount   *providers.MailboxAccount
	OTP              func() (string, error)
	RefreshBeforeIDs func()
	Link             func() (string, error)
	Log              func(string)
	CancelCheck      func() bool
}

func (c *registerContext) log(message string) {
	if c != nil && c.Log != nil {
		c.Log(message)
	}
}

func (c *registerContext) cancelled() bool {
	return c != nil && c.CancelCheck != nil && c.CancelCheck()
}

func (c *registerContext) raiseIfCancelled() error {
	if c.cancelled() {
		return fmt.Errorf("任务已取消")
	}
	return nil
}

// registrationStepDelay pauses for a random 1.1-3.0 seconds (in 0.1s steps)
// between registration steps to mimic human pacing and avoid risk-control
// triggers. The wait stops early when the task is cancelled.
func registrationStepDelay(cancelCheck func() bool) {
	delay := time.Duration(randIntRange(11, 30)) * 100 * time.Millisecond
	sleepInterruptible(delay.Seconds(), cancelCheck)
}

func registerStepDelay(ctx *registerContext) error {
	registrationStepDelay(func() bool { return ctx != nil && ctx.cancelled() })
	if ctx == nil {
		return nil
	}
	return ctx.raiseIfCancelled()
}

func (c *registerContext) extraString(key, def string) string {
	if v := strings.TrimSpace(strVal(c.Extra[key])); v != "" {
		return v
	}
	return def
}

func (c *registerContext) extraTruthy(key string) bool {
	return core.Truthy(c.Extra[key])
}

func (c *registerContext) extraInt(key string, def int) int {
	if v, ok := c.Extra[key]; ok && v != nil && strVal(v) != "" {
		return core.ToInt(v, def)
	}
	return def
}

func registerAccountImpl(req *RegisterRequest) (*RegisterResult, error) {
	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	if platform == "" {
		platform = "chatgpt"
	}
	executor := strings.ToLower(strings.TrimSpace(req.ExecutorType))
	if executor == "" {
		executor = "protocol"
	}
	extra := map[string]any{}
	for k, v := range req.Extra {
		extra[k] = v
	}
	identityProvider := strings.ToLower(strings.TrimSpace(req.IdentityProvider))
	if identityProvider == "" {
		identityProvider = strings.ToLower(strings.TrimSpace(configStr(extra, "identity_provider")))
	}
	if identityProvider == "" {
		if v := strings.ToLower(strings.TrimSpace(configStr(extra, "identity_provider"))); v != "" {
			identityProvider = v
		} else {
			identityProvider = "mailbox"
		}
	}
	logFn := req.Log
	if logFn == nil {
		logFn = func(string) {}
	}
	cancelCheck := req.CancelCheck
	if cancelCheck == nil {
		cancelCheck = func() bool { return false }
	}
	ctx := &registerContext{
		Platform:         platform,
		ExecutorType:     executor,
		CaptchaSolver:    req.CaptchaSolver,
		Proxy:            strings.TrimSpace(req.Proxy),
		Extra:            extra,
		Email:            strings.TrimSpace(req.Email),
		Password:         req.Password,
		PasswordProvided: req.PasswordProvided,
		IdentityProvider: identityProvider,
		MailboxAccount:   req.MailboxAccount,
		RefreshBeforeIDs: req.RefreshBeforeIDs,
		Log:              logFn,
		CancelCheck:      cancelCheck,
	}
	if ctx.Email == "" && req.MailboxAccount != nil {
		ctx.Email = strings.TrimSpace(req.MailboxAccount.Email)
	}
	timeout := ctx.extraInt("registration_mail_code_timeout_seconds", 0)
	if timeout <= 0 {
		timeout = 180
	}
	if req.OTPCallback != nil {
		cb := req.OTPCallback
		ctx.OTP = func() (string, error) {
			code, err := cb("", timeout, "")
			if err != nil {
				return "", err
			}
			ctx.log("验证码已获取")
			return code, nil
		}
	} else {
		ctx.OTP = func() (string, error) { return "", fmt.Errorf("未配置邮箱验证码回调") }
	}
	if req.LinkCallback != nil {
		lb := req.LinkCallback
		ctx.Link = func() (string, error) { return lb("", timeout) }
	}

	// Platform-specific default passwords.
	switch platform {
	case "chatgpt":
		if ctx.Password == "" {
			ctx.Password = generateChatGPTRegistrationPassword(16)
		}
	case "cursor":
		if ctx.Password == "" {
			ctx.Password = generateCursorPassword()
		}
	case "kiro":
		if ctx.Password == "" {
			ctx.Password = generateKiroPassword()
		}
	}

	if err := ctx.raiseIfCancelled(); err != nil {
		return nil, err
	}

	var result *RegisterResult
	var err error
	switch platform {
	case "chatgpt":
		result, err = registerChatGPT(ctx)
	case "cursor":
		result, err = registerCursor(ctx)
	case "kiro":
		result, err = registerKiro(ctx)
	default:
		return nil, fmt.Errorf("平台 '%s' 未注册", platform)
	}
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("注册流程未返回账号")
	}
	if err := ctx.raiseIfCancelled(); err != nil {
		return nil, err
	}
	if result.Extra == nil {
		result.Extra = map[string]any{}
	}
	result.Extra = attachIdentityMetadata(result.Extra, ctx, req)
	if result.Status == "" {
		result.Status = "registered"
	}
	return result, nil
}

func registerChatGPT(ctx *registerContext) (*RegisterResult, error) {
	if ctx.IdentityProvider == "oauth_browser" {
		return nil, fmt.Errorf("ChatGPT 暂不支持 identity_provider='oauth_browser'，当前支持: [mailbox]")
	}
	if strings.TrimSpace(ctx.Email) == "" {
		return nil, fmt.Errorf("ChatGPT 注册流程未获取到可用邮箱，请提供 email 或配置支持的 identity_provider")
	}
	var raw map[string]any
	var err error
	switch ctx.ExecutorType {
	case "protocol":
		raw, err = chatgptRegisterProtocol(ctx)
	case "browser_protocol", "browser", "headless", "headed":
		raw, err = chatgptRegisterBrowser(ctx)
	default:
		return nil, fmt.Errorf("ChatGPT 暂不支持 '%s' 执行器，当前支持: [protocol browser_protocol browser]", ctx.ExecutorType)
	}
	if err != nil {
		return nil, err
	}
	return mapChatGPTResult(raw, ctx.Password, ""), nil
}

func registerCursor(ctx *registerContext) (*RegisterResult, error) {
	if ctx.IdentityProvider == "oauth_browser" {
		raw, err := cursorOAuthBrowserRegister(ctx)
		if err != nil {
			return nil, err
		}
		return mapCursorOAuthResult(raw), nil
	}
	if strings.TrimSpace(ctx.Email) == "" {
		return nil, fmt.Errorf("Cursor 注册流程依赖 mailbox provider，当前未获取到邮箱账号")
	}
	switch ctx.ExecutorType {
	case "protocol":
		raw, err := cursorProtocolRegister(ctx)
		if err != nil {
			return nil, err
		}
		return mapCursorMailboxResult(raw), nil
	case "headless", "headed", "browser":
		raw, err := cursorBrowserRegister(ctx)
		if err != nil {
			return nil, err
		}
		return mapCursorMailboxResult(raw), nil
	default:
		return nil, fmt.Errorf("Cursor 暂不支持 '%s' 执行器，当前支持: [protocol headless headed]", ctx.ExecutorType)
	}
}

func registerKiro(ctx *registerContext) (*RegisterResult, error) {
	if ctx.IdentityProvider == "oauth_browser" {
		raw, err := kiroOAuthBrowserRegister(ctx)
		if err != nil {
			return nil, err
		}
		return mapKiroResult(raw, "", configStr(ctx.Extra, "oauth_provider")), nil
	}
	if strings.TrimSpace(ctx.Email) == "" {
		return nil, fmt.Errorf("Kiro 注册流程依赖 mailbox provider，当前未获取到邮箱账号")
	}
	switch ctx.ExecutorType {
	case "protocol":
		raw, err := kiroProtocolRegister(ctx)
		if err != nil {
			return nil, err
		}
		return mapKiroResult(raw, "", ""), nil
	case "headless", "headed", "browser":
		raw, err := kiroBrowserRegister(ctx)
		if err != nil {
			return nil, err
		}
		return mapKiroResult(raw, "", ""), nil
	default:
		return nil, fmt.Errorf("Kiro 暂不支持 '%s' 执行器，当前支持: [protocol headless headed]", ctx.ExecutorType)
	}
}

// ---------------------------------------------------------------------------
// Result mappers (mirror plugin._map_*_result)
// ---------------------------------------------------------------------------

func cookiesToExtraValue(value any) any {
	switch v := value.(type) {
	case map[string]any, []any:
		b, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(b)
	default:
		return value
	}
}

func mapChatGPTResult(result map[string]any, password, userID string) *RegisterResult {
	if result == nil {
		result = map[string]any{}
	}
	strOrEmpty := func(v any) string { return strVal(v) }
	registrationState := mapVal(result["registration_state"])
	existing := core.Truthy(result["existing_account"]) || core.Truthy(registrationState["existing_account"])
	accountStatus := firstNonEmptyStr(result["account_status"], registrationState["account_status"])
	cookiesVal := any("")
	if cp, ok := result["cookies"]; ok && cp != nil {
		cookiesVal = cookiesToExtraValue(cp)
	}
	profileVal := any(map[string]any{})
	if p, ok := result["profile"].(map[string]any); ok && p != nil {
		profileVal = p
	}
	extra := map[string]any{
		"account_id":             strOrEmpty(result["account_id"]),
		"access_token":           strOrEmpty(result["access_token"]),
		"refresh_token":          strOrEmpty(result["refresh_token"]),
		"id_token":               strOrEmpty(result["id_token"]),
		"session_token":          strOrEmpty(result["session_token"]),
		"workspace_id":           strOrEmpty(result["workspace_id"]),
		"cookies":                cookiesVal,
		"profile":                profileVal,
		"expires_at":             result["expires_at"],
		"registration_auth_mode": strOrEmpty(result["registration_auth_mode"]),
		"existing_account":       existing,
		"account_status":         strOrEmpty(accountStatus),
	}
	for _, key := range []string{
		"codex_auth_path", "codex_email", "codex_account_id", "codex_plan_type",
		"codex_access_token", "codex_refresh_token", "codex_id_token", "codex_expires_at",
		"codex_last_refresh", "totp_secret", "totp_pending_enrollment", "totp_setup_status",
		"totp_setup_error",
	} {
		v, ok := result[key]
		if !ok || v == nil || strVal(v) == "" {
			continue
		}
		if key == "totp_pending_enrollment" {
			if m, ok := v.(map[string]any); ok {
				extra[key] = marshalCompact(m)
				continue
			}
		}
		extra[key] = v
	}
	if result["totp_enabled"] == true || result["mfa_enabled"] == true {
		extra["mfa_enabled"] = true
		extra["totp_enabled"] = true
	}
	if post, ok := result["post_codex_oauth"].(map[string]any); ok {
		extra["post_codex_oauth"] = post
	}
	resPassword := password
	if resPassword == "" {
		resPassword = strVal(result["password"])
	}
	passwordNotSet := core.Truthy(result["password_not_set"])
	if passwordNotSet {
		resPassword = ""
		extra["password_not_set"] = true
	}
	uid := userID
	if uid == "" {
		uid = strVal(result["account_id"])
	}
	token := strVal(result["access_token"])
	if token == "" {
		token = strVal(result["session_token"])
	}
	return &RegisterResult{
		Email:    strVal(result["email"]),
		Password: resPassword,
		UserID:   uid,
		Token:    token,
		Status:   "registered",
		Extra:    extra,
	}
}

func mapCursorMailboxResult(result map[string]any) *RegisterResult {
	if result == nil {
		result = map[string]any{}
	}
	return &RegisterResult{
		Email:    strVal(result["email"]),
		Password: strVal(result["password"]),
		Token:    strVal(result["token"]),
		Status:   "registered",
		Extra:    map[string]any{},
	}
}

func mapCursorOAuthResult(result map[string]any) *RegisterResult {
	if result == nil {
		result = map[string]any{}
	}
	userInfo := mapVal(result["user_info"])
	return &RegisterResult{
		Email:    strVal(result["email"]),
		Password: "",
		Token:    strVal(result["token"]),
		Status:   "registered",
		Extra:    map[string]any{"user_info": userInfo},
	}
}

func mapKiroResult(result map[string]any, password, oauthProvider string) *RegisterResult {
	if result == nil {
		result = map[string]any{}
	}
	provider := oauthProvider
	if provider == "" {
		provider = strVal(result["oauthProvider"])
	}
	resPassword := password
	if resPassword == "" {
		resPassword = strVal(result["password"])
	}
	extra := map[string]any{
		"name":          strVal(result["name"]),
		"accessToken":   strVal(result["accessToken"]),
		"sessionToken":  strVal(result["sessionToken"]),
		"csrfToken":     strVal(result["csrfToken"]),
		"oauthProvider": provider,
		"clientId":      strVal(result["clientId"]),
		"clientSecret":  strVal(result["clientSecret"]),
		"refreshToken":  strVal(result["refreshToken"]),
	}
	return &RegisterResult{
		Email:    strVal(result["email"]),
		Password: resPassword,
		Token:    strVal(result["accessToken"]),
		Status:   "registered",
		Extra:    extra,
	}
}

func attachIdentityMetadata(extra map[string]any, ctx *registerContext, req *RegisterRequest) map[string]any {
	if extra == nil {
		extra = map[string]any{}
	}
	oauthProvider := configStr(extra, "oauth_provider")
	if oauthProvider == "" {
		oauthProvider = configStr(ctx.Extra, "oauth_provider")
	}
	metadata := mapVal(ctx.Extra["identity_metadata"])
	snapshot := map[string]any{
		"identity_provider":    ctx.IdentityProvider,
		"resolved_email":       ctx.Email,
		"oauth_provider":       oauthProvider,
		"chrome_user_data_dir": configStr(ctx.Extra, "chrome_user_data_dir"),
		"chrome_cdp_url":       configStr(ctx.Extra, "chrome_cdp_url"),
		"metadata":             metadata,
	}
	mailboxAccount := req.MailboxAccount
	if mailboxAccount == nil && ctx.MailboxAccount != nil {
		mailboxAccount = ctx.MailboxAccount
	}
	if mailboxAccount != nil {
		providerName := configStr(ctx.Extra, "mail_provider")
		mailboxEmail := strings.TrimSpace(mailboxAccount.Email)
		if providerName != "" || mailboxEmail != "" || mailboxAccount.AccountID != "" {
			mailboxSnap := map[string]any{
				"provider":   providerName,
				"email":      mailboxEmail,
				"account_id": mailboxAccount.AccountID,
			}
			snapshot["mailbox"] = mailboxSnap
			extra["verification_mailbox"] = mailboxSnap
		}
		if mailboxAccount.Extra != nil {
			if pa, ok := mailboxAccount.Extra["provider_account"].(map[string]any); ok && pa != nil {
				snapshot["provider_account"] = pa
			}
			if pr, ok := mailboxAccount.Extra["provider_resource"].(map[string]any); ok && pr != nil {
				snapshot["provider_resource"] = pr
			}
		}
	}
	extra["identity"] = snapshot
	if pa, ok := snapshot["provider_account"].(map[string]any); ok {
		existing := listVal(extra["provider_accounts"])
		extra["provider_accounts"] = append(existing, pa)
	}
	if pr, ok := snapshot["provider_resource"].(map[string]any); ok {
		existing := listVal(extra["provider_resources"])
		extra["provider_resources"] = append(existing, pr)
	}
	return extra
}

// ---------------------------------------------------------------------------
// Password generators
// ---------------------------------------------------------------------------

func generateChatGPTRegistrationPassword(length int) string {
	specials := ",._!@#"
	if length < 12 {
		length = 12
	}
	pool := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789" + specials
	chars := []rune{
		randomCharFrom("abcdefghijklmnopqrstuvwxyz"),
		randomCharFrom("ABCDEFGHIJKLMNOPQRSTUVWXYZ"),
		randomCharFrom("0123456789"),
		randomCharFrom(specials),
	}
	for len(chars) < length {
		chars = append(chars, randomCharFrom(pool))
	}
	shuffleRunes(chars)
	return string(chars[:length])
}

func generateCursorPassword() string {
	return randomCharset(16, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!@#$")
}

func generateKiroPassword() string {
	return tokenURLSafe(12) + "!A1"
}

var _ = time.Now
