package kakaopipe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// WorkstationScannerClient mirrors workstation_client.WorkstationScannerClient.
type WorkstationScannerClient struct {
	BaseURL string
	CDKKey  string
	HTTP    *http.Client
}

// NewWorkstationScannerClient constructs the 546789 scanner client.
func NewWorkstationScannerClient(baseURL, cdkKey string) (*WorkstationScannerClient, error) {
	normalized, err := NormalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	return &WorkstationScannerClient{BaseURL: normalized, CDKKey: strings.TrimSpace(cdkKey), HTTP: newVendorHTTPClient()}, nil
}

func rawOrigin(u *url.URL) (string, string, string) {
	return strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
}

func (c *WorkstationScannerClient) urlFor(path string) (string, error) {
	target, err := resolveRelativeURL(c.BaseURL, path)
	if err != nil {
		return "", err
	}
	base, err := url.Parse(c.BaseURL)
	if err != nil {
		return "", err
	}
	resolved, err := url.Parse(target)
	if err != nil {
		return "", err
	}
	bs, bh, bp := rawOrigin(base)
	rs, rh, rp := rawOrigin(resolved)
	if bs != rs || bh != rh || bp != rp {
		return "", errors.New("扫码接口路径必须与已配置接口地址同源")
	}
	return target, nil
}

func (c *WorkstationScannerClient) request(method, path string, jsonBody map[string]any) (map[string]any, error) {
	target, err := c.urlFor(path)
	if err != nil {
		return nil, err
	}
	bodyBytes, err := encodeJSONBody(jsonBody)
	if err != nil {
		return nil, &CustomerApiProblem{StatusCode: 503, Code: "network_error", Message: "连接 546789 扫码接口失败: " + err.Error()}
	}
	var reader io.Reader
	if bodyBytes != nil {
		reader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, target, reader)
	if err != nil {
		return nil, &CustomerApiProblem{StatusCode: 503, Code: "network_error", Message: "连接 546789 扫码接口失败: " + err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	if bodyBytes != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &CustomerApiProblem{StatusCode: 503, Code: "network_error", Message: "连接 546789 扫码接口失败: " + err.Error()}
	}
	raw := readResponseBody(resp)
	status := resp.StatusCode
	payload, parsedOK := decodeJSONMap(raw)
	if status >= 300 && status < 400 {
		return nil, &CustomerApiProblem{StatusCode: status, Code: "unexpected_redirect", Message: "546789 接口返回了未允许的重定向"}
	}
	if status >= 400 {
		detail := ""
		message := ""
		code := ""
		if parsedOK {
			if v, exists := payload["detail"]; exists && v != nil {
				detail = coreStr(v)
			}
			message = coreStr(payload["message"])
			code = coreStr(payload["code"])
		}
		if detail == "" {
			detail = message
		}
		if detail == "" {
			detail = string(raw)
		}
		if detail == "" {
			detail = fmt.Sprintf("HTTP %d", status)
		}
		if code == "" {
			code = fmt.Sprintf("http_%d", status)
		}
		return nil, &CustomerApiProblem{StatusCode: status, Code: code, Message: truncateRunes(detail, 1000)}
	}
	if !parsedOK {
		return nil, &CustomerApiProblem{StatusCode: status, Code: "invalid_response", Message: "546789 接口返回格式无效"}
	}
	return payload, nil
}

// TestConnection mirrors WorkstationScannerClient.test_connection.
func (c *WorkstationScannerClient) TestConnection() (map[string]any, error) {
	return c.request(http.MethodGet, "/api/health", nil)
}

// CheckCDK mirrors WorkstationScannerClient.check_cdk.
func (c *WorkstationScannerClient) CheckCDK() (map[string]any, error) {
	if c.CDKKey == "" {
		return nil, errors.New("546789 CDK 未配置")
	}
	return c.request(http.MethodGet, "/api/payment-cdk/quota/"+quoteSegment(c.CDKKey), nil)
}

// SubmitPayment mirrors WorkstationScannerClient.submit_payment.
func (c *WorkstationScannerClient) SubmitPayment(paymentURL string) (map[string]any, error) {
	if c.CDKKey == "" {
		return nil, errors.New("546789 CDK 未配置")
	}
	return c.request(http.MethodPost, "/api/payment-submissions/batch", map[string]any{
		"payment_urls": []any{paymentURL},
		"submit_cdk":   c.CDKKey,
	})
}

// GetSubmission mirrors WorkstationScannerClient.get_submission.
func (c *WorkstationScannerClient) GetSubmission(submissionID string) (map[string]any, error) {
	if strings.TrimSpace(submissionID) == "" {
		return nil, errors.New("546789 submission ID 为空")
	}
	payload, err := c.request(http.MethodPost, "/api/payment-submissions/status", map[string]any{
		"ids": []any{submissionID},
	})
	if err != nil {
		return nil, err
	}
	items := asAnyList(payload["items"])
	var item map[string]any
	for _, value := range items {
		candidate, ok := value.(map[string]any)
		if ok && coreStr(candidate["id"]) == submissionID {
			item = candidate
			break
		}
	}
	if item == nil {
		return nil, &CustomerApiProblem{StatusCode: 502, Code: "submission_missing", Message: "546789 状态响应缺少对应任务"}
	}
	okFlag := true
	if raw, exists := payload["ok"]; exists {
		okFlag = coreTruthy(raw)
	}
	return map[string]any{"ok": okFlag, "data": item}, nil
}

// QRURL mirrors WorkstationScannerClient.qr_url.
func (c *WorkstationScannerClient) QRURL(submissionID string) string {
	target, err := c.urlFor("/api/payment-submissions/" + quoteSegment(submissionID) + "/qr.png")
	if err != nil {
		return ""
	}
	return target
}
