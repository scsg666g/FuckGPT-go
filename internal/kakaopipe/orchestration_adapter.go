package kakaopipe

import (
	"fmt"
	"strings"
	"time"

	"fuckgpt-go/internal/workflows"
)

var adapterWaitingStates = map[string]bool{
	"supplier_submitting": true, "supplier_processing": true,
	"scanner_submitting": true, "scanner_processing": true, "scanner_accepted_untracked": true,
	"scanner_succeeded": true, "plus_checking": true, "plus_pending": true,
}

var adapterManualAttentionStates = map[string]bool{
	"supplier_submit_unconfirmed": true, "supplier_poll_failed": true,
	"scanner_poll_failed": true, "scanner_submit_unconfirmed": true,
	"scanner_recovery_unconfirmed": true, "plus_unconfirmed": true, "plus_check_failed": true,
}

var adapterFailedStates = map[string]bool{
	"supplier_failed": true, "scanner_failed": true,
}

var adapterNonRestartableSupplierErrorCodes = map[string]bool{
	"approve_blocked": true, "invalid_payment_url": true, "zero_amount_not_verified": true,
}

func intOrZero(value any) int { return pyInt(value) }

func boolInput(value any, defaultVal bool) bool {
	if value == nil {
		return defaultVal
	}
	if s, ok := value.(string); ok && strings.TrimSpace(s) == "" {
		return defaultVal
	}
	if b, ok := value.(bool); ok {
		return b
	}
	lower := strings.ToLower(strings.TrimSpace(coreStr(value)))
	switch lower {
	case "0", "false", "no", "off", "disabled":
		return false
	}
	return true
}

func secondsUntil(value any, fallback int) int {
	when, ok := parseDateTime(value)
	if !ok {
		return fallback
	}
	seconds := int(time.Until(when).Seconds())
	if seconds < 1 {
		seconds = 1
	}
	if seconds > 120 {
		seconds = 120
	}
	return seconds
}

// KakaoUpgradeAdapter exposes the Kakao pipeline as one orchestration step.
type KakaoUpgradeAdapter struct {
	Service *Service
}

// NewKakaoUpgradeAdapter constructs the adapter for a service.
func NewKakaoUpgradeAdapter(service *Service) *KakaoUpgradeAdapter {
	if service == nil {
		service = NewService()
	}
	return &KakaoUpgradeAdapter{Service: service}
}

func (a *KakaoUpgradeAdapter) svc() *Service {
	if a.Service == nil {
		a.Service = NewService()
	}
	return a.Service
}

// Key mirrors KakaoUpgradeAdapter.key.
func (a *KakaoUpgradeAdapter) Key() string { return "kakao.upgrade" }

func (a *KakaoUpgradeAdapter) getPipeline(accountID int) map[string]any {
	pipeline, err := a.svc().GetAccountPipeline(accountID)
	if err != nil {
		return nil
	}
	return pipeline
}

func pipelineIsComplete(pipeline map[string]any) bool {
	return text(pipeline["state"]) == "completed" ||
		text(pipeline["final_result"]) == "plus" ||
		text(pipeline["plus_status"]) == "plus"
}

// Start mirrors KakaoUpgradeAdapter.start.
func (a *KakaoUpgradeAdapter) Start(inputs map[string]any, idempotencyKey string, attempt int) workflows.StepTransition {
	if inputs == nil {
		inputs = map[string]any{}
	}
	accountID := intOrZero(inputs["account_id"])
	if accountID <= 0 {
		return workflows.Failed("Kakao 升级步骤缺少 account_id", workflows.TransitionOptions{Code: "kakao_account_missing"})
	}
	existing := a.getPipeline(accountID)
	if existing != nil {
		if existing["archived_at"] != nil {
			return a.mapPipeline(existing)
		}
		if !pipelineIsComplete(existing) {
			if updated, err := a.svc().SetCodexPostActionsEnabled(accountID, false); err == nil && updated != nil {
				existing = updated
			}
		}
		return a.advanceOrMap(existing, inputs, attempt)
	}
	if a.svc().accountIsPlus(accountID) {
		return workflows.Skipped(map[string]any{"account_id": accountID, "already_plus": true}, "账号当前已是 Plus，Kakao 升级已跳过")
	}
	paymentMethod := text(inputs["payment_method"])
	if paymentMethod == "" {
		paymentMethod = "kakao_pay"
	}
	pipeline, err := a.svc().StartExtraction(accountID, optionalInt(inputs["supplier_setting_id"]), paymentMethod, false)
	if err != nil {
		if latest := a.getPipeline(accountID); latest != nil {
			return a.mapPipeline(latest)
		}
		return workflows.Failed(err.Error(), workflows.TransitionOptions{Code: "kakao_start_failed"})
	}
	return a.advanceOrMap(pipeline, inputs, attempt)
}

// Resume mirrors KakaoUpgradeAdapter.resume.
func (a *KakaoUpgradeAdapter) Resume(inputs map[string]any, externalRef string, attempt int) workflows.StepTransition {
	if inputs == nil {
		inputs = map[string]any{}
	}
	accountID := intOrZero(inputs["account_id"])
	if accountID <= 0 {
		accountID = accountIDFromRef(externalRef)
	}
	if accountID <= 0 {
		return workflows.Failed("Kakao 升级步骤缺少 account_id", workflows.TransitionOptions{Code: "kakao_account_missing"})
	}
	existing := a.getPipeline(accountID)
	if existing != nil && existing["archived_at"] != nil {
		return a.mapPipeline(existing)
	}
	if existing != nil && !pipelineIsComplete(existing) {
		_, _ = a.svc().SetCodexPostActionsEnabled(accountID, false)
	}
	pipeline, err := a.svc().AdvanceBackground(accountID)
	if err != nil {
		if latest := a.getPipeline(accountID); latest != nil {
			pipeline = latest
		} else {
			return workflows.Failed(err.Error(), workflows.TransitionOptions{Code: "kakao_resume_failed"})
		}
	}
	return a.advanceOrMap(pipeline, inputs, attempt)
}

// Cancel is a no-op: cancellation must not reset supplier/scanner state.
func (a *KakaoUpgradeAdapter) Cancel(inputs map[string]any, externalRef string) {}

func (a *KakaoUpgradeAdapter) advanceOrMap(pipeline map[string]any, inputs map[string]any, attempt int) workflows.StepTransition {
	if pipeline == nil {
		return workflows.Failed("Kakao 流水线状态缺失", workflows.TransitionOptions{Code: "kakao_state_missing"})
	}
	if pipeline["archived_at"] != nil {
		return a.mapPipeline(pipeline)
	}
	state := text(pipeline["state"])
	accountID := intOrZero(pipeline["account_id"])
	if accountID <= 0 {
		accountID = intOrZero(inputs["account_id"])
	}
	paymentMethod := text(inputs["payment_method"])
	if paymentMethod == "" {
		paymentMethod = "kakao_pay"
	}
	if attempt > 1 && state == "supplier_failed" && !supplierFailureIsFinal(pipeline) {
		restarted, err := a.svc().StartExtraction(accountID, optionalInt(inputs["supplier_setting_id"]), paymentMethod, false)
		if err != nil {
			if latest := a.getPipeline(accountID); latest != nil {
				return a.mapPipeline(latest)
			}
			return workflows.Failed(err.Error(), workflows.TransitionOptions{Code: "kakao_start_failed"})
		}
		return a.mapPipeline(restarted)
	}
	if state == "link_ready" {
		if boolInput(inputs["auto_submit_scanner"], true) {
			submitted, err := a.svc().SubmitScanner(accountID, optionalInt(inputs["scanner_setting_id"]), text(inputs["scanner_kind"]))
			if err != nil {
				if latest := a.getPipeline(accountID); latest != nil {
					return a.mapPipeline(latest)
				}
				return workflows.Failed(err.Error(), workflows.TransitionOptions{Code: "kakao_scanner_submit_failed"})
			}
			return a.mapPipeline(submitted)
		}
		return workflows.NeedsAttention("Kakao 长链已就绪，请确认后上传扫码，或开启自动上传扫码后重试", workflows.TransitionOptions{Code: "kakao_scanner_upload_required"})
	}
	if attempt > 1 && state == "scanner_failed" && text(pipeline["payment_url"]) != "" {
		if boolInput(inputs["auto_submit_scanner"], true) {
			submitted, err := a.svc().SubmitScanner(accountID, optionalInt(inputs["scanner_setting_id"]), text(inputs["scanner_kind"]))
			if err != nil {
				if latest := a.getPipeline(accountID); latest != nil {
					return a.mapPipeline(latest)
				}
				return workflows.Failed(err.Error(), workflows.TransitionOptions{Code: "kakao_scanner_submit_failed"})
			}
			return a.mapPipeline(submitted)
		}
	}
	if attempt > 1 {
		switch state {
		case "scanner_succeeded", "plus_check_failed", "plus_unconfirmed", "scanner_recovery_unconfirmed", "scanner_submit_unconfirmed":
			disabled := false
			checked, err := a.svc().CheckPlus(accountID, true, &disabled)
			if err != nil {
				if latest := a.getPipeline(accountID); latest != nil {
					checked = latest
				}
			}
			if checked != nil {
				return a.mapPipeline(checked)
			}
		}
	}
	return a.mapPipeline(pipeline)
}

func (a *KakaoUpgradeAdapter) mapPipeline(pipeline map[string]any) workflows.StepTransition {
	state := text(pipeline["state"])
	accountID := intOrZero(pipeline["account_id"])
	output := adapterOutput(pipeline)
	if pipeline["archived_at"] != nil {
		disposition := text(pipeline["archive_disposition"])
		if disposition == "completed" {
			return workflows.Succeeded(output, "Kakao 流水线已完成并归档")
		}
		return workflows.NeedsAttention("Kakao 流水线已放弃并归档，工作流不会继续推进", workflows.TransitionOptions{
			Code:   "kakao_pipeline_archived",
			Output: output,
		})
	}
	if state == "completed" || text(pipeline["final_result"]) == "plus" || text(pipeline["plus_status"]) == "plus" {
		return workflows.Succeeded(output, "Kakao 已确认升级为 Plus")
	}
	if adapterWaitingStates[state] {
		return workflows.Waiting(adapterExternalRef(accountID), adapterNextWaitSeconds(pipeline), output, adapterWaitingMessage(pipeline))
	}
	if adapterManualAttentionStates[state] || adapterFailedStates[state] {
		message := text(pipeline["last_error_message"])
		if message == "" {
			message = adapterAttentionMessage(state)
		}
		code := text(pipeline["last_error_code"])
		if code == "" {
			code = "kakao_" + state
		}
		return workflows.NeedsAttention(message, workflows.TransitionOptions{Code: code, Output: output})
	}
	if state == "idle" {
		return workflows.NeedsAttention("Kakao 流水线尚未启动", workflows.TransitionOptions{Code: "kakao_pipeline_idle", Output: output})
	}
	stateLabel := state
	if stateLabel == "" {
		stateLabel = "unknown"
	}
	return workflows.NeedsAttention(fmt.Sprintf("Kakao 流水线状态未识别: %s", stateLabel), workflows.TransitionOptions{
		Code:   "kakao_state_unknown",
		Output: output,
	})
}

func supplierFailureIsFinal(pipeline map[string]any) bool {
	code := strings.ToLower(strings.ReplaceAll(text(pipeline["last_error_code"]), "-", "_"))
	message := strings.ToLower(text(pipeline["last_error_message"]))
	if adapterNonRestartableSupplierErrorCodes[code] {
		return true
	}
	if strings.Contains(code, "approve") || strings.Contains(message, "approve") {
		return strings.Contains(code, "blocked") || strings.Contains(message, "blocked") ||
			strings.Contains(message, "未通过") || strings.Contains(message, "不通过")
	}
	return false
}

func optionalInt(value any) *int {
	current := intOrZero(value)
	if current > 0 {
		return &current
	}
	return nil
}

func accountIDFromRef(value string) int {
	textVal := text(value)
	if strings.HasPrefix(textVal, "kakao:") {
		parts := strings.SplitN(textVal, ":", 2)
		if len(parts) > 1 {
			textVal = parts[1]
		} else {
			textVal = ""
		}
	}
	return intOrZero(textVal)
}

func adapterExternalRef(accountID int) string {
	if accountID > 0 {
		return fmt.Sprintf("kakao:%d", accountID)
	}
	return "kakao"
}

func adapterOutput(pipeline map[string]any) map[string]any {
	return map[string]any{
		"account_id":                     intOrZero(pipeline["account_id"]),
		"state":                          text(pipeline["state"]),
		"payment_method":                 text(pipeline["payment_method"]),
		"supplier_status":                text(pipeline["supplier_status"]),
		"supplier_order_id":              text(pipeline["supplier_order_id"]),
		"payment_url_present":            text(pipeline["payment_url"]) != "",
		"scanner_driver":                 text(pipeline["scanner_driver"]),
		"scanner_status":                 text(pipeline["scanner_status"]),
		"scanner_order_id":               text(pipeline["scanner_order_id"]),
		"scanner_submit_attempts":        intOrZero(pipeline["scanner_submit_attempts"]),
		"scanner_compensation_attempted": pyTruthy(pipeline["scanner_compensation_attempted"]),
		"scanner_recovery_check_count":   intOrZero(pipeline["scanner_recovery_check_count"]),
		"plus_status":                    text(pipeline["plus_status"]),
		"plus_check_count":               intOrZero(pipeline["plus_check_count"]),
		"final_result":                   text(pipeline["final_result"]),
		"completion_source":              text(pipeline["completion_source"]),
		"last_error_code":                text(pipeline["last_error_code"]),
		"last_error_message":             text(pipeline["last_error_message"]),
		"archived_at":                    pipeline["archived_at"],
		"archive_disposition":            text(pipeline["archive_disposition"]),
		"archive_reason":                 text(pipeline["archive_reason"]),
		"purged_at":                      pipeline["purged_at"],
	}
}

func adapterNextWaitSeconds(pipeline map[string]any) int {
	state := text(pipeline["state"])
	if state == "plus_pending" || state == "plus_checking" {
		return secondsUntil(pipeline["plus_next_check_at"], 10)
	}
	if state == "scanner_accepted_untracked" {
		return secondsUntil(pipeline["scanner_recovery_next_check_at"], 10)
	}
	return 5
}

func adapterWaitingMessage(pipeline map[string]any) string {
	state := text(pipeline["state"])
	switch state {
	case "supplier_submitting", "supplier_processing":
		return "Kakao 提链处理中"
	case "scanner_submitting", "scanner_processing":
		return "已提交扫码供应商，等待处理结果"
	case "scanner_accepted_untracked":
		return "已提交给供应商，正在通过账号状态确认结果"
	case "scanner_succeeded", "plus_checking", "plus_pending":
		return "正在确认账号 Plus 状态"
	}
	return "Kakao 流水线处理中"
}

func adapterAttentionMessage(state string) string {
	messages := map[string]string{
		"supplier_submit_unconfirmed":  "提链提交结果无法确认，请人工检查后处理",
		"supplier_poll_failed":         "提链订单查询暂停，请人工检查供应商结果",
		"supplier_failed":              "Kakao 提链失败，请人工检查供应商配置或账号状态",
		"scanner_poll_failed":          "扫码订单查询暂停，请人工检查原订单结果",
		"scanner_submit_unconfirmed":   "扫码提交结果无法确认，请人工检查是否已扣费或重复提交",
		"scanner_recovery_unconfirmed": "30 分钟内未确认 Plus，请人工检查是否已扣费或重复提交",
		"scanner_failed":               "扫码供应商处理失败，请人工检查支付链接或 CDK",
		"plus_unconfirmed":             "10 分钟内未确认 Plus，请人工检查供应商结果",
		"plus_check_failed":            "Plus 状态检查失败，请人工重试",
	}
	if message, ok := messages[state]; ok {
		return message
	}
	return "Kakao 流水线需要人工处理"
}
