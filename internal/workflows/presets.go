package workflows

import (
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"fuckgpt-go/internal/core"
)

const lastUsedPresetName = "__last_used__"

var validLaunchModes = map[string]bool{"single": true, "batch": true}

const presetColumns = `id, definition_key, definition_version, name, is_default, is_last_used, input_json, launch_mode, batch_concurrency, batch_count, created_at, updated_at`

type presetRow struct {
	ID                int
	DefinitionKey     string
	DefinitionVersion int
	Name              string
	IsDefault         bool
	IsLastUsed        bool
	InputJSON         string
	LaunchMode        string
	BatchConcurrency  int
	BatchCount        int
	CreatedAt         any
	UpdatedAt         any
}

func presetFromMap(m map[string]any) *presetRow {
	if m == nil {
		return nil
	}
	return &presetRow{
		ID:                rowInt(m["id"]),
		DefinitionKey:     rowStr(m["definition_key"]),
		DefinitionVersion: rowInt(m["definition_version"]),
		Name:              rowStr(m["name"]),
		IsDefault:         rowBool(m["is_default"]),
		IsLastUsed:        rowBool(m["is_last_used"]),
		InputJSON:         rowStr(m["input_json"]),
		LaunchMode:        rowStr(m["launch_mode"]),
		BatchConcurrency:  rowInt(m["batch_concurrency"]),
		BatchCount:        rowInt(m["batch_count"]),
		CreatedAt:         m["created_at"],
		UpdatedAt:         m["updated_at"],
	}
}

func (p *presetRow) input() map[string]any { return loadJSON(p.InputJSON) }

func getPresetByID(q querier, id int) *presetRow {
	return presetFromMap(qOne(q, `SELECT `+presetColumns+` FROM workflow_input_presets WHERE id=?`, id))
}

func insertPreset(q querier, p *presetRow) {
	res, err := q.Exec(`INSERT INTO workflow_input_presets(definition_key, definition_version, name, is_default, is_last_used, input_json, launch_mode, batch_concurrency, batch_count, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		p.DefinitionKey, p.DefinitionVersion, p.Name, boolToInt(p.IsDefault), boolToInt(p.IsLastUsed), p.InputJSON,
		p.LaunchMode, p.BatchConcurrency, p.BatchCount, nullTime(p.CreatedAt), nullTime(p.UpdatedAt))
	if err == nil {
		if id, e := res.LastInsertId(); e == nil {
			p.ID = int(id)
		}
	}
}

func updatePreset(q querier, p *presetRow) {
	qExec(q, `UPDATE workflow_input_presets SET definition_key=?, definition_version=?, name=?, is_default=?, is_last_used=?, input_json=?, launch_mode=?, batch_concurrency=?, batch_count=?, updated_at=? WHERE id=?`,
		p.DefinitionKey, p.DefinitionVersion, p.Name, boolToInt(p.IsDefault), boolToInt(p.IsLastUsed), p.InputJSON,
		p.LaunchMode, p.BatchConcurrency, p.BatchCount, nullTime(p.UpdatedAt), p.ID)
}

func definitionForPreset(q querier, definitionKey string, version int) (*definitionRow, error) {
	key := strings.TrimSpace(definitionKey)
	query := `SELECT ` + definitionColumns + ` FROM workflow_definitions WHERE "key"=?`
	args := []any{key}
	if version > 0 {
		query += ` AND version=?`
		args = append(args, version)
	} else {
		query += ` ORDER BY version DESC LIMIT 1`
	}
	model := definitionFromMap(qOne(q, query, args...))
	if model == nil {
		return nil, errors.New("工作流定义不存在")
	}
	return model, nil
}

func templateInput(definition *definitionRow) map[string]any {
	payload := definition.definition()
	if sample, ok := payload["sample_input"].(map[string]any); ok {
		return deepCopyMap(sample)
	}
	return map[string]any{}
}

func serializePreset(model *presetRow, definition *definitionRow) map[string]any {
	currentVersion := definition.versionOrOne()
	presetVersion := model.DefinitionVersion
	if presetVersion <= 0 {
		presetVersion = 1
	}
	name := model.Name
	if model.IsLastUsed {
		name = "上次使用"
	}
	launchMode := model.LaunchMode
	if !validLaunchModes[launchMode] {
		launchMode = "single"
	}
	batchConcurrency := model.BatchConcurrency
	if batchConcurrency == 0 {
		batchConcurrency = 1
	}
	batchConcurrency = clampInt(batchConcurrency, 1, 50)
	batchCount := model.BatchCount
	if batchCount == 0 {
		batchCount = 5
	}
	batchCount = clampInt(batchCount, 1, 200)
	return map[string]any{
		"id":                         model.ID,
		"definition_key":             model.DefinitionKey,
		"definition_version":         presetVersion,
		"current_definition_version": currentVersion,
		"version_mismatch":           presetVersion != currentVersion,
		"name":                       name,
		"is_default":                 model.IsDefault,
		"is_last_used":               model.IsLastUsed,
		"input":                      deepMergeMaps(templateInput(definition), model.input()),
		"launch_mode":                launchMode,
		"batch_concurrency":          batchConcurrency,
		"batch_count":                batchCount,
		"created_at":                 core.SerializeTime(model.CreatedAt),
		"updated_at":                 core.SerializeTime(model.UpdatedAt),
	}
}

func normalizeLaunchSettings(payload map[string]any) (string, int, int, error) {
	launchMode := "single"
	if pyTruthy(payload["launch_mode"]) {
		launchMode = core.Str(payload["launch_mode"])
	}
	launchMode = strings.ToLower(strings.TrimSpace(launchMode))
	if !validLaunchModes[launchMode] {
		return "", 0, 0, errors.New("未知启动模式")
	}
	concRaw := payload["batch_concurrency"]
	conc := 1
	if pyTruthy(concRaw) {
		v, err := intStrict(concRaw)
		if err != nil {
			return "", 0, 0, err
		}
		conc = v
	}
	conc = clampInt(conc, 1, 50)
	countRaw := payload["batch_count"]
	count := 5
	if pyTruthy(countRaw) {
		v, err := intStrict(countRaw)
		if err != nil {
			return "", 0, 0, err
		}
		count = v
	}
	count = clampInt(count, 1, 200)
	return launchMode, conc, count, nil
}

func looseBool(v any) bool {
	if s, ok := v.(string); ok {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off", "":
			return false
		}
	}
	return pyTruthy(v)
}

// ListWorkflowInputPresets mirrors list_workflow_input_presets.
func ListWorkflowInputPresets(definitionKey string, version int) (map[string]any, error) {
	q := core.DB()
	definition, err := definitionForPreset(q, definitionKey, version)
	if err != nil {
		return nil, err
	}
	rows := qAll(q, `SELECT `+presetColumns+` FROM workflow_input_presets WHERE definition_key=? ORDER BY is_last_used, name`, definition.Key)
	models := make([]*presetRow, 0, len(rows))
	for _, m := range rows {
		models = append(models, presetFromMap(m))
	}
	named := []*presetRow{}
	var lastUsed *presetRow
	var defaultPreset *presetRow
	for _, item := range models {
		if item.IsLastUsed {
			if lastUsed == nil {
				lastUsed = item
			}
			continue
		}
		named = append(named, item)
		if defaultPreset == nil && item.IsDefault {
			defaultPreset = item
		}
	}
	items := make([]map[string]any, 0, len(named))
	for _, item := range named {
		items = append(items, serializePreset(item, definition))
	}
	var lastUsedOut any
	if lastUsed != nil {
		lastUsedOut = serializePreset(lastUsed, definition)
	}
	var defaultID any
	if defaultPreset != nil {
		defaultID = defaultPreset.ID
	}
	return map[string]any{
		"definition_key":     definition.Key,
		"definition_version": definition.versionOrOne(),
		"template_input":     templateInput(definition),
		"items":              items,
		"last_used":          lastUsedOut,
		"default_id":         defaultID,
	}, nil
}

// SaveWorkflowInputPreset mirrors save_workflow_input_preset.
func SaveWorkflowInputPreset(definitionKey string, payload map[string]any, presetID int) (map[string]any, error) {
	name := ""
	if payload["name"] != nil {
		name = strings.TrimSpace(core.Str(payload["name"]))
	}
	if name == "" {
		return nil, errors.New("预设名称不能为空")
	}
	if name == lastUsedPresetName {
		return nil, errors.New("预设名称不可用")
	}
	if utf8.RuneCountInString(name) > 80 {
		return nil, errors.New("预设名称不能超过 80 个字符")
	}
	inputPayload, ok := payload["input"].(map[string]any)
	if !ok {
		return nil, errors.New("运行配置必须是 JSON 对象")
	}
	launchMode, batchConcurrency, batchCount, err := normalizeLaunchSettings(payload)
	if err != nil {
		return nil, err
	}

	var opErr error
	var result map[string]any
	_ = withTx(func(tx *sql.Tx) {
		definitionVersion := 0
		if pyTruthy(payload["definition_version"]) {
			v, err := intStrict(payload["definition_version"])
			if err != nil {
				opErr = err
				return
			}
			definitionVersion = v
		}
		definition, err := definitionForPreset(tx, definitionKey, definitionVersion)
		if err != nil {
			opErr = err
			return
		}
		var model *presetRow
		if presetID > 0 {
			model = getPresetByID(tx, presetID)
		}
		if model != nil && (model.DefinitionKey != definition.Key || model.IsLastUsed) {
			opErr = errors.New("运行配置预设不存在")
			return
		}
		duplicate := presetFromMap(qOne(tx, `SELECT `+presetColumns+` FROM workflow_input_presets WHERE definition_key=? AND name=?`, definition.Key, name))
		if duplicate != nil && (model == nil || duplicate.ID != model.ID) {
			if presetID > 0 {
				opErr = errors.New("同名运行配置预设已存在")
				return
			}
			model = duplicate
		}
		now := core.NowDB()
		isNew := false
		if model == nil {
			model = &presetRow{DefinitionKey: definition.Key, Name: name, CreatedAt: now}
			isNew = true
		}
		var requestedDefault *bool
		if raw, exists := payload["is_default"]; exists && raw != nil {
			b := looseBool(raw)
			requestedDefault = &b
		}
		if requestedDefault != nil && *requestedDefault {
			defaults := qAll(tx, `SELECT `+presetColumns+` FROM workflow_input_presets WHERE definition_key=? AND is_default=1`, definition.Key)
			for _, m := range defaults {
				item := presetFromMap(m)
				item.IsDefault = false
				item.UpdatedAt = now
				updatePreset(tx, item)
			}
		}
		model.Name = name
		model.DefinitionVersion = definition.versionOrOne()
		model.IsLastUsed = false
		if requestedDefault != nil {
			model.IsDefault = *requestedDefault
		}
		model.LaunchMode = launchMode
		model.BatchConcurrency = batchConcurrency
		model.BatchCount = batchCount
		model.InputJSON = dumpJSON(inputPayload)
		model.UpdatedAt = now
		if isNew {
			insertPreset(tx, model)
		} else {
			updatePreset(tx, model)
		}
		result = serializePreset(model, definition)
	})
	if opErr != nil {
		return nil, opErr
	}
	return result, nil
}

// SaveLastUsedWorkflowInput mirrors save_last_used_workflow_input.
func SaveLastUsedWorkflowInput(definitionKey string, payload map[string]any) (map[string]any, error) {
	inputPayload, ok := payload["input"].(map[string]any)
	if !ok {
		return nil, errors.New("运行配置必须是 JSON 对象")
	}
	launchMode, batchConcurrency, batchCount, err := normalizeLaunchSettings(payload)
	if err != nil {
		return nil, err
	}
	var opErr error
	var result map[string]any
	_ = withTx(func(tx *sql.Tx) {
		definitionVersion := 0
		if pyTruthy(payload["definition_version"]) {
			v, err := intStrict(payload["definition_version"])
			if err != nil {
				opErr = err
				return
			}
			definitionVersion = v
		}
		definition, err := definitionForPreset(tx, definitionKey, definitionVersion)
		if err != nil {
			opErr = err
			return
		}
		model := presetFromMap(qOne(tx, `SELECT `+presetColumns+` FROM workflow_input_presets WHERE definition_key=? AND name=?`, definition.Key, lastUsedPresetName))
		now := core.NowDB()
		isNew := false
		if model == nil {
			model = &presetRow{DefinitionKey: definition.Key, Name: lastUsedPresetName, IsLastUsed: true, CreatedAt: now}
			isNew = true
		}
		model.DefinitionVersion = definition.versionOrOne()
		model.IsDefault = false
		model.IsLastUsed = true
		model.LaunchMode = launchMode
		model.BatchConcurrency = batchConcurrency
		model.BatchCount = batchCount
		model.InputJSON = dumpJSON(inputPayload)
		model.UpdatedAt = now
		if isNew {
			insertPreset(tx, model)
		} else {
			updatePreset(tx, model)
		}
		result = serializePreset(model, definition)
	})
	if opErr != nil {
		return nil, opErr
	}
	return result, nil
}

// DeleteWorkflowInputPreset mirrors delete_workflow_input_preset.
func DeleteWorkflowInputPreset(definitionKey string, presetID int) bool {
	deleted := false
	_ = withTx(func(tx *sql.Tx) {
		model := getPresetByID(tx, presetID)
		if model == nil || model.IsLastUsed || model.DefinitionKey != strings.TrimSpace(definitionKey) {
			return
		}
		qExec(tx, `DELETE FROM workflow_input_presets WHERE id=?`, presetID)
		deleted = true
	})
	return deleted
}
