// Package platforms owns the platform runtime, action execution, account checks,
// registration flows and desktop integration for chatgpt / cursor / kiro.
// FACADE CONTRACT: consumed by tasks (and api via action descriptors).
package platforms

import (
	"fmt"
	"strings"
	"time"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

// RegisterRequest describes one platform registration attempt.
type RegisterRequest struct {
	Platform         string
	ExecutorType     string
	CaptchaSolver    string
	Proxy            string
	Extra            map[string]any
	Email            string
	Password         string
	PasswordProvided bool
	IdentityProvider string // "mailbox" or "oauth_browser"
	MailboxAccount   *providers.MailboxAccount
	OTPCallback      func(keyword string, timeout int, codePattern string) (string, error)
	LinkCallback     func(keyword string, timeout int) (string, error)
	RefreshBeforeIDs func()
	Log              func(string)
	CancelCheck      func() bool
}

// RegisterResult is the normalized registration outcome.
type RegisterResult struct {
	Email        string
	Password     string
	UserID       string
	Region       string
	Token        string
	Status       string
	TrialEndTime int64
	Extra        map[string]any
}

// ActionOptions carries proxy/log/cancel context for platform actions.
type ActionOptions struct {
	Proxy       string
	Log         func(string)
	CancelCheck func() bool
	// Optional mailbox callbacks used by relogin / enable_2fa / reset_password.
	OTPCallback  func(keyword string, timeout int, codePattern string) (string, error)
	LinkCallback func(keyword string, timeout int) (string, error)
	// ProxyResolved marks opts.Proxy as an already-effective proxy URL (for
	// example a local StageTrafficMeter relay); it is used without re-chaining.
	ProxyResolved bool
	// ProxyMode is the requested proxy mode used to classify traffic egress.
	ProxyMode string
	// TrafficTaskID is recorded on traffic events for metered actions.
	TrafficTaskID string
	// SkipTrafficMeter disables the built-in action traffic meter (callers
	// such as post-registration 2FA already wrap the action in their own meter).
	SkipTrafficMeter bool
}

// ListActionDescriptors returns platform action descriptors (id/label/params).
func ListActionDescriptors(platform string) []map[string]any {
	return actionDescriptorsFor(strings.ToLower(strings.TrimSpace(platform)))
}

// CheckAccount runs platform.check_valid for the given account map
// (see accounts.BuildPlatformAccount). Returns validity plus the raw check overview
// dict (keys like valid, checked_at, last_error, profile, failure_code, chatgpt_usage,
// subscription_status, validity_status, remote_email, ...). ok=false with non-nil
// overview["last_error"] describes a failed check.
func CheckAccount(platform string, account map[string]any, proxy string, raiseErrors bool, timeoutSeconds int) (valid bool, overview map[string]any) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	defer func() {
		if rec := recover(); rec != nil {
			valid = false
			overview = map[string]any{
				"valid": false, "checked_at": utcnowISO(),
				"last_error": fmt.Sprint(rec), "check_error": fmt.Sprint(rec),
				"_error": fmt.Sprint(rec),
			}
		}
	}()
	if account == nil {
		return false, map[string]any{"valid": false, "checked_at": utcnowISO(), "last_error": "账号不存在", "check_error": "账号不存在"}
	}
	if timeoutSeconds <= 0 {
		timeoutSeconds = 20
	}
	if timeoutSeconds < 5 {
		timeoutSeconds = 5
	}
	extra := accountExtra(account)
	disablePool := strings.TrimSpace(proxy) == ""
	if v, ok := extra["disable_proxy_pool"]; ok && v != nil {
		disablePool = core.Truthy(v)
	}
	strictProxy := false
	if v, ok := extra["strict_proxy"]; ok && v != nil {
		strictProxy = core.Truthy(v)
	}
	raiseCheck := raiseErrors
	if v, ok := extra["raise_check_errors"]; ok && v != nil {
		raiseCheck = core.Truthy(v)
	}
	if v, ok := extra["request_timeout_seconds"]; ok && v != nil && strVal(v) != "" {
		if t := core.ToInt(v, timeoutSeconds); t > 0 {
			timeoutSeconds = t
		}
	}
	if timeoutSeconds < 5 {
		timeoutSeconds = 5
	}
	ctx := &checkContext{
		Proxy:        strings.TrimSpace(proxy),
		RaiseErrors:  raiseCheck,
		Timeout:      timeoutSeconds,
		DisablePool:  disablePool,
		StrictProxy:  strictProxy,
		Log:          func(string) {},
		Enable2FASet: false,
		Platform:     platform,
	}
	switch platform {
	case "chatgpt":
		valid, overview = chatgptCheckValid(account, ctx)
	case "cursor":
		valid, overview = cursorCheckValid(account, ctx)
	case "kiro":
		valid, overview = kiroCheckValid(account, ctx)
	default:
		overview = map[string]any{
			"valid":       false,
			"checked_at":  utcnowISO(),
			"last_error":  fmt.Sprintf("平台 '%s' 未注册", platform),
			"check_error": fmt.Sprintf("平台 '%s' 未注册", platform),
		}
		if raiseErrors {
			overview["_error"] = fmt.Sprintf("平台 '%s' 未注册", platform)
		}
		return false, overview
	}
	if overview == nil {
		overview = map[string]any{}
	}
	if _, ok := overview["checked_at"]; !ok {
		overview["checked_at"] = utcnowISO()
	}
	if _, ok := overview["valid"]; !ok {
		overview["valid"] = valid
	}
	return valid, overview
}

// ExecuteAction runs one platform action and returns the raw result dict
// {"ok": bool, "data": any, "error": str} (credentials are NOT stripped so that
// tasks/accounts can persist them; callers must sanitize before logging).
func ExecuteAction(platform, actionID string, account map[string]any, params map[string]any, opts *ActionOptions) (result map[string]any, err error) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	defer func() {
		if rec := recover(); rec != nil {
			result = actionResult(false, nil, fmt.Sprint(rec))
			err = nil
		}
	}()
	actionID = strings.TrimSpace(actionID)
	if params == nil {
		params = map[string]any{}
	}
	if account == nil {
		return actionResult(false, map[string]any{"error_type": "account_missing"}, "账号不存在"), nil
	}
	logFn := func(string) {}
	cancelCheck := func() bool { return false }
	otpCB := func(keyword string, timeout int, codePattern string) (string, error) {
		return "", fmt.Errorf("未绑定可收码邮箱")
	}
	linkCB := func(keyword string, timeout int) (string, error) {
		return "", fmt.Errorf("未绑定可收码邮箱")
	}
	hasOTP := false
	hasLink := false
	proxy := ""
	if opts != nil {
		if opts.Log != nil {
			logFn = opts.Log
		}
		if opts.CancelCheck != nil {
			cancelCheck = opts.CancelCheck
		}
		if opts.OTPCallback != nil {
			otpCB = opts.OTPCallback
			hasOTP = true
		}
		if opts.LinkCallback != nil {
			linkCB = opts.LinkCallback
			hasLink = true
		}
		if raw := strings.TrimSpace(opts.Proxy); raw != "" {
			if opts.ProxyResolved || providers.IsChainProxyURL(raw) {
				proxy = raw
			} else {
				proxy = providers.ChainProxyURL(raw)
			}
		}
	}
	if proxy == "" {
		resolvedProxy, proxyErr := resolveProxyByMode(params)
		if proxyErr != "" {
			return actionResult(false, nil, proxyErr), nil
		}
		proxy = resolvedProxy
	}
	if cancelCheck() {
		return actionResult(false, nil, "任务已取消"), nil
	}

	// Traffic metering mirrors infrastructure.platform_runtime.execute_action:
	// stage actions (enable_2fa/relogin/reset_password/codex_oauth_authorize) run
	// through a local StageTrafficMeter so the resulting bytes are attributed to
	// the account and stage (流量 column / traffic summary).
	accountID := core.ToInt(account["id"], 0)
	actionTaskID := ""
	skipMeter := false
	proxyModeOpt := ""
	if opts != nil {
		actionTaskID = opts.TrafficTaskID
		skipMeter = opts.SkipTrafficMeter
		proxyModeOpt = opts.ProxyMode
	}
	if actionTaskID == "" {
		actionTaskID = core.Str(params["_traffic_task_id"])
	}
	meterStage := ""
	if !skipMeter {
		meterStage = accounts.StageForAction(actionID)
	}
	runtimeProxy := proxy
	var actionMeter *providers.StageTrafficMeter
	meterEgress := "direct"
	meterViaFront := false
	meterStarted := time.Now()
	if meterStage != "" {
		effectiveMode := strings.TrimSpace(core.Str(params["_proxy_log_mode"]))
		if effectiveMode == "" {
			effectiveMode = proxyModeOpt
		}
		if effectiveMode == "" {
			effectiveMode = core.Str(params["platform_proxy_mode"])
		}
		meterEgress, meterViaFront = providers.ClassifyProxyRoute(proxy, effectiveMode)
		if meter, merr := providers.NewStageTrafficMeter(proxy, fmt.Sprintf("%s:%d", meterStage, accountID)); merr == nil {
			actionMeter = meter
			runtimeProxy = meter.LocalURL()
		}
	}
	if actionMeter != nil {
		defer func() {
			if actionMeter == nil {
				return
			}
			meter := actionMeter
			actionMeter = nil
			snapshot := meter.Snapshot()
			meter.Close()
			success := result != nil && core.Truthy(result["ok"])
			errText := ""
			if err != nil {
				errText = err.Error()
			} else if result != nil {
				errText = core.Str(result["error"])
			}
			accounts.RecordTrafficEvent(accountID, meterStage, meterEgress, meterViaFront, snapshot, success, errText,
				int(time.Since(meterStarted).Milliseconds()), map[string]any{"action_id": actionID}, actionTaskID)
		}()
	}

	ctx := &actionContext{
		Platform:        platform,
		Proxy:           runtimeProxy,
		Log:             logFn,
		CancelCheck:     cancelCheck,
		Params:          params,
		Account:         account,
		OTPCallback:     otpCB,
		LinkCallback:    linkCB,
		HasOTPCallback:  hasOTP,
		HasLinkCallback: hasLink,
	}
	switch platform {
	case "chatgpt":
		result, err = chatgptExecuteAction(actionID, account, ctx)
	case "cursor":
		result, err = cursorExecuteAction(actionID, account, ctx)
	case "kiro":
		result, err = kiroExecuteAction(actionID, account, ctx)
	default:
		msg := fmt.Sprintf("平台 '%s' 未注册", platform)
		return actionResult(false, map[string]any{"error_type": "not_supported"}, msg), nil
	}
	if err != nil {
		msg := err.Error()
		if isNotSupportedFailure(msg) {
			return actionResult(false, map[string]any{"error_type": "not_supported"}, msg), nil
		}
		return actionResult(false, nil, msg), nil
	}
	if result == nil {
		return actionResult(false, nil, "平台动作返回格式无效"), nil
	}
	if _, ok := result["ok"]; !ok {
		result["ok"] = false
	}
	if _, ok := result["data"]; !ok {
		result["data"] = nil
	}
	if _, ok := result["error"]; !ok {
		result["error"] = ""
	}
	if cancelCheck() {
		return actionResult(false, result["data"], "任务已取消"), nil
	}
	return result, nil
}

func isNotSupportedFailure(message string) bool {
	lowered := strings.ToLower(message)
	return strings.Contains(lowered, "notimplemented") || strings.Contains(message, "不支持") || strings.Contains(message, "未知操作") || strings.Contains(message, "Unknown action")
}

func actionResult(ok bool, data any, errText string) map[string]any {
	return map[string]any{"ok": ok, "data": data, "error": errText}
}

// RegisterAccount is implemented by platform registration flows.
func RegisterAccount(req *RegisterRequest) (*RegisterResult, error) {
	if req == nil {
		return nil, facadeErr("注册请求为空")
	}
	return registerAccountImpl(req)
}

type facadeErr string

func (e facadeErr) Error() string { return string(e) }

// ---------------------------------------------------------------------------
// Shared runtime contexts
// ---------------------------------------------------------------------------

type checkContext struct {
	Platform     string
	Proxy        string
	RaiseErrors  bool
	Timeout      int
	DisablePool  bool
	StrictProxy  bool
	Enable2FASet bool
	Email        string
	Password     string
	Extra        map[string]any
	Log          func(string)
	CancelCheck  func() bool
	OTPCallback  func(keyword string, timeout int, codePattern string) (string, error)
	LinkCallback func(keyword string, timeout int) (string, error)
}

type actionContext struct {
	Platform        string
	Proxy           string
	Log             func(string)
	CancelCheck     func() bool
	Params          map[string]any
	Account         map[string]any
	OTPCallback     func(keyword string, timeout int, codePattern string) (string, error)
	LinkCallback    func(keyword string, timeout int) (string, error)
	HasOTPCallback  bool
	HasLinkCallback bool
}

func (c *actionContext) log(message string) {
	if c != nil && c.Log != nil {
		c.Log(message)
	}
}

func (c *actionContext) cancelled() bool {
	return c != nil && c.CancelCheck != nil && c.CancelCheck()
}

func raiseIfCancelled(cancel func() bool) error {
	if cancel != nil && cancel() {
		return fmt.Errorf("任务已取消")
	}
	return nil
}

func configTruthy(extra map[string]any, key string) bool {
	if extra == nil {
		return false
	}
	return core.Truthy(extra[key])
}

func configStr(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	return strings.TrimSpace(strVal(extra[key]))
}

func configInt(extra map[string]any, key string, def int) int {
	if extra == nil {
		return def
	}
	v, ok := extra[key]
	if !ok || v == nil || strVal(v) == "" {
		return def
	}
	return core.ToInt(v, def)
}

func accountID(account map[string]any) int {
	if account == nil {
		return 0
	}
	return core.ToInt(account["id"], 0)
}

func accountEmail(account map[string]any) string {
	if account == nil {
		return ""
	}
	return strings.TrimSpace(strVal(account["email"]))
}

func accountPassword(account map[string]any) string {
	if account == nil {
		return ""
	}
	return strVal(account["password"])
}

func accountUserID(account map[string]any) string {
	if account == nil {
		return ""
	}
	return strings.TrimSpace(strVal(account["user_id"]))
}

func accountExtra(account map[string]any) map[string]any {
	if account == nil {
		return map[string]any{}
	}
	raw := account["extra"]
	if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
		return core.ParseJSONObject(s)
	}
	if m, ok := raw.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}
