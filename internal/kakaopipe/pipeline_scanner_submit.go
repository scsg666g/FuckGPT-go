package kakaopipe

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func (s *Service) startUntrackedPlusConfirmation(p *Pipeline, scannerStatus, reason, eventMessage string) {
	started := nowUTC()
	deadline := started.Add(untrackedPlusWindowSeconds * time.Second)
	p.State = "scanner_accepted_untracked"
	p.ScannerStatus = scannerStatus
	p.ScannerOrderID = ""
	p.ScannerCustomerToken = ""
	p.ScannerPollURL = ""
	p.ScanURL = ""
	p.ScanExpiresAt = ""
	if strings.TrimSpace(reason) == "" {
		p.ScannerRecoveryReason = "submission_untracked"
	} else {
		p.ScannerRecoveryReason = strings.TrimSpace(reason)
	}
	p.ScannerRecoveryStartedAt = nullDBTime(started)
	p.ScannerRecoveryCheckCount = 0
	next := started.Add(untrackedPlusInitialDelaySecs * time.Second)
	if next.After(deadline) {
		next = deadline
	}
	p.ScannerRecoveryNextCheckAt = nullDBTime(next)
	p.ScannerRecoveryDeadlineAt = nullDBTime(deadline)
	p.ScannerProcessingStartedAt = sql.NullString{}
	p.ScannerDeadlineAt = sql.NullString{}
	p.PlusStatus = "waiting"
	p.LastErrorCode = ""
	p.LastErrorMessage = ""
	p.UpdatedAt = dbTimeString(started)
	p.appendWarning(eventMessage)
}

// SubmitScanner mirrors KakaoPipelineService.submit_scanner.
func (s *Service) SubmitScanner(accountID int, scannerSettingID *int, scannerKind string) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	return s.submitScannerLocked(accountID, scannerSettingID, scannerKind)
}

func (s *Service) submitScannerLocked(accountID int, scannerSettingID *int, scannerKind string) (map[string]any, error) {
	kind := text(scannerKind)
	if kind == "" {
		kind = s.defaultScannerKind()
	}
	if kind != "scanner" && kind != "scanner_546789" {
		return nil, fmt.Errorf("未知扫码供应商")
	}
	setting, config, err := settingPayloadForKind(kind)
	if err != nil {
		return nil, err
	}
	if scannerSettingID != nil && *scannerSettingID > 0 && (setting == nil || setting.ID != *scannerSettingID) {
		return nil, fmt.Errorf("选择的扫码配置不存在")
	}
	if config.cdkKey == "" {
		return nil, fmt.Errorf("%s 没有可用 CDK", config.displayName)
	}
	accessToken := ""
	sessionCookie := ""
	if config.driverType == "customer_api" {
		accessToken, sessionCookie, err = s.accountCredentials(accountID)
		if err != nil {
			return nil, err
		}
	}
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil || (p.State != "link_ready" && p.State != "scanner_failed") || p.PaymentURL == "" {
		return nil, fmt.Errorf("必须先成功提取 Kakao 长链")
	}
	paymentURL := p.PaymentURL
	paymentMethod := p.PaymentMethod
	p.State = "scanner_submitting"
	if setting != nil {
		p.ScannerSettingID = sql.NullInt64{Int64: int64(setting.ID), Valid: true}
	} else {
		p.ScannerSettingID = sql.NullInt64{}
	}
	p.ScannerDriver = config.driverType
	p.ScannerName = config.displayName
	p.ScannerBaseURL = config.baseURL
	p.ScannerCDKKey = config.cdkKey
	p.ScannerStatus = "SUBMITTING"
	p.ScannerOrderID = ""
	p.ScannerCustomerToken = ""
	p.ScannerPollURL = ""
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
	p.LastErrorCode = ""
	p.LastErrorMessage = ""
	p.UpdatedAt = dbTimeString(nowUTC())
	if err := p.Save(); err != nil {
		return nil, err
	}
	if config.driverType == "payment_submission" {
		return s.submitWorkstationScannerLocked(accountID, false, "")
	}
	return s.submitCustomerScannerLocked(accountID, kind, config, paymentURL, paymentMethod, accessToken, sessionCookie)
}

func (s *Service) submitCustomerScannerLocked(accountID int, kind string, config settingPayload, paymentURL, paymentMethod, accessToken, sessionCookie string) (map[string]any, error) {
	run := func() (map[string]any, error) {
		p, err := loadPipeline(accountID, false, false)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, fmt.Errorf("Kakao pipeline does not exist")
		}
		p.ScannerSubmitAttempts = 1
		p.appendEvent(fmt.Sprintf("已向 %s 上传扫码任务", config.displayName), "info", nil)
		if err := p.Save(); err != nil {
			return nil, err
		}
		client, err := NewCustomerAPIClient(config.baseURL, config.cdkKey)
		if err != nil {
			return nil, err
		}
		payload, err := client.CreateScanner(accessToken, paymentURL, paymentMethod, sessionCookie)
		if err != nil {
			return nil, err
		}
		data := asAnyMap(payload["data"])
		order := asAnyMap(data["order"])
		orderID := text(order["id"])
		customerToken := text(data["customerToken"])
		pollURL := text(data["pollUrl"])
		if orderID == "" || customerToken == "" || pollURL == "" {
			return nil, fmt.Errorf("扫码接口响应缺少 order/customerToken/pollUrl")
		}
		latest, err := loadPipeline(accountID, false, false)
		if err != nil {
			return nil, err
		}
		if latest == nil {
			return nil, fmt.Errorf("Kakao pipeline does not exist")
		}
		latest.ScannerOrderID = orderID
		latest.ScannerCustomerToken = customerToken
		latest.ScannerPollURL = pollURL
		orderStatus := text(order["status"])
		if orderStatus == "" {
			orderStatus = "PENDING"
		}
		latest.ScannerStatus = strings.ToUpper(orderStatus)
		latest.State = "scanner_processing"
		latest.ScannerResponseJSON = dumpJSON(payload, "{}")
		started := nowUTC()
		latest.ScannerProcessingStartedAt = nullDBTime(started)
		defaultDeadline := started.Add(scannerProcessingWindowSeconds * time.Second)
		latest.ScannerDeadlineAt = nullDBTime(earlierDeadline(defaultDeadline, findScanValue(data, expiresFoundKeys)))
		latest.UpdatedAt = dbTimeString(nowUTC())
		latest.appendEvent(fmt.Sprintf("扫码订单已创建: %s", orderID), "info", nil)
		if err := latest.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(latest, true, 0, nil), nil
	}
	result, err := run()
	if err == nil {
		return result, nil
	}
	code := "scanner_submit_failed"
	if cae, ok := AsCustomerApiProblem(err); ok {
		code = cae.Code
	}
	depleted := isCDKDepleted(code, err.Error())
	if depleted {
		s.removeCDKs(kind, []string{config.cdkKey})
	}
	latest, lerr := loadPipeline(accountID, false, false)
	if lerr == nil && latest != nil {
		message := err.Error()
		if depleted {
			message = message + "；已删除用完的 CDK，可使用池中下一条重新上传"
		}
		if isAmbiguousSubmitProblem(err) {
			s.startUntrackedPlusConfirmation(latest, "SUBMIT_UNCONFIRMED", code, "扫码提交结果不确定，停止重复上传并转为 30 分钟 Plus 观察")
			_ = latest.Save()
			return serializePipeline(latest, true, 0, nil), nil
		}
		latest.setError("scanner_failed", code, message)
		latest.ScannerStatus = "FAILED"
		_ = latest.Save()
	}
	return nil, err
}

func (s *Service) submitWorkstationScannerLocked(accountID int, compensation bool, reason string) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil || p.ScannerDriver != "payment_submission" || p.PaymentURL == "" {
		return nil, fmt.Errorf("当前账号没有可补偿的 546789 扫码任务")
	}
	if compensation && p.ScannerCompensationAttempted {
		s.startUntrackedPlusConfirmation(p, "SUBMIT_UNCONFIRMED", "compensation_already_used", "扫码订单无法追踪且补偿已使用，停止提交并转为 30 分钟 Plus 观察")
		if err := p.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(p, true, 0, nil), nil
	}
	if compensation {
		p.ScannerCompensationAttempted = true
		if strings.TrimSpace(reason) == "" {
			p.ScannerRecoveryReason = "submission_untracked"
		} else {
			p.ScannerRecoveryReason = strings.TrimSpace(reason)
		}
		p.ScannerStatus = "COMPENSATING"
		p.appendWarning("扫码任务无法追踪，立即执行唯一一次补偿提交")
	} else {
		p.ScannerStatus = "SUBMITTING"
		name := p.ScannerName
		if name == "" {
			name = "546789 扫码平台"
		}
		p.appendEvent(fmt.Sprintf("已向 %s 上传扫码任务", name), "info", nil)
	}
	p.ScannerSubmitAttempts++
	p.State = "scanner_submitting"
	p.UpdatedAt = dbTimeString(nowUTC())
	baseURL := p.ScannerBaseURL
	cdkKey := p.ScannerCDKKey
	paymentURL := p.PaymentURL
	if err := p.Save(); err != nil {
		return nil, err
	}

	run := func() (map[string]any, error) {
		client, err := NewWorkstationScannerClient(baseURL, cdkKey)
		if err != nil {
			return nil, err
		}
		payload, err := client.SubmitPayment(paymentURL)
		if err != nil {
			return nil, err
		}
		submissions := asAnyList(payload["submissions"])
		order := map[string]any{}
		if len(submissions) > 0 {
			if first, ok := submissions[0].(map[string]any); ok {
				order = first
			}
		}
		orderID := text(order["id"])
		if orderID == "" {
			return nil, &CustomerApiProblem{StatusCode: 502, Code: "missing_submission_id", Message: "546789 扫码接口响应缺少 submission ID"}
		}
		latest, err := loadPipeline(accountID, false, false)
		if err != nil {
			return nil, err
		}
		if latest == nil {
			return nil, fmt.Errorf("Kakao pipeline does not exist")
		}
		latest.ScannerOrderID = orderID
		latest.ScannerCustomerToken = ""
		latest.ScannerPollURL = ""
		orderState := text(order["state"])
		if orderState == "" {
			orderState = "PENDING"
		}
		latest.ScannerStatus = strings.ToUpper(orderState)
		latest.State = "scanner_processing"
		latest.ScannerResponseJSON = dumpJSON(payload, "{}")
		latest.ScanURL = client.QRURL(orderID)
		latest.ScanExpiresAt = ""
		latest.ScannerPollFailures = 0
		started := nowUTC()
		latest.ScannerProcessingStartedAt = nullDBTime(started)
		defaultDeadline := started.Add(scannerProcessingWindowSeconds * time.Second)
		latest.ScannerDeadlineAt = nullDBTime(earlierDeadline(defaultDeadline, findScanValue(order, expiresFoundKeys)))
		latest.LastErrorCode = ""
		latest.LastErrorMessage = ""
		latest.UpdatedAt = dbTimeString(nowUTC())
		latest.appendEvent(fmt.Sprintf("扫码订单已创建: %s", orderID), "info", nil)
		if err := latest.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(latest, true, 0, nil), nil
	}
	result, err := run()
	if err == nil {
		return result, nil
	}
	if compensation && isDuplicatePaymentSubmission(err) {
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr == nil && latest != nil {
			s.startUntrackedPlusConfirmation(latest, "DUPLICATE_ACCEPTED", "duplicate_submission", "补偿提交确认上游已接收支付链接，转为无单号 Plus 确认")
			_ = latest.Save()
			return serializePipeline(latest, true, 0, nil), nil
		}
	}
	code := "scanner_submit_failed"
	if cae, ok := AsCustomerApiProblem(err); ok {
		code = cae.Code
	}
	if isWorkstationCDKDepleted(code, err.Error()) {
		s.removeCDKs("scanner_546789", []string{cdkKey})
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr == nil && latest != nil {
			latest.setError("scanner_failed", code, fmt.Sprintf("%s；已删除用完的 CDK，可使用池中下一条重新上传", err.Error()))
			latest.ScannerStatus = "FAILED"
			_ = latest.Save()
		}
		return nil, err
	}
	ambiguous := isAmbiguousSubmitProblem(err)
	if !compensation && ambiguous {
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr == nil && latest != nil {
			latest.LastErrorCode = code
			latest.LastErrorMessage = truncateRunes(err.Error(), 1000)
			latest.appendWarning("首次提交结果不确定: " + err.Error())
			_ = latest.Save()
		}
		return s.submitWorkstationScannerLocked(accountID, true, code)
	}
	latest, lerr := loadPipeline(accountID, false, false)
	if lerr == nil && latest != nil {
		if compensation {
			if ambiguous {
				s.startUntrackedPlusConfirmation(latest, "SUBMIT_UNCONFIRMED", code, "两次扫码提交结果均无法确认，停止提交并转为 30 分钟 Plus 观察")
			} else {
				latest.setError("scanner_submit_unconfirmed", code, fmt.Sprintf("唯一一次补偿提交仍未确认: %s", err.Error()))
				latest.ScannerStatus = "UNCONFIRMED"
				latest.ScanURL = ""
				latest.ScanExpiresAt = ""
			}
		} else {
			latest.setError("scanner_failed", code, err.Error())
			latest.ScannerStatus = "FAILED"
		}
		_ = latest.Save()
		if !compensation {
			return nil, err
		}
		return serializePipeline(latest, true, 0, nil), nil
	}
	return nil, err
}

func (s *Service) resumeScannerSubmitLocked(accountID int) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return serializePipeline(nil, false, 0, nil), nil
	}
	if p.ScannerDriver != "payment_submission" {
		s.startUntrackedPlusConfirmation(p, "SUBMIT_UNCONFIRMED", "scanner_submit_interrupted", "扫码提交被服务重启中断，停止重复上传并转为 30 分钟 Plus 观察")
		if err := p.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(p, true, 0, nil), nil
	}
	alreadyCompensated := p.ScannerCompensationAttempted
	if !alreadyCompensated {
		return s.submitWorkstationScannerLocked(accountID, true, "process_interrupted")
	}
	latest, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if latest == nil {
		return serializePipeline(nil, false, 0, nil), nil
	}
	s.startUntrackedPlusConfirmation(latest, "SUBMIT_UNCONFIRMED", "compensation_interrupted", "补偿提交被服务重启中断，停止再次提交并转为 30 分钟 Plus 观察")
	if err := latest.Save(); err != nil {
		return nil, err
	}
	return serializePipeline(latest, true, 0, nil), nil
}

func (s *Service) markInterruptedSupplierSubmitLocked(accountID int) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return serializePipeline(nil, false, 0, nil), nil
	}
	if p.State == "supplier_submitting" {
		p.setError("supplier_submit_unconfirmed", "supplier_submit_interrupted", "提链提交被服务重启中断，结果无法确认；为避免重复订单已停止自动重试")
		p.SupplierStatus = "UNCONFIRMED"
		if err := p.Save(); err != nil {
			return nil, err
		}
	}
	return serializePipeline(p, true, 0, nil), nil
}
