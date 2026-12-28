package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/mailboxes"
	"fuckgpt-go/internal/providers"
)

const (
	autoRegisterRiskBaseCooldownSeconds = 600
	autoRegisterRiskMaxCooldownSeconds  = 3600
	autoRegisterRiskMaxBackoffLevel     = 3
	autoRegisterRiskFailureThreshold    = 3
)

func autoRegisterStatePath() string {
	return filepath.Join(core.ProjectRoot(), "data", "auto_register_state.json")
}

func nowEpoch() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

func maskProxyForLabel(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return "直连"
	}
	parsed, err := url.Parse(text)
	if err != nil || parsed.Hostname() == "" {
		return text
	}
	auth := ""
	if parsed.User != nil && parsed.User.Username() != "" {
		auth = parsed.User.Username() + ":***@"
	}
	port := ""
	if p := parsed.Port(); p != "" {
		port = ":" + p
	}
	return parsed.Scheme + "://" + auth + parsed.Hostname() + port
}

type autoRegisterLog struct {
	ID      int            `json:"id"`
	Time    string         `json:"time"`
	Level   string         `json:"level"`
	Message string         `json:"message"`
	Detail  map[string]any `json:"detail,omitempty"`
}

type autoRegisterActive struct {
	TaskID     string  `json:"task_id"`
	Email      string  `json:"email"`
	Attempt    int     `json:"attempt"`
	StartedAt  float64 `json:"started_at"`
	Provider   string  `json:"provider"`
	Executor   string  `json:"executor"`
	ProxyLabel string  `json:"proxy_label"`
}

func (a autoRegisterActive) toMap() map[string]any {
	return map[string]any{
		"task_id":     a.TaskID,
		"email":       a.Email,
		"attempt":     a.Attempt,
		"started_at":  a.StartedAt,
		"provider":    a.Provider,
		"executor":    a.Executor,
		"proxy_label": a.ProxyLabel,
	}
}

type autoRegisterRecoveryActive struct {
	ResourceID int
	Email      string
	StartedAt  float64
	Manual     bool
	Status     string
}

func (r autoRegisterRecoveryActive) toMap() map[string]any {
	return map[string]any{
		"resource_id": r.ResourceID,
		"email":       r.Email,
		"started_at":  r.StartedAt,
		"manual":      r.Manual,
		"status":      r.Status,
	}
}

// AutoRegisterService mirrors services.auto_register.AutoRegisterService.
type AutoRegisterService struct {
	mu     sync.Mutex
	saveMu sync.Mutex

	stopCh     chan struct{}
	stopClosed bool
	threadDone chan struct{}
	alive      bool
	status     string
	lastError  string

	logs   []autoRegisterLog
	logSeq int

	active       map[string]autoRegisterActive
	states       map[string]map[string]any
	statesLoaded bool
	stats        map[string]int

	recoveryActive   map[int]autoRegisterRecoveryActive
	recoveryQueue    []int
	recoveryItems    map[int]map[string]any
	recoveryRunning  map[int]chan struct{}
	recoveryWakeup   chan struct{}
	recoveryDispatch bool

	idleSignature string
	lastIdleLogAt float64

	// Circuit breaker for OpenAI create-account risk controls
	// (registration_disallowed). Prevents the auto queue from burning the whole
	// mailbox pool during a risk block.
	consecutiveRiskFailures int
	riskPausedUntil         float64
	riskBackoffLevel        int
	lastRiskLogAt           float64
}

func newAutoRegisterService() *AutoRegisterService {
	return &AutoRegisterService{
		status:          "stopped",
		logs:            []autoRegisterLog{},
		active:          map[string]autoRegisterActive{},
		states:          map[string]map[string]any{},
		stats:           map[string]int{"launched": 0, "succeeded": 0, "failed": 0, "retry_waiting": 0, "exhausted": 0, "recovered": 0, "recovery_failed": 0},
		recoveryActive:  map[int]autoRegisterRecoveryActive{},
		recoveryItems:   map[int]map[string]any{},
		recoveryRunning: map[int]chan struct{}{},
		recoveryWakeup:  make(chan struct{}, 1),
	}
}

// DefaultAutoRegister is the process-wide auto-register service.
var DefaultAutoRegister = newAutoRegisterService()

func (s *AutoRegisterService) log(message, level string, detail ...map[string]any) {
	if level == "" {
		level = "info"
	}
	s.mu.Lock()
	s.logSeq++
	entry := autoRegisterLog{
		ID:      s.logSeq,
		Time:    utcNowISO(),
		Level:   strings.TrimSpace(level),
		Message: message,
	}
	for _, d := range detail {
		if len(d) > 0 {
			copied := map[string]any{}
			for k, v := range d {
				copied[k] = v
			}
			entry.Detail = copied
			break
		}
	}
	s.logs = append(s.logs, entry)
	if len(s.logs) > 500 {
		s.logs = s.logs[len(s.logs)-500:]
	}
	s.mu.Unlock()
}

func (s *AutoRegisterService) loadStates() {
	s.mu.Lock()
	if s.statesLoaded {
		s.mu.Unlock()
		return
	}
	s.statesLoaded = true
	s.mu.Unlock()

	orphanEmails := ReclaimOrphanedAllocations()
	normalizedEmails := NormalizeRetryablePendingReviews()
	raw, err := os.ReadFile(autoRegisterStatePath())
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.log(fmt.Sprintf("读取自动注册状态文件失败，将重新开始: %v", err), "warning")
		}
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		s.log(fmt.Sprintf("读取自动注册状态文件失败，将重新开始: %v", err), "warning")
		return
	}
	loadedStates := map[string]map[string]any{}
	if emails, ok := payload["emails"].(map[string]any); ok {
		for email, value := range emails {
			key := strings.ToLower(strings.TrimSpace(email))
			if key == "" {
				continue
			}
			if m, ok := value.(map[string]any); ok {
				copied := map[string]any{}
				for k, v := range m {
					copied[k] = v
				}
				loadedStates[key] = copied
			}
		}
	}
	loadedStats := map[string]int{}
	for key := range s.stats {
		loadedStats[key] = s.stats[key]
	}
	if stats, ok := payload["stats"].(map[string]any); ok {
		for key := range loadedStats {
			if v, exists := stats[key]; exists {
				loadedStats[key] = anyInt(v, loadedStats[key])
			}
		}
	}
	conflictEmails := []string{}
	for email, state := range loadedStates {
		if core.Str(state["status"]) != "exhausted" {
			continue
		}
		lastErr := strings.ToLower(core.Str(state["last_error"]))
		if strings.Contains(lastErr, "收件箱正在被其他任务占用") || strings.Contains(lastErr, "已被另一个注册尝试领取") ||
			strings.Contains(lastErr, "指定邮箱当前不可用") {
			delete(loadedStates, email)
			conflictEmails = append(conflictEmails, email)
		}
	}
	for _, email := range append(append([]string{}, normalizedEmails...), orphanEmails...) {
		delete(loadedStates, email)
	}
	s.mu.Lock()
	s.states = loadedStates
	s.stats = loadedStats
	s.mu.Unlock()
	if len(orphanEmails) > 0 {
		s.log(fmt.Sprintf("已清理 %d 个任务已结束/不存在的孤儿邮箱占用并放回池中", len(orphanEmails)), "warning")
	}
	if len(conflictEmails) > 0 {
		s.log(fmt.Sprintf("已重置 %d 个因同收件箱别名并发冲突而误耗尽的邮箱状态", len(conflictEmails)), "warning")
	}
	if len(normalizedEmails) > 0 {
		s.log(fmt.Sprintf("已将 %d 个非登录恢复类待复核邮箱（registration_disallowed 等）重新放回邮箱池并设置冷却，等待后续重新注册", len(normalizedEmails)), "warning")
	}
	if len(normalizedEmails)+len(orphanEmails)+len(conflictEmails) > 0 {
		s.saveStates()
	}
}

func (s *AutoRegisterService) saveStates() {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	emails := map[string]map[string]any{}
	for k, v := range s.states {
		copied := map[string]any{}
		for kk, vv := range v {
			copied[kk] = vv
		}
		emails[k] = copied
	}
	stats := map[string]int{}
	for k, v := range s.stats {
		stats[k] = v
	}
	s.mu.Unlock()

	path := autoRegisterStatePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.log(fmt.Sprintf("保存自动注册状态失败: %v", err), "warning")
		return
	}
	temp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	file, err := os.Create(temp)
	if err != nil {
		s.log(fmt.Sprintf("保存自动注册状态失败: %v", err), "warning")
		return
	}
	payload := map[string]any{"emails": emails, "stats": stats}
	enc := json.NewEncoder(file)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	encErr := enc.Encode(payload)
	closeErr := file.Close()
	if encErr != nil || closeErr != nil {
		_ = os.Remove(temp)
		if encErr != nil {
			s.log(fmt.Sprintf("保存自动注册状态失败: %v", encErr), "warning")
		} else {
			s.log(fmt.Sprintf("保存自动注册状态失败: %v", closeErr), "warning")
		}
		return
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		s.log(fmt.Sprintf("保存自动注册状态失败: %v", err), "warning")
	}
}

// Start launches the polling loop if not already running.
func (s *AutoRegisterService) Start() map[string]any {
	s.loadStates()
	s.mu.Lock()
	if s.alive {
		s.mu.Unlock()
		return s.Snapshot()
	}
	s.stopCh = make(chan struct{})
	s.stopClosed = false
	s.status = "running"
	s.lastError = ""
	s.alive = true
	stopCh := s.stopCh
	done := make(chan struct{})
	s.threadDone = done
	s.mu.Unlock()
	go s.run(stopCh, done)
	return s.Snapshot()
}

// Stop asks the polling loop to stop and joins it briefly.
func (s *AutoRegisterService) Stop() map[string]any {
	s.mu.Lock()
	if s.stopCh != nil && !s.stopClosed {
		close(s.stopCh)
		s.stopClosed = true
	}
	if s.status == "running" || s.status == "waiting" {
		s.status = "stopping"
	}
	done := s.threadDone
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	s.mu.Lock()
	if !s.alive {
		s.status = "stopped"
		s.threadDone = nil
	}
	s.mu.Unlock()
	return s.Snapshot()
}

func waitStop(stopCh chan struct{}, seconds float64) bool {
	if seconds < 0 {
		seconds = 0
	}
	timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-stopCh:
		return true
	case <-timer.C:
		return false
	}
}

func stopRequested(stopCh chan struct{}) bool {
	select {
	case <-stopCh:
		return true
	default:
		return false
	}
}

func (s *AutoRegisterService) setStatus(status string) {
	s.mu.Lock()
	s.status = status
	s.mu.Unlock()
}

func (s *AutoRegisterService) run(stopCh chan struct{}, done chan struct{}) {
	defer close(done)
	s.log("自动注册服务已启动", "success")
	finalStatus := "stopped"
	panicked := false
	defer func() {
		if rec := recover(); rec != nil {
			panicked = true
			s.mu.Lock()
			s.status = "error"
			s.lastError = fmt.Sprint(rec)
			s.mu.Unlock()
			s.log("自动注册服务异常停止: "+truncateRunes(fmt.Sprint(rec), 300), "error")
		}
		s.mu.Lock()
		if !panicked {
			s.status = finalStatus
		}
		if s.threadDone == done {
			s.alive = false
			s.threadDone = nil
		}
		status := s.status
		s.mu.Unlock()
		if status != "error" {
			s.log("自动注册服务已停止", "info")
		}
	}()

	for !stopRequested(stopCh) {
		cfg := GetAutoRegisterConfig()
		if !pythonTruthy(cfg["auto_register_enabled"]) {
			// Keep the loop alive for automatic pending-review recovery when
			// only auto_register_recovery_enabled is turned on. Previously the
			// loop exited immediately and the recovery toggle silently did
			// nothing unless full auto registration was also running.
			if !pythonTruthy(cfg["auto_register_recovery_enabled"]) {
				s.log("自动注册与待复核恢复开关均已关闭，服务停止", "info")
				finalStatus = "stopped"
				return
			}
			s.setStatus("waiting")
			s.maybeAutoRecovery(cfg)
			poll := anyRegisterInt(cfg["auto_register_poll_seconds"], 15)
			if poll < 2 {
				poll = 2
			}
			if waitStop(stopCh, float64(poll)) {
				break
			}
			continue
		}
		s.reapActive(cfg)
		s.mu.Lock()
		riskPausedUntil := s.riskPausedUntil
		s.mu.Unlock()
		if now := nowEpoch(); now < riskPausedUntil {
			s.setStatus("waiting")
			poll := anyRegisterInt(cfg["auto_register_poll_seconds"], 15)
			if poll < 2 {
				poll = 2
			}
			s.mu.Lock()
			shouldLog := now-s.lastRiskLogAt >= 60
			if shouldLog {
				s.lastRiskLogAt = now
			}
			s.mu.Unlock()
			if shouldLog {
				s.log(fmt.Sprintf("检测到 OpenAI 注册风控（registration_disallowed），自动注册暂停派发中，剩余 %d 秒", int(riskPausedUntil-now)), "warning")
			}
			s.maybeAutoRecovery(cfg)
			if waitStop(stopCh, float64(poll)) {
				break
			}
			continue
		}
		provider := s.resolveProvider(cfg)
		poolInfo := s.apiMailboxSnapshot(provider)
		if !pythonTruthy(poolInfo["supported"]) {
			s.setStatus("waiting")
			message := core.Str(poolInfo["error"])
			if message == "" {
				message = "邮箱服务商不支持自动注册队列"
			}
			s.mu.Lock()
			changed := message != s.idleSignature
			if changed {
				s.idleSignature = message
			}
			s.mu.Unlock()
			if changed {
				s.log(message, "error")
			}
			poll := anyRegisterInt(cfg["auto_register_poll_seconds"], 15)
			if poll < 2 {
				poll = 2
			}
			if waitStop(stopCh, float64(poll)) {
				return
			}
			continue
		}
		availableEmails := stringListOf(poolInfo["available_emails"])
		activeEmails := s.activeEmailSet()
		slots := anyRegisterInt(cfg["auto_register_concurrency"], 1) - len(activeEmails)
		if slots < 0 {
			slots = 0
		}
		candidates, fresh, retryable := s.selectQueue(availableEmails, cfg, activeEmails)
		if slots > 0 && len(candidates) > 0 {
			s.setStatus("running")
			s.mu.Lock()
			s.idleSignature = ""
			s.lastIdleLogAt = 0
			s.mu.Unlock()
			for _, email := range selectUniqueInboxCandidates(candidates, activeEmails, slots) {
				if stopRequested(stopCh) {
					break
				}
				key := strings.ToLower(strings.TrimSpace(email))
				s.mu.Lock()
				attempts := anyInt(s.states[key]["attempts"], 0)
				s.mu.Unlock()
				if err := s.launchTask(email, attempts+1, cfg, provider); err != nil {
					s.log(fmt.Sprintf("启动邮箱 %s 的注册任务失败: %s", email, truncateRunes(err.Error(), 300)), "error", map[string]any{"email": email})
				}
			}
		} else {
			s.setStatus("waiting")
			now := nowEpoch()
			signature := fmt.Sprintf("available=%d;fresh=%d;retry=%d;active=%d;error=%s",
				len(availableEmails), len(fresh), len(retryable), len(activeEmails), core.Str(poolInfo["error"]))
			s.mu.Lock()
			shouldLog := signature != s.idleSignature || now-s.lastIdleLogAt >= 60
			if shouldLog {
				s.idleSignature = signature
				s.lastIdleLogAt = now
			}
			s.mu.Unlock()
			if shouldLog {
				poll := anyRegisterInt(cfg["auto_register_poll_seconds"], 15)
				if errText := core.Str(poolInfo["error"]); errText != "" {
					s.log(fmt.Sprintf("邮箱池暂不可用: %s，等待 %d 秒后重试", errText, poll), "warning")
				} else if len(activeEmails) > 0 {
					s.log(fmt.Sprintf("正在等待运行中的任务（%d 个）；当前可分配邮箱 %d 个", len(activeEmails), len(availableEmails)), "info")
				} else {
					s.log(fmt.Sprintf("暂无可分配邮箱（可用 %d / 重试冷却中 %d），继续检测；检查间隔 %d 秒",
						len(availableEmails), len(retryable), poll), "info")
				}
			}
		}
		s.maybeAutoRecovery(cfg)
		poll := anyRegisterInt(cfg["auto_register_poll_seconds"], 15)
		if poll < 2 {
			poll = 2
		}
		if stopRequested(stopCh) {
			break
		}
		if waitStop(stopCh, float64(poll)) {
			break
		}
	}
}

func anyRegisterInt(value any, def int) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	parsed := core.ToInt(value, def)
	if core.Str(value) == "" {
		return def
	}
	return parsed
}

func stringListOf(value any) []string {
	switch list := value.(type) {
	case []string:
		return append([]string{}, list...)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			out = append(out, core.Str(item))
		}
		return out
	}
	return []string{}
}

func (s *AutoRegisterService) activeEmailSet() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for _, info := range s.active {
		out[strings.ToLower(strings.TrimSpace(info.Email))] = true
	}
	return out
}

func (s *AutoRegisterService) resolveRecoveryProxy(cfg map[string]any) (string, *workerProxyLease, string, error) {
	mode := strings.ToLower(strings.TrimSpace(core.Str(cfg["auto_register_recovery_proxy_mode"])))
	if mode == "" {
		mode = "follow_platform"
	}
	value := strings.TrimSpace(core.Str(cfg["auto_register_recovery_proxy_value"]))
	if mode == "follow_platform" {
		mode = strings.ToLower(strings.TrimSpace(core.Str(cfg["auto_register_proxy_mode"])))
		if mode == "" {
			mode = "direct"
		}
		value = strings.TrimSpace(core.Str(cfg["auto_register_proxy_value"]))
	}
	switch mode {
	case "front_proxy":
		front := strings.TrimSpace(providers.FrontProxyURL())
		if front == "" {
			return "", nil, "", errors.New("恢复代理选择前置代理，但系统设置中未配置前置代理")
		}
		return front, nil, "前置代理 " + maskProxyForLabel(front), nil
	case "proxy_service":
		policy := providers.LoadWorkerProxyPolicy()
		lease, err := acquireWorkerProxyLease("auto-recovery-"+core.RandomID("", 16), func(msg string) { s.log(msg, "info") }, nil, policy)
		if err != nil {
			return "", nil, "", err
		}
		return lease.URL(), lease, "代理服务 " + maskProxyForLabel(lease.URL()), nil
	case "manual":
		if value == "" {
			return "", nil, "", errors.New("恢复代理选择手动代理，但未填写代理地址")
		}
		return value, nil, "手动代理 " + maskProxyForLabel(value), nil
	}
	return "", nil, "直连", nil
}

func (s *AutoRegisterService) startRecoveryInternal(resourceID int, manual bool, allowStartDispatcher bool) (map[string]any, error) {
	rid := resourceID
	if manual {
		AllowManualRecovery(rid)
	}
	item, err := GetRecoverableResource(rid)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if _, exists := s.recoveryActive[rid]; exists {
		s.mu.Unlock()
		return map[string]any{
			"ok": true, "started": false, "message": "该邮箱的登录恢复已经在运行中", "resource": item,
		}, nil
	}
	s.recoveryActive[rid] = autoRegisterRecoveryActive{
		ResourceID: rid, Email: core.Str(item["email"]), StartedAt: nowEpoch(), Manual: manual, Status: "queued",
	}
	s.recoveryQueue = append(s.recoveryQueue, rid)
	s.recoveryItems[rid] = item
	startDispatcher := false
	if !s.recoveryDispatch && allowStartDispatcher {
		s.recoveryDispatch = true
		startDispatcher = true
	}
	s.mu.Unlock()
	if startDispatcher {
		go s.recoveryDispatchLoop()
	}
	select {
	case s.recoveryWakeup <- struct{}{}:
	default:
	}
	source := "自动"
	if manual {
		source = "手动"
	}
	s.log(fmt.Sprintf("启动%s待复核邮箱登录恢复: %s（resource #%d，尝试 #%d）",
		source, core.Str(item["email"]), rid, anyInt(item["recovery_attempts"], 0)+1), "info",
		map[string]any{"resource_id": rid, "email": item["email"]})
	return map[string]any{"ok": true, "started": true, "message": "登录恢复任务已加入队列", "resource": item}, nil
}

// StartRecovery mirrors AutoRegisterService.start_recovery.
func (s *AutoRegisterService) StartRecovery(resourceID int, manual bool) (map[string]any, error) {
	return s.startRecoveryInternal(resourceID, manual, true)
}

func (s *AutoRegisterService) recoveryDispatchLoop() {
	for {
		type startItem struct {
			rid  int
			item map[string]any
			done chan struct{}
		}
		toStart := []startItem{}
		s.mu.Lock()
		for rid, ch := range s.recoveryRunning {
			select {
			case <-ch:
				delete(s.recoveryRunning, rid)
			default:
			}
		}
		cfg := GetAutoRegisterConfig()
		limit := anyRegisterInt(cfg["auto_register_recovery_concurrency"], 1)
		if limit < 1 {
			limit = 1
		}
		if limit > 10 {
			limit = 10
		}
		for len(s.recoveryRunning) < limit && len(s.recoveryQueue) > 0 {
			rid := s.recoveryQueue[0]
			s.recoveryQueue = s.recoveryQueue[1:]
			item, hasItem := s.recoveryItems[rid]
			delete(s.recoveryItems, rid)
			entry, hasEntry := s.recoveryActive[rid]
			if !hasEntry || !hasItem {
				continue
			}
			entry.Status = "running"
			entry.StartedAt = nowEpoch()
			s.recoveryActive[rid] = entry
			ch := make(chan struct{})
			s.recoveryRunning[rid] = ch
			toStart = append(toStart, startItem{rid: rid, item: item, done: ch})
		}
		if len(s.recoveryRunning) == 0 && len(s.recoveryQueue) == 0 {
			s.recoveryDispatch = false
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		for _, st := range toStart {
			go s.recoveryThreadEntry(st.rid, st.item, cfg, st.done)
		}
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-timer.C:
		case <-s.recoveryWakeup:
			timer.Stop()
		}
		select {
		case <-s.recoveryWakeup:
		default:
		}
	}
}

func (s *AutoRegisterService) recoveryThreadEntry(resourceID int, item map[string]any, cfg map[string]any, done chan struct{}) {
	defer func() {
		if rec := recover(); rec != nil {
			s.mu.Lock()
			delete(s.recoveryActive, resourceID)
			s.mu.Unlock()
			s.log(fmt.Sprintf("待复核恢复调度异常: resource #%d：%s", resourceID, truncateRunes(fmt.Sprint(rec), 200)), "error",
				map[string]any{"resource_id": resourceID})
		}
		close(done)
		select {
		case s.recoveryWakeup <- struct{}{}:
		default:
		}
	}()
	s.recoveryWorker(resourceID, item, cfg)
}

// StartRecoveries mirrors AutoRegisterService.start_recoveries.
func (s *AutoRegisterService) StartRecoveries(resourceIDs []any, manual bool) map[string]any {
	started := []int{}
	skipped := []map[string]any{}
	seen := map[int]bool{}
	for _, raw := range resourceIDs {
		rid, ok := toPositiveIntChecked(raw)
		if !ok {
			skipped = append(skipped, map[string]any{"resource_id": raw, "reason": "无效的资源编号"})
			continue
		}
		if rid <= 0 || seen[rid] {
			continue
		}
		seen[rid] = true
		result, err := s.startRecoveryInternal(rid, manual, true)
		if err != nil {
			skipped = append(skipped, map[string]any{"resource_id": rid, "reason": truncateRunes(err.Error(), 200)})
			continue
		}
		if pythonTruthy(result["started"]) {
			started = append(started, rid)
		} else {
			reason := core.Str(result["message"])
			if reason == "" {
				reason = "未启动"
			}
			skipped = append(skipped, map[string]any{"resource_id": rid, "reason": reason})
		}
	}
	limit := anyRegisterInt(GetAutoRegisterConfig()["auto_register_recovery_concurrency"], 1)
	if limit < 1 {
		limit = 1
	}
	if limit > 10 {
		limit = 10
	}
	if len(started) > 0 {
		s.log(fmt.Sprintf("批量提交待复核邮箱登录恢复: %d 个任务（并发上限 %d）", len(started), limit), "info")
	}
	message := ""
	if len(started) > 0 {
		message = fmt.Sprintf("已提交 %d 个登录恢复任务（并发上限 %d）", len(started), limit)
		if len(skipped) > 0 {
			message += fmt.Sprintf("；跳过 %d 个", len(skipped))
		}
	} else if len(skipped) > 0 {
		message = fmt.Sprintf("未启动恢复任务：%s", core.Str(skipped[0]["reason"]))
	} else {
		message = "未选择有效的待复核邮箱"
	}
	return map[string]any{"ok": len(started) > 0, "started": started, "skipped": skipped, "message": message}
}

func toPositiveIntChecked(raw any) (int, bool) {
	if raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		if v != float64(int(v)) {
			return 0, false
		}
		return int(v), true
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n), true
		}
		return 0, false
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0, false
		}
		n, err := strconv.Atoi(trimmed)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// DeleteRecoveries mirrors AutoRegisterService.delete_recoveries.
func (s *AutoRegisterService) DeleteRecoveries(resourceIDs []any) map[string]any {
	deleted := []int{}
	skipped := []map[string]any{}
	seen := map[int]bool{}
	for _, raw := range resourceIDs {
		rid, ok := toPositiveIntChecked(raw)
		if !ok {
			skipped = append(skipped, map[string]any{"resource_id": raw, "reason": "无效的资源编号"})
			continue
		}
		if rid <= 0 || seen[rid] {
			continue
		}
		seen[rid] = true
		s.mu.Lock()
		_, active := s.recoveryActive[rid]
		s.mu.Unlock()
		if active {
			skipped = append(skipped, map[string]any{"resource_id": rid, "reason": "该邮箱正在恢复中，暂不能删除"})
			continue
		}
		removed := DeletePendingRecoveryResource(rid)
		if removed {
			deleted = append(deleted, rid)
		} else {
			skipped = append(skipped, map[string]any{"resource_id": rid, "reason": "记录不存在或已不在待复核列表"})
		}
	}
	if len(deleted) > 0 {
		s.log(fmt.Sprintf("已从待复核恢复列表删除 %d 条记录（邮箱资源已归档）", len(deleted)), "info")
	}
	message := ""
	if len(deleted) > 0 {
		message = fmt.Sprintf("已删除 %d 条待复核记录（已归档）", len(deleted))
		if len(skipped) > 0 {
			message += fmt.Sprintf("；跳过 %d 条", len(skipped))
		}
	} else {
		first := "未选择有效记录"
		if len(skipped) > 0 {
			first = core.Str(skipped[0]["reason"])
		}
		message = fmt.Sprintf("未删除任何记录：%s", first)
	}
	return map[string]any{"ok": len(deleted) > 0, "deleted": deleted, "skipped": skipped, "message": message}
}

func (s *AutoRegisterService) recoveryWorker(resourceID int, item map[string]any, cfg map[string]any) {
	email := core.Str(item["email"])
	s.mu.Lock()
	if entry, ok := s.recoveryActive[resourceID]; ok {
		entry.Status = "running"
		s.recoveryActive[resourceID] = entry
	}
	s.mu.Unlock()
	var lease *workerProxyLease
	maxAttempts := anyRegisterInt(cfg["auto_register_recovery_max_attempts"], 2)
	cooldown := anyRegisterInt(cfg["auto_register_recovery_cooldown_seconds"], 600)
	defer func() {
		if lease != nil {
			lease.Release()
		}
		s.mu.Lock()
		delete(s.recoveryActive, resourceID)
		s.mu.Unlock()
	}()
	handleFailure := func(prefix, errText string, errorLevel string) {
		s.mu.Lock()
		s.stats["recovery_failed"]++
		s.mu.Unlock()
		_, _ = RecordRecoveryFailure(resourceID, errText, maxAttempts, cooldown)
		s.log(fmt.Sprintf("%s: %s：%s", prefix, email, truncateRunes(errText, 300)), errorLevel,
			map[string]any{"resource_id": resourceID, "email": email})
	}
	proxy, acquiredLease, proxyLabel, err := s.resolveRecoveryProxy(cfg)
	lease = acquiredLease
	if err != nil {
		handleFailure("待复核恢复异常", err.Error(), "error")
		return
	}
	otpTimeout := anyRegisterInt(cfg["auto_register_recovery_otp_timeout_seconds"], 180)
	enable2FA := pythonTruthy(cfg["auto_register_recovery_enable_2fa"])
	s.log(fmt.Sprintf("待复核恢复 %s：使用代理=%s，OTP 超时=%ds，2FA=%s",
		email, proxyLabel, otpTimeout, boolLabel(enable2FA, "开启", "关闭")), "info",
		map[string]any{"resource_id": resourceID, "email": email})
	result := RecoverPendingMailbox(resourceID, proxy, otpTimeout, enable2FA, func(message string) {
		level := "info"
		if strings.Contains(message, "失败") || strings.Contains(message, "跳过") {
			level = "warning"
		}
		s.log(fmt.Sprintf("[恢复 %s] %s", email, message), level,
			map[string]any{"resource_id": resourceID, "email": email})
	})
	if pythonTruthy(result["ok"]) {
		s.mu.Lock()
		s.stats["recovered"]++
		s.mu.Unlock()
		s.log(fmt.Sprintf("待复核恢复成功: %s → 账号 #%v（新密码%s，2FA=%s）",
			email, result["account_id"],
			boolLabel(pythonTruthy(result["password_saved"]), "已保存", "未设置"),
			boolLabel(pythonTruthy(result["totp_enabled"]), "已开启", "未开启")), "success",
			map[string]any{"resource_id": resourceID, "email": email})
		return
	}
	errText := core.Str(result["error"])
	if errText == "" {
		errText = "登录恢复失败"
	}
	handleFailure("待复核恢复失败", errText, "error")
}

func boolLabel(value bool, trueText, falseText string) string {
	if value {
		return trueText
	}
	return falseText
}

func (s *AutoRegisterService) maybeAutoRecovery(cfg map[string]any) {
	if !pythonTruthy(cfg["auto_register_recovery_enabled"]) {
		return
	}
	limit := anyRegisterInt(cfg["auto_register_recovery_concurrency"], 1)
	if limit < 1 {
		limit = 1
	}
	if limit > 10 {
		limit = 10
	}
	s.mu.Lock()
	activeIDs := map[int]bool{}
	for rid := range s.recoveryActive {
		activeIDs[rid] = true
	}
	slots := limit - len(activeIDs)
	s.mu.Unlock()
	if slots <= 0 {
		return
	}
	maxAttempts := anyRegisterInt(cfg["auto_register_recovery_max_attempts"], 2)
	now := nowEpoch()
	pending := ListPendingRecoverableResources()
	started := 0
	for _, item := range pending {
		rid := anyInt(item["resource_id"], 0)
		if rid <= 0 || activeIDs[rid] {
			continue
		}
		if pythonTruthy(item["recovery_exhausted"]) {
			continue
		}
		if anyInt(item["recovery_attempts"], 0) >= maxAttempts {
			continue
		}
		if anyFloat(item["recovery_next_at"]) > now {
			continue
		}
		lastError := core.Str(item["recovery_last_error"])
		if lastError == "" {
			lastError = core.Str(item["last_failure_reason"])
		}
		if lastError == "" {
			lastError = "-"
		}
		failureCode := core.Str(item["failure_code"])
		if failureCode == "" {
			failureCode = "-"
		}
		s.log(fmt.Sprintf("检测到可登录恢复的待复核邮箱: %s（失败码 %s，上次错误 %s）",
			core.Str(item["email"]), failureCode, truncateRunes(lastError, 120)), "info",
			map[string]any{"resource_id": rid, "email": item["email"]})
		result, err := s.startRecoveryInternal(rid, false, true)
		if err != nil {
			s.log(fmt.Sprintf("自动启动恢复失败: %s", truncateRunes(err.Error(), 200)), "warning")
			continue
		}
		if pythonTruthy(result["started"]) {
			activeIDs[rid] = true
			started++
		}
		if started >= slots {
			return
		}
	}
}

// ResetRetryStates mirrors AutoRegisterService.reset_retry_states.
func (s *AutoRegisterService) ResetRetryStates(email string) map[string]any {
	s.loadStates()
	target := strings.ToLower(strings.TrimSpace(email))
	removed := 0
	s.mu.Lock()
	if target != "" {
		if _, ok := s.states[target]; ok {
			delete(s.states, target)
			removed = 1
		}
	} else {
		for key, value := range s.states {
			if core.Str(value["status"]) != "success" {
				delete(s.states, key)
				removed++
			}
		}
	}
	s.stats["retry_waiting"] = 0
	s.stats["exhausted"] = 0
	s.mu.Unlock()
	s.saveStates()
	s.log(fmt.Sprintf("已重置 %d 个邮箱的重试状态", removed), "info")
	return s.Snapshot()
}

func (s *AutoRegisterService) resolveProvider(cfg map[string]any) string {
	configured := strings.TrimSpace(core.Str(cfg["auto_register_mail_provider"]))
	if configured != "" {
		return configured
	}
	if def := strings.TrimSpace(providers.DefaultProviderKey("mailbox", true)); def != "" {
		return def
	}
	return "api_mailbox"
}

type apiMailboxParsedEntry struct {
	Email string
	Key   string
}

func parseApiMailboxRowLines(text string) ([]apiMailboxParsedEntry, error) {
	entries := []apiMailboxParsedEntry{}
	seen := map[string]bool{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for index, rawLine := range lines {
		line := strings.TrimSpace(strings.TrimPrefix(rawLine, "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		var email string
		if strings.Contains(line, "----") {
			parts := strings.SplitN(line, "----", 2)
			email = strings.TrimSpace(parts[0])
			apiURL := strings.TrimSpace(parts[1])
			if !strings.Contains(email, "@") || apiURL == "" {
				return nil, fmt.Errorf("API 邮箱第 %d 行格式错误，应为：邮箱----完整 API URL 或 邮箱---token---flysms/icsms取件URL", index+1)
			}
			parsed, err := url.Parse(apiURL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return nil, fmt.Errorf("API 邮箱第 %d 行 URL 无效，仅支持 http/https", index+1)
			}
		} else if strings.Contains(line, "---") {
			parts := strings.SplitN(line, "---", 3)
			if len(parts) != 3 {
				return nil, fmt.Errorf("API 邮箱第 %d 行格式错误，应为：邮箱---token---flysms/icsms取件URL", index+1)
			}
			email = strings.TrimSpace(parts[0])
			token := strings.TrimSpace(parts[1])
			pickup := strings.TrimSpace(parts[2])
			if !strings.Contains(email, "@") || token == "" || pickup == "" {
				return nil, fmt.Errorf("API 邮箱第 %d 行格式错误，应为：邮箱---token---flysms/icsms取件URL", index+1)
			}
			parsed, err := url.Parse(pickup)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return nil, fmt.Errorf("API 邮箱第 %d 行 URL 无效，仅支持 http/https", index+1)
			}
		} else {
			return nil, fmt.Errorf("API 邮箱第 %d 行格式错误，应为：邮箱----完整 API URL 或 邮箱---token---flysms/icsms取件URL", index+1)
		}
		email = strings.TrimSpace(email)
		key := strings.ToLower(email)
		if seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, apiMailboxParsedEntry{Email: email, Key: key})
	}
	return entries, nil
}

func requiredJSONText(item map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := item[key]; ok && v != nil && core.Str(v) != "" {
			return strings.TrimSpace(core.Str(v))
		}
	}
	return ""
}

func parseApiMailboxJSON(payload any) ([]apiMailboxParsedEntry, error) {
	var items []any
	switch typed := payload.(type) {
	case []any:
		items = typed
	case map[string]any:
		if raw, ok := typed["mailboxes"]; ok {
			list, ok := raw.([]any)
			if !ok {
				return nil, errors.New(`JSON 字段 "mailboxes" 必须是数组`)
			}
			items = list
		} else if _, ok := typed["email"]; ok {
			items = []any{typed}
		} else {
			return nil, errors.New(`JSON 根节点应为数组或包含 "mailboxes" 数组的对象`)
		}
	default:
		return nil, errors.New(`JSON 根节点应为数组或包含 "mailboxes" 数组的对象`)
	}
	entries := []apiMailboxParsedEntry{}
	seen := map[string]bool{}
	for index, item := range items {
		email := ""
		switch typed := item.(type) {
		case string:
			parsed, err := parseApiMailboxRowLines(typed)
			if err != nil || len(parsed) != 1 {
				return nil, fmt.Errorf("JSON 第 %d 项格式错误：字符串条目必须包含一组邮箱配置", index+1)
			}
			email = parsed[0].Email
		case map[string]any:
			email = requiredJSONText(typed, "email", "mailbox")
			if email == "" {
				return nil, fmt.Errorf("JSON 第 %d 项格式错误", index+1)
			}
		default:
			return nil, fmt.Errorf("JSON 第 %d 项格式错误：条目必须是字符串或对象", index+1)
		}
		key := strings.ToLower(strings.TrimSpace(email))
		if key == "" {
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, apiMailboxParsedEntry{Email: strings.TrimSpace(email), Key: key})
	}
	return entries, nil
}

func (s *AutoRegisterService) apiMailboxEntries(config map[string]any) ([]apiMailboxParsedEntry, error) {
	entries := []apiMailboxParsedEntry{}
	if poolText := core.Str(config["api_mailbox_pool_text"]); strings.TrimSpace(poolText) != "" {
		parsed, err := parseApiMailboxRowLines(poolText)
		if err != nil {
			return nil, err
		}
		entries = append(entries, parsed...)
	}
	if poolFile := strings.TrimSpace(core.Str(config["api_mailbox_pool_file"])); poolFile != "" {
		path := poolFile
		if strings.HasPrefix(path, "~") {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, strings.TrimPrefix(path, "~"))
			}
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(core.ProjectRoot(), path)
		}
		if strings.ToLower(filepath.Ext(path)) != ".json" {
			return nil, fmt.Errorf("API 邮箱池文件必须是 JSON 文件: %s", path)
		}
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("API 邮箱池 JSON 文件不存在: %s", path)
			}
			return nil, fmt.Errorf("读取 API 邮箱池 JSON 文件失败: %s: %v", path, err)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("API 邮箱池 JSON 路径不是文件: %s", path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取 API 邮箱池 JSON 文件失败: %s: %v", path, err)
		}
		text := strings.TrimPrefix(string(raw), "\ufeff")
		if strings.TrimSpace(text) == "" {
			// empty file contributes no entries
		} else {
			var payload any
			if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &payload); err != nil {
				trimmed := strings.TrimLeft(text, " \t\r\n")
				if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
					return nil, fmt.Errorf("API 邮箱池 JSON 格式错误: %s: %v", path, err)
				}
				parsed, textErr := parseApiMailboxRowLines(text)
				if textErr != nil {
					return nil, fmt.Errorf("API 邮箱池文件既不是有效 JSON，也不是逐行邮箱配置: %s；%v", path, textErr)
				}
				entries = append(entries, parsed...)
			} else {
				parsed, jsonErr := parseApiMailboxJSON(payload)
				if jsonErr != nil {
					return nil, fmt.Errorf("API 邮箱池 JSON 内容无效: %s: %v", path, jsonErr)
				}
				entries = append(entries, parsed...)
			}
		}
	}
	deduped := []apiMailboxParsedEntry{}
	seen := map[string]bool{}
	for _, entry := range entries {
		if entry.Key == "" || seen[entry.Key] {
			continue
		}
		seen[entry.Key] = true
		deduped = append(deduped, entry)
	}
	if len(deduped) == 0 {
		return nil, errors.New("API 邮箱池为空，请填写邮箱 API 池或配置邮箱池 JSON 文件路径")
	}
	return deduped, nil
}

func aliasGroupKey(identifier string) string {
	text := strings.ToLower(strings.TrimSpace(identifier))
	at := strings.LastIndex(text, "@")
	if at < 0 {
		return text
	}
	local := text[:at]
	domain := text[at+1:]
	if idx := strings.Index(local, "+"); idx >= 0 {
		local = local[:idx]
	}
	return local + "@" + domain
}

func (s *AutoRegisterService) apiMailboxSnapshot(provider string) map[string]any {
	if provider != "api_mailbox" {
		return map[string]any{
			"provider": provider, "supported": false,
			"error": "自动注册队列目前仅支持 api_mailbox（API 邮箱池）",
			"total": 0, "available": 0,
			"fresh": []any{}, "retryable": []any{}, "available_emails": []any{},
		}
	}
	fail := func(message string) map[string]any {
		return map[string]any{
			"provider": provider, "supported": true, "error": message,
			"total": 0, "available": 0, "available_emails": []any{},
		}
	}
	config := providers.ResolveRuntimeSettings("mailbox", "api_mailbox", nil)
	entries, err := s.apiMailboxEntries(config)
	if err != nil {
		return fail(err.Error())
	}
	rows, _ := core.QueryAll("SELECT resource_identifier, status, metadata_json FROM mailbox_resources WHERE provider_name=?", "api_mailbox")
	unavailable := map[string]bool{}
	allocatedGroups := map[string]bool{}
	now := time.Now().UTC()
	for _, row := range rows {
		identifier := core.Str(row["resource_identifier"])
		status := core.Str(row["status"])
		metadata := core.ParseJSONObject(core.Str(row["metadata_json"]))
		cooldownUntil, ok := core.ParseTime(core.Str(metadata["cooldown_until"]))
		cooling := ok && cooldownUntil.After(now)
		if status != mailboxes.ResourceAvailable || cooling {
			unavailable[identifier] = true
		}
		if status == mailboxes.ResourceAllocated && strings.Contains(identifier, "@") {
			allocatedGroups[aliasGroupKey(identifier)] = true
		}
	}
	emails := []string{}
	for _, entry := range entries {
		if unavailable[entry.Key] {
			continue
		}
		if len(allocatedGroups) > 0 && allocatedGroups[aliasGroupKey(entry.Key)] {
			continue
		}
		email := strings.TrimSpace(entry.Email)
		if email == "" {
			email = strings.TrimSpace(entry.Key)
		}
		if email != "" {
			emails = append(emails, email)
		}
	}
	availableAny := make([]any, 0, len(emails))
	for _, e := range emails {
		availableAny = append(availableAny, e)
	}
	return map[string]any{
		"provider": provider, "supported": true, "error": "",
		"total": len(entries), "available": len(emails), "available_emails": availableAny,
	}
}

// selectUniqueInboxCandidates limits one dispatch batch to a single address per
// iCloud inbox (base + plus aliases). Without this, several workers launched in
// the same loop iteration race before DB allocations become visible and fight
// over the same verification-code inbox.
func selectUniqueInboxCandidates(candidates []string, activeEmails map[string]bool, limit int) []string {
	if limit <= 0 {
		return nil
	}
	usedGroups := map[string]bool{}
	for activeEmail := range activeEmails {
		usedGroups[aliasGroupKey(activeEmail)] = true
	}
	selected := make([]string, 0, limit)
	for _, email := range candidates {
		if len(selected) >= limit {
			break
		}
		group := aliasGroupKey(email)
		if usedGroups[group] {
			continue
		}
		usedGroups[group] = true
		selected = append(selected, email)
	}
	return selected
}

func (s *AutoRegisterService) selectQueue(availableEmails []string, cfg map[string]any, activeEmails map[string]bool) ([]string, []string, []string) {
	now := nowEpoch()
	maxRetries := anyRegisterInt(cfg["auto_register_failure_max_retries"], 3)
	queueMode := core.Str(cfg["auto_register_failure_queue_mode"])
	if queueMode == "" {
		queueMode = "tail"
	}
	fresh := []string{}
	type retryEntry struct {
		at    float64
		email string
	}
	retryable := []retryEntry{}
	activeGroups := map[string]bool{}
	for activeEmail := range activeEmails {
		activeGroups[aliasGroupKey(activeEmail)] = true
	}
	for _, email := range availableEmails {
		key := strings.ToLower(strings.TrimSpace(email))
		if key == "" || activeEmails[key] || activeGroups[aliasGroupKey(email)] {
			continue
		}
		s.mu.Lock()
		state := map[string]any{}
		if existing, ok := s.states[key]; ok {
			for k, v := range existing {
				state[k] = v
			}
		}
		s.mu.Unlock()
		if core.Str(state["status"]) == "success" {
			continue
		}
		attempts := anyInt(state["attempts"], 0)
		failures := anyInt(state["failures"], 0)
		if attempts <= 0 {
			fresh = append(fresh, email)
			continue
		}
		if failures >= maxRetries {
			// Risk-blocked emails can be retried after the long cooldown even
			// if their normal retry budget is already used up.
			if core.Str(state["last_failure_kind"]) == "registration_disallowed" && now >= anyFloat(state["next_retry_at"]) {
				retryable = append(retryable, retryEntry{at: anyFloat(state["next_retry_at"]), email: email})
			}
			continue
		}
		nextRetry := anyFloat(state["next_retry_at"])
		if now >= nextRetry {
			retryable = append(retryable, retryEntry{at: nextRetry, email: email})
		}
	}
	sort.SliceStable(retryable, func(i, j int) bool {
		if retryable[i].at != retryable[j].at {
			return retryable[i].at < retryable[j].at
		}
		return retryable[i].email < retryable[j].email
	})
	retryEmails := make([]string, 0, len(retryable))
	for _, item := range retryable {
		retryEmails = append(retryEmails, item.email)
	}
	candidates := []string{}
	if queueMode == "fallback" {
		if len(fresh) > 0 {
			candidates = append(candidates, fresh...)
		} else {
			candidates = append(candidates, retryEmails...)
		}
	} else {
		candidates = append(candidates, fresh...)
		candidates = append(candidates, retryEmails...)
	}
	return candidates, fresh, retryEmails
}

func (s *AutoRegisterService) resolveTaskProxy(cfg map[string]any) (string, string, string, error) {
	mode := strings.ToLower(strings.TrimSpace(core.Str(cfg["auto_register_proxy_mode"])))
	if mode == "" {
		mode = "direct"
	}
	value := strings.TrimSpace(core.Str(cfg["auto_register_proxy_value"]))
	switch mode {
	case "front_proxy":
		front := strings.TrimSpace(providers.FrontProxyURL())
		if front == "" {
			return "", "", "", errors.New("已选择前置代理，但系统设置中未配置前置代理")
		}
		return "manual", front, "前置代理 " + maskProxyForLabel(front), nil
	case "manual":
		if value == "" {
			return "", "", "", errors.New("已选择手动代理，但未填写代理地址")
		}
		return "manual", value, "手动代理 " + maskProxyForLabel(value), nil
	case "proxy_service":
		return "proxy_service", "", "代理服务", nil
	}
	return "direct", "", "直连", nil
}

func (s *AutoRegisterService) launchTask(email string, attempt int, cfg map[string]any, provider string) error {
	proxyMode, proxyValue, proxyLabel, err := s.resolveTaskProxy(cfg)
	if err != nil {
		return err
	}
	executor := core.Str(cfg["auto_register_executor"])
	if executor == "" {
		executor = "protocol"
	}
	maxRetries := anyRegisterInt(cfg["auto_register_failure_max_retries"], 3)
	cooldown := anyRegisterInt(cfg["auto_register_failure_cooldown_seconds"], 0)
	enable2FA := pythonTruthy(cfg["auto_register_enable_2fa"])
	twoFAMode := core.Str(cfg["auto_register_2fa_proxy_mode"])
	if twoFAMode == "" {
		twoFAMode = "follow_platform"
	}
	extra := map[string]any{
		"identity_provider":                       "mailbox",
		"mail_provider":                           provider,
		"api_mailbox_selected_email":              email,
		"enable_2fa_after_register":               boolLabel(enable2FA, "true", "false"),
		"enable_2fa_proxy_mode":                   twoFAMode,
		"auto_codex_oauth_after_register":         boolLabel(pythonTruthy(cfg["auto_register_codex_oauth"]), "true", "false"),
		"_auto_register_single_attempt":           true,
		"_auto_register_release_retry_limit":      maxRetries,
		"_auto_register_failure_cooldown_seconds": cooldown,
		"_auto_register_attempt":                  attempt,
		"_auto_register_email":                    email,
	}
	payload := map[string]any{
		"count":                1,
		"concurrency":          1,
		"platform":             "chatgpt",
		"platform_proxy_mode":  proxyMode,
		"platform_proxy_value": proxyValue,
		"executor_type":        executor,
		"captcha_solver":       "auto",
		"extra":                extra,
	}
	task := CreateRegisterTask(payload)
	if task == nil {
		return errors.New("创建注册任务失败")
	}
	WakeUpTaskRuntime()
	taskID := core.Str(task["task_id"])
	if taskID == "" {
		taskID = core.Str(task["id"])
	}
	twoFAText := "2FA 关闭"
	if enable2FA {
		twoFAText = fmt.Sprintf("2FA 开启(%s)", twoFAMode)
	}
	s.log(fmt.Sprintf("选择邮箱 %s（第 %d/%d 次）→ 创建任务 %s；代理: %s；方式: %s；%s",
		email, attempt, maxRetries, taskID, proxyLabel, executor, twoFAText), "info",
		map[string]any{"task_id": taskID, "email": email, "attempt": attempt})
	s.mu.Lock()
	s.active[taskID] = autoRegisterActive{
		TaskID: taskID, Email: email, Attempt: attempt, StartedAt: nowEpoch(),
		Provider: provider, Executor: executor, ProxyLabel: proxyLabel,
	}
	s.stats["launched"]++
	s.mu.Unlock()
	return nil
}

func (s *AutoRegisterService) reapActive(cfg map[string]any) {
	s.mu.Lock()
	items := make([]autoRegisterActive, 0, len(s.active))
	for _, info := range s.active {
		items = append(items, info)
	}
	s.mu.Unlock()
	maxRetries := anyRegisterInt(cfg["auto_register_failure_max_retries"], 3)
	cooldown := anyRegisterInt(cfg["auto_register_failure_cooldown_seconds"], 0)
	queueMode := core.Str(cfg["auto_register_failure_queue_mode"])
	if queueMode == "" {
		queueMode = "tail"
	}
	for _, info := range items {
		taskID := info.TaskID
		task := GetTask(taskID)
		if task != nil && !TerminalTaskStatuses[core.Str(task["status"])] {
			continue
		}
		email := strings.TrimSpace(info.Email)
		key := strings.ToLower(email)
		startedAt := info.StartedAt
		if startedAt == 0 {
			startedAt = nowEpoch()
		}
		duration := nowEpoch() - startedAt
		if duration < 0 {
			duration = 0
		}
		s.mu.Lock()
		_, stillActive := s.active[taskID]
		if stillActive {
			delete(s.active, taskID)
		}
		s.mu.Unlock()
		if !stillActive {
			continue
		}
		result := map[string]any{}
		if task != nil {
			if r, ok := task["result"].(map[string]any); ok {
				result = r
			}
		}
		successCount := anyInt(result["success"], 0)
		if successCount == 0 && task != nil {
			successCount = anyInt(task["success"], 0)
		}
		succeeded := task != nil && (core.Str(task["status"]) == StatusSucceeded || successCount > 0)
		errorsList := []any{}
		if task != nil {
			errorsList = listOf(task["errors"])
		}
		errorText := ""
		if len(errorsList) > 0 {
			errorText = core.Str(errorsList[0])
		} else if task != nil {
			errorText = core.Str(task["error"])
			if errorText == "" {
				errorText = core.Str(task["status"])
			}
		}
		if errorText == "" {
			errorText = "任务记录不存在"
		}
		now := nowEpoch()

		if succeeded {
			accountIDs := listOf(result["account_ids"])
			s.mu.Lock()
			state := s.states[key]
			attempts := anyInt(state["attempts"], 0) + 1
			s.states[key] = map[string]any{
				"attempts": attempts, "failures": 0, "status": "success",
				"last_success_at": now, "next_retry_at": 0.0, "last_error": "",
				"last_task_id": taskID, "updated_at": now,
			}
			s.stats["succeeded"]++
			// A successful registration means the risk block has lifted.
			s.consecutiveRiskFailures = 0
			s.riskBackoffLevel = 0
			s.mu.Unlock()
			accountText := ""
			if len(accountIDs) > 0 {
				accountText = fmt.Sprintf("（账号 ID %v）", accountIDs[0])
			}
			s.log(fmt.Sprintf("任务 %s 完成：%s 注册成功%s，耗时 %.1f 秒", taskID, email, accountText, duration),
				"success", map[string]any{"task_id": taskID, "email": email})
		} else {
			riskFailure := strings.Contains(strings.ToLower(errorText), "registration_disallowed")
			var riskLogLevel, riskLogMessage, breakerMessage string
			s.mu.Lock()
			state := s.states[key]
			attempts := anyInt(state["attempts"], 0) + 1
			if riskFailure {
				riskFailures := anyInt(state["risk_failures"], 0) + 1
				maxRiskRetries := maxRetries * 2
				if maxRiskRetries < 3 {
					maxRiskRetries = 3
				}
				exhausted := riskFailures >= maxRiskRetries
				nextRetryAt := 0.0
				status := "exhausted"
				if !exhausted {
					status = "retry_wait"
					nextRetryAt = now + float64(autoRegisterRiskBaseCooldownSeconds)
				}
				s.states[key] = map[string]any{
					"attempts": attempts, "failures": anyInt(state["failures"], 0),
					"risk_failures": riskFailures, "status": status,
					"last_attempt_at": now, "last_error": truncateRunes(errorText, 500),
					"next_retry_at": nextRetryAt, "last_task_id": taskID,
					"last_failure_kind": "registration_disallowed", "updated_at": now,
				}
				s.stats["failed"]++
				if exhausted {
					s.stats["exhausted"]++
					riskLogLevel = "error"
					riskLogMessage = fmt.Sprintf("任务 %s 失败：%s 连续风控失败 %d/%d 次，已暂停该邮箱自动重试（原因: %s）",
						taskID, email, riskFailures, maxRiskRetries, truncateRunes(errorText, 220))
				} else {
					s.stats["retry_waiting"]++
					riskLogLevel = "warning"
					riskLogMessage = fmt.Sprintf("任务 %s 失败：%s 被 OpenAI 风控拒绝（registration_disallowed，%d/%d），冷却 %d 秒后再试（原因: %s）",
						taskID, email, riskFailures, maxRiskRetries, autoRegisterRiskBaseCooldownSeconds, truncateRunes(errorText, 200))
				}
				s.consecutiveRiskFailures++
				if s.consecutiveRiskFailures >= autoRegisterRiskFailureThreshold {
					level := s.riskBackoffLevel
					if level < 0 {
						level = 0
					}
					if level > autoRegisterRiskMaxBackoffLevel {
						level = autoRegisterRiskMaxBackoffLevel
					}
					pauseSeconds := autoRegisterRiskBaseCooldownSeconds << level
					if pauseSeconds > autoRegisterRiskMaxCooldownSeconds {
						pauseSeconds = autoRegisterRiskMaxCooldownSeconds
					}
					s.riskPausedUntil = now + float64(pauseSeconds)
					if s.riskBackoffLevel < autoRegisterRiskMaxBackoffLevel {
						s.riskBackoffLevel++
					}
					s.consecutiveRiskFailures = 0
					breakerMessage = fmt.Sprintf("连续检测到 %d 次 OpenAI registration_disallowed 风控拒绝，自动注册暂停派发 %d 秒（%d 分钟），避免继续消耗邮箱池",
						autoRegisterRiskFailureThreshold, pauseSeconds, pauseSeconds/60)
				}
				s.mu.Unlock()
				if breakerMessage != "" {
					s.log(breakerMessage, "error")
				}
				s.log(riskLogMessage, riskLogLevel, map[string]any{"task_id": taskID, "email": email})
			} else {
				failures := anyInt(state["failures"], 0) + 1
				exhausted := failures >= maxRetries
				nextRetryAt := 0.0
				if !exhausted {
					nextRetryAt = now + float64(cooldown)
				}
				status := "retry_wait"
				if exhausted {
					status = "exhausted"
				}
				s.states[key] = map[string]any{
					"attempts": attempts, "failures": failures, "status": status,
					"last_attempt_at": now, "last_error": truncateRunes(errorText, 500),
					"next_retry_at": nextRetryAt, "last_task_id": taskID, "updated_at": now,
				}
				s.stats["failed"]++
				if exhausted {
					s.stats["exhausted"]++
				} else {
					s.stats["retry_waiting"]++
				}
				s.mu.Unlock()
				if exhausted {
					s.log(fmt.Sprintf("任务 %s 失败：%s 第 %d/%d 次失败，达到最大重试次数，不再自动尝试（原因: %s）",
						taskID, email, failures, maxRetries, truncateRunes(errorText, 240)), "error",
						map[string]any{"task_id": taskID, "email": email})
				} else {
					queueText := "仅在无可用新邮箱时使用"
					if queueMode == "tail" {
						queueText = "放回队列末尾"
					}
					s.log(fmt.Sprintf("任务 %s 失败：%s（第 %d/%d 次），冷却 %d 秒后%s（原因: %s）",
						taskID, email, failures, maxRetries, cooldown, queueText, truncateRunes(errorText, 240)), "warning",
						map[string]any{"task_id": taskID, "email": email})
				}
			}
		}
		s.saveStates()
	}
}

// Snapshot mirrors AutoRegisterService.snapshot.
func (s *AutoRegisterService) Snapshot() map[string]any {
	// Make persisted stats/email states visible immediately after a restart
	// even while the service is stopped, so the UI doesn't flash zeros until
	// the start button is pressed.
	s.loadStates()
	cfg := GetAutoRegisterConfig()
	s.reapActive(cfg)
	provider := s.resolveProvider(cfg)
	poolInfo := s.apiMailboxSnapshot(provider)
	availableEmails := stringListOf(poolInfo["available_emails"])
	activeEmails := s.activeEmailSet()
	candidates, fresh, retryable := s.selectQueue(availableEmails, cfg, activeEmails)
	pendingRecovery := ListPendingRecoverableResources()

	s.mu.Lock()
	activeRecovery := []map[string]any{}
	for _, entry := range s.recoveryActive {
		activeRecovery = append(activeRecovery, entry.toMap())
	}
	activeCopy := make([]autoRegisterActive, 0, len(s.active))
	for _, info := range s.active {
		activeCopy = append(activeCopy, info)
	}
	statesCopy := map[string]map[string]any{}
	for email, value := range s.states {
		if core.Str(value["status"]) == "success" {
			continue
		}
		copied := map[string]any{}
		for k, v := range value {
			copied[k] = v
		}
		statesCopy[email] = copied
	}
	maxRetries := anyRegisterInt(cfg["auto_register_failure_max_retries"], 3)
	exhausted := []string{}
	for email, value := range s.states {
		if anyInt(value["failures"], 0) >= maxRetries {
			exhausted = append(exhausted, email)
		}
	}
	statsCopy := map[string]int{}
	for k, v := range s.stats {
		statsCopy[k] = v
	}
	logsCopy := append([]autoRegisterLog{}, s.logs...)
	status := s.status
	alive := s.alive
	lastError := s.lastError
	s.mu.Unlock()

	activeTasks := []map[string]any{}
	for _, info := range activeCopy {
		task := GetTask(info.TaskID)
		item := info.toMap()
		statusText := "unknown"
		progress := ""
		errorText := ""
		if task != nil {
			if text := core.Str(task["status"]); text != "" {
				statusText = text
			}
			progress = core.Str(task["progress"])
			errorText = core.Str(task["error"])
		}
		item["status"] = statusText
		item["progress"] = progress
		item["error"] = errorText
		activeTasks = append(activeTasks, item)
	}

	sort.SliceStable(activeRecovery, func(i, j int) bool {
		return anyInt(activeRecovery[i]["resource_id"], 0) < anyInt(activeRecovery[j]["resource_id"], 0)
	})

	recoveryEnabled := pythonTruthy(cfg["auto_register_recovery_enabled"])
	recoveryConcurrency := anyRegisterInt(cfg["auto_register_recovery_concurrency"], 1)
	return map[string]any{
		"status":     status,
		"running":    alive,
		"last_error": lastError,
		"config":     cfg,
		"stats":      statsCopy,
		"recovery": map[string]any{
			"enabled":       recoveryEnabled,
			"concurrency":   recoveryConcurrency,
			"pending":       pendingRecovery,
			"active":        activeRecovery,
			"pending_count": len(pendingRecovery),
		},
		"mailbox": map[string]any{
			"provider":      provider,
			"supported":     pythonTruthy(poolInfo["supported"]),
			"total":         anyInt(poolInfo["total"], 0),
			"available":     anyInt(poolInfo["available"], 0),
			"fresh":         len(fresh),
			"retryable":     len(retryable),
			"active_emails": len(activeEmails),
			"exhausted":     len(exhausted),
			"selectable":    len(candidates),
			"error":         core.Str(poolInfo["error"]),
		},
		"active_tasks": activeTasks,
		"email_states": statesCopy,
		"logs":         logsCopy,
		"state_file":   autoRegisterStatePath(),
		"updated_at":   utcNowISO(),
	}
}
