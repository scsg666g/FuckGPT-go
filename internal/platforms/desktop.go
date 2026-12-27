package platforms

import (
	"bytes"
	"encoding/csv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func runCommandHidden(name string, args ...string) (bool, string) {
	cmd := exec.Command(name, args...)
	configureHiddenProcess(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case err := <-done:
		return err == nil, strings.TrimSpace(out.String())
	case <-time.After(5 * time.Second):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return false, ""
	}
}

func normalizeProcessPattern(value string) string {
	raw := strings.Trim(strings.TrimSpace(value), "\"'")
	if raw == "" {
		return ""
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	normalized = strings.TrimRight(normalized, "/")
	if strings.Contains(normalized, "/") {
		return strings.ToLower(normalized)
	}
	name := filepath.Base(normalized)
	if strings.HasSuffix(strings.ToLower(name), ".exe") {
		name = name[:len(name)-4]
	}
	return strings.ToLower(name)
}

func listProcessEntries() []string {
	if runtime.GOOS == "windows" {
		ok, output := runCommandHidden("tasklist", "/FO", "CSV", "/NH")
		if !ok {
			return nil
		}
		reader := csv.NewReader(strings.NewReader(output))
		rows, err := reader.ReadAll()
		if err != nil {
			return nil
		}
		out := []string{}
		for _, row := range rows {
			if len(row) > 0 && strings.TrimSpace(row[0]) != "" {
				out = append(out, strings.TrimSpace(row[0]))
			}
		}
		return out
	}
	ok, output := runCommandHidden("ps", "-ax", "-o", "comm=")
	if !ok {
		return nil
	}
	out := []string{}
	for _, line := range strings.Split(output, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func isProcessRunning(patterns []string) bool {
	normalized := []string{}
	for _, p := range patterns {
		if n := normalizeProcessPattern(p); n != "" {
			normalized = append(normalized, n)
		}
	}
	if len(normalized) == 0 {
		return false
	}
	for _, entry := range listProcessEntries() {
		ne := normalizeProcessPattern(entry)
		if ne == "" {
			continue
		}
		for _, pattern := range normalized {
			if strings.Contains(pattern, "/") {
				if ne == pattern {
					return true
				}
				continue
			}
			if ne == pattern ||
				strings.HasSuffix(ne, "/"+pattern) ||
				strings.HasSuffix(ne, "/"+pattern+".exe") ||
				strings.HasSuffix(ne, ".app/contents/macos/"+pattern) ||
				strings.HasSuffix(ne, ".app/contents/macos/"+pattern+".exe") {
				return true
			}
		}
	}
	return false
}

func existingPaths(paths []string) []string {
	out := []string{}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// whichLikePython mirrors shutil.which on Windows/Linux: an exact file match
// in a PATH directory wins before PATHEXT extensions are tried.
func whichLikePython(name string) (string, bool) {
	if strings.ContainsAny(name, `/\\`) {
		if info, err := os.Stat(name); err == nil && !info.IsDir() {
			return name, true
		}
		return "", false
	}
	pathEnv := os.Getenv("PATH")
	extensions := []string{""}
	if runtime.GOOS == "windows" {
		pathext := os.Getenv("PATHEXT")
		if pathext == "" {
			pathext = ".COM;.EXE;.BAT;.CMD"
		}
		for _, ext := range strings.Split(pathext, ";") {
			ext = strings.TrimSpace(ext)
			if ext != "" {
				extensions = append(extensions, ext, strings.ToLower(ext))
			}
		}
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		for _, ext := range extensions {
			candidate := filepath.Join(dir, name+ext)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, true
			}
		}
	}
	return "", false
}

func existingBinaries(names []string) []string {
	out := []string{}
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if resolved, ok := whichLikePython(name); ok {
			out = append(out, resolved)
		}
	}
	return out
}

// buildDesktopAppState mirrors core.desktop_apps.build_desktop_app_state.
func buildDesktopAppState(
	appID, appName string,
	processPatterns []string,
	installPaths []string,
	binaryNames []string,
	configPaths []string,
	currentAccountPresent bool,
	extra map[string]any,
) map[string]any {
	installCandidates := existingPaths(installPaths)
	binaryCandidates := existingBinaries(binaryNames)
	configCandidates := existingPaths(configPaths)
	running := isProcessRunning(processPatterns)
	installed := len(installCandidates) > 0 || len(binaryCandidates) > 0 || len(configCandidates) > 0
	configured := len(configCandidates) > 0 || currentAccountPresent

	state := map[string]any{
		"app_id":                  appID,
		"app_name":                appName,
		"running":                 running,
		"installed":               installed,
		"configured":              configured,
		"ready":                   installed && configured,
		"current_account_present": currentAccountPresent,
		"install_paths":           installCandidates,
		"binaries":                binaryCandidates,
		"config_paths":            configCandidates,
		"status_label":            map[bool]string{true: "已打开", false: "未打开"}[running],
	}
	if installed && configured {
		state["ready_label"] = "已就绪"
	} else if installed {
		state["ready_label"] = "未配置"
	} else {
		state["ready_label"] = "未安装"
	}
	for k, v := range extra {
		state[k] = v
	}
	return state
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return envOr("USERPROFILE", envOr("HOME", ""))
}

func appDataDir() string {
	if v := strings.TrimSpace(os.Getenv("APPDATA")); v != "" {
		return v
	}
	return filepath.Join(homeDir(), "AppData", "Roaming")
}

func localAppDataDir() string {
	if v := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); v != "" {
		return v
	}
	return filepath.Join(homeDir(), "AppData", "Local")
}

func xdgConfigHome() string {
	if v := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".config")
}

func init() {
	RegisterDesktopState("chatgpt", getCodexDesktopState)
	RegisterDesktopState("cursor", getCursorDesktopState)
	RegisterDesktopState("kiro", getKiroDesktopState)
}
