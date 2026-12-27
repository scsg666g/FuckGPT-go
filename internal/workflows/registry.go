package workflows

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

var (
	registryMu  sync.RWMutex
	adaptersReg = map[string]StepAdapter{}
	defsReg     = map[string]map[string]any{}
)

func definitionRegKey(key string, version int) string {
	return fmt.Sprintf("%s\x00%d", key, version)
}

// RegisterStepAdapter registers a step adapter by its key (mirrors register_step_adapter).
func RegisterStepAdapter(adapter StepAdapter) {
	if adapter == nil {
		panic("工作流 adapter key 不能为空")
	}
	key := strings.TrimSpace(adapter.Key())
	if key == "" {
		panic("工作流 adapter key 不能为空")
	}
	registryMu.Lock()
	adaptersReg[key] = adapter
	registryMu.Unlock()
}

// GetStepAdapter returns the registered adapter for key.
func GetStepAdapter(key string) (StepAdapter, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	adapter, ok := adaptersReg[key]
	if !ok || adapter == nil {
		return nil, false
	}
	return adapter, true
}

// ListStepAdapters returns sorted adapter keys.
func ListStepAdapters() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	keys := make([]string, 0, len(adaptersReg))
	for key := range adaptersReg {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// RegisterWorkflowDefinition registers a builtin/programmatic workflow definition.
func RegisterWorkflowDefinition(definition map[string]any) error {
	if definition == nil {
		definition = map[string]any{}
	}
	key := strings.TrimSpace(coreStr(definition["key"]))
	if key == "" {
		return errors.New("工作流定义 key 不能为空")
	}
	version := 1
	if pyTruthy(definition["version"]) {
		v, err := intStrict(definition["version"])
		if err != nil {
			return err
		}
		version = maxInt(v, 1)
	}
	copied := deepCopyMap(definition)
	copied["key"] = key
	copied["version"] = version
	registryMu.Lock()
	defsReg[definitionRegKey(key, version)] = copied
	registryMu.Unlock()
	return nil
}

// RegisteredWorkflowDefinitions returns registered definitions sorted by key, version.
func RegisteredWorkflowDefinitions() []map[string]any {
	registryMu.RLock()
	type entry struct {
		key     string
		version int
		def     map[string]any
	}
	entries := make([]entry, 0, len(defsReg))
	for _, def := range defsReg {
		entries = append(entries, entry{
			key:     coreStr(def["key"]),
			version: jsonInt(def["version"]),
			def:     def,
		})
	}
	registryMu.RUnlock()
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].key != entries[j].key {
			return entries[i].key < entries[j].key
		}
		return entries[i].version < entries[j].version
	})
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, deepCopyMap(e.def))
	}
	return out
}

func coreStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
