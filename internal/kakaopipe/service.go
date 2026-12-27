package kakaopipe

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/platforms"
	"fuckgpt-go/internal/providers"
	"fuckgpt-go/internal/tasks"
)

// Service mirrors features.kakao_pipeline.service.KakaoPipelineService.
type Service struct{}

// NewService constructs a stateless KakaoPipelineService (account locks are process-wide).
func NewService() *Service { return &Service{} }

var (
	accountLocksMu sync.Mutex
	accountLocks   = map[int]*sync.Mutex{}
)

func accountLock(accountID int) *sync.Mutex {
	accountLocksMu.Lock()
	defer accountLocksMu.Unlock()
	lock, ok := accountLocks[accountID]
	if !ok {
		lock = &sync.Mutex{}
		accountLocks[accountID] = lock
	}
	return lock
}

// ---------- constants ----------

var activeStates = map[string]bool{
	"supplier_submitting": true, "supplier_processing": true,
	"scanner_submitting": true, "scanner_processing": true, "scanner_accepted_untracked": true,
	"scanner_succeeded": true, "plus_checking": true, "plus_pending": true,
}

const codexPostActionState = "codex_post_action"

var backgroundPollStates = map[string]bool{
	"supplier_submitting": true, "supplier_processing": true,
	"scanner_submitting": true, "scanner_processing": true, "scanner_accepted_untracked": true,
	"scanner_succeeded": true, "plus_checking": true, "plus_pending": true,
	codexPostActionState: true,
}

var remoteBackgroundPollStates = map[string]bool{
	"supplier_submitting": true, "supplier_processing": true,
	"scanner_submitting": true, "scanner_processing": true, "scanner_accepted_untracked": true,
	"scanner_succeeded": true, "plus_checking": true, "plus_pending": true,
}

var archiveUncertainStates = map[string]bool{
	"supplier_poll_failed": true, "supplier_submit_unconfirmed": true,
	"scanner_poll_failed": true, "scanner_submit_unconfirmed": true,
	"scanner_recovery_unconfirmed": true, "plus_unconfirmed": true, "plus_check_failed": true,
}

var kakaoAccountViews = map[string]bool{
	"workspace": true, "completed": true, "archived": true, "all": true,
}

var archiveDispositions = map[string]bool{
	"auto": true, "completed": true, "abandoned": true,
}

var terminalRemoteFailures = map[string]bool{
	"FAILED": true, "CANCELLED": true, "EXPIRED": true, "REJECTED": true,
}

var i7ScannerSuccessStatuses = map[string]bool{
	"SUCCESS": true, "SUCCEEDED": true, "COMPLETED": true, "CONFIRMED": true,
}

var i7SubscriptionSuccessStatuses = map[string]bool{
	"VERIFIED": true, "PLUS": true,
}

var workstationProcessingStatuses = map[string]bool{
	"QUEUED": true, "PENDING": true, "PROCESSING": true, "ASSIGNED": true, "RUNNING": true, "CHECKING": true,
}

var workstationFailureStatuses = map[string]bool{
	"FAILED": true, "EXPIRED": true, "CANCELLED": true, "REJECTED": true, "ERROR": true, "CLOSED": true,
}

const (
	maxArchiveBatchSize             = 500
	maxScannerPollFailures          = 6
	supplierProcessingWindowSeconds = 15 * 60
	scannerProcessingWindowSeconds  = 30 * 60
	submitRecoveryGraceSeconds      = 60
	untrackedPlusInitialDelaySecs   = 30
	untrackedPlusWindowSeconds      = 30 * 60
	plusConfirmWindowSeconds        = 10 * 60
	plusConfirmMinIntervalSeconds   = 60
	plusConfirmMaxIntervalSeconds   = 120
)

var untrackedPlusInitialDelays = []int{30, 60}
var plusConfirmInitialDelays = []int{5, 10, 30, 30, 30}

// ---------- helpers ----------

func firstTruthyText(values ...any) string {
	for _, v := range values {
		if pyTruthy(v) {
			return text(v)
		}
	}
	return ""
}

func findScanValue(value any, wanted map[string]bool) string {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if wanted[normalizedKey(key)] {
				if t := text(v[key]); t != "" {
					return t
				}
			}
		}
		for _, key := range keys {
			if found := findScanValue(v[key], wanted); found != "" {
				return found
			}
		}
	case []any:
		for _, child := range v {
			if found := findScanValue(child, wanted); found != "" {
				return found
			}
		}
	case []map[string]any:
		for _, child := range v {
			if found := findScanValue(child, wanted); found != "" {
				return found
			}
		}
	}
	return ""
}

var expiresFoundKeys = map[string]bool{"expires_at": true, "expire_at": true, "expired_at": true}
var qrFoundKeys = map[string]bool{"qr_url": true, "qrcode_url": true, "qr_code": true, "scan_url": true}

func validPaymentURL(value string) (string, error) {
	textVal := text(value)
	parsed, err := url.Parse(textVal)
	if err != nil {
		return "", fmt.Errorf("供应商返回的不是受支持的 NicePay HTTPS 长链")
	}
	host := strings.ToLower(parsed.Hostname())
	if parsed.Scheme != "https" || host == "" || !(host == "nicepay.co.kr" || strings.HasSuffix(host, ".nicepay.co.kr")) {
		return "", fmt.Errorf("供应商返回的不是受支持的 NicePay HTTPS 长链")
	}
	return textVal, nil
}

func safeScanURL(value string) string {
	textVal := text(value)
	parsed, err := url.Parse(textVal)
	if err != nil {
		return ""
	}
	if (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
		return textVal
	}
	return ""
}

func scannerOutcome(data map[string]any) string {
	mainStatus := strings.ToUpper(text(data["status"]))
	subscription := asAnyMap(data["subscription"])
	subscriptionStatus := strings.ToUpper(text(subscription["status"]))
	if terminalRemoteFailures[mainStatus] || terminalRemoteFailures[subscriptionStatus] {
		return "failed"
	}
	if i7ScannerSuccessStatuses[mainStatus] && i7SubscriptionSuccessStatuses[subscriptionStatus] {
		return "success"
	}
	return "processing"
}

func workstationOutcome(status string) string {
	normalized := strings.ToUpper(text(status))
	switch {
	case normalized == "COMPLETED":
		return "success"
	case normalized == "UNKNOWN":
		return "missing"
	case workstationFailureStatuses[normalized]:
		return "failed"
	case workstationProcessingStatuses[normalized]:
		return "processing"
	default:
		return "unrecognized"
	}
}

func problemFromPayload(data map[string]any, defaultCode, defaultMessage string) (string, string) {
	errorObj := asAnyMap(data["error"])
	code := firstTruthyText(errorObj["code"], data["problemCode"])
	if code == "" {
		code = defaultCode
	}
	message := firstTruthyText(errorObj["message"], data["problemReason"])
	if message == "" {
		message = defaultMessage
	}
	return code, message
}

func isDuplicatePaymentSubmission(err error) bool {
	cae, ok := AsCustomerApiProblem(err)
	if !ok || cae.StatusCode != 409 {
		return false
	}
	compact := compactAlnum(strings.ToLower(cae.Code + " " + cae.Message))
	for _, token := range []string{"支付链接已经提交", "支付链接已提交", "paymentlinkalreadysubmitted", "duplicatepaymentlink"} {
		if strings.Contains(compact, token) {
			return true
		}
	}
	return strings.Contains(compact, "支付链接") && strings.Contains(compact, "重复点击")
}

func isAmbiguousSubmitProblem(err error) bool {
	cae, ok := AsCustomerApiProblem(err)
	if !ok {
		return true
	}
	if cae.Code == "network_error" || cae.Code == "invalid_json" || cae.Code == "invalid_response" {
		return true
	}
	return cae.StatusCode >= 500
}

func isTransientPollProblem(err error) bool {
	cae, ok := AsCustomerApiProblem(err)
	if !ok {
		return false
	}
	if cae.Code == "network_error" || cae.Code == "invalid_json" || cae.Code == "invalid_response" {
		return true
	}
	return cae.StatusCode >= 500
}

func isMissingSubmissionProblem(err error) bool {
	cae, ok := AsCustomerApiProblem(err)
	return ok && cae.Code == "submission_missing"
}

func (s *Service) accountCredentials(accountID int) (string, string, error) {
	account := accounts.BuildPlatformAccount(accountID)
	if account == nil || text(account["platform"]) != "chatgpt" {
		return "", "", fmt.Errorf("ChatGPT 账号不存在")
	}
	extra := asAnyMap(account["extra"])
	token := firstTruthyText(account["token"], extra["access_token"], extra["accessToken"])
	sessionCookie := firstTruthyText(extra["session_cookie"], extra["session_token"], extra["sessionToken"])
	if sessionCookie == "" && pyTruthy(extra["cookies"]) {
		cookies := extra["cookies"]
		if s, ok := cookies.(string); ok {
			sessionCookie = s
		} else {
			sessionCookie = dumpJSON(cookies, "{}")
		}
	}
	if token == "" && sessionCookie == "" {
		return "", "", fmt.Errorf("账号缺少 session_cookie 和 access_token")
	}
	return token, sessionCookie, nil
}

func planIndicatesPlus(plan, planState string) bool {
	if strings.ToLower(text(planState)) == "subscribed" {
		return true
	}
	lower := strings.ToLower(text(plan))
	for _, token := range []string{"plus", "pro", "team", "business", "enterprise"} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func (s *Service) accountIsPlus(accountID int) bool {
	account := accounts.Get(accountID)
	if account == nil {
		return false
	}
	view := asAnyMap(account["account_view"])
	subscription := asAnyMap(view["subscription"])
	plan := firstTruthyText(subscription["plan"], account["plan_name"])
	planState := firstTruthyText(subscription["state"], account["plan_state"])
	return planIndicatesPlus(plan, planState)
}

func (s *Service) accountPlusFromSnapshot(accountID int, checkStartedAt time.Time) (bool, string, string, bool) {
	account := accounts.Get(accountID)
	if account == nil {
		account = map[string]any{}
	}
	view := asAnyMap(account["account_view"])
	subscription := asAnyMap(view["subscription"])
	statusView := asAnyMap(view["status"])
	checkedAtRaw := statusView["checked_at"]
	if !pyTruthy(checkedAtRaw) {
		checkedAtRaw = account["checked_at"]
	}
	checkedAt, checkedOK := parseDateTime(checkedAtRaw)
	freshCheck := checkedOK && !checkedAt.Before(checkStartedAt)
	plan := strings.ToLower(firstTruthyText(subscription["plan"], account["plan_name"]))
	planState := strings.ToLower(firstTruthyText(subscription["state"], account["plan_state"]))
	isPlus := freshCheck && planIndicatesPlus(plan, planState)
	return isPlus, plan, planState, freshCheck
}

// ---------- action runtime + recovery ----------

type actionResult struct {
	Ok    bool
	Data  map[string]any
	Error string
}

type accountSnapshot struct {
	Ok    bool
	Valid *bool
	Data  map[string]any
	Error string
}

func snapshotFromAction(result actionResult) accountSnapshot {
	snap := accountSnapshot{Ok: result.Ok, Data: result.Data, Error: result.Error}
	if result.Data != nil {
		if raw, exists := result.Data["valid"]; exists {
			if b, ok := raw.(bool); ok {
				snap.Valid = &b
			}
		}
	}
	return snap
}

type reloginResult struct {
	Ok    bool
	Data  map[string]any
	Error string
}

type authRecoveryFlags struct {
	Attempted      bool
	ReloginOk      bool
	RecoveryFailed bool
}

func (s *Service) appendAccountPipelineEvent(accountID int, message, level string) {
	row, err := core.QueryOne("SELECT events_json, archived_at FROM kakao_pipelines WHERE account_id=?", accountID)
	if err != nil || row == nil {
		return
	}
	if row["archived_at"] != nil {
		return
	}
	events := core.ParseJSONList(rowStr(row, "events_json"))
	events = append(events, map[string]any{
		"time":    formatNowZ(),
		"level":   level,
		"message": truncateRunes(message, 1000),
		"detail":  map[string]any{},
	})
	if len(events) > 200 {
		events = events[len(events)-200:]
	}
	now := dbTimeString(nowUTC())
	_, _ = core.DB().Exec("UPDATE kakao_pipelines SET events_json=?, updated_at=? WHERE account_id=? AND archived_at IS NULL",
		dumpJSON(events, "[]"), now, accountID)
}

func (s *Service) rawRunAction(accountID int, actionID string, params map[string]any) actionResult {
	account := accounts.BuildPlatformAccount(accountID)
	logFn := func(message string) {
		s.appendAccountPipelineEvent(accountID, message, "info")
	}
	opts := &platforms.ActionOptions{Log: logFn}
	result, err := platforms.ExecuteAction("chatgpt", actionID, account, params, opts)
	if err != nil {
		errorText := err.Error()
		_ = accounts.ApplyActionResult(accountID, "chatgpt", actionID, map[string]any{"ok": false, "error": errorText})
		return actionResult{Ok: false, Data: map[string]any{}, Error: errorText}
	}
	if result == nil {
		_ = accounts.ApplyActionResult(accountID, "chatgpt", actionID, map[string]any{"ok": false, "error": "平台动作返回格式无效"})
		return actionResult{Ok: false, Data: map[string]any{}, Error: "平台动作返回格式无效"}
	}
	ok := pyTruthy(result["ok"])
	data := asAnyMap(result["data"])
	errorText := text(result["error"])
	_ = accounts.ApplyActionResult(accountID, "chatgpt", actionID, map[string]any{
		"ok":    ok,
		"error": errorText,
		"data":  data,
	})
	return actionResult{Ok: ok, Data: data, Error: errorText}
}

func (s *Service) acquireWorkerProxy(accountID int) (string, error) {
	key := providers.DefaultProviderKey("proxy", true)
	if key == "" {
		return "", fmt.Errorf("代理服务未返回可用代理")
	}
	def, _ := providers.GetDefinition("proxy", key)
	if def == nil {
		return "", fmt.Errorf("代理服务配置不存在")
	}
	runtime := providers.ResolveRuntimeSettings("proxy", key, nil)
	driver := def.DriverType
	if driver == "" {
		driver = key
	}
	client, err := providers.CreateProxyProvider(driver, runtime)
	if err != nil {
		return "", fmt.Errorf("代理获取失败: %s", err.Error())
	}
	policy := providers.LoadWorkerProxyPolicy()
	attempts := policy.AcquireMaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	lastReason := "代理服务未返回可用代理"
	for attempt := 1; attempt <= attempts; attempt++ {
		proxy, err := client.GetProxy()
		proxy = strings.TrimSpace(proxy)
		if err != nil {
			lastReason = err.Error()
		} else if proxy == "" {
			lastReason = "代理服务未返回可用代理"
		} else {
			valid := true
			if policy.PreflightEnabled {
				probe, probeErr := providers.ProbeProxy(proxy, &policy)
				if probeErr != nil {
					lastReason = "代理预检失败: " + probeErr.Error()
					valid = false
				} else if probe != nil && providers.UnsupportedOpenAIRegions[probe.Country] {
					lastReason = fmt.Sprintf("代理出口地区不受支持 %s (%s)", probe.Country, probe.ExitIP)
					valid = false
				}
			}
			if valid {
				effective := providers.ChainProxyURL(proxy)
				if effective == "" {
					effective = proxy
				}
				return effective, nil
			}
		}
		if attempt < attempts && policy.AcquireRetryDelay > 0 {
			time.Sleep(time.Duration(policy.AcquireRetryDelay * float64(time.Second)))
		}
	}
	return "", fmt.Errorf("代理获取失败: %s", lastReason)
}

func isRetryableNetworkError(message string) bool {
	lower := strings.ToLower(message)
	for _, token := range []string{
		"timeout", "timed out", "connection", "connectionreset", "connection refused", "eof",
		"network", "temporary failure", "超时", "连接失败", "网络",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func (s *Service) executeActionWithWorkerProxy(accountID int, actionID string, params map[string]any, scopeID string) actionResult {
	proxyMode := normalizeProxyMode(text(params["platform_proxy_mode"]), "direct")
	if proxyMode != "proxy_service" {
		runtimeParams := copyMap(params)
		runtimeParams["_traffic_task_id"] = scopeID
		return s.rawRunAction(accountID, actionID, runtimeParams)
	}
	policy := providers.LoadWorkerProxyPolicy()
	attempts := policy.ReplaceMaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var last actionResult
	for attempt := 1; attempt <= attempts; attempt++ {
		proxyURL, err := s.acquireWorkerProxy(accountID)
		if err != nil {
			return actionResult{Ok: false, Data: map[string]any{}, Error: err.Error()}
		}
		runtimeParams := copyMap(params)
		runtimeParams["platform_proxy_mode"] = "manual"
		runtimeParams["platform_proxy_value"] = proxyURL
		runtimeParams["_proxy_log_mode"] = "proxy_service"
		runtimeParams["_traffic_task_id"] = scopeID
		result := s.rawRunAction(accountID, actionID, runtimeParams)
		last = result
		retry := !result.Ok && isRetryableNetworkError(result.Error)
		if !retry || attempt >= attempts {
			return result
		}
		s.appendAccountPipelineEvent(accountID, fmt.Sprintf("代理网络异常，换 IP 重试 (%d/%d): %s", attempt+1, attempts, result.Error), "warning")
	}
	return last
}

func (s *Service) queryAccountStateWithRelogin(accountID int) (actionResult, authRecoveryFlags) {
	proxyOptions := s.accountProxyOptions()
	queryParams := map[string]any{
		"platform_proxy_mode":  proxyOptions["mode"],
		"platform_proxy_value": proxyOptions["value"],
	}
	scopeID := fmt.Sprintf("kakao-plus:%d", accountID)
	execute := func(actionID string, params map[string]any) actionResult {
		return s.executeActionWithWorkerProxy(accountID, actionID, params, scopeID)
	}
	logEvent := func(message, level string) {
		s.appendAccountPipelineEvent(accountID, message, level)
	}
	checkState := func() accountSnapshot {
		return snapshotFromAction(execute("query_state", queryParams))
	}
	relogin := func() reloginResult {
		params := map[string]any{
			"browser_mode":         "headless",
			"keep_browser_open":    "false",
			"platform_proxy_mode":  queryParams["platform_proxy_mode"],
			"platform_proxy_value": queryParams["platform_proxy_value"],
		}
		res := execute("relogin", params)
		return reloginResult{Ok: res.Ok, Data: res.Data, Error: res.Error}
	}

	label := "Plus "
	initial := checkState()
	flags := authRecoveryFlags{}
	finalSnap := initial
	reloginError := ""
	reloginData := map[string]any{}
	if initial.Ok && initial.Valid != nil && !*initial.Valid {
		flags.Attempted = true
		logEvent(label+"检测发现账号登录已失效，开始自动重新登录", "warning")
		reloginRes := relogin()
		flags.ReloginOk = reloginRes.Ok
		reloginError = reloginRes.Error
		reloginData = reloginRes.Data
		if !reloginRes.Ok {
			flags.RecoveryFailed = true
			errText := reloginRes.Error
			if errText == "" {
				errText = "未知错误"
			}
			logEvent(label+"自动重新登录失败: "+errText, "error")
		} else {
			logEvent(label+"自动重新登录成功，重新刷新账号状态与额度", "info")
			refreshed := checkState()
			finalSnap = refreshed
			if refreshed.Ok && refreshed.Valid != nil && !*refreshed.Valid {
				flags.RecoveryFailed = true
				reloginError = "自动重新登录后账号仍为失效状态"
				logEvent(label+reloginError, "error")
			} else if refreshed.Ok {
				stateLabel := "状态未确定"
				if refreshed.Valid != nil && *refreshed.Valid {
					stateLabel = "有效"
				}
				logEvent(label+"重新登录后刷新完成: "+stateLabel, "info")
			} else if !refreshed.Ok {
				errText := refreshed.Error
				if errText == "" {
					errText = "未知错误"
				}
				logEvent(label+"重新登录成功，但刷新账号状态失败: "+errText, "warning")
			}
		}
	}
	if !flags.Attempted {
		return actionResult{Ok: initial.Ok, Data: initial.Data, Error: initial.Error}, flags
	}
	if !flags.ReloginOk {
		if reloginError == "" {
			reloginError = "自动重新登录失败"
		}
		return actionResult{Ok: false, Data: reloginData, Error: "账号失效且" + reloginError}, flags
	}
	if flags.RecoveryFailed {
		errText := reloginError
		if errText == "" {
			errText = "自动重新登录后账号仍为失效状态"
		}
		return actionResult{Ok: false, Data: finalSnap.Data, Error: errText}, flags
	}
	return actionResult{Ok: finalSnap.Ok, Data: finalSnap.Data, Error: finalSnap.Error}, flags
}

// ---------- single pipeline access ----------

func (s *Service) getAccountPipelineLocked(accountID int) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, true)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("账号还没有 Kakao 操作记录")
	}
	return serializePipeline(p, true, 0, nil), nil
}

// GetAccountPipeline returns the detail pipeline for an account.
func (s *Service) GetAccountPipeline(accountID int) (map[string]any, error) {
	return s.getAccountPipelineLocked(accountID)
}

// SetCodexPostActionsEnabled persists which surface owns the optional Codex/push tail.
func (s *Service) SetCodexPostActionsEnabled(accountID int, enabled bool) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("Kakao pipeline does not exist")
	}
	if p.State != "completed" {
		p.CodexPostActionArmed = enabled
		p.CodexPostActionDoneAt = nullDBTime(time.Time{})
		p.UpdatedAt = dbTimeString(nowUTC())
		if err := p.Save(); err != nil {
			return nil, err
		}
	}
	return serializePipeline(p, true, 0, nil), nil
}

// ---------- accounts listing ----------

func likeSearchCondition(searchText string) (string, []any) {
	escaped := strings.ReplaceAll(searchText, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "%", "\\%")
	escaped = strings.ReplaceAll(escaped, "_", "\\_")
	pattern := "%" + escaped + "%"
	allDigits := searchText != ""
	for _, r := range searchText {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		if id, err := strconv.Atoi(searchText); err == nil {
			return "(a.id = ? OR LOWER(a.email) LIKE LOWER(?) ESCAPE '\\')", []any{id, pattern}
		}
	}
	return "LOWER(a.email) LIKE LOWER(?) ESCAPE '\\'", []any{pattern}
}

// ListAccounts mirrors KakaoPipelineService.list_accounts.
func (s *Service) ListAccounts(search string, page, pageSize int, view string) (map[string]any, error) {
	selectedView := strings.ToLower(text(view))
	if selectedView == "" {
		selectedView = "workspace"
	}
	if !kakaoAccountViews[selectedView] {
		return nil, fmt.Errorf("未知 Kakao 账号视图")
	}
	boundedPage := page
	if boundedPage < 1 {
		boundedPage = 1
	}
	boundedPageSize := pageSize
	if boundedPageSize < 1 {
		boundedPageSize = 1
	}
	if boundedPageSize > 100 {
		boundedPageSize = 100
	}
	searchText := text(search)

	fromClause := " FROM accounts a LEFT JOIN kakao_pipelines p ON p.account_id = a.id WHERE a.platform = ?"
	args := []any{"chatgpt"}
	if searchText != "" {
		cond, condArgs := likeSearchCondition(searchText)
		fromClause += " AND " + cond
		args = append(args, condArgs...)
	}
	completedCondition := "((p.state = 'completed' OR p.final_result = 'plus') AND (p.codex_post_action_armed = 0 OR p.codex_post_action_done_at IS NOT NULL))"
	switch selectedView {
	case "workspace":
		fromClause += " AND p.archived_at IS NULL AND (p.id IS NULL OR NOT " + completedCondition + ")"
	case "completed":
		fromClause += " AND p.archived_at IS NULL AND p.id IS NOT NULL AND " + completedCondition
	case "archived":
		fromClause += " AND p.archived_at IS NOT NULL"
	}
	countRow, err := core.QueryOne("SELECT COUNT(a.id) AS total"+fromClause, args...)
	if err != nil {
		return nil, err
	}
	total := 0
	if countRow != nil {
		total = pyInt(countRow["total"])
	}
	orderBy := " ORDER BY a.created_at DESC, a.id DESC"
	switch selectedView {
	case "archived":
		orderBy = " ORDER BY p.archived_at DESC, a.id DESC"
	case "completed":
		orderBy = " ORDER BY COALESCE(p.completed_at, p.updated_at) DESC, a.id DESC"
	}
	pageArgs := append(append([]any{}, args...), boundedPageSize, (boundedPage-1)*boundedPageSize)
	rows, err := core.QueryAll("SELECT a.id, a.email, a.created_at"+fromClause+orderBy+" LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, err
	}
	accountIDs := make([]int, 0, len(rows))
	for _, row := range rows {
		accountIDs = append(accountIDs, rowInt(row, "id"))
	}
	views := map[int]map[string]any{}
	if len(accountIDs) > 0 {
		views = accounts.LoadAccountViews(accountIDs)
	}
	pageAccounts := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		accountID := rowInt(row, "id")
		account := views[accountID]
		if account == nil {
			account = accounts.Get(accountID)
		}
		if account == nil {
			account = map[string]any{"id": accountID, "email": rowStr(row, "email")}
		}
		pageAccounts = append(pageAccounts, account)
	}
	pipelines := map[int]*Pipeline{}
	if len(accountIDs) > 0 {
		placeholders := make([]string, len(accountIDs))
		pargs := make([]any, len(accountIDs))
		for i, id := range accountIDs {
			placeholders[i] = "?"
			pargs[i] = id
		}
		if pipelineRows, perr := core.QueryAll("SELECT "+pipelineColumns+" FROM kakao_pipelines WHERE account_id IN ("+strings.Join(placeholders, ",")+")", pargs...); perr == nil {
			for _, prow := range pipelineRows {
				p := pipelineFromRow(prow)
				pipelines[p.AccountID] = p
			}
		}
	}
	postCtx := loadPostActionsContext(accountIDs, pipelines)
	items := make([]any, 0, len(pageAccounts))
	for _, account := range pageAccounts {
		accountID := pyInt(account["id"])
		accountView := asAnyMap(account["account_view"])
		identity := asAnyMap(accountView["identity"])
		subscription := asAnyMap(accountView["subscription"])
		status := asAnyMap(accountView["status"])
		security := asAnyMap(accountView["security"])
		email := firstTruthyText(identity["email"], account["email"])
		plan := firstTruthyText(subscription["plan"], account["plan_name"])
		if plan == "" {
			plan = "unknown"
		}
		planState := firstTruthyText(subscription["state"], account["plan_state"])
		if planState == "" {
			planState = "unknown"
		}
		validity := firstTruthyText(status["validity"], account["validity_status"])
		if validity == "" {
			validity = "unknown"
		}
		var checkedAt any
		if v, exists := status["checked_at"]; exists {
			checkedAt = v
		}
		items = append(items, map[string]any{
			"id":         accountID,
			"email":      email,
			"plan":       plan,
			"plan_state": planState,
			"validity":   validity,
			"checked_at": checkedAt,
			"account_view": map[string]any{
				"status": map[string]any{"checked_at": checkedAt},
				"security": map[string]any{
					"phone_bound":         pyTruthy(security["phone_bound"]),
					"phone_number_masked": text(security["phone_number_masked"]),
				},
			},
			"pipeline": serializePipeline(pipelines[accountID], false, accountID, postCtx),
		})
	}
	return map[string]any{
		"total":     total,
		"page":      boundedPage,
		"page_size": boundedPageSize,
		"view":      selectedView,
		"items":     items,
	}, nil
}

// ---------- reset ----------

// Reset removes a pipeline record (optionally cancelling linked tasks).
func (s *Service) Reset(accountID int, force bool) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return serializePipeline(nil, false, accountID, nil), nil
	}
	linkedTaskIDs := make([]string, 0, 2)
	if p.CodexTaskID != "" {
		linkedTaskIDs = append(linkedTaskIDs, p.CodexTaskID)
	}
	if p.CodexPushTaskID != "" {
		linkedTaskIDs = append(linkedTaskIDs, p.CodexPushTaskID)
	}
	linkedActive := false
	for _, taskID := range linkedTaskIDs {
		if t := tasks.LoadTaskRow(taskID); t != nil && taskActiveStatuses[t.Status] {
			linkedActive = true
			break
		}
	}
	if linkedActive && !force {
		return nil, fmt.Errorf("Codex authorization or NexusVault push is still running")
	}
	if activeStates[p.State] && !force {
		return nil, fmt.Errorf("任务进行中，不能重置")
	}
	if force {
		for _, taskID := range linkedTaskIDs {
			tasks.RequestCancel(taskID)
		}
	}
	_, err = core.DB().Exec("DELETE FROM kakao_pipelines WHERE id=?", p.ID)
	if err != nil {
		return nil, err
	}
	return serializePipeline(nil, false, accountID, nil), nil
}
