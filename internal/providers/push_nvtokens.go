package providers

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const nvtokensDefaultEndpoint = "https://nvtokens.com/api/inventory/cards/import"

func init() {
	RegisterPushFactory("nvtokens", func(config map[string]any) (PushProvider, error) {
		return newNVTokensPushProvider(config), nil
	})
}

type nvTokensPushProvider struct {
	endpoint string
	apiKey   string
	timeout  float64
}

func newNVTokensPushProvider(config map[string]any) *nvTokensPushProvider {
	endpoint := pyStr(config["nvtokens_endpoint"])
	if endpoint == "" {
		endpoint = nvtokensDefaultEndpoint
	}
	return &nvTokensPushProvider{
		endpoint: strings.TrimSpace(endpoint),
		apiKey:   strings.TrimSpace(pyStr(config["nvtokens_api_key"])),
		timeout:  pushTimeout(config, "nvtokens_timeout", 20),
	}
}

func (p *nvTokensPushProvider) ConfigurationError() string {
	if p.apiKey == "" {
		return "请先配置 NexusVault API Key"
	}
	parsed, err := url.Parse(p.endpoint)
	if err != nil {
		return "NexusVault 推送地址无效"
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return "NexusVault 推送地址必须是有效的 HTTP(S) 地址"
	}
	return ""
}

func (p *nvTokensPushProvider) Push(payload map[string]any) (PushResponse, error) {
	if cfgErr := p.ConfigurationError(); cfgErr != "" {
		return PushResponse{OK: false, Error: cfgErr}, nil
	}
	body := []byte(pyJSONDumps(payload))
	status, err := doPushRequest(http.MethodPost, p.endpoint, map[string]string{
		"content-type": "application/json",
		"x-api-key":    p.apiKey,
	}, body, p.timeout)
	if err != nil {
		if isTimeoutError(err) {
			return PushResponse{OK: false, Error: fmt.Sprintf("请求超时（%s 秒）", floatG(p.timeout))}, nil
		}
		return PushResponse{OK: false, Error: "连接失败：" + pushHTTPErrorName(err)}, nil
	}
	if status >= 200 && status < 300 {
		return PushResponse{OK: true, HTTPStatus: status}, nil
	}
	return PushResponse{OK: false, HTTPStatus: status, Error: fmt.Sprintf("远端返回 HTTP %d", status)}, nil
}

func (p *nvTokensPushProvider) TestConnection() map[string]any {
	if cfgErr := p.ConfigurationError(); cfgErr != "" {
		return map[string]any{"ok": false, "error": cfgErr}
	}
	return map[string]any{"ok": true, "message": "NexusVault 配置有效，可在账号列表选择账号后推送"}
}
