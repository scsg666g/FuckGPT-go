package kaikaimail

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

func formatG(value float64) string {
	return strconv.FormatFloat(value, 'g', 6, 64)
}

// Labels mirrors core.kaikaimail_auto.LABELS.
var AutoLabels = map[string]string{"child": "子号", "mother": "母号"}

var autoKindOrder = []string{"child", "mother"}

// Batch mirrors core.kaikaimail_auto.Batch.
type Batch struct {
	Batch     int `json:"batch"`
	Limit     int `json:"limit"`
	CostCents int `json:"cost_cents"`
}

// AutoPlan mirrors core.kaikaimail_auto.AutoPlan.
type AutoPlan struct {
	Interval   int   `json:"interval"`
	Child      Batch `json:"child"`
	Mother     Batch `json:"mother"`
	SplitAlias bool  `json:"split_alias"`
}

func (p AutoPlan) batchFor(kind string) Batch {
	if kind == "mother" {
		return p.Mother
	}
	return p.Child
}

func (p *AutoPlan) asMap() map[string]any {
	if p == nil {
		return nil
	}
	return map[string]any{
		"interval": p.Interval,
		"child": map[string]any{
			"batch": p.Child.Batch, "limit": p.Child.Limit, "cost_cents": p.Child.CostCents,
		},
		"mother": map[string]any{
			"batch": p.Mother.Batch, "limit": p.Mother.Limit, "cost_cents": p.Mother.CostCents,
		},
		"split_alias": p.SplitAlias,
	}
}

// AutoRun mirrors core.kaikaimail_auto.AutoRun.
type AutoRun struct {
	lock sync.Mutex

	stopCh        chan struct{}
	stopClosed    bool
	status        string
	plan          *AutoPlan
	counts        map[string]int
	stockChecks   int
	lastCheckedAt any
	outOfStock    []string
	stopReason    string
	charged       int
	logs          []map[string]any
	runID         string
}

// NewAutoRun constructs an idle AutoRun.
func NewAutoRun() *AutoRun {
	return &AutoRun{
		stopCh:     make(chan struct{}),
		status:     "idle",
		counts:     map[string]int{"child": 0, "mother": 0},
		outOfStock: []string{},
		logs:       []map[string]any{},
	}
}

var autoRunInstance = NewAutoRun()

// AutoRunInstance returns the process-wide AutoRun singleton.
func AutoRunInstance() *AutoRun { return autoRunInstance }

func autoErr(message string, status int) *Error {
	return &Error{Message: message, Status: status}
}

func nowISOUTC() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
}

func randomUUIDHex() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (r *AutoRun) Snapshot() map[string]any {
	r.lock.Lock()
	defer r.lock.Unlock()
	counts := map[string]any{"child": r.counts["child"], "mother": r.counts["mother"]}
	logs := make([]map[string]any, len(r.logs))
	copy(logs, r.logs)
	outOfStock := append([]string{}, r.outOfStock...)
	if outOfStock == nil {
		outOfStock = []string{}
	}
	var plan any
	if r.plan != nil {
		plan = r.plan.asMap()
	}
	return map[string]any{
		"id":              r.runID,
		"status":          r.status,
		"plan":            plan,
		"counts":          counts,
		"charged_cents":   r.charged,
		"logs":            logs,
		"stock_checks":    r.stockChecks,
		"last_checked_at": r.lastCheckedAt,
		"out_of_stock":    outOfStock,
	}
}

func (r *AutoRun) log(message, level string, exportID *string) {
	var exportValue any
	if exportID != nil {
		exportValue = *exportID
	}
	entry := map[string]any{
		"time":      nowISOUTC(),
		"level":     level,
		"message":   message,
		"export_id": exportValue,
	}
	r.lock.Lock()
	r.logs = append([]map[string]any{entry}, r.logs...)
	if len(r.logs) > 200 {
		r.logs = r.logs[:200]
	}
	r.lock.Unlock()
}

// Start mirrors AutoRun.start.
func (r *AutoRun) Start(plan AutoPlan, readConfig func() map[string]any) error {
	config := readConfig()
	if strings.TrimSpace(pyStrValue(config["kaikaimai_api_key"])) == "" {
		return autoErr("请先保存 KaikaiMail API Key", 400)
	}
	path := strings.TrimSpace(pyStrValue(config["kaikaimai_pool_file"]))
	if plan.SplitAlias && path == "" {
		return autoErr("开启邮箱分裂前，请先设置邮箱池文件路径", 400)
	}
	pool := ""
	if path != "" {
		resolved, err := KaikaiMailPoolPath(path)
		if err != nil {
			return autoErr("请检查邮箱池 JSON 文件路径", 400)
		}
		pool = resolved
	}
	r.lock.Lock()
	if r.status == "running" || r.status == "waiting" || r.status == "stopping" {
		r.lock.Unlock()
		return autoErr("已有自动获取任务正在运行", 409)
	}
	r.runID = randomUUIDHex()
	planCopy := plan
	r.plan = &planCopy
	r.counts = map[string]int{"child": 0, "mother": 0}
	r.stockChecks = 0
	r.lastCheckedAt = nil
	r.outOfStock = []string{}
	r.stopReason = ""
	r.charged = 0
	r.stopCh = make(chan struct{})
	r.stopClosed = false
	r.status = "running"
	stopCh := r.stopCh
	r.lock.Unlock()
	go r.run(planCopy, config, pool, readConfig, stopCh)
	return nil
}

// Stop mirrors AutoRun.stop.
func (r *AutoRun) Stop(shutdown bool) {
	r.lock.Lock()
	defer r.lock.Unlock()
	if r.status == "running" || r.status == "waiting" {
		if shutdown {
			r.stopReason = "服务关闭"
		} else {
			r.stopReason = "收到停止请求"
		}
		r.status = "stopping"
		if r.stopCh != nil && !r.stopClosed {
			close(r.stopCh)
			r.stopClosed = true
		}
	}
}

func isStopped(stopCh <-chan struct{}) bool {
	if stopCh == nil {
		return false
	}
	select {
	case <-stopCh:
		return true
	default:
		return false
	}
}

func waitStop(stopCh <-chan struct{}, seconds float64) bool {
	if seconds <= 0 {
		return isStopped(stopCh)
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

func configEqual(a, b map[string]any) bool {
	aj, aerr := json.Marshal(a)
	bj, berr := json.Marshal(b)
	if aerr != nil || berr != nil {
		return fmt.Sprint(a) == fmt.Sprint(b)
	}
	return string(aj) == string(bj)
}

func intValue(v any) int {
	switch value := v.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return int(n)
		}
	}
	return 0
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func removeKind(list []string, kind string) []string {
	out := list[:0]
	for _, item := range list {
		if item != kind {
			out = append(out, item)
		}
	}
	return out
}

func minInt(values ...int) int {
	result := values[0]
	for _, v := range values[1:] {
		if v < result {
			result = v
		}
	}
	return result
}

func (r *AutoRun) run(plan AutoPlan, config map[string]any, pool string, readConfig func() map[string]any, stopCh <-chan struct{}) {
	r.log(fmt.Sprintf("开始新一轮，每 %d 秒检查库存，子号上限 %d，母号上限 %d",
		plan.Interval, plan.Child.Limit, plan.Mother.Limit), "info", nil)
	status, err := r.cycle(plan, config, pool, readConfig, stopCh)
	if err == nil {
		if status == "completed" {
			r.log("所有已启用类型均已达到本轮上限", "info", nil)
		} else {
			r.lock.Lock()
			reason := r.stopReason
			r.lock.Unlock()
			r.log(fmt.Sprintf("%s，已停止自动获取", reason), "info", nil)
		}
	} else {
		status = "error"
		var ke *Error
		if errors.As(err, &ke) {
			r.log(fmt.Sprintf("%s，本轮已停止", err.Error()), "error", nil)
		} else {
			r.log("运行异常，本轮已停止。请核对平台提取记录后再开始。", "error", nil)
		}
	}
	r.lock.Lock()
	r.status = status
	r.lock.Unlock()
}

func (r *AutoRun) cycle(plan AutoPlan, config map[string]any, pool string, readConfig func() map[string]any, stopCh <-chan struct{}) (string, error) {
	pending := []string{}
	rules := map[string]Batch{}
	for _, kind := range autoKindOrder {
		rule := plan.batchFor(kind)
		if rule.Limit != 0 {
			pending = append(pending, kind)
			rules[kind] = rule
		}
	}
	_, _, _, delay, connErr := ConnectionOptions(config)
	if connErr != nil {
		return "", connErr
	}
	recoveryDelay := 30.0
	if float64(plan.Interval) > recoveryDelay {
		recoveryDelay = float64(plan.Interval)
	}
	if float64(delay) > recoveryDelay {
		recoveryDelay = float64(delay)
	}
	waiting := false
	for !isStopped(stopCh) {
		if !configEqual(readConfig(), config) {
			return "", autoErr("邮箱服务配置已更改，请重新确认", 502)
		}
		started := time.Now()
		data, err := PlatformOverview(config, r.logMessage, stopCh)
		if err != nil {
			var ke *Error
			if errors.As(err, &ke) && ke.Temp {
				r.lock.Lock()
				if isStopped(stopCh) {
					r.lock.Unlock()
					return "stopped", nil
				}
				r.status = "waiting"
				r.lock.Unlock()
				r.log(fmt.Sprintf("%s，暂停下单，%s 秒后重新查询", err.Error(), formatG(recoveryDelay)), "warning", nil)
				waiting = true
				waitStop(stopCh, recoveryDelay)
				continue
			}
			return "", err
		}
		if waiting {
			r.lock.Lock()
			if isStopped(stopCh) {
				r.lock.Unlock()
				return "stopped", nil
			}
			r.status = "running"
			r.lock.Unlock()
			r.log(fmt.Sprintf("连接已恢复，重新核对余额和库存用时 %.1f 秒", time.Since(started).Seconds()), "success", nil)
			waiting = false
		}
		r.lock.Lock()
		if isStopped(stopCh) {
			r.lock.Unlock()
			return "stopped", nil
		}
		r.stockChecks++
		r.lastCheckedAt = nowISOUTC()
		previouslyEmpty := append([]string{}, r.outOfStock...)
		newEmpty := []string{}
		for _, kind := range pending {
			if intValue(data[kind]) == 0 {
				newEmpty = append(newEmpty, kind)
			}
		}
		r.outOfStock = newEmpty
		r.lock.Unlock()

		available := intValue(data["available_points_cents"])
		pendingSnapshot := append([]string{}, pending...)
		for _, kind := range pendingSnapshot {
			if isStopped(stopCh) {
				return "stopped", nil
			}
			label := AutoLabels[kind]
			rule := rules[kind]
			r.lock.Lock()
			currentCount := r.counts[kind]
			r.lock.Unlock()
			remaining := rule.Limit - currentCount
			if intValue(data[kind+"_cost_cents"]) != rule.CostCents {
				return "", autoErr(fmt.Sprintf("%s单价变化，请刷新后确认", label), 502)
			}
			if available < rule.CostCents {
				continue
			}
			quantity := minInt(rule.Batch, remaining, intValue(data[kind]), available/rule.CostCents)
			if quantity <= 0 {
				if !containsString(previouslyEmpty, kind) {
					r.log(fmt.Sprintf("%s暂无库存，按 %d 秒间隔继续检查", label, plan.Interval), "info", nil)
				}
				continue
			}
			if containsString(previouslyEmpty, kind) {
				r.log(fmt.Sprintf("%s已补货，继续获取，剩余 %d 个", label, remaining), "info", nil)
			}
			if !configEqual(readConfig(), config) {
				return "", autoErr("邮箱服务配置已更改，请重新确认", 502)
			}
			if isStopped(stopCh) {
				return "stopped", nil
			}
			charged, err := r.order(plan, config, pool, kind, quantity, stopCh)
			if err != nil {
				return "", err
			}
			available -= charged
			r.lock.Lock()
			newCount := r.counts[kind]
			r.lock.Unlock()
			if newCount >= rule.Limit {
				pending = removeKind(pending, kind)
				if len(pending) > 0 && !isStopped(stopCh) {
					otherLabels := make([]string, 0, len(pending))
					for _, other := range pending {
						otherLabels = append(otherLabels, AutoLabels[other])
					}
					r.log(fmt.Sprintf("%s已达上限 %d 个，继续检查%s库存", label, rule.Limit, strings.Join(otherLabels, "、")), "success", nil)
				}
			}
		}
		if isStopped(stopCh) {
			return "stopped", nil
		}
		if len(pending) == 0 {
			return "completed", nil
		}
		minCost := -1
		for _, kind := range pending {
			cost := rules[kind].CostCents
			if minCost < 0 || cost < minCost {
				minCost = cost
			}
		}
		if available < minCost {
			return "", autoErr("剩余可用积分不足", 502)
		}
		waitStop(stopCh, float64(plan.Interval))
	}
	return "stopped", nil
}

func (r *AutoRun) logMessage(message string) {
	r.log(message, "info", nil)
}

func (r *AutoRun) order(plan AutoPlan, config map[string]any, pool, kind string, quantity int, stopCh <-chan struct{}) (int, error) {
	label := AutoLabels[kind]
	r.log(fmt.Sprintf("提交%s %d 个", label, quantity), "info", nil)
	wrap := func(err error) error {
		return autoErr(fmt.Sprintf("%s，请核对平台提取记录", err.Error()), 502)
	}
	createResp, err := Request(config, "POST", "/exports", RequestOptions{
		Headers: map[string]string{"Idempotency-Key": randomUUIDHex()},
		Log:     r.logMessage,
		JSON:    map[string]any{"account_type": kind, "count": quantity},
	})
	if err != nil {
		return 0, wrap(err)
	}
	order, err := ExportSummary(createResp)
	if err != nil {
		return 0, wrap(err)
	}
	exportID, _ := order["id"].(string)
	deadline := time.Now().Add(600 * time.Second)
	status := pyStrValue(order["status"])
	for status == "queued" || status == "running" || status == "writing" {
		if !time.Now().Before(deadline) {
			return 0, wrap(autoErr("订单等待超时", 502))
		}
		time.Sleep(2 * time.Second)
		result, pollErr := Request(config, "GET", "/exports/"+exportID, RequestOptions{Log: r.logMessage})
		if pollErr != nil {
			var ke *Error
			if errors.As(pollErr, &ke) && ke.Temp {
				if isStopped(stopCh) || !time.Now().Add(30*time.Second).Before(deadline) {
					return 0, wrap(pollErr)
				}
				r.log(fmt.Sprintf("%s，30 秒后继续查询订单 %s", pollErr.Error(), exportID), "warning", nil)
				if waitStop(stopCh, 30) {
					return 0, wrap(pollErr)
				}
				continue
			}
			return 0, wrap(pollErr)
		}
		order, err = ExportSummary(result)
		if err != nil {
			return 0, wrap(err)
		}
		if id, _ := order["id"].(string); id != exportID {
			return 0, wrap(autoErr("订单编号不一致", 502))
		}
		status = pyStrValue(order["status"])
	}
	if status != "completed" {
		return 0, autoErr(fmt.Sprintf("%s提取失败或已冲正", label), 502)
	}
	actual, okActual := StrictInt(order["actual_count"])
	charged, okCharged := StrictInt(order["charged_cents"])
	if !okActual || actual <= 0 || actual > quantity || !okCharged || charged < 0 {
		return 0, autoErr("结算数据异常，请核对平台提取记录", 502)
	}
	r.lock.Lock()
	r.counts[kind] += actual
	r.charged += charged
	r.lock.Unlock()
	exportRef := exportID
	r.log(fmt.Sprintf("%s已获取 %d 个，扣除 %s 积分", label, actual, formatG(float64(charged)/100.0)), "success", &exportRef)
	if pool != "" {
		content, derr := DownloadExportContent(config, exportID, r.logMessage)
		if derr != nil {
			return 0, autoErr(fmt.Sprintf("邮箱已购买，%s，请从日志下载文件", derr.Error()), 502)
		}
		added, aliases, aerr := AppendKaikaiMailPool(pool, content, plan.SplitAlias)
		if aerr != nil {
			return 0, autoErr("邮箱已购买但写入失败，请从日志下载文件", 502)
		}
		summary := fmt.Sprintf("邮箱池新增 %d 个%s", added-aliases, label)
		if plan.SplitAlias {
			summary += fmt.Sprintf("，新增 %d 个别名", aliases)
		}
		r.log(summary, "info", nil)
	}
	rule := plan.batchFor(kind)
	if charged > actual*rule.CostCents {
		return 0, autoErr("实际费用超出预计，请核对平台提取记录", 502)
	}
	return charged, nil
}
