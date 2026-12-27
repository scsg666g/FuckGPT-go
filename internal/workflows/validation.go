package workflows

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"

	"fuckgpt-go/internal/core"
)

func intStrict(v any) (int, error) {
	switch n := v.(type) {
	case nil:
		return 0, nil
	case bool:
		if n {
			return 1, nil
		}
		return 0, nil
	case int:
		return n, nil
	case int64:
		return int(n), nil
	case float64:
		return int(n), nil
	case float32:
		return int(n), nil
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), nil
		}
		if f, err := n.Float64(); err == nil {
			return int(f), nil
		}
		return 0, fmt.Errorf("invalid literal for int() with base 10: '%s'", n.String())
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0, fmt.Errorf("invalid literal for int() with base 10: '%s'", n)
		}
		i, err := strconv.Atoi(s)
		if err != nil {
			return 0, fmt.Errorf("invalid literal for int() with base 10: '%s'", n)
		}
		return i, nil
	}
	return 0, fmt.Errorf("invalid literal for int() with base 10: '%v'", v)
}

func normalizeWorkflowLimits(rawLimits any, stepIDs map[string]bool, adapterKeys map[string]bool) (map[string]any, error) {
	normalized := map[string]any{"adapters": map[string]any{}, "steps": map[string]any{}}
	if rawLimits == nil {
		return normalized, nil
	}
	if s, ok := rawLimits.(string); ok && s == "" {
		return normalized, nil
	}
	limits, ok := rawLimits.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("limits 必须是对象")
	}
	rawAdapters := map[string]any{}
	if m, ok := limits["adapters"].(map[string]any); ok {
		rawAdapters = m
	}
	rawSteps := map[string]any{}
	if m, ok := limits["steps"].(map[string]any); ok {
		rawSteps = m
	}
	normAdapters := map[string]any{}
	for key, value := range rawAdapters {
		adapterKey := strings.TrimSpace(key)
		if !adapterKeys[adapterKey] {
			return nil, fmt.Errorf("adapter 限流引用了未注册 adapter: %s", adapterKey)
		}
		limit, err := normPositiveLimit(value, 0, 200)
		if err != nil {
			return nil, err
		}
		if limit > 0 {
			normAdapters[adapterKey] = limit
		}
	}
	normSteps := map[string]any{}
	for key, value := range rawSteps {
		stepID := strings.TrimSpace(key)
		if !stepIDs[stepID] {
			return nil, fmt.Errorf("步骤限流引用了不存在的步骤: %s", stepID)
		}
		limit, err := normPositiveLimit(value, 0, 200)
		if err != nil {
			return nil, err
		}
		if limit > 0 {
			normSteps[stepID] = limit
		}
	}
	normalized["adapters"] = normAdapters
	normalized["steps"] = normSteps
	return normalized, nil
}

// ValidateWorkflowDefinition mirrors application.workflows.validate_workflow_definition.
func ValidateWorkflowDefinition(definition map[string]any) (map[string]any, error) {
	if definition == nil {
		definition = map[string]any{}
	}
	key := strings.TrimSpace(core.Str(definition["key"]))
	versionRaw := definition["version"]
	version := 1
	if pyTruthy(versionRaw) {
		v, err := intStrict(versionRaw)
		if err != nil {
			return nil, err
		}
		version = maxInt(v, 1)
	}
	if key == "" {
		return nil, fmt.Errorf("工作流定义 key 不能为空")
	}
	steps := stepDefs(definition)
	if len(steps) == 0 {
		return nil, fmt.Errorf("工作流至少需要一个步骤")
	}

	knownAdapters := map[string]bool{}
	for _, k := range ListStepAdapters() {
		knownAdapters[k] = true
	}
	normalizedSteps := make([]any, 0, len(steps))
	seen := map[string]bool{}
	for _, raw := range steps {
		step := deepCopyMap(raw)
		stepID := strings.TrimSpace(core.Str(step["id"]))
		adapterKey := strings.TrimSpace(core.Str(step["uses"]))
		if stepID == "" {
			return nil, fmt.Errorf("工作流步骤 id 不能为空")
		}
		if seen[stepID] {
			return nil, fmt.Errorf("工作流步骤 id 重复: %s", stepID)
		}
		if adapterKey == "" {
			return nil, fmt.Errorf("步骤 %s 缺少 uses", stepID)
		}
		if !knownAdapters[adapterKey] {
			return nil, fmt.Errorf("步骤 %s 使用了未注册 adapter: %s", stepID, adapterKey)
		}
		needs := []any{}
		for _, item := range toAnyListDefault(step["needs"]) {
			text := strings.TrimSpace(core.Str(item))
			if text != "" {
				needs = append(needs, text)
			}
		}
		onFailure := strings.TrimSpace(core.Str(step["on_failure"]))
		if onFailure == "" {
			onFailure = failurePolicyFail
		}
		if !failurePolicies[onFailure] {
			return nil, fmt.Errorf("步骤 %s 的 on_failure 不支持: %s", stepID, onFailure)
		}
		stepConcurrency, err := normPositiveLimit(step["concurrency"], 0, 200)
		if err != nil {
			return nil, err
		}
		stuckAfter := strings.TrimSpace(core.Str(step["stuck_after"]))
		name := stepID
		if pyTruthy(step["name"]) {
			name = core.Str(step["name"])
		}
		stepInput := map[string]any{}
		if m, ok := step["input"].(map[string]any); ok {
			stepInput = m
		}
		maxAttemptsRaw := step["max_attempts"]
		maxAttempts := 1
		if pyTruthy(maxAttemptsRaw) {
			v, err := intStrict(maxAttemptsRaw)
			if err != nil {
				return nil, err
			}
			maxAttempts = maxInt(v, 1)
		}
		retryDelay, hasRetryDelay := step["retry_delay"]
		if !hasRetryDelay {
			retryDelay = "30s"
		}
		timeout, hasTimeout := step["timeout"]
		if !hasTimeout {
			timeout = ""
		}
		step["id"] = stepID
		step["name"] = name
		step["uses"] = adapterKey
		step["needs"] = needs
		step["input"] = stepInput
		step["max_attempts"] = maxAttempts
		step["retry_delay"] = retryDelay
		step["timeout"] = timeout
		step["concurrency"] = stepConcurrency
		step["on_failure"] = onFailure
		step["stuck_after"] = stuckAfter
		if rawIf, exists := step["if"]; exists {
			switch rawIf.(type) {
			case map[string]any, bool:
			default:
				return nil, fmt.Errorf("步骤 %s 的 if 条件必须是对象或布尔值", stepID)
			}
		}
		if _, err := parseDurationStrict(step["retry_delay"], 30); err != nil {
			return nil, err
		}
		if _, err := parseDurationStrict(step["timeout"], 0); err != nil {
			return nil, err
		}
		if stuckAfter != "" {
			if _, err := parseDurationStrict(stuckAfter, defaultStuckSeconds); err != nil {
				return nil, err
			}
		}
		normalizedSteps = append(normalizedSteps, step)
		seen[stepID] = true
	}

	for _, item := range normalizedSteps {
		step := item.(map[string]any)
		for _, need := range toAnyListDefault(step["needs"]) {
			needID := core.Str(need)
			if !seen[needID] {
				return nil, fmt.Errorf("步骤 %s 依赖不存在: %s", core.Str(step["id"]), needID)
			}
		}
	}

	graph := map[string][]string{}
	for _, item := range normalizedSteps {
		step := item.(map[string]any)
		deps := []string{}
		for _, need := range toAnyListDefault(step["needs"]) {
			deps = append(deps, core.Str(need))
		}
		graph[core.Str(step["id"])] = deps
	}
	visiting := map[string]bool{}
	visited := map[string]bool{}
	var visit func(node string) error
	visit = func(node string) error {
		if visited[node] {
			return nil
		}
		if visiting[node] {
			return fmt.Errorf("工作流存在循环依赖: %s", node)
		}
		visiting[node] = true
		for _, dep := range graph[node] {
			if err := visit(dep); err != nil {
				return err
			}
		}
		delete(visiting, node)
		visited[node] = true
		return nil
	}
	for _, item := range normalizedSteps {
		node := core.Str(item.(map[string]any)["id"])
		if err := visit(node); err != nil {
			return nil, err
		}
	}

	stuckAfter := "30m"
	if pyTruthy(definition["stuck_after"]) {
		stuckAfter = strings.TrimSpace(core.Str(definition["stuck_after"]))
	}
	if _, err := parseDurationStrict(stuckAfter, defaultStuckSeconds); err != nil {
		return nil, err
	}
	limits, err := normalizeWorkflowLimits(definition["limits"], seen, knownAdapters)
	if err != nil {
		return nil, err
	}

	name := key
	if pyTruthy(definition["name"]) {
		name = core.Str(definition["name"])
	}
	description := ""
	if pyTruthy(definition["description"]) {
		description = core.Str(definition["description"])
	}
	enabled := true
	if raw, exists := definition["enabled"]; exists {
		enabled = pyTruthy(raw)
	}
	result := deepCopyMap(definition)
	result["key"] = key
	result["version"] = version
	result["name"] = name
	result["description"] = description
	result["enabled"] = enabled
	result["stuck_after"] = stuckAfter
	result["limits"] = limits
	result["steps"] = normalizedSteps
	return result, nil
}

// SyncRegisteredWorkflowDefinitions mirrors sync_registered_workflow_definitions.
func SyncRegisteredWorkflowDefinitions() {
	_ = withTx(func(tx *sql.Tx) {
		for _, raw := range RegisteredWorkflowDefinitions() {
			definition, err := ValidateWorkflowDefinition(raw)
			if err != nil {
				log.Printf("[WARN] 已注册工作流定义校验失败: %v", err)
				continue
			}
			key := core.Str(definition["key"])
			version := jsonInt(definition["version"])
			now := core.NowDB()
			model := findDefinitionRow(tx, key, version, false)
			isNew := model == nil
			if isNew {
				model = &definitionRow{Key: key, Version: version, CreatedAt: now}
			}
			model.Name = core.Str(definition["name"])
			model.Description = core.Str(definition["description"])
			model.Enabled = pyTruthy(definition["enabled"])
			model.DefinitionJSON = dumpJSON(definition)
			model.UpdatedAt = now
			if isNew {
				insertDefinition(tx, model)
			} else {
				updateDefinition(tx, model)
			}
		}
	})
}

// ListWorkflowAdapters mirrors list_workflow_adapters.
func ListWorkflowAdapters() []map[string]any {
	items := []map[string]any{}
	for _, key := range ListStepAdapters() {
		items = append(items, map[string]any{"key": key})
	}
	return items
}

// ensureRegisteredDefinitionsExist inserts registered definitions that are not
// yet persisted (e.g. adapters registered after the startup sync hook ran).
func ensureRegisteredDefinitionsExist() {
	registered := RegisteredWorkflowDefinitions()
	if len(registered) == 0 {
		return
	}
	db := core.DB()
	missing := []map[string]any{}
	for _, raw := range registered {
		key := strings.TrimSpace(core.Str(raw["key"]))
		version := 1
		if pyTruthy(raw["version"]) {
			if v, err := intStrict(raw["version"]); err == nil {
				version = maxInt(v, 1)
			}
		}
		if findDefinitionRow(db, key, version, false) == nil {
			missing = append(missing, raw)
		}
	}
	if len(missing) == 0 {
		return
	}
	_ = withTx(func(tx *sql.Tx) {
		for _, raw := range missing {
			definition, err := ValidateWorkflowDefinition(raw)
			if err != nil {
				continue
			}
			key := core.Str(definition["key"])
			version := jsonInt(definition["version"])
			now := core.NowDB()
			model := &definitionRow{
				Key:            key,
				Version:        version,
				Name:           core.Str(definition["name"]),
				Description:    core.Str(definition["description"]),
				Enabled:        pyTruthy(definition["enabled"]),
				DefinitionJSON: dumpJSON(definition),
				UpdatedAt:      now,
			}
			insertDefinition(tx, model)
		}
	})
}

// ListWorkflowDefinitions mirrors list_workflow_definitions.
func ListWorkflowDefinitions(includeDisabled bool) []map[string]any {
	ensureRegisteredDefinitionsExist()
	query := `SELECT ` + definitionColumns + ` FROM workflow_definitions`
	if !includeDisabled {
		query += ` WHERE enabled=1`
	}
	query += ` ORDER BY "key", version`
	rows := qAll(core.DB(), query)
	items := make([]map[string]any, 0, len(rows))
	for _, m := range rows {
		items = append(items, definitionFromMap(m).serialized())
	}
	return items
}

// CreateOrUpdateWorkflowDefinition mirrors create_or_update_workflow_definition.
func CreateOrUpdateWorkflowDefinition(definition map[string]any) (map[string]any, error) {
	normalized, err := ValidateWorkflowDefinition(definition)
	if err != nil {
		return nil, err
	}
	key := core.Str(normalized["key"])
	version := jsonInt(normalized["version"])
	var saved *definitionRow
	_ = withTx(func(tx *sql.Tx) {
		now := core.NowDB()
		model := findDefinitionRow(tx, key, version, false)
		isNew := model == nil
		if isNew {
			model = &definitionRow{Key: key, Version: version, CreatedAt: now}
		}
		model.Name = core.Str(normalized["name"])
		model.Description = core.Str(normalized["description"])
		model.Enabled = pyTruthy(normalized["enabled"])
		model.DefinitionJSON = dumpJSON(normalized)
		model.UpdatedAt = now
		if isNew {
			insertDefinition(tx, model)
		} else {
			updateDefinition(tx, model)
		}
		saved = model
	})
	if saved == nil {
		return nil, fmt.Errorf("保存工作流定义失败")
	}
	return saved.serialized(), nil
}
