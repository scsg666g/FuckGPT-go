package providers

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"fuckgpt-go/internal/core"
)

//go:embed seed_definitions.json
var seedDefinitionsJSON []byte

var SupportedMailboxProviderKeys = []string{
	"local_ms_pool", "api_mailbox", "hotmail007", "tempmail_lol", "moemail", "duckmail", "gptmail", "maliapi",
}
var SupportedSMSProviderKeys = []string{"smsbower", "herosms", "smspool", "fivesim", "smstome"}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// Definition mirrors ProviderDefinitionModel.
type Definition struct {
	ID              int
	ProviderType    string
	ProviderKey     string
	Label           string
	Description     string
	DriverType      string
	DefaultAuthMode string
	Enabled         bool
	IsBuiltin       bool
	Category        string
	AuthModes       []map[string]any
	Fields          []map[string]any
	Metadata        map[string]any
}

func (d *Definition) GetAuthModes() []map[string]any {
	if d.AuthModes == nil {
		return []map[string]any{}
	}
	return d.AuthModes
}

func (d *Definition) GetFields() []map[string]any {
	if d.Fields == nil {
		return []map[string]any{}
	}
	return d.Fields
}

type seedDef struct {
	ProviderType    string           `json:"provider_type"`
	ProviderKey     string           `json:"provider_key"`
	Label           string           `json:"label"`
	Description     string           `json:"description"`
	DriverType      string           `json:"driver_type"`
	DefaultAuthMode string           `json:"default_auth_mode"`
	Enabled         bool             `json:"enabled"`
	Category        string           `json:"category"`
	AuthModes       []map[string]any `json:"auth_modes"`
	Fields          []map[string]any `json:"fields"`
	Metadata        map[string]any   `json:"metadata"`
}

func scanDefinition(rows *sql.Rows) ([]*Definition, error) {
	defer rows.Close()
	out := []*Definition{}
	for rows.Next() {
		var d Definition
		var enabled, builtin int
		var authJSON, fieldsJSON, metaJSON string
		if err := rows.Scan(&d.ID, &d.ProviderType, &d.ProviderKey, &d.Label, &d.Description,
			&d.DriverType, &d.DefaultAuthMode, &enabled, &builtin, &d.Category, &authJSON, &fieldsJSON, &metaJSON); err != nil {
			return nil, err
		}
		d.Enabled = enabled != 0
		d.IsBuiltin = builtin != 0
		d.AuthModes = anyMapList(core.ParseJSONList(authJSON))
		d.Fields = anyMapList(core.ParseJSONList(fieldsJSON))
		d.Metadata = core.ParseJSONObject(metaJSON)
		out = append(out, &d)
	}
	return out, rows.Err()
}

func anyMapList(items []any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

const definitionColumns = "id, provider_type, provider_key, label, description, driver_type, default_auth_mode, enabled, is_builtin, category, auth_modes_json, fields_json, metadata_json"

// EnsureSeeded syncs built-in provider definitions into the database.
func EnsureSeeded() error {
	var seeds []seedDef
	if err := json.Unmarshal(seedDefinitionsJSON, &seeds); err != nil {
		return err
	}
	db := core.DB()
	now := core.NowDB()
	for _, seed := range seeds {
		existing, err := GetDefinition(seed.ProviderType, seed.ProviderKey)
		if err != nil {
			return err
		}
		enabled := seed.Enabled
		if seed.ProviderType == "mailbox" {
			enabled = contains(SupportedMailboxProviderKeys, seed.ProviderKey)
		} else if seed.ProviderType == "sms" {
			enabled = contains(SupportedSMSProviderKeys, seed.ProviderKey)
		}
		cat := seed.Category
		authJSON := core.DumpJSONList(seed.AuthModes)
		if seed.AuthModes == nil {
			authJSON = core.DumpJSONList([]any{})
		}
		fieldsJSON := core.DumpJSONList(seed.Fields)
		if seed.Fields == nil {
			fieldsJSON = core.DumpJSONList([]any{})
		}
		if existing == nil {
			_, err = db.Exec(`INSERT INTO provider_definitions(provider_type, provider_key, label, description, driver_type, default_auth_mode, enabled, is_builtin, category, auth_modes_json, fields_json, metadata_json, created_at, updated_at)
				VALUES(?,?,?,?,?,?,?,1,?,?,?,?,?,?)`,
				seed.ProviderType, seed.ProviderKey, seed.Label, seed.Description, seed.DriverType, seed.DefaultAuthMode,
				boolInt(enabled), cat, authJSON, fieldsJSON, core.DumpJSON(seed.Metadata), now, now)
		} else {
			metaJSON := core.DumpJSON(existing.Metadata)
			if len(existing.Metadata) == 0 {
				metaJSON = core.DumpJSON(seed.Metadata)
			}
			_, err = db.Exec(`UPDATE provider_definitions SET label=?, description=?, driver_type=?, default_auth_mode=?, enabled=?, is_builtin=1, category=?, auth_modes_json=?, fields_json=?, metadata_json=?, updated_at=? WHERE id=?`,
				seed.Label, seed.Description, seed.DriverType, seed.DefaultAuthMode, boolInt(enabled), cat, authJSON, fieldsJSON, metaJSON, now, existing.ID)
		}
		if err != nil {
			return err
		}
	}
	// disable unsupported historical definitions
	rows, err := db.Query("SELECT id, provider_type, provider_key, enabled FROM provider_definitions")
	if err != nil {
		return err
	}
	type row struct {
		id          int
		ptype, pkey string
		enabled     int
	}
	var updates []int
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.ptype, &r.pkey, &r.enabled); err != nil {
			rows.Close()
			return err
		}
		if r.enabled != 0 && r.ptype == "mailbox" && !contains(SupportedMailboxProviderKeys, r.pkey) {
			updates = append(updates, r.id)
		}
		if r.enabled != 0 && r.ptype == "sms" && !contains(SupportedMailboxProviderKeys, r.pkey) && !contains(SupportedSMSProviderKeys, r.pkey) {
			updates = append(updates, r.id)
		}
	}
	rows.Close()
	for _, id := range updates {
		_, _ = db.Exec("UPDATE provider_definitions SET enabled=0, updated_at=? WHERE id=?", now, id)
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ProcessMigrations mirrors Python's legacy key/auth mode migrations and cleanup.
func ProcessMigrations() {
	db := core.DB()
	legacyKeys := map[[2]string]string{
		{"captcha", "yescaptcha"}: "yescaptcha_api",
		{"captcha", "twocaptcha"}: "twocaptcha_api",
	}
	for old, newKey := range legacyKeys {
		for _, table := range []string{"provider_settings", "provider_definitions"} {
			var oldID, newID int
			e1 := db.QueryRow(fmt.Sprintf("SELECT id FROM %s WHERE provider_type=? AND provider_key=?", table), old[0], old[1]).Scan(&oldID)
			e2 := db.QueryRow(fmt.Sprintf("SELECT id FROM %s WHERE provider_type=? AND provider_key=?", table), old[0], newKey).Scan(&newID)
			if e1 == nil {
				if e2 == nil {
					_, _ = db.Exec(fmt.Sprintf("DELETE FROM %s WHERE id=?", table), oldID)
				} else {
					_, _ = db.Exec(fmt.Sprintf("UPDATE %s SET provider_key=? WHERE id=?", table), newKey, oldID)
				}
			}
		}
	}
	legacyModes := map[string]string{
		"endpoint_only": "password", "manual_login": "password", "bearer_token": "bearer",
		"jwt_token": "token", "admin_token": "token", "api_key": "apikey",
	}
	rows, _ := db.Query("SELECT id, provider_type, provider_key, auth_mode FROM provider_settings")
	type sr struct {
		id                    int
		ptype, pkey, authMode string
	}
	var list []sr
	if rows != nil {
		for rows.Next() {
			var r sr
			if rows.Scan(&r.id, &r.ptype, &r.pkey, &r.authMode) == nil {
				list = append(list, r)
			}
		}
		rows.Close()
	}
	for _, r := range list {
		if strings.TrimSpace(r.authMode) == "" {
			continue
		}
		def, _ := GetDefinition(r.ptype, r.pkey)
		if def == nil {
			continue
		}
		valid := map[string]bool{}
		for _, m := range def.AuthModes {
			if v, ok := m["value"].(string); ok {
				valid[v] = true
			}
		}
		if len(valid) == 0 || valid[r.authMode] {
			continue
		}
		newMode := legacyModes[r.authMode]
		if newMode == "" || !valid[newMode] {
			newMode = def.DefaultAuthMode
		}
		if newMode != "" {
			_, _ = db.Exec("UPDATE provider_settings SET auth_mode=?, updated_at=? WHERE id=?", newMode, core.NowDB(), r.id)
		}
	}
	// cleanup non-real mailbox generic_http
	var id int
	if err := db.QueryRow("SELECT id FROM provider_definitions WHERE provider_type='mailbox' AND provider_key='generic_http'").Scan(&id); err == nil {
		var sid int
		if err := db.QueryRow("SELECT id FROM provider_settings WHERE provider_type='mailbox' AND provider_key='generic_http'").Scan(&sid); err == nil {
			var cfg, auth string
			_ = db.QueryRow("SELECT config_json, auth_json FROM provider_settings WHERE id=?", sid).Scan(&cfg, &auth)
			if len(core.ParseJSONObject(cfg)) == 0 && len(core.ParseJSONObject(auth)) == 0 {
				_, _ = db.Exec("DELETE FROM provider_settings WHERE id=?", sid)
				_, _ = db.Exec("DELETE FROM provider_definitions WHERE id=?", id)
			}
		} else {
			_, _ = db.Exec("DELETE FROM provider_definitions WHERE id=?", id)
		}
	}
}

// ListDefinitions returns provider definitions filtered for supported keys.
func ListDefinitions(providerType string, enabledOnly bool) ([]*Definition, error) {
	q := "SELECT " + definitionColumns + " FROM provider_definitions WHERE provider_type=?"
	if enabledOnly {
		q += " AND enabled=1"
	}
	q += " ORDER BY id"
	rows, err := core.DB().Query(q, providerType)
	if err != nil {
		return nil, err
	}
	items, err := scanDefinition(rows)
	if err != nil {
		return nil, err
	}
	out := make([]*Definition, 0, len(items))
	for _, item := range items {
		if providerType == "mailbox" && !contains(SupportedMailboxProviderKeys, item.ProviderKey) {
			continue
		}
		if providerType == "sms" && !contains(SupportedSMSProviderKeys, item.ProviderKey) {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

// GetDefinition fetches one definition by type+key.
func GetDefinition(providerType, providerKey string) (*Definition, error) {
	rows, err := core.DB().Query("SELECT "+definitionColumns+" FROM provider_definitions WHERE provider_type=? AND provider_key=? LIMIT 1", providerType, providerKey)
	if err != nil {
		return nil, err
	}
	items, err := scanDefinition(rows)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return items[0], nil
}

// GetDefinitionByID fetches a definition by id.
func GetDefinitionByID(id int) (*Definition, error) {
	rows, err := core.DB().Query("SELECT "+definitionColumns+" FROM provider_definitions WHERE id=?", id)
	if err != nil {
		return nil, err
	}
	items, err := scanDefinition(rows)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return items[0], nil
}

// ListDriverTemplates de-duplicates definitions by driver_type.
func ListDriverTemplates(providerType string) []map[string]any {
	rows, err := core.DB().Query("SELECT "+definitionColumns+" FROM provider_definitions WHERE provider_type=? ORDER BY is_builtin DESC, id", providerType)
	if err != nil {
		return []map[string]any{}
	}
	defs, err := scanDefinition(rows)
	if err != nil {
		return []map[string]any{}
	}
	seen := map[string]bool{}
	out := []map[string]any{}
	for _, d := range defs {
		if providerType == "mailbox" && !contains(SupportedMailboxProviderKeys, d.ProviderKey) {
			continue
		}
		if providerType == "sms" && !contains(SupportedSMSProviderKeys, d.ProviderKey) {
			continue
		}
		dt := d.DriverType
		if dt == "" || seen[dt] {
			continue
		}
		seen[dt] = true
		out = append(out, map[string]any{
			"provider_type": d.ProviderType, "provider_key": d.ProviderKey, "driver_type": dt,
			"label": d.Label, "description": d.Description, "default_auth_mode": d.DefaultAuthMode,
			"auth_modes": d.GetAuthModes(), "fields": d.GetFields(),
		})
	}
	return out
}

// SerializeDefinition mirrors ProviderDefinitionsService._serialize.
func SerializeDefinition(d *Definition) map[string]any {
	return map[string]any{
		"id": d.ID, "provider_type": d.ProviderType, "provider_key": d.ProviderKey, "value": d.ProviderKey,
		"label": d.Label, "description": d.Description, "driver_type": d.DriverType,
		"default_auth_mode": d.DefaultAuthMode, "auth_modes": d.GetAuthModes(), "fields": d.GetFields(),
		"enabled": d.Enabled, "is_builtin": d.IsBuiltin, "category": d.Category, "metadata": d.Metadata,
	}
}

// DeleteDefinition removes a definition if no settings reference it.
func DeleteDefinition(id int) (bool, error) {
	db := core.DB()
	def, err := GetDefinitionByID(id)
	if err != nil {
		return false, err
	}
	if def == nil {
		return false, nil
	}
	var count int
	_ = db.QueryRow("SELECT COUNT(*) FROM provider_settings WHERE provider_type=? AND provider_key=?", def.ProviderType, def.ProviderKey).Scan(&count)
	if count > 0 {
		return false, core.Err(400, "请先删除对应 provider 配置，再删除 definition")
	}
	res, err := db.Exec("DELETE FROM provider_definitions WHERE id=?", id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SaveDefinition creates or updates a provider definition.
func SaveDefinition(def *Definition) (*Definition, error) {
	db := core.DB()
	now := core.NowDB()
	if def.ID > 0 {
		existing, err := GetDefinitionByID(def.ID)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			return nil, core.Err(400, "provider definition 不存在")
		}
		_, err = db.Exec(`UPDATE provider_definitions SET provider_type=?, provider_key=?, label=?, description=?, driver_type=?, default_auth_mode=?, enabled=?, metadata_json=?, updated_at=? WHERE id=?`,
			def.ProviderType, def.ProviderKey, def.Label, def.Description, def.DriverType, def.DefaultAuthMode, boolInt(def.Enabled), core.DumpJSON(def.Metadata), now, def.ID)
		if err != nil {
			return nil, err
		}
		return GetDefinitionByID(def.ID)
	}
	existing, _ := GetDefinition(def.ProviderType, def.ProviderKey)
	if existing != nil {
		def.ID = existing.ID
		return SaveDefinition(def)
	}
	res, err := db.Exec(`INSERT INTO provider_definitions(provider_type, provider_key, label, description, driver_type, default_auth_mode, enabled, is_builtin, category, auth_modes_json, fields_json, metadata_json, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		def.ProviderType, def.ProviderKey, def.Label, def.Description, def.DriverType, def.DefaultAuthMode, boolInt(def.Enabled), boolInt(def.IsBuiltin), def.Category,
		core.DumpJSONList(def.AuthModes), core.DumpJSONList(def.Fields), core.DumpJSON(def.Metadata), now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return GetDefinitionByID(int(id))
}

// ---------- provider settings ----------

// Setting mirrors ProviderSettingModel.
type Setting struct {
	ID           int
	ProviderType string
	ProviderKey  string
	DisplayName  string
	AuthMode     string
	Enabled      bool
	IsDefault    bool
	Config       map[string]any
	Auth         map[string]any
	Metadata     map[string]any
	CreatedAt    string
	UpdatedAt    string
}

const settingColumns = "id, provider_type, provider_key, display_name, auth_mode, enabled, is_default, config_json, auth_json, metadata_json, created_at, updated_at"

func scanSettings(rows *sql.Rows) ([]*Setting, error) {
	defer rows.Close()
	out := []*Setting{}
	for rows.Next() {
		var s Setting
		var enabled, isDefault int
		var cfg, auth, meta, created, updated string
		if err := rows.Scan(&s.ID, &s.ProviderType, &s.ProviderKey, &s.DisplayName, &s.AuthMode, &enabled, &isDefault, &cfg, &auth, &meta, &created, &updated); err != nil {
			return nil, err
		}
		s.Enabled = enabled != 0
		s.IsDefault = isDefault != 0
		s.Config = core.ParseJSONObject(cfg)
		s.Auth = core.ParseJSONObject(auth)
		s.Metadata = core.ParseJSONObject(meta)
		s.CreatedAt = created
		s.UpdatedAt = updated
		out = append(out, &s)
	}
	return out, rows.Err()
}

// ListSettings lists settings by provider type (filtering supported keys and sorting by id).
func ListSettings(providerType string) []*Setting {
	rows, err := core.DB().Query("SELECT "+settingColumns+" FROM provider_settings WHERE provider_type=? ORDER BY id", providerType)
	if err != nil {
		return []*Setting{}
	}
	items, err := scanSettings(rows)
	if err != nil {
		return []*Setting{}
	}
	out := make([]*Setting, 0, len(items))
	for _, item := range items {
		if providerType == "mailbox" && !contains(SupportedMailboxProviderKeys, item.ProviderKey) {
			continue
		}
		if providerType == "sms" && !contains(SupportedSMSProviderKeys, item.ProviderKey) {
			continue
		}
		out = append(out, item)
	}
	return out
}

// GetSettingByID fetches a setting by id.
func GetSettingByID(id int) *Setting {
	rows, err := core.DB().Query("SELECT "+settingColumns+" FROM provider_settings WHERE id=?", id)
	if err != nil {
		return nil
	}
	items, err := scanSettings(rows)
	if err != nil || len(items) == 0 {
		return nil
	}
	return items[0]
}

// GetSettingByKey fetches a setting by type+key.
func GetSettingByKey(providerType, providerKey string) *Setting {
	rows, err := core.DB().Query("SELECT "+settingColumns+" FROM provider_settings WHERE provider_type=? AND provider_key=? LIMIT 1", providerType, providerKey)
	if err != nil {
		return nil
	}
	items, err := scanSettings(rows)
	if err != nil || len(items) == 0 {
		return nil
	}
	return items[0]
}

// ResolveRuntimeSettings merges definition defaults, stored config/auth and overrides.
func ResolveRuntimeSettings(providerType, providerKey string, overrides map[string]any) map[string]any {
	payload := map[string]any{}
	if def, _ := GetDefinition(providerType, providerKey); def != nil {
		for _, field := range def.Fields {
			key := strings.TrimSpace(core.Str(field["key"]))
			if key == "" {
				continue
			}
			if dv, ok := field["default_value"]; ok && dv != nil && core.Str(dv) != "" {
				payload[key] = dv
			}
		}
	}
	if item := GetSettingByKey(providerType, providerKey); item != nil {
		for k, v := range item.Config {
			payload[k] = v
		}
		for k, v := range item.Auth {
			payload[k] = v
		}
	}
	for k, v := range overrides {
		payload[k] = v
	}
	return payload
}

// ListEnabledSettings returns enabled settings of a type sorted default-first then id.
func ListEnabledSettings(providerType string) []*Setting {
	items := ListSettings(providerType)
	out := make([]*Setting, 0, len(items))
	for _, item := range items {
		if item.Enabled {
			out = append(out, item)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// DefaultProviderKey returns the first enabled (default-preferred) provider key.
func DefaultProviderKey(providerType string, enabledOnly bool) string {
	var items []*Setting
	if enabledOnly {
		items = ListEnabledSettings(providerType)
	} else {
		items = ListSettings(providerType)
	}
	if len(items) == 0 {
		return ""
	}
	return items[0].ProviderKey
}

func normalizeDefault(providerType string, preferredID int) {
	db := core.DB()
	items := ListSettings(providerType)
	// Python normalizes all settings of the type (including unsupported ones); mirror with raw query.
	rows, err := db.Query("SELECT id, enabled, is_default FROM provider_settings WHERE provider_type=? ORDER BY id", providerType)
	if err != nil {
		return
	}
	type info struct {
		id                 int
		enabled, isDefault bool
	}
	var all []info
	for rows.Next() {
		var id, en, de int
		if rows.Scan(&id, &en, &de) == nil {
			all = append(all, info{id, en != 0, de != 0})
		}
	}
	rows.Close()
	_ = items
	chosen := -1
	if preferredID > 0 {
		for _, it := range all {
			if it.id == preferredID && it.enabled {
				chosen = preferredID
				break
			}
		}
	}
	if chosen < 0 {
		for _, it := range all {
			if it.enabled && it.isDefault {
				chosen = it.id
				break
			}
		}
	}
	if chosen < 0 {
		for _, it := range all {
			if it.enabled {
				chosen = it.id
				break
			}
		}
	}
	now := core.NowDB()
	for _, it := range all {
		should := it.id == chosen
		if it.isDefault != should {
			_, _ = db.Exec("UPDATE provider_settings SET is_default=?, updated_at=? WHERE id=?", boolInt(should), now, it.id)
		}
	}
}

// DeleteSetting removes a setting and re-normalizes defaults.
func DeleteSetting(id int) bool {
	item := GetSettingByID(id)
	if item == nil {
		return false
	}
	_, err := core.DB().Exec("DELETE FROM provider_settings WHERE id=?", id)
	if err != nil {
		return false
	}
	normalizeDefault(item.ProviderType, 0)
	return true
}

// SaveSetting creates or updates a provider setting.
func SaveSetting(settingID int, providerType, providerKey, displayName, authMode string, enabled, isDefault bool, config, auth, metadata map[string]any) (*Setting, error) {
	def, _ := GetDefinition(providerType, providerKey)
	if def == nil {
		return nil, core.Err(400, fmt.Sprintf("未知 provider: %s/%s", providerType, providerKey))
	}
	db := core.DB()
	now := core.NowDB()
	var item *Setting
	if settingID > 0 {
		item = GetSettingByID(settingID)
		if item == nil {
			return nil, core.Err(400, "provider setting 不存在")
		}
	} else {
		item = GetSettingByKey(providerType, providerKey)
	}
	if displayName == "" {
		displayName = core.FirstNonEmpty(def.Label, providerKey)
	}
	if authMode == "" {
		authMode = def.DefaultAuthMode
	}
	if config == nil {
		config = map[string]any{}
	}
	if auth == nil {
		auth = map[string]any{}
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	if item == nil {
		res, err := db.Exec(`INSERT INTO provider_settings(provider_type, provider_key, display_name, auth_mode, enabled, is_default, config_json, auth_json, metadata_json, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			providerType, providerKey, displayName, authMode, boolInt(enabled), boolInt(isDefault && enabled),
			core.DumpJSON(config), core.DumpJSON(auth), core.DumpJSON(metadata), now, now)
		if err != nil {
			return nil, err
		}
		id, _ := res.LastInsertId()
		item = GetSettingByID(int(id))
	} else {
		_, err := db.Exec(`UPDATE provider_settings SET display_name=?, auth_mode=?, enabled=?, is_default=?, config_json=?, auth_json=?, metadata_json=?, updated_at=? WHERE id=?`,
			displayName, authMode, boolInt(enabled), boolInt(isDefault && enabled), core.DumpJSON(config), core.DumpJSON(auth), core.DumpJSON(metadata), now, item.ID)
		if err != nil {
			return nil, err
		}
		item = GetSettingByID(item.ID)
	}
	preferred := 0
	if item.IsDefault {
		preferred = item.ID
	}
	normalizeDefault(providerType, preferred)
	return GetSettingByID(item.ID), nil
}

// PreviewSecret mirrors ProviderSettingsService._preview_secret.
func PreviewSecret(value any) string {
	text := core.Str(value)
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= 10 {
		return text
	}
	return string(runes[:6]) + "..." + string(runes[len(runes)-4:])
}

// SerializeSetting mirrors ProviderSettingsService._serialize.
func SerializeSetting(item *Setting) map[string]any {
	def, _ := GetDefinition(item.ProviderType, item.ProviderKey)
	authModes := []map[string]any{}
	fields := []map[string]any{}
	catalogLabel := item.ProviderKey
	description := ""
	driverType := ""
	if def != nil {
		authModes = def.GetAuthModes()
		fields = def.GetFields()
		catalogLabel = def.Label
		description = def.Description
		driverType = def.DriverType
	}
	preview := map[string]any{}
	for k, v := range item.Auth {
		preview[k] = PreviewSecret(v)
	}
	isBuiltin := false
	category := ""
	if def != nil {
		isBuiltin = def.IsBuiltin
		category = def.Category
	}
	cfg := item.Config
	if cfg == nil {
		cfg = map[string]any{}
	}
	auth := item.Auth
	if auth == nil {
		auth = map[string]any{}
	}
	meta := item.Metadata
	if meta == nil {
		meta = map[string]any{}
	}
	return map[string]any{
		"id": item.ID, "provider_type": item.ProviderType, "provider_key": item.ProviderKey,
		"display_name": item.DisplayName, "catalog_label": catalogLabel, "description": description,
		"driver_type": driverType, "auth_mode": item.AuthMode, "auth_modes": authModes,
		"enabled": item.Enabled, "is_default": item.IsDefault, "is_builtin": isBuiltin,
		"category": category, "fields": fields, "config": cfg, "auth": auth,
		"auth_preview": preview, "metadata": meta,
	}
}

// ListSettingsSerialized returns API-ready settings for a type.
func ListSettingsSerialized(providerType string) []map[string]any {
	items := ListSettings(providerType)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, SerializeSetting(item))
	}
	return out
}

// ValidJSON checks JSON encoding quickly.
func ValidJSON(raw string) bool {
	var v any
	return json.Unmarshal([]byte(raw), &v) == nil
}
