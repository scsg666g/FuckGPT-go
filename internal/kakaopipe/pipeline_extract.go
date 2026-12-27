package kakaopipe

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func numericZero(v any) bool {
	switch value := v.(type) {
	case nil:
		return true
	case bool:
		return !value
	case int:
		return value == 0
	case int64:
		return value == 0
	case float64:
		return value == 0
	case json.Number:
		f, err := value.Float64()
		return err == nil && f == 0
	}
	return false
}

func ensureSupplierProcessingWindow(p *Pipeline) {
	if !isValidNullString(p.SupplierProcessingStartedAt) {
		if strings.TrimSpace(p.UpdatedAt) != "" {
			p.SupplierProcessingStartedAt = sql.NullString{String: p.UpdatedAt, Valid: true}
		} else {
			p.SupplierProcessingStartedAt = nullDBTime(nowUTC())
		}
	}
	started, ok := parseDateTime(p.SupplierProcessingStartedAt)
	if !ok {
		started = nowUTC()
	}
	expected := started.Add(supplierProcessingWindowSeconds * time.Second)
	if !isValidNullString(p.SupplierDeadlineAt) {
		p.SupplierDeadlineAt = nullDBTime(expected)
		return
	}
	deadline, ok := parseDateTime(p.SupplierDeadlineAt)
	if !ok || deadline.After(expected) {
		p.SupplierDeadlineAt = nullDBTime(expected)
	}
}

func supplierProcessingExpired(p *Pipeline) bool {
	if !isValidNullString(p.SupplierDeadlineAt) {
		return false
	}
	deadline, ok := parseDateTime(p.SupplierDeadlineAt)
	if !ok {
		return false
	}
	return !deadline.After(nowUTC())
}

// StartExtraction mirrors KakaoPipelineService.start_extraction.
func (s *Service) StartExtraction(accountID int, supplierSettingID *int, paymentMethod string, enablePostActions bool) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()

	existing, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if existing != nil && isValidNullString(existing.ArchivedAt) {
		return nil, fmt.Errorf("Kakao 流水线已归档，请先恢复后再操作")
	}
	if s.accountIsPlus(accountID) {
		return nil, fmt.Errorf("当前账号已经是 Plus，无需再次提链扫码")
	}
	accessToken, _, err := s.accountCredentials(accountID)
	if err != nil {
		return nil, err
	}
	if accessToken == "" {
		return nil, fmt.Errorf("提链供应商仍需要账号 access_token")
	}
	setting, config, err := settingPayloadForKind("supplier")
	if err != nil {
		return nil, err
	}
	if supplierSettingID != nil && *supplierSettingID > 0 && (setting == nil || setting.ID != *supplierSettingID) {
		return nil, fmt.Errorf("选择的供应商配置不存在")
	}
	method := strings.ToLower(text(paymentMethod))
	if method == "" {
		method = "kakao_pay"
	}
	if method != "kakao_pay" && method != "naver_pay" {
		return nil, fmt.Errorf("不支持的支付方式")
	}
	client, err := NewCustomerAPIClient(config.baseURL, config.cdkKey)
	if err != nil {
		return nil, err
	}
	p, err := loadPipeline(accountID, true, false)
	if err != nil {
		return nil, err
	}
	if p.State != "idle" && p.State != "supplier_failed" {
		return nil, fmt.Errorf("当前账号已有 Kakao 流程记录，请先完成或重置后再提链")
	}
	p.State = "supplier_submitting"
	p.PaymentMethod = method
	if setting != nil {
		p.SupplierSettingID = sql.NullInt64{Int64: int64(setting.ID), Valid: true}
	} else {
		p.SupplierSettingID = sql.NullInt64{}
	}
	p.SupplierName = config.displayName
	p.SupplierBaseURL = config.baseURL
	p.SupplierCDKKey = config.cdkKey
	p.SupplierOrderID = ""
	p.SupplierCustomerToken = ""
	p.SupplierPollURL = ""
	p.SupplierStatus = "SUBMITTING"
	p.SupplierResponseJSON = "{}"
	p.SupplierProcessingStartedAt = sql.NullString{}
	p.SupplierDeadlineAt = sql.NullString{}
	p.PaymentURL = ""
	p.ScannerSettingID = sql.NullInt64{}
	p.ScannerDriver = "customer_api"
	p.ScannerName = ""
	p.ScannerBaseURL = ""
	p.ScannerCDKKey = ""
	p.ScannerOrderID = ""
	p.ScannerCustomerToken = ""
	p.ScannerPollURL = ""
	p.ScannerStatus = ""
	p.ScannerResponseJSON = "{}"
	p.ScanURL = ""
	p.ScanExpiresAt = ""
	p.ScannerSubmitAttempts = 0
	p.ScannerCompensationAttempted = false
	p.ScannerPollFailures = 0
	p.ScannerRecoveryReason = ""
	p.ScannerRecoveryCheckCount = 0
	p.ScannerRecoveryStartedAt = sql.NullString{}
	p.ScannerRecoveryNextCheckAt = sql.NullString{}
	p.ScannerRecoveryDeadlineAt = sql.NullString{}
	p.ScannerProcessingStartedAt = sql.NullString{}
	p.ScannerDeadlineAt = sql.NullString{}
	p.PlusStatus = ""
	p.FinalResult = ""
	p.CompletionSource = ""
	p.PlusCheckCount = 0
	p.PlusCheckStartedAt = sql.NullString{}
	p.PlusNextCheckAt = sql.NullString{}
	p.PlusCheckDeadlineAt = sql.NullString{}
	p.PlusCheckPausedAt = sql.NullString{}
	p.CodexPostActionArmed = enablePostActions
	p.CodexTaskID = ""
	p.CodexAttemptCount = 0
	p.CodexInterruptedRetryCount = 0
	p.CodexSkippedAt = sql.NullString{}
	p.CodexEnqueueError = ""
	p.CodexPushTaskID = ""
	p.CodexPushAttemptCount = 0
	p.CodexPushSkipReason = ""
	p.CodexPushEnqueueError = ""
	p.CodexPostActionDoneAt = sql.NullString{}
	p.LastErrorCode = ""
	p.LastErrorMessage = ""
	p.CompletedAt = sql.NullString{}
	p.UpdatedAt = dbTimeString(nowUTC())
	p.appendEvent(fmt.Sprintf("已向 %s 提交提链请求", config.displayName), "info", nil)
	if err := p.Save(); err != nil {
		return nil, err
	}

	payload, err := client.CreateExtraction(accessToken, method)
	if err != nil {
		code := "supplier_submit_failed"
		if cae, ok := AsCustomerApiProblem(err); ok {
			code = cae.Code
		}
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr == nil && latest != nil {
			if isAmbiguousSubmitProblem(err) {
				latest.setError("supplier_submit_unconfirmed", code, fmt.Sprintf("提链提交结果无法确认，为避免重复订单已停止自动重试: %s", err.Error()))
				latest.SupplierStatus = "UNCONFIRMED"
			} else {
				latest.setError("supplier_failed", code, err.Error())
				latest.SupplierStatus = "FAILED"
			}
			_ = latest.Save()
		}
		return nil, err
	}
	data := asAnyMap(payload["data"])
	order := asAnyMap(data["order"])
	orderID := text(order["id"])
	customerToken := text(data["customerToken"])
	pollURL := text(data["pollUrl"])
	if orderID == "" || customerToken == "" || pollURL == "" {
		verr := fmt.Errorf("供应商创建订单响应缺少 order/customerToken/pollUrl")
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr == nil && latest != nil {
			if isAmbiguousSubmitProblem(verr) {
				latest.setError("supplier_submit_unconfirmed", "supplier_submit_failed", fmt.Sprintf("提链提交结果无法确认，为避免重复订单已停止自动重试: %s", verr.Error()))
				latest.SupplierStatus = "UNCONFIRMED"
			} else {
				latest.setError("supplier_failed", "supplier_submit_failed", verr.Error())
				latest.SupplierStatus = "FAILED"
			}
			_ = latest.Save()
		}
		return nil, verr
	}
	latest, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if latest == nil {
		return nil, fmt.Errorf("Kakao pipeline does not exist")
	}
	latest.SupplierOrderID = orderID
	latest.SupplierCustomerToken = customerToken
	latest.SupplierPollURL = pollURL
	orderStatus := text(order["status"])
	if orderStatus == "" {
		orderStatus = "PENDING"
	}
	latest.SupplierStatus = strings.ToUpper(orderStatus)
	latest.State = "supplier_processing"
	latest.SupplierResponseJSON = dumpJSON(payload, "{}")
	started := nowUTC()
	latest.SupplierProcessingStartedAt = nullDBTime(started)
	defaultDeadline := started.Add(supplierProcessingWindowSeconds * time.Second)
	latest.SupplierDeadlineAt = nullDBTime(earlierDeadline(defaultDeadline, findScanValue(data, expiresFoundKeys)))
	latest.UpdatedAt = dbTimeString(nowUTC())
	latest.appendEvent(fmt.Sprintf("供应商订单已创建: %s", orderID), "info", nil)
	if err := latest.Save(); err != nil {
		return nil, err
	}
	return serializePipeline(latest, true, 0, nil), nil
}

// PollSupplier mirrors KakaoPipelineService.poll_supplier.
func (s *Service) PollSupplier(accountID int) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	return s.pollSupplierLocked(accountID)
}

func (s *Service) pollSupplierLocked(accountID int) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil || p.SupplierOrderID == "" {
		return nil, fmt.Errorf("当前账号没有供应商提链订单")
	}
	manualRecovery := p.State == "supplier_poll_failed"
	if p.State != "supplier_processing" && p.State != "supplier_poll_failed" {
		return serializePipeline(p, true, 0, nil), nil
	}
	ensureSupplierProcessingWindow(p)
	if !manualRecovery && supplierProcessingExpired(p) {
		p.setError("supplier_poll_failed", "supplier_processing_timeout", "提链供应商处理超过 15 分钟，已停止自动查询")
		if err := p.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(p, true, 0, nil), nil
	}
	client, err := NewCustomerAPIClient(p.SupplierBaseURL, p.SupplierCDKKey)
	if err != nil {
		return nil, err
	}
	pollURL := p.SupplierPollURL
	customerToken := p.SupplierCustomerToken

	payload, err := client.GetOrder(pollURL, customerToken)
	if err != nil {
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr == nil && latest != nil {
			code := "supplier_poll_failed"
			if cae, ok := AsCustomerApiProblem(err); ok {
				code = cae.Code
			}
			latest.LastErrorCode = code
			latest.LastErrorMessage = truncateRunes(err.Error(), 1000)
			latest.UpdatedAt = dbTimeString(nowUTC())
			latest.appendEvent("刷新供应商状态失败: "+err.Error(), "warning", nil)
			_ = latest.Save()
		}
		return nil, err
	}
	data := asAnyMap(payload["data"])
	status := strings.ToUpper(text(data["status"]))
	if status == "" {
		status = "PENDING"
	}
	latest, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if latest == nil {
		return serializePipeline(nil, true, 0, nil), nil
	}
	if latest.State != "supplier_processing" && latest.State != "supplier_poll_failed" {
		return serializePipeline(latest, true, 0, nil), nil
	}
	previous := latest.SupplierStatus
	latest.SupplierStatus = status
	latest.SupplierResponseJSON = dumpJSON(payload, "{}")
	remoteDeadline := findScanValue(data, expiresFoundKeys)
	if isValidNullString(latest.SupplierDeadlineAt) && remoteDeadline != "" {
		if existing, ok := parseDateTime(latest.SupplierDeadlineAt); ok {
			latest.SupplierDeadlineAt = nullDBTime(earlierDeadline(existing, remoteDeadline))
		}
	}
	latest.UpdatedAt = dbTimeString(nowUTC())
	if previous != status {
		latest.appendEvent("供应商状态: "+status, "info", nil)
	}
	if status == "READY" {
		qualification := asAnyMap(data["qualification"])
		extraction := asAnyMap(data["extraction"])
		zeroVerified := strictBoolTrue(qualification["zeroVerified"])
		promo := qualification["postPromoAmountKrw"]
		tax := qualification["postTaxAmountKrw"]
		amountsOK := numericZero(promo) && numericZero(tax)
		paymentURL, verr := validPaymentURL(text(extraction["paymentUrl"]))
		if verr != nil {
			latest.setError("supplier_failed", "invalid_payment_url", verr.Error())
		} else if !zeroVerified || !amountsOK {
			latest.setError("supplier_failed", "zero_amount_not_verified", "供应商未完成 0 KRW 双重校验")
		} else {
			latest.PaymentURL = paymentURL
			latest.State = "link_ready"
			latest.LastErrorCode = ""
			latest.LastErrorMessage = ""
			message := "Kakao 长链提取成功，等待人工上传扫码"
			if s.autoUploadAfterExtract() {
				message = "Kakao 长链提取成功，准备自动上传扫码"
			}
			latest.appendEvent(message, "info", nil)
		}
	} else if terminalRemoteFailures[status] {
		code, message := problemFromPayload(data, "supplier_failed", "供应商提链失败")
		latest.setError("supplier_failed", code, message)
	} else {
		if supplierProcessingExpired(latest) {
			latest.setError("supplier_poll_failed", "supplier_processing_timeout", "提链订单仍在处理中且已超过 15 分钟，可稍后手动继续查询原订单")
		} else {
			latest.State = "supplier_processing"
		}
	}
	if err := latest.Save(); err != nil {
		return nil, err
	}
	result := serializePipeline(latest, true, 0, nil)
	return s.maybeAutoSubmitScannerLocked(accountID, result)
}

func (s *Service) maybeAutoSubmitScannerLocked(accountID int, result map[string]any) (map[string]any, error) {
	if text(result["state"]) != "link_ready" || !s.autoUploadAfterExtract() {
		return result, nil
	}
	submitted, err := s.submitScannerLocked(accountID, nil, "")
	if err == nil {
		return submitted, nil
	}
	latest, lerr := loadPipeline(accountID, false, false)
	if lerr == nil && latest != nil {
		if latest.State == "link_ready" {
			latest.LastErrorCode = "auto_upload_failed"
			latest.LastErrorMessage = truncateRunes("自动上传扫码失败: "+err.Error(), 1000)
			latest.UpdatedAt = dbTimeString(nowUTC())
			latest.appendWarning(latest.LastErrorMessage)
			_ = latest.Save()
		}
		return serializePipeline(latest, true, 0, nil), nil
	}
	return result, nil
}
