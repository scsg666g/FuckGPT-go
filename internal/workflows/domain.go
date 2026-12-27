package workflows

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

// Step status constants mirroring domain/workflows.py.
const (
	StepPending         = "pending"
	StepReady           = "ready"
	StepRunning         = "running"
	StepWaitingExternal = "waiting_external"
	StepRetryScheduled  = "retry_scheduled"
	StepSucceeded       = "succeeded"
	StepFailed          = "failed"
	StepSkipped         = "skipped"
	StepCancelled       = "cancelled"
	StepNeedsAttention  = "needs_attention"
)

var stepTerminal = map[string]bool{
	StepSucceeded: true, StepFailed: true, StepSkipped: true, StepCancelled: true,
}

// Run status constants mirroring domain/workflows.py.
const (
	RunPending         = "pending"
	RunRunning         = "running"
	RunWaitingExternal = "waiting_external"
	RunRetryScheduled  = "retry_scheduled"
	RunNeedsAttention  = "needs_attention"
	RunCancelRequested = "cancel_requested"
	RunPaused          = "paused"
	RunSucceeded       = "succeeded"
	RunFailed          = "failed"
	RunCancelled       = "cancelled"
)

var runTerminal = map[string]bool{RunSucceeded: true, RunFailed: true, RunCancelled: true}

// Error categories mirroring domain/workflows.py.
const (
	ErrorConfig           = "config_error"
	ErrorSupplier         = "supplier_error"
	ErrorNetwork          = "network_error"
	ErrorAccount          = "account_error"
	ErrorOperatorRequired = "operator_required"
	ErrorUnknown          = "unknown_error"
)

// ClassifyError mirrors domain.workflows.classify_error.
func ClassifyError(code, message string, retryable bool) string {
	text := strings.ToLower(code + " " + message)
	if retryable {
		return ErrorNetwork
	}
	if containsAny(text, "config", "setting", "target", "missing", "未选择", "缺少", "配置") {
		return ErrorConfig
	}
	if containsAny(text, "supplier", "scanner", "cdk", "kakao", "上游", "供应商", "扫码") {
		return ErrorSupplier
	}
	if containsAny(text, "network", "timeout", "timed out", "connection", "curl", "网络", "超时") {
		return ErrorNetwork
	}
	if containsAny(text, "account", "账号", "login", "oauth", "codex", "token") {
		return ErrorAccount
	}
	if containsAny(text, "manual", "attention", "operator", "人工", "确认") {
		return ErrorOperatorRequired
	}
	return ErrorUnknown
}

// DefaultOperatorHint mirrors domain.workflows.default_operator_hint.
func DefaultOperatorHint(category string, retryable bool) string {
	if retryable {
		return "可等待自动重试，或稍后人工重试。"
	}
	switch category {
	case ErrorConfig:
		return "检查配置或补齐参数后重试。"
	case ErrorSupplier:
		return "检查供应商状态、CDK 或上游订单后重试。"
	case ErrorNetwork:
		return "检查网络连通性，稍后重试。"
	case ErrorAccount:
		return "检查账号状态、凭据或授权结果后重试。"
	case ErrorOperatorRequired:
		return "按提示人工处理后重试。"
	}
	return "查看步骤日志和子任务结果后处理。"
}

// StepTransition mirrors domain.workflows.StepTransition.
type StepTransition struct {
	Status      string
	Output      map[string]any
	Error       map[string]any
	ExternalRef string
	NextRunAt   *time.Time
	Message     string
	Retryable   bool
}

// NewTransition creates a transition with empty output/error maps.
func NewTransition(status string) StepTransition {
	return StepTransition{Status: status, Output: map[string]any{}, Error: map[string]any{}}
}

// Succeeded mirrors StepTransition.succeeded.
func Succeeded(output map[string]any, message string) StepTransition {
	return StepTransition{Status: StepSucceeded, Output: cloneMapNonNil(output), Error: map[string]any{}, Message: message}
}

// Skipped mirrors StepTransition.skipped.
func Skipped(output map[string]any, message string) StepTransition {
	return StepTransition{Status: StepSkipped, Output: cloneMapNonNil(output), Error: map[string]any{}, Message: message}
}

// Waiting mirrors StepTransition.waiting.
func Waiting(externalRef string, seconds int, output map[string]any, message string) StepTransition {
	if seconds < 1 {
		seconds = 1
	}
	next := utcNow().Add(time.Duration(seconds) * time.Second)
	return StepTransition{
		Status:      StepWaitingExternal,
		Output:      cloneMapNonNil(output),
		Error:       map[string]any{},
		ExternalRef: externalRef,
		NextRunAt:   &next,
		Message:     message,
	}
}

// TransitionOptions carries optional parameters for Failed / NeedsAttention.
type TransitionOptions struct {
	Code         string
	Retryable    bool
	Category     string
	OperatorHint string
	Output       map[string]any
}

// Failed mirrors StepTransition.failed.
func Failed(message string, opts ...TransitionOptions) StepTransition {
	var o TransitionOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	code := o.Code
	if code == "" {
		code = "step_failed"
	}
	category := o.Category
	if category == "" {
		category = ClassifyError(code, message, o.Retryable)
	}
	hint := o.OperatorHint
	if hint == "" {
		hint = DefaultOperatorHint(category, o.Retryable)
	}
	return StepTransition{
		Status: StepFailed,
		Output: map[string]any{},
		Error: map[string]any{
			"code":          code,
			"message":       message,
			"category":      category,
			"operator_hint": hint,
		},
		Message:   message,
		Retryable: o.Retryable,
	}
}

// NeedsAttention mirrors StepTransition.needs_attention.
func NeedsAttention(message string, opts ...TransitionOptions) StepTransition {
	var o TransitionOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	code := o.Code
	if code == "" {
		code = "needs_attention"
	}
	category := o.Category
	if category == "" {
		category = ErrorOperatorRequired
	}
	hint := o.OperatorHint
	if hint == "" {
		hint = DefaultOperatorHint(category, false)
	}
	return StepTransition{
		Status: StepNeedsAttention,
		Output: cloneMapNonNil(o.Output),
		Error: map[string]any{
			"code":          code,
			"message":       message,
			"category":      category,
			"operator_hint": hint,
		},
		Message: message,
	}
}

// StepAdapter mirrors domain.workflows.StepAdapter.
type StepAdapter interface {
	Key() string
	Start(inputs map[string]any, idempotencyKey string, attempt int) StepTransition
	Resume(inputs map[string]any, externalRef string, attempt int) StepTransition
	Cancel(inputs map[string]any, externalRef string)
}

func utcNow() time.Time { return time.Now().UTC() }

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func containsAny(text string, tokens ...string) bool {
	for _, t := range tokens {
		if strings.Contains(text, t) {
			return true
		}
	}
	return false
}

// ParseDurationSeconds mirrors domain.workflows.parse_duration_seconds (lenient).
func ParseDurationSeconds(value any, def int) int {
	n, err := parseDurationStrict(value, def)
	if err != nil {
		if def > 0 {
			return def
		}
		return 0
	}
	return n
}

func parseDurationStrict(value any, def int) (int, error) {
	if value == nil {
		return maxInt(def, 0), nil
	}
	if s, ok := value.(string); ok && s == "" {
		return maxInt(def, 0), nil
	}
	switch v := value.(type) {
	case int:
		return maxInt(v, 0), nil
	case int64:
		return maxInt(int(v), 0), nil
	case float64:
		return maxInt(int(v), 0), nil
	case float32:
		return maxInt(int(v), 0), nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, err
		}
		return maxInt(int(f), 0), nil
	}
	text := strings.ToLower(strings.TrimSpace(fmt.Sprint(value)))
	if text == "" {
		return 0, fmt.Errorf("could not convert string to float: ''")
	}
	multipliers := map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}
	last := text[len(text)-1]
	if mult, ok := multipliers[last]; ok {
		f, err := strconv.ParseFloat(strings.TrimSpace(text[:len(text)-1]), 64)
		if err != nil {
			return 0, fmt.Errorf("could not convert string to float: '%s'", text[:len(text)-1])
		}
		return maxInt(int(f*mult), 0), nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0, fmt.Errorf("could not convert string to float: '%s'", text)
	}
	return maxInt(int(f), 0), nil
}

type missingSentinel struct{}

var sentinel = &missingSentinel{}

// GetPath mirrors domain.workflows.get_path (missing returns def).
func GetPath(context map[string]any, path string, def any) any {
	var current any = context
	for _, part := range strings.Split(path, ".") {
		if part == "" {
			continue
		}
		if m, ok := current.(map[string]any); ok {
			if val, exists := m[part]; exists {
				current = val
				continue
			}
			return def
		}
		if isDigits(part) {
			list := toAnyList(current)
			if list != nil {
				idx, err := strconv.Atoi(part)
				if err == nil && idx >= 0 && idx < len(list) {
					current = list[idx]
					continue
				}
				return def
			}
		}
		return def
	}
	return current
}

// toAnyList converts JSON arrays and Go typed slices into []any.
func toAnyList(v any) []any {
	switch t := v.(type) {
	case nil:
		return nil
	case []any:
		return t
	case []byte:
		return nil
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = rv.Index(i).Interface()
		}
		return out
	}
	return nil
}

// toAnyListDefault returns an empty list instead of nil.
func toAnyListDefault(v any) []any {
	if list := toAnyList(v); list != nil {
		return list
	}
	return []any{}
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ResolveValue mirrors domain.workflows.resolve_value.
func ResolveValue(value any, context map[string]any) any {
	switch v := value.(type) {
	case map[string]any:
		if len(v) == 1 {
			if raw, ok := v["$path"]; ok {
				return GetPath(context, core.Str(raw), nil)
			}
		}
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = ResolveValue(item, context)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = ResolveValue(item, context)
		}
		return out
	default:
		if list := toAnyList(value); list != nil {
			out := make([]any, len(list))
			for i, item := range list {
				out[i] = ResolveValue(item, context)
			}
			return out
		}
		return value
	}
}

// EvaluateCondition mirrors domain.workflows.evaluate_condition.
func EvaluateCondition(condition any, context map[string]any) (bool, error) {
	if condition == nil {
		return true, nil
	}
	switch c := condition.(type) {
	case map[string]any:
		if len(c) == 0 {
			return true, nil
		}
	case []any:
		if len(c) == 0 {
			return true, nil
		}
	case bool:
		return c, nil
	default:
		return false, fmt.Errorf("工作流条件必须是对象")
	}
	cond, ok := condition.(map[string]any)
	if !ok {
		return false, fmt.Errorf("工作流条件必须是对象")
	}
	if raw, exists := cond["all"]; exists {
		items := toAnyListDefault(raw)
		for _, item := range items {
			res, err := EvaluateCondition(item, context)
			if err != nil {
				return false, err
			}
			if !res {
				return false, nil
			}
		}
		return true, nil
	}
	if raw, exists := cond["any"]; exists {
		items := toAnyListDefault(raw)
		for _, item := range items {
			res, err := EvaluateCondition(item, context)
			if err != nil {
				return false, err
			}
			if res {
				return true, nil
			}
		}
		return false, nil
	}
	if raw, exists := cond["not"]; exists {
		res, err := EvaluateCondition(raw, context)
		if err != nil {
			return false, err
		}
		return !res, nil
	}

	path := core.Str(cond["path"])
	op := "truthy"
	if raw, exists := cond["op"]; exists && raw != nil && core.Str(raw) != "" {
		op = core.Str(raw)
	} else if raw, exists := cond["op"]; exists && raw != nil {
		op = core.Str(raw)
		if op == "" {
			op = "truthy"
		}
	}
	actual := GetPath(context, path, sentinel)
	expected := ResolveValue(cond["value"], context)
	switch op {
	case "exists":
		if actual == sentinel || actual == nil {
			return false, nil
		}
		if s, ok := actual.(string); ok && s == "" {
			return false, nil
		}
		return true, nil
	case "truthy":
		return actual != sentinel && pyTruthy(actual), nil
	case "eq":
		return actual != sentinel && valuesEqual(actual, expected), nil
	case "ne":
		return actual == sentinel || !valuesEqual(actual, expected), nil
	case "in":
		return actual != sentinel && valueIn(actual, expected), nil
	case "not_in":
		return actual == sentinel || !valueIn(actual, expected), nil
	}
	return false, fmt.Errorf("不支持的工作流条件操作符: %s", op)
}

func valueIn(actual, expected any) bool {
	if expected == nil {
		return false
	}
	if container, ok := expected.(map[string]any); ok {
		if s, ok := actual.(string); ok {
			_, exists := container[s]
			return exists
		}
		_, exists := container[core.Str(actual)]
		return exists
	}
	if container, ok := expected.(string); ok {
		if s, ok := actual.(string); ok {
			return strings.Contains(container, s)
		}
		return false
	}
	if list := toAnyList(expected); list != nil {
		for _, item := range list {
			if valuesEqual(actual, item) {
				return true
			}
		}
	}
	return false
}

func pyTruthy(v any) bool {
	switch value := v.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != ""
	case int:
		return value != 0
	case int64:
		return value != 0
	case float64:
		return value != 0
	case float32:
		return value != 0
	case json.Number:
		f, err := value.Float64()
		if err != nil {
			return value.String() != ""
		}
		return f != 0
	case []any:
		return len(value) > 0
	case map[string]any:
		return len(value) > 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() > 0
	}
	return true
}

func toFloatOK(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func valuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ab, aIsBool := a.(bool)
	bb, bIsBool := b.(bool)
	if aIsBool || bIsBool {
		af, aok := toFloatOK(a)
		bf, bok := toFloatOK(b)
		if aok && bok {
			return af == bf
		}
		if aIsBool && bIsBool {
			return ab == bb
		}
	}
	af, aok := toFloatOK(a)
	bf, bok := toFloatOK(b)
	aStr, aIsStr := a.(string)
	_, bIsStr := b.(string)
	if aok && bok && !aIsStr && !bIsStr {
		return af == bf
	}
	if aIsStr || bIsStr {
		if aIsStr && bIsStr {
			return aStr == core.Str(b)
		}
		return false
	}
	return reflect.DeepEqual(a, b)
}

func cloneMapNonNil(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopy(v)
	}
	return out
}

func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = deepCopy(val)
		}
		return out
	case []byte:
		return t
	}
	if list := toAnyList(v); list != nil {
		out := make([]any, len(list))
		for i, val := range list {
			out[i] = deepCopy(val)
		}
		return out
	}
	return v
}

func deepCopyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopy(v)
	}
	return out
}

func deepMergeMaps(base, override map[string]any) map[string]any {
	merged := deepCopyMap(base)
	for key, value := range override {
		if ov, ok := value.(map[string]any); ok {
			if existing, ok := merged[key].(map[string]any); ok {
				merged[key] = deepMergeMaps(existing, ov)
				continue
			}
		}
		merged[key] = deepCopy(value)
	}
	return merged
}

// dumpJSON mirrors application.workflows._dump_json.
func dumpJSON(v any) string {
	if v == nil {
		return "{}"
	}
	var sb strings.Builder
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimRight(sb.String(), "\n")
}

func loadJSON(raw string) map[string]any {
	return core.ParseJSONObject(raw)
}

// ---- time helpers ----

func toTimeOrZero(v any) time.Time {
	return core.EnsureTime(v)
}

// dueAt mirrors _due: nil or <= now.
func dueAt(value any, now time.Time) bool {
	t := core.EnsureTime(value)
	if t.IsZero() {
		return true
	}
	return !t.After(now)
}

func secondsBetween(start, end any) int {
	startT := core.EnsureTime(start)
	if startT.IsZero() {
		return 0
	}
	endT := core.EnsureTime(end)
	if endT.IsZero() {
		endT = utcNow()
	}
	diff := int(endT.Sub(startT).Seconds())
	if diff < 0 {
		return 0
	}
	return diff
}

func firstSet(values ...any) any {
	for _, v := range values {
		if pyTruthy(v) {
			return v
		}
	}
	return nil
}

func durationFromRun(r *runRow) int {
	return secondsBetween(firstSet(r.StartedAt, r.CreatedAt), firstSet(r.FinishedAt, utcNow()))
}

func durationFromStep(s *stepRow) int {
	return secondsBetween(firstSet(s.StartedAt, s.CreatedAt), firstSet(s.FinishedAt, utcNow()))
}

func formatLocalClock(v any) string {
	t := core.EnsureTime(v)
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("15:04:05")
}

func jsonInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
		if f, err := n.Float64(); err == nil {
			return int(f)
		}
	case bool:
		if n {
			return 1
		}
		return 0
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0
		}
		if i, err := strconv.Atoi(s); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f)
		}
	}
	return 0
}

func normPositiveLimit(value any, def, maximum int) (int, error) {
	if value == nil || value == "" || value == 0 {
		return clampLimit(def, maximum), nil
	}
	var number int
	switch v := value.(type) {
	case bool:
		if v {
			number = 1
		}
	case int:
		number = v
	case int64:
		number = int(v)
	case float64:
		number = int(v)
	case float32:
		number = int(v)
	case json.Number:
		if i, err := v.Int64(); err == nil {
			number = int(i)
		} else if f, err := v.Float64(); err == nil {
			number = int(f)
		} else {
			return 0, fmt.Errorf("并发限制必须是数字")
		}
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return clampLimit(def, maximum), nil
		}
		n, err := strconv.Atoi(trimmed)
		if err != nil {
			return 0, fmt.Errorf("并发限制必须是数字")
		}
		number = n
	default:
		return 0, fmt.Errorf("并发限制必须是数字")
	}
	if number <= 0 {
		return 0, nil
	}
	if number > maximum {
		return maximum, nil
	}
	return number, nil
}

func clampLimit(n, maximum int) int {
	if n <= 0 {
		return 0
	}
	if n > maximum {
		return maximum
	}
	return n
}
