package kakaopipe

import (
	"fuckgpt-go/internal/workflows"
)

func init() {
	registerKakaoWorkflowComponents()
}

// RegisterKakaoWorkflowComponents registers the Kakao step adapter and workflow template.
func RegisterKakaoWorkflowComponents() {
	registerKakaoWorkflowComponents()
}

func registerKakaoWorkflowComponents() {
	workflows.RegisterStepAdapter(NewKakaoUpgradeAdapter(nil))
	_ = workflows.RegisterWorkflowDefinition(kakaoWorkflowDefinition())
}

func kakaoWorkflowDefinition() map[string]any {
	return map[string]any{
		"key":         "register_kakao_codex_push",
		"version":     1,
		"name":        "注册 → Kakao 升级 → Codex 授权 → 推送",
		"description": "注册单个 ChatGPT 账号，完成 Kakao Plus 升级、Codex 授权后推送到指定目标。",
		"sample_input": map[string]any{
			"registration": map[string]any{
				"count":                1,
				"concurrency":          1,
				"executor_type":        "browser",
				"platform_proxy_mode":  "direct",
				"platform_proxy_value": "",
				"extra": map[string]any{
					"identity_provider": "mailbox",
					"browser_visible":   false,
				},
			},
			"kakao": map[string]any{
				"payment_method":      "kakao_pay",
				"supplier_setting_id": nil,
				"scanner_setting_id":  nil,
				"scanner_kind":        "",
				"auto_submit_scanner": true,
			},
			"codex": map[string]any{
				"oauth_mode":           "browser",
				"browser_mode":         "headless",
				"keep_browser_open":    "false",
				"platform_proxy_mode":  "direct",
				"platform_proxy_value": "",
			},
			"push": map[string]any{
				"target_key":     "nvtokens",
				"payload_format": "codex",
			},
		},
		"ui_schema": map[string]any{
			"sections": []any{
				map[string]any{
					"title": "注册",
					"fields": []any{
						map[string]any{"path": "registration.count", "label": "注册数量", "type": "number", "min": 1, "max": 200},
						map[string]any{"path": "registration.concurrency", "label": "注册并发", "type": "number", "min": 1, "max": 20},
						map[string]any{
							"path": "registration.executor_type", "label": "注册执行器", "type": "select",
							"options": []any{
								map[string]any{"label": "浏览器协议模式", "value": "browser_protocol"},
								map[string]any{"label": "浏览器模式", "value": "browser"},
							},
						},
						map[string]any{
							"path": "registration.extra.browser_visible", "label": "显示浏览器窗口", "type": "boolean",
							"helper": "适用于浏览器协议模式和浏览器模式；关闭时在后台运行。",
						},
						map[string]any{
							"path": "registration.platform_proxy_mode", "label": "注册代理模式", "type": "select",
							"options": []any{
								map[string]any{"label": "直连", "value": "direct"},
								map[string]any{"label": "手动代理", "value": "manual"},
								map[string]any{"label": "代理服务", "value": "proxy_service"},
							},
						},
						map[string]any{
							"path": "registration.platform_proxy_value", "label": "注册手动代理", "type": "text",
							"placeholder": "http://user:pass@host:port",
						},
					},
				},
				map[string]any{
					"title":       "Kakao",
					"description": "默认沿用 Kakao 流水线配置；这里只需设置本次任务需要覆盖的选项。",
					"fields": []any{
						map[string]any{
							"path": "kakao.payment_method", "label": "支付方式", "type": "select",
							"options": []any{
								map[string]any{"label": "Kakao Pay", "value": "kakao_pay"},
								map[string]any{"label": "Naver Pay", "value": "naver_pay"},
							},
						},
						map[string]any{
							"path": "kakao.scanner_kind", "label": "扫码供应商", "type": "select",
							"options": []any{
								map[string]any{"label": "使用 Kakao 全局默认", "value": ""},
								map[string]any{"label": "I7wap 扫码平台", "value": "scanner"},
								map[string]any{"label": "546789 扫码平台", "value": "scanner_546789"},
							},
						},
						map[string]any{
							"path": "kakao.auto_submit_scanner", "label": "自动上传扫码", "type": "boolean",
							"helper": "关闭后，长链生成时任务会暂停并等待人工处理。",
						},
						map[string]any{
							"path": "kakao.supplier_setting_id", "label": "提链供应商配置 ID", "type": "number", "min": 0,
							"advanced": true, "helper": "留空使用 Kakao 流水线中的全局提链供应商。",
						},
						map[string]any{
							"path": "kakao.scanner_setting_id", "label": "扫码供应商配置 ID", "type": "number", "min": 0,
							"advanced": true, "helper": "留空使用上方所选扫码供应商的全局配置。",
						},
					},
				},
				map[string]any{
					"title": "Codex",
					"fields": []any{
						map[string]any{
							"path": "codex.oauth_mode", "label": "授权模式", "type": "select",
							"options": []any{
								map[string]any{"label": "浏览器模式", "value": "browser"},
								map[string]any{"label": "浏览器协议模式（Fetch 优先）", "value": "browser_protocol"},
								map[string]any{"label": "协议模式（复用已有会话）", "value": "protocol"},
							},
							"helper": "协议模式不启动浏览器，需要账号已保存可复用 session/cookies。",
						},
						map[string]any{
							"path": "codex.browser_mode", "label": "浏览器模式", "type": "select",
							"options": []any{
								map[string]any{"label": "无头模式", "value": "headless"},
								map[string]any{"label": "可视模式", "value": "headed"},
							},
						},
						map[string]any{"path": "codex.keep_browser_open", "label": "保持浏览器打开", "type": "boolean"},
						map[string]any{
							"path": "codex.platform_proxy_mode", "label": "Codex 代理模式", "type": "select",
							"options": []any{
								map[string]any{"label": "直连", "value": "direct"},
								map[string]any{"label": "手动代理", "value": "manual"},
								map[string]any{"label": "代理服务", "value": "proxy_service"},
							},
						},
						map[string]any{
							"path": "codex.platform_proxy_value", "label": "Codex 手动代理", "type": "text",
							"placeholder": "http://user:pass@host:port",
						},
					},
				},
				map[string]any{
					"title": "推送",
					"fields": []any{
						map[string]any{"path": "push.target_key", "label": "推送目标", "type": "text", "placeholder": "nvtokens"},
						map[string]any{
							"path": "push.payload_format", "label": "推送格式", "type": "select",
							"options": []any{
								map[string]any{"label": "Codex", "value": "codex"},
								map[string]any{"label": "账号", "value": "account"},
							},
						},
					},
				},
			},
		},
		"steps": []any{
			map[string]any{
				"id": "register", "name": "注册账号", "uses": "account.register",
				"input":   map[string]any{"payload": map[string]any{"$path": "workflow.inputs.registration"}},
				"timeout": "30m", "max_attempts": 1,
			},
			map[string]any{
				"id": "kakao", "name": "Kakao 升级", "uses": "kakao.upgrade",
				"needs": []any{"register"},
				"input": map[string]any{
					"account_id":          map[string]any{"$path": "steps.register.output.account_id"},
					"payment_method":      map[string]any{"$path": "workflow.inputs.kakao.payment_method"},
					"supplier_setting_id": map[string]any{"$path": "workflow.inputs.kakao.supplier_setting_id"},
					"scanner_setting_id":  map[string]any{"$path": "workflow.inputs.kakao.scanner_setting_id"},
					"scanner_kind":        map[string]any{"$path": "workflow.inputs.kakao.scanner_kind"},
					"auto_submit_scanner": map[string]any{"$path": "workflow.inputs.kakao.auto_submit_scanner"},
				},
				"timeout": "90m", "max_attempts": 1,
			},
			map[string]any{
				"id": "codex", "name": "Codex 授权", "uses": "codex.authorize",
				"needs": []any{"kakao"},
				"input": map[string]any{
					"account_id": map[string]any{"$path": "steps.register.output.account_id"},
					"platform":   "chatgpt",
					"params":     map[string]any{"$path": "workflow.inputs.codex"},
				},
				"timeout": "20m", "max_attempts": 2, "retry_delay": "10s",
			},
			map[string]any{
				"id": "push", "name": "推送账号", "uses": "account.push",
				"needs": []any{"codex"},
				"if":    map[string]any{"path": "workflow.inputs.push.target_key", "op": "exists"},
				"input": map[string]any{
					"account_id":     map[string]any{"$path": "steps.register.output.account_id"},
					"platform":       "chatgpt",
					"target_key":     map[string]any{"$path": "workflow.inputs.push.target_key"},
					"payload_format": map[string]any{"$path": "workflow.inputs.push.payload_format"},
				},
				"timeout": "5m", "max_attempts": 3, "retry_delay": "30s",
			},
		},
	}
}
