package platforms

import "fuckgpt-go/internal/core"

// Descriptor mirrors domain.platforms.PlatformDescriptor.
type Descriptor struct {
	Name                    string   `json:"name"`
	DisplayName             string   `json:"display_name"`
	Version                 string   `json:"version"`
	SupportedExecutors      []string `json:"supported_executors"`
	SupportedIdentityModes  []string `json:"supported_identity_modes"`
	SupportedOAuthProviders []string `json:"supported_oauth_providers"`
	Capabilities            []string `json:"capabilities"`
}

var registry = []*Descriptor{
	{
		Name: "chatgpt", DisplayName: "ChatGPT", Version: "1.0.0",
		SupportedExecutors:      []string{"protocol", "browser_protocol", "browser"},
		SupportedIdentityModes:  []string{"mailbox"},
		SupportedOAuthProviders: []string{},
		Capabilities:            []string{"query_state", "switch_desktop", "relogin", "codex_oauth_authorize", "upload_cpa", "upload_tm"},
	},
	{
		Name: "cursor", DisplayName: "Cursor", Version: "1.0.0",
		SupportedExecutors:      []string{"protocol", "headless", "headed"},
		SupportedIdentityModes:  []string{"mailbox"},
		SupportedOAuthProviders: []string{},
		Capabilities:            []string{"switch_desktop", "query_state", "generate_link"},
	},
	{
		Name: "kiro", DisplayName: "Kiro", Version: "1.0.0",
		SupportedExecutors:      []string{"protocol", "headless", "headed"},
		SupportedIdentityModes:  []string{"mailbox"},
		SupportedOAuthProviders: []string{},
		Capabilities:            []string{"switch_desktop", "refresh_token", "query_state"},
	},
}

// ListPlatforms returns registered platform descriptors (mirrors core.registry.list_platforms).
func ListPlatforms() []*Descriptor {
	out := make([]*Descriptor, 0, len(registry))
	for _, item := range registry {
		cp := *item
		out = append(out, &cp)
	}
	return out
}

// GetPlatform returns a descriptor by name or nil.
func GetPlatform(name string) *Descriptor {
	for _, item := range registry {
		if item.Name == name {
			return item
		}
	}
	return nil
}

var executorLabels = map[string]string{
	"protocol":         "协议模式",
	"browser_protocol": "浏览器协议模式",
	"browser":          "浏览器模式",
	"headless":         "后台浏览器自动",
	"headed":           "可视浏览器自动",
}

var identityModeLabels = map[string]string{
	"mailbox": "系统邮箱",
}

func choiceOptions(values []string, labels map[string]string) []map[string]any {
	out := []map[string]any{}
	for _, v := range values {
		label := labels[v]
		if label == "" {
			label = v
		}
		out = append(out, map[string]any{"value": v, "label": label})
	}
	return out
}

// SerializePlatform mirrors PlatformsService.list_platforms item shape.
func SerializePlatform(item *Descriptor) map[string]any {
	return map[string]any{
		"name": item.Name, "display_name": item.DisplayName, "version": item.Version,
		"supported_executors":             item.SupportedExecutors,
		"supported_identity_modes":        item.SupportedIdentityModes,
		"supported_oauth_providers":       item.SupportedOAuthProviders,
		"supported_executor_options":      choiceOptions(item.SupportedExecutors, executorLabels),
		"supported_identity_mode_options": choiceOptions(item.SupportedIdentityModes, identityModeLabels),
	}
}

// CollectPlatformChoiceOptions mirrors application.platforms.collect_platform_choice_options.
func CollectPlatformChoiceOptions(items []*Descriptor) map[string][]map[string]any {
	var executors, identities []string
	seenE := map[string]bool{}
	seenI := map[string]bool{}
	for _, item := range items {
		for _, v := range item.SupportedExecutors {
			if v != "" && !seenE[v] {
				seenE[v] = true
				executors = append(executors, v)
			}
		}
		for _, v := range item.SupportedIdentityModes {
			if v != "" && !seenI[v] {
				seenI[v] = true
				identities = append(identities, v)
			}
		}
	}
	return map[string][]map[string]any{
		"executor_options":      choiceOptions(executors, executorLabels),
		"identity_mode_options": choiceOptions(identities, identityModeLabels),
	}
}

// GetDesktopState returns platform desktop state (implemented in desktop.go).
func GetDesktopState(platform string) map[string]any {
	if fn := desktopStateHandlers[platform]; fn != nil {
		return fn()
	}
	desc := GetPlatform(platform)
	name := platform
	display := platform
	if desc != nil {
		display = desc.DisplayName
	}
	return map[string]any{
		"available": false,
		"message":   display + " 暂未提供桌面应用状态探测",
		"platform":  name,
	}
}

var desktopStateHandlers = map[string]func() map[string]any{}

// RegisterDesktopState registers a platform's desktop state probe.
func RegisterDesktopState(platform string, fn func() map[string]any) {
	desktopStateHandlers[platform] = fn
}

// Health platform count helper.
func PlatformCount() int { return len(registry) }

var _ = core.NowISO
