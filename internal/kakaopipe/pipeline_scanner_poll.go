package kakaopipe

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func ensureScannerProcessingWindow(p *Pipeline) {
	if !isValidNullString(p.ScannerProcessingStartedAt) {
		if strings.TrimSpace(p.UpdatedAt) != "" {
			p.ScannerProcessingStartedAt = sql.NullString{String: p.UpdatedAt, Valid: true}
		} else {
			p.ScannerProcessingStartedAt = nullDBTime(nowUTC())
		}
	}
	started, ok := parseDateTime(p.ScannerProcessingStartedAt)
	if !ok {
		started = nowUTC()
	}
	expected := started.Add(scannerProcessingWindowSeconds * time.Second)
	if !isValidNullString(p.ScannerDeadlineAt) {
		p.ScannerDeadlineAt = nullDBTime(expected)
		return
	}
	deadline, ok := parseDateTime(p.ScannerDeadlineAt)
	if !ok || deadline.After(expected) {
		p.ScannerDeadlineAt = nullDBTime(expected)
	}
}

func scannerProcessingExpired(p *Pipeline) bool {
	if !isValidNullString(p.ScannerDeadlineAt) {
		return false
	}
	deadline, ok := parseDateTime(p.ScannerDeadlineAt)
	if !ok {
		return false
	}
	return !deadline.After(nowUTC())
}

// PollScanner mirrors KakaoPipelineService.poll_scanner.
func (s *Service) PollScanner(accountID int) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	return s.pollScannerLocked(accountID)
}

func (s *Service) pollScannerLocked(accountID int) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil || p.ScannerOrderID == "" {
		return nil, fmt.Errorf("当前账号没有扫码订单")
	}
	manualRecovery := p.State == "scanner_poll_failed"
	if p.State != "scanner_processing" && p.State != "scanner_poll_failed" {
		return serializePipeline(p, true, 0, nil), nil
	}
	ensureScannerProcessingWindow(p)
	if !manualRecovery && scannerProcessingExpired(p) {
		p.setError("scanner_poll_failed", "scanner_processing_timeout", "扫码订单处理超过 30 分钟，已停止自动查询，可手动继续查询原订单")
		if err := p.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(p, true, 0, nil), nil
	}
	scannerDriver := p.ScannerDriver
	if scannerDriver == "" {
		scannerDriver = "customer_api"
	}
	pollURL := p.ScannerPollURL
	customerToken := p.ScannerCustomerToken
	baseURL := p.ScannerBaseURL
	cdkKey := p.ScannerCDKKey
	orderID := p.ScannerOrderID

	var payload map[string]any
	var pollErr error
	if scannerDriver == "payment_submission" {
		client, cerr := NewWorkstationScannerClient(baseURL, "")
		if cerr != nil {
			pollErr = cerr
		} else {
			payload, pollErr = client.GetSubmission(orderID)
		}
	} else {
		client, cerr := NewCustomerAPIClient(baseURL, cdkKey)
		if cerr != nil {
			pollErr = cerr
		} else {
			payload, pollErr = client.GetOrder(pollURL, customerToken)
		}
	}
	if pollErr != nil {
		if scannerDriver == "payment_submission" && isMissingSubmissionProblem(pollErr) {
			return s.submitWorkstationScannerLocked(accountID, true, "submission_missing")
		}
		latest, lerr := loadPipeline(accountID, false, false)
		if lerr == nil && latest != nil {
			if latest.State != "scanner_processing" && latest.State != "scanner_poll_failed" {
				return serializePipeline(latest, true, 0, nil), nil
			}
			latest.ScannerPollFailures++
			code := "scanner_poll_failed"
			if cae, ok := AsCustomerApiProblem(pollErr); ok {
				code = cae.Code
			}
			latest.LastErrorCode = code
			latest.LastErrorMessage = truncateRunes(pollErr.Error(), 1000)
			latest.UpdatedAt = dbTimeString(nowUTC())
			latest.appendEvent("刷新扫码状态失败: "+pollErr.Error(), "warning", nil)
			transient := isTransientPollProblem(pollErr)
			if !transient || latest.ScannerPollFailures >= maxScannerPollFailures {
				message := pollErr.Error()
				if transient {
					message = "扫码状态连续查询失败，已停止自动轮询: " + pollErr.Error()
				}
				latest.setError("scanner_poll_failed", latest.LastErrorCode, message)
			}
			_ = latest.Save()
			if latest.State == "scanner_poll_failed" {
				return serializePipeline(latest, true, 0, nil), nil
			}
		}
		return nil, pollErr
	}

	data := asAnyMap(payload["data"])
	var status string
	var outcome string
	if scannerDriver == "payment_submission" {
		status = strings.ToUpper(text(data["state"]))
		if status == "" {
			status = "PENDING"
		}
		outcome = workstationOutcome(status)
	} else {
		status = strings.ToUpper(text(data["status"]))
		if status == "" {
			status = "PENDING"
		}
		outcome = scannerOutcome(data)
	}
	paymentData := any(data)
	if v, exists := data["payment"]; exists && pyTruthy(v) {
		paymentData = v
	}
	scanURL := safeScanURL(findScanValue(paymentData, qrFoundKeys))
	expiresAt := findScanValue(data, expiresFoundKeys)

	latest, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if latest == nil {
		return serializePipeline(nil, true, 0, nil), nil
	}
	if latest.State != "scanner_processing" && latest.State != "scanner_poll_failed" {
		return serializePipeline(latest, true, 0, nil), nil
	}
	previous := latest.ScannerStatus
	latest.ScannerStatus = status
	latest.ScannerResponseJSON = dumpJSON(payload, "{}")
	if scanURL != "" {
		latest.ScanURL = scanURL
	}
	if expiresAt != "" {
		latest.ScanExpiresAt = expiresAt
	}
	if isValidNullString(latest.ScannerDeadlineAt) && expiresAt != "" {
		if existing, ok := parseDateTime(latest.ScannerDeadlineAt); ok {
			latest.ScannerDeadlineAt = nullDBTime(earlierDeadline(existing, expiresAt))
		}
	}
	latest.UpdatedAt = dbTimeString(nowUTC())
	if previous != status {
		latest.appendEvent("扫码状态: "+status, "info", nil)
	}
	switch outcome {
	case "success":
		latest.ScannerPollFailures = 0
		latest.State = "scanner_succeeded"
		latest.LastErrorCode = ""
		latest.LastErrorMessage = ""
		latest.appendEvent("扫码平台返回成功，等待本地 Plus 复检", "info", nil)
	case "missing":
		latest.ScannerPollFailures = 0
		if err := latest.Save(); err != nil {
			return nil, err
		}
		return s.submitWorkstationScannerLocked(accountID, true, "unknown_submission")
	case "failed":
		latest.ScannerPollFailures = 0
		var code, message string
		if scannerDriver == "payment_submission" {
			if status == "EXPIRED" {
				code = "payment_link_expired"
				message = "支付链接已失效"
			} else {
				code = "scanner_failed"
				message = fmt.Sprintf("546789 扫码任务失败: %s", status)
			}
		} else {
			code, message = problemFromPayload(data, "scanner_failed", fmt.Sprintf("扫码任务失败: %s", status))
		}
		if scannerDriver == "customer_api" && isCDKDepleted(code, message) {
			s.removeCDKs("scanner", []string{latest.ScannerCDKKey})
			message = message + "；已删除用完的 CDK，可使用池中下一条重新上传"
		}
		latest.setError("scanner_failed", code, message)
	case "processing":
		latest.ScannerPollFailures = 0
		if scannerProcessingExpired(latest) {
			latest.setError("scanner_poll_failed", "scanner_processing_timeout", "扫码订单仍在处理中且已超过 30 分钟，可稍后手动继续查询原订单")
		} else {
			latest.State = "scanner_processing"
		}
	default:
		latest.ScannerPollFailures++
		latest.LastErrorCode = "scanner_unknown_status"
		latest.LastErrorMessage = truncateRunes(fmt.Sprintf("扫码平台返回未识别状态: %s", status), 1000)
		latest.appendWarning(latest.LastErrorMessage)
		if latest.ScannerPollFailures >= maxScannerPollFailures {
			latest.setError("scanner_poll_failed", "scanner_unknown_status", latest.LastErrorMessage)
		} else {
			latest.State = "scanner_processing"
		}
	}
	if err := latest.Save(); err != nil {
		return nil, err
	}
	return serializePipeline(latest, true, 0, nil), nil
}
