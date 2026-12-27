package providers

import (
	"fmt"
	"strings"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/kaikaimail"
)

// ValidateKaikaiMailOptions mirrors core.kaikaimail.connection_options.
func ValidateKaikaiMailOptions(config, auth map[string]any) error {
	merged := map[string]any{}
	for k, v := range config {
		merged[k] = v
	}
	for k, v := range auth {
		merged[k] = v
	}
	_, _, _, _, err := kaikaimail.ConnectionOptions(merged)
	return err
}

// TestKaikaiMailConfig mirrors api/provider_settings.py _test_kaikaimai.
func TestKaikaiMailConfig(extra map[string]any) map[string]any {
	resp, err := kaikaimail.Request(extra, "GET", "/balance", kaikaimail.RequestOptions{})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	balance, err := kaikaimail.ReadJSON(resp, "balance")
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	points, ok := balance["available_points"]
	if !ok || points == nil {
		return map[string]any{"ok": false, "error": "KaikaiMail 未返回可用积分"}
	}
	num, isNum := points.(float64)
	if !isNum {
		if n, ok2 := points.(int); ok2 {
			num = float64(n)
		} else {
			return map[string]any{"ok": false, "error": "KaikaiMail 未返回可用积分"}
		}
	}
	info := strings.TrimSpace(resp.Info)
	return map[string]any{"ok": true, "message": fmt.Sprintf("连接成功，可用积分 %g（%s）", num, info)}
}

var _ = core.NowISO
