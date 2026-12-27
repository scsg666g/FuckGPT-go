// Package lifecycle ports core/lifecycle.py and core/scheduler.py: periodic
// trial expiry flagging, validity checks and CPA scheduled pushes.
package lifecycle

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fuckgpt-go/internal/accounts"
	"fuckgpt-go/internal/bg"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/platforms"
	"fuckgpt-go/internal/providers"
	"fuckgpt-go/internal/tasks"
)

// FlagExpiringTrials mirrors core.lifecycle.flag_expiring_trials.
func FlagExpiringTrials(hoursWarning int) map[string]int {
	now := int(time.Now().Unix())
	warning := now + hoursWarning*3600
	results := map[string]int{"warned": 0, "expired": 0, "skipped": 0}
	rows, err := core.QueryAll("SELECT account_id, trial_end_time FROM account_subscription WHERE plan_state = 'trial'")
	if err != nil {
		return results
	}
	for _, row := range rows {
		trialEnd := core.ToInt64(row["trial_end_time"], 0)
		accountID := core.ToInt(row["account_id"], 0)
		if trialEnd == 0 || accountID <= 0 {
			results["skipped"]++
			continue
		}
		if trialEnd < int64(now) {
			_ = accounts.PatchAccountGraph(accountID, map[string]any{
				"lifecycle_status": "expired",
				"summary_updates":  map[string]any{"plan_state": "expired"},
			})
			results["expired"]++
		} else if trialEnd < int64(warning) {
			results["warned"]++
		} else {
			results["skipped"]++
		}
	}
	return results
}

// CheckAccountsValidity mirrors core.lifecycle.check_accounts_validity.
func CheckAccountsValidity(platform string, limit int, logFn func(string)) map[string]int {
	if limit <= 0 {
		limit = 100
	}
	q := "SELECT a.id, a.platform, a.email FROM accounts a"
	args := []any{}
	if platform != "" {
		q += " WHERE a.platform = ?"
		args = append(args, platform)
	}
	q += " ORDER BY a.created_at DESC, a.id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := core.QueryAll(q, args...)
	results := map[string]int{"valid": 0, "invalid": 0, "error": 0, "skipped": 0}
	if err != nil {
		return results
	}
	activeStatuses := map[string]bool{"registered": true, "trial": true, "subscribed": true}
	targets := []map[string]any{}
	for _, row := range rows {
		id := core.ToInt(row["id"], 0)
		view := accounts.Get(id)
		lifecycle := ""
		if view != nil {
			lifecycle = core.Str(view["lifecycle_status"])
		}
		if activeStatuses[lifecycle] {
			targets = append(targets, row)
		}
	}
	results["skipped"] = len(rows) - len(targets)
	for _, row := range targets {
		id := core.ToInt(row["id"], 0)
		plat := core.Str(row["platform"])
		email := core.Str(row["email"])
		account := accounts.BuildPlatformAccount(id)
		if account == nil {
			results["skipped"]++
			continue
		}
		valid, overview := platforms.CheckAccount(plat, account, "", false, 20)
		if errText := core.Str(overview["_error"]); errText != "" {
			results["error"]++
			if logFn != nil {
				logFn(fmt.Sprintf("  %s (%s): 检测异常 %s", email, plat, errText))
			}
			continue
		}
		_ = accounts.ApplyCheckResult(id, plat, valid, overview, false, core.Str(overview["_recovered_access_token"]))
		if valid {
			results["valid"]++
		} else {
			results["invalid"]++
			if logFn != nil {
				logFn(fmt.Sprintf("  %s (%s): 失效", email, plat))
			}
		}
	}
	if logFn != nil {
		logFn(fmt.Sprintf("检测完成: 有效 %d, 失效 %d, 异常 %d, 跳过 %d", results["valid"], results["invalid"], results["error"], results["skipped"]))
	}
	return results
}

type cpaPushSchedule struct {
	Interval   int
	BatchSize  int
	BatchDelay int
}

func parseCPAPushNumber(config map[string]any, key string) (int, error) {
	raw, ok := config[key]
	if !ok || raw == nil {
		return 0, nil
	}
	text := strings.TrimSpace(core.Str(raw))
	if text == "" {
		return 0, nil
	}
	digits := strings.TrimLeft(text, "0")
	for _, c := range text {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid")
		}
	}
	if len(digits) > 16 {
		return 0, fmt.Errorf("invalid")
	}
	n := core.ToInt(digits, 0)
	if n > (1<<53)-1 {
		return 0, fmt.Errorf("invalid")
	}
	return n, nil
}

func getCPAPushSchedule() cpaPushSchedule {
	setting := providers.GetSettingByKey("push", "cpa")
	if setting == nil || !setting.Enabled {
		return cpaPushSchedule{}
	}
	interval, err1 := parseCPAPushNumber(setting.Config, "cpa_push_interval_seconds")
	batchSize, err2 := parseCPAPushNumber(setting.Config, "cpa_push_batch_size")
	batchDelay, err3 := parseCPAPushNumber(setting.Config, "cpa_push_batch_delay_seconds")
	if err1 != nil || err2 != nil || err3 != nil {
		return cpaPushSchedule{}
	}
	return cpaPushSchedule{Interval: interval, BatchSize: batchSize, BatchDelay: batchDelay}
}

// AccountCheckSettings mirrors core.account_check_settings.get_account_check_settings.
type AccountCheckSettings struct {
	Enabled             bool
	StartupDelaySeconds int
	IntervalMinutes     int
	BatchLimit          int
	Concurrency         int
	RequestTimeout      int
	ProxyMode           string
	ProxyURL            string
}

func getAccountCheckSettings() AccountCheckSettings {
	stored := core.ConfigGetAll()
	get := func(key, def string) string {
		if v, ok := stored[key]; ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	bounded := func(raw string, def, min, max int) int {
		n := core.ToInt(raw, def)
		if n < min {
			n = min
		}
		if n > max {
			n = max
		}
		return n
	}
	mode := strings.ToLower(get("account_validity_proxy_mode", "direct"))
	if mode != "direct" && mode != "manual" && mode != "proxy_service" {
		mode = "direct"
	}
	return AccountCheckSettings{
		Enabled:             core.Truthy(get("account_validity_auto_enabled", "false")),
		StartupDelaySeconds: bounded(get("account_validity_startup_delay_seconds", "300"), 300, 0, 86400),
		IntervalMinutes:     bounded(get("account_validity_interval_minutes", "360"), 360, 5, 43200),
		BatchLimit:          bounded(get("account_validity_batch_limit", "100"), 100, 1, 1000),
		Concurrency:         bounded(get("account_validity_concurrency", "2"), 2, 1, 20),
		RequestTimeout:      bounded(get("account_validity_request_timeout_seconds", "20"), 20, 5, 300),
		ProxyMode:           mode,
		ProxyURL:            get("account_validity_proxy_url", ""),
	}
}

// LifecycleManager mirrors core.lifecycle.LifecycleManager.
type LifecycleManager struct {
	mu                sync.Mutex
	running           bool
	stopCh            chan struct{}
	nextValidityCheck float64
	lastTrialCheck    float64
	cpaPushInterval   int
	nextCPAPush       float64
	cpaPushBacklog    bool
	WarningHours      int
}

// NewLifecycleManager creates a manager with the default 48h warning window.
func NewLifecycleManager() *LifecycleManager {
	return &LifecycleManager{WarningHours: 48}
}

var manager = NewLifecycleManager()

// Manager returns the process-wide lifecycle manager.
func Manager() *LifecycleManager { return manager }

// Start launches the background loop.
func (m *LifecycleManager) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running {
		return
	}
	m.running = true
	m.stopCh = make(chan struct{})
	go m.loop()
	fmt.Println("[LifecycleManager] started")
}

// Stop stops the background loop.
func (m *LifecycleManager) Stop() {
	m.mu.Lock()
	if !m.running {
		m.mu.Unlock()
		return
	}
	m.running = false
	close(m.stopCh)
	m.mu.Unlock()
}

func (m *LifecycleManager) loop() {
	for {
		select {
		case <-m.stopCh:
			return
		default:
		}
		now := float64(time.Now().UnixNano()) / 1e9
		if now-m.lastTrialCheck >= 60 {
			func() {
				defer func() {
					if r := recover(); r != nil {
						fmt.Printf("[LifecycleManager] error: %v\n", r)
					}
				}()
				FlagExpiringTrials(m.WarningHours)
				m.lastTrialCheck = now
			}()
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Printf("[LifecycleManager] error: %v\n", r)
				}
			}()
			m.scheduleValidityCheck(now)
		}()
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Printf("[LifecycleManager] CPA 定时任务调度失败: %v\n", r)
				}
			}()
			m.scheduleCPAPush(now)
		}()
		sleep := 5 * time.Second
		if m.cpaPushInterval != 0 {
			sleep = time.Second
		}
		select {
		case <-m.stopCh:
			return
		case <-time.After(sleep):
		}
	}
}

func (m *LifecycleManager) scheduleCPAPush(now float64) {
	schedule := getCPAPushSchedule()
	if schedule.Interval != m.cpaPushInterval {
		m.cpaPushInterval = schedule.Interval
		m.nextCPAPush = now + float64(schedule.Interval)
	}
	if schedule.Interval == 0 {
		m.cpaPushBacklog = false
		return
	}
	if !m.cpaPushBacklog && now < m.nextCPAPush {
		return
	}
	rows, _ := core.QueryAll("SELECT id, status, finished_at, payload_json FROM tasks WHERE platform='chatgpt' AND type=? AND payload_json LIKE '%\"source\":\"' || ? || '\"%' ORDER BY created_at DESC, id DESC LIMIT 1", tasks.TypeAccountPush, tasks.CPAScheduledPushSource)
	// Fallback if JSON source formatting differs (spaces): scan latest account_push tasks.
	if len(rows) == 0 {
		rows, _ = core.QueryAll("SELECT id, status, finished_at, payload_json FROM tasks WHERE platform='chatgpt' AND type=? ORDER BY created_at DESC, id DESC LIMIT 20", tasks.TypeAccountPush)
		filtered := rows[:0]
		for _, r := range rows {
			if core.Str(core.ParseJSONObject(core.Str(r["payload_json"]))["source"]) == tasks.CPAScheduledPushSource {
				filtered = append(filtered, r)
			}
		}
		rows = filtered
		if len(rows) > 1 {
			rows = rows[:1]
		}
	}
	if len(rows) > 0 {
		prev := rows[0]
		status := core.Str(prev["status"])
		if !tasks.TerminalTaskStatuses[status] {
			return
		}
		if schedule.BatchDelay > 0 {
			if t := core.EnsureTime(prev["finished_at"]); !t.IsZero() {
				if time.Since(t).Seconds() < float64(schedule.BatchDelay) {
					return
				}
			}
		}
	}
	m.nextCPAPush = now + float64(schedule.Interval)
	activeRows, _ := core.QueryAll("SELECT id FROM tasks WHERE platform='chatgpt' AND type=? AND status NOT IN ('succeeded','failed','interrupted','cancelled')", tasks.TypeRegister)
	exclude := map[string]bool{}
	for _, r := range activeRows {
		exclude[core.Str(r["id"])] = true
	}
	limit := 0
	if schedule.BatchSize > 0 {
		limit = schedule.BatchSize + 1
	}
	accountIDs := accounts.ListUnpushedIDs("chatgpt", limit, exclude)
	m.cpaPushBacklog = false
	if len(accountIDs) == 0 {
		return
	}
	options := providers.ResolveRuntimeSettings("push", "cpa", nil)
	provider, err := providers.CreatePushProvider("cpa", options)
	if err != nil || provider == nil || provider.ConfigurationError() != "" {
		return
	}
	if schedule.BatchSize > 0 {
		m.cpaPushBacklog = len(accountIDs) > schedule.BatchSize
		if len(accountIDs) > schedule.BatchSize {
			accountIDs = accountIDs[:schedule.BatchSize]
		}
	}
	tasks.CreateAccountPushTask("chatgpt", accountIDs, "cpa", "codex", tasks.CPAScheduledPushSource, "", nil)
	tasks.WakeUpTaskRuntime()
}

func (m *LifecycleManager) scheduleValidityCheck(now float64) {
	settings := getAccountCheckSettings()
	if !settings.Enabled {
		m.nextValidityCheck = 0
		return
	}
	if m.nextValidityCheck <= 0 {
		m.nextValidityCheck = now + float64(settings.StartupDelaySeconds)
		return
	}
	if now < m.nextValidityCheck {
		return
	}
	var existing int
	_ = core.DB().QueryRow("SELECT COUNT(*) FROM tasks WHERE type=? AND status IN ('pending','claimed','running','cancel_requested')", tasks.TypeAccountCheckAll).Scan(&existing)
	if existing == 0 {
		tasks.CreateAccountCheckAllTask(map[string]any{
			"platform": "chatgpt", "limit": settings.BatchLimit,
			"platform_proxy_mode": settings.ProxyMode, "platform_proxy_value": settings.ProxyURL,
			"concurrency": settings.Concurrency, "request_timeout_seconds": settings.RequestTimeout,
			"automatic": true,
		})
		tasks.WakeUpTaskRuntime()
		fmt.Println("[LifecycleManager] scheduled account validity check")
	}
	m.nextValidityCheck = now + float64(settings.IntervalMinutes*60)
}

var schedulerOnce sync.Once
var schedulerRunning atomic.Bool

// startScheduler mirrors core.scheduler (hourly trial expiry check).
func startScheduler() {
	schedulerRunning.Store(true)
	go func() {
		for schedulerRunning.Load() {
			func() {
				defer func() {
					if r := recover(); r != nil {
						fmt.Printf("[Scheduler] 错误: %v\n", r)
					}
				}()
				checkTrialExpiry()
			}()
			time.Sleep(time.Hour)
		}
	}()
	fmt.Println("[Scheduler] 已启动")
}

func checkTrialExpiry() {
	rows, _ := core.QueryAll("SELECT id FROM accounts")
	now := int(time.Now().Unix())
	updated := 0
	for _, row := range rows {
		id := core.ToInt(row["id"], 0)
		view := accounts.Get(id)
		if view == nil || core.Str(view["lifecycle_status"]) != "trial" {
			continue
		}
		overview := core.AsAnyMap(view["overview"])
		trialEnd := core.ToInt64(overview["trial_end_time"], 0)
		if trialEnd > 0 && trialEnd < int64(now) {
			_ = accounts.PatchAccountGraph(id, map[string]any{"lifecycle_status": "expired"})
			updated++
		}
	}
	if updated > 0 {
		fmt.Printf("[Scheduler] %d 个 trial 账号已到期\n", updated)
	}
}

func init() {
	bg.Register(func() error {
		schedulerOnce.Do(func() { startScheduler() })
		manager.Start()
		return nil
	}, func() {
		schedulerRunning.Store(false)
		manager.Stop()
	})
}
