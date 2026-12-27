package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const smstomeDefaultBaseURL = "https://smstome.com"

var smstomeDefaultCountries = []string{
	"poland", "united-kingdom", "slovenia", "sweden", "finland", "belgium",
}

var smstomeCountryLabels = map[string]string{
	"poland": "Poland", "united-kingdom": "United Kingdom", "slovenia": "Slovenia",
	"sweden": "Sweden", "finland": "Finland", "belgium": "Belgium",
}

var smstomeCountryRegions = map[string]string{
	"poland": "PL", "united-kingdom": "GB", "slovenia": "SI",
	"sweden": "SE", "finland": "FI", "belgium": "BE",
}

// SMSSentMarker is implemented by providers that need an inbox baseline before polling.
type SMSSentMarker interface {
	MarkSMSSent(activationID string) (string, error)
}

func init() {
	RegisterSMSFactory("smstome", func(config map[string]any) (SMSProvider, error) {
		return newSMSToMeClient(config), nil
	})
}

type smstoMeClient struct {
	cookie             string
	baseURL            string
	defaultService     string
	defaultCountry     string
	stateFile          string
	maxPagesPerCountry int
	requestTimeout     float64
	pollInterval       float64

	buyMaxAttempts    int
	buyRetryInterval  float64
	otpTimeoutSeconds int

	client *http.Client
	logFn  func(string)

	seenMu sync.Mutex
	seen   map[string]map[string]bool
}

func newSMSToMeClient(config map[string]any) *smstoMeClient {
	get := func(key string, def any) any { return configValue(config, key, def) }
	c := &smstoMeClient{seen: map[string]map[string]bool{}}
	c.cookie = pyText(get("smstome_cookie", ""))
	c.baseURL = strings.TrimRight(pyText(get("smstome_base_url", smstomeDefaultBaseURL)), "/")
	if c.baseURL == "" {
		c.baseURL = smstomeDefaultBaseURL
	}
	c.defaultService = "openai"
	c.defaultCountry = pyText(get("smstome_country_slugs", strings.Join(smstomeDefaultCountries, ",")))
	if c.defaultCountry == "" {
		c.defaultCountry = strings.Join(smstomeDefaultCountries, ",")
	}
	c.stateFile = pyText(get("smstome_state_file", "data/.smstome_phone_state.json"))
	if c.stateFile == "" {
		c.stateFile = "data/.smstome_phone_state.json"
	}
	maxPages := intValueDefault(get("smstome_sync_max_pages_per_country", 5), 5, 0)
	if maxPages < 1 {
		maxPages = 1
	}
	c.maxPagesPerCountry = maxPages
	c.requestTimeout = floatValueDefault(get("smstome_request_timeout", 20), 20, 0)
	if c.requestTimeout < 0.5 {
		c.requestTimeout = 0.5
	}
	c.pollInterval = floatValueDefault(get("smstome_poll_interval_seconds", 5), 5, 0)
	c.buyMaxAttempts = int(floatValueDefault(get("smstome_phone_attempts", 3), 3, 0))
	if c.buyMaxAttempts < 1 {
		c.buyMaxAttempts = 1
	}
	c.buyRetryInterval = floatValueDefault(get("smstome_buy_retry_interval", 2), 2, 0)
	c.otpTimeoutSeconds = int(floatValueDefault(get("smstome_otp_timeout_seconds", 120), 120, 0))
	if c.otpTimeoutSeconds < 1 {
		c.otpTimeoutSeconds = 1
	}
	c.client = newSMSHTTPClient(cfgSMSProxy(config), time.Duration(c.requestTimeout*float64(time.Second)))
	c.client.CheckRedirect = nil
	c.logFn = cfgLogFn(config)
	return c
}

func (c *smstoMeClient) ConfigurationError() string { return "" }

func (c *smstoMeClient) GetBalance() (float64, error) {
	return 0, errors.New("SMSToMe 不支持余额查询")
}

func smstoMeCountrySlugs(value string) []string {
	result := []string{}
	seen := map[string]bool{}
	for _, item := range regexp.MustCompile(`[\s,;|]+`).Split(value, -1) {
		slug := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(item)), "_", "-")
		if slug != "" && !seen[slug] {
			seen[slug] = true
			result = append(result, slug)
		}
	}
	return result
}

func (c *smstoMeClient) headers() map[string]string {
	h := map[string]string{
		"Accept":          "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		"Accept-Language": "en-US,en;q=0.9",
		"User-Agent":      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/123 Safari/537.36",
	}
	if c.cookie != "" {
		h["Cookie"] = c.cookie
	}
	return h
}

func (c *smstoMeClient) getHTML(rawURL string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return "", errors.New("SMSToMe 请求失败: " + redactPlain(err.Error(), c.cookie))
	}
	for k, v := range c.headers() {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", errors.New("SMSToMe 请求失败: " + redactPlain(err.Error(), c.cookie))
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, rerr := buf.ReadFrom(resp.Body); rerr != nil {
		return "", errors.New("SMSToMe 请求失败: " + redactPlain(rerr.Error(), c.cookie))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", errors.New("SMSToMe 请求失败: " + redactPlain(fmt.Sprintf("HTTP %d", resp.StatusCode), c.cookie))
	}
	body := buf.String()
	if strings.TrimSpace(body) == "" {
		return "", errors.New("SMSToMe 返回空页面")
	}
	return body, nil
}

var (
	smstomeAnchorRe  = regexp.MustCompile(`(?is)<article\b[^>]*>|</article\s*>|<a\b([^>]*)>(.*?)</a\s*>`)
	smstomeHrefRe    = regexp.MustCompile(`(?is)href\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	smstomeTagRe     = regexp.MustCompile(`(?is)<[^>]*>`)
	smstomeTableRe   = regexp.MustCompile(`(?is)<table\b[^>]*>(.*?)</table\s*>`)
	smstomeTrRe      = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</tr\s*>`)
	smstomeTdRe      = regexp.MustCompile(`(?is)<td\b[^>]*>(.*?)</td\s*>`)
	smstomeThRe      = regexp.MustCompile(`(?is)<th\b`)
	smstomeBreakRe   = regexp.MustCompile(`(?is)<(?:br|p|div)\b[^>]*>`)
	smstomeSpaceRe   = regexp.MustCompile(`\s+`)
	smstomePublishRe = regexp.MustCompile(`[\s-]`)
)

func normalizeHTMLText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func htmlToText(inner string) string {
	withBreaks := smstomeBreakRe.ReplaceAllString(inner, " ")
	withoutTags := smstomeTagRe.ReplaceAllString(withBreaks, " ")
	return normalizeHTMLText(html.UnescapeString(withoutTags))
}

type phoneEntry struct {
	Phone string
	Href  string
}

func parsePhoneEntries(page string) []phoneEntry {
	entries := []phoneEntry{}
	articleDepth := 0
	for _, match := range smstomeAnchorRe.FindAllStringSubmatch(page, -1) {
		full := strings.ToLower(match[0])
		switch {
		case strings.HasPrefix(full, "<article"):
			articleDepth++
		case strings.HasPrefix(full, "</article"):
			if articleDepth > 0 {
				articleDepth--
			}
		default:
			if articleDepth == 0 {
				continue
			}
			attrs := match[1]
			hrefMatch := smstomeHrefRe.FindStringSubmatch(attrs)
			href := ""
			if len(hrefMatch) > 0 {
				for i := 1; i < len(hrefMatch); i++ {
					if hrefMatch[i] != "" {
						href = hrefMatch[i]
						break
					}
				}
			}
			if !strings.Contains(href, "/phone/") {
				continue
			}
			phone := htmlToText(match[2])
			if phone != "" {
				entries = append(entries, phoneEntry{Phone: phone, Href: href})
			}
		}
	}
	return entries
}

func resolveURL(base, href string) string {
	baseU, err := url.Parse(base)
	if err != nil {
		return href
	}
	ref, err := url.Parse(href)
	if err != nil {
		return href
	}
	return baseU.ResolveReference(ref).String()
}

func parseSmsRows(page string) [][3]string {
	rows := [][3]string{}
	tableMatch := smstomeTableRe.FindStringSubmatch(page)
	if len(tableMatch) < 2 {
		return rows
	}
	tableBody := tableMatch[1]
	for _, tr := range smstomeTrRe.FindAllStringSubmatch(tableBody, -1) {
		rowHTML := tr[1]
		if smstomeThRe.MatchString(rowHTML) {
			continue
		}
		cells := []string{}
		for _, td := range smstomeTdRe.FindAllStringSubmatch(rowHTML, -1) {
			inner := smstomeBreakRe.ReplaceAllString(td[1], " ")
			inner = smstomeTagRe.ReplaceAllString(inner, " ")
			cells = append(cells, normalizeHTMLText(html.UnescapeString(inner)))
		}
		if len(cells) >= 3 && cells[2] != "" {
			rows = append(rows, [3]string{cells[0], cells[1], cells[2]})
		}
	}
	return rows
}

func (c *smstoMeClient) listPhoneEntries(slug string) ([]phoneEntry, error) {
	entries := []phoneEntry{}
	seen := map[string]bool{}
	base := c.baseURL + "/country/" + slug
	for page := 1; page <= c.maxPagesPerCountry; page++ {
		pageURL := base
		if page != 1 {
			pageURL = fmt.Sprintf("%s?page=%d", base, page)
		}
		text, err := c.getHTML(pageURL)
		if err != nil {
			return nil, err
		}
		parsed := parsePhoneEntries(text)
		newCount := 0
		for _, item := range parsed {
			if seen[item.Phone] {
				continue
			}
			seen[item.Phone] = true
			entries = append(entries, phoneEntry{Phone: item.Phone, Href: resolveURL(c.baseURL+"/", item.Href)})
			newCount++
		}
		if len(parsed) == 0 || (page > 1 && newCount == 0) {
			break
		}
	}
	return entries, nil
}

func (c *smstoMeClient) loadUsed() map[string]bool {
	used := map[string]bool{}
	raw, err := os.ReadFile(c.stateFile)
	if err != nil {
		return used
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var payload any
	if err := dec.Decode(&payload); err != nil {
		return used
	}
	var values []any
	switch p := payload.(type) {
	case map[string]any:
		if list, ok := p["used_numbers"].([]any); ok {
			values = list
		}
	case []any:
		values = p
	}
	for _, item := range values {
		text := pyText(item)
		if text != "" {
			used[text] = true
		}
	}
	return used
}

func (c *smstoMeClient) markUsed(phone string) {
	values := c.loadUsed()
	values[phone] = true
	_ = os.MkdirAll(filepath.Dir(c.stateFile), 0o755)
	list := make([]string, 0, len(values))
	for item := range values {
		list = append(list, item)
	}
	sort.Strings(list)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"used_numbers": list})
	content := strings.TrimRight(buf.String(), "\n")
	_ = os.WriteFile(c.stateFile, []byte(content), 0o644)
}

func (c *smstoMeClient) GetNumber(service, country string, options map[string]any) (SmsActivation, error) {
	slugs := smstoMeCountrySlugs(country)
	if len(slugs) == 0 {
		slugs = smstoMeCountrySlugs(c.defaultCountry)
	}
	if len(slugs) == 0 {
		slugs = append([]string{}, smstomeDefaultCountries...)
	}
	used := c.loadUsed()
	type candidate struct{ phone, slug, url string }
	candidates := []candidate{}
	for _, slug := range slugs {
		entries, err := c.listPhoneEntries(slug)
		if err != nil {
			return SmsActivation{}, err
		}
		for _, entry := range entries {
			if used[entry.Phone] {
				continue
			}
			candidates = append(candidates, candidate{entry.Phone, slug, entry.Href})
		}
	}
	if len(candidates) == 0 {
		return SmsActivation{}, errors.New("SMSToMe 当前国家暂无未使用号码 (NO_NUMBERS)")
	}
	chosen := candidates[rand.IntN(len(candidates))]
	c.markUsed(chosen.phone)
	if c.logFn != nil {
		c.logFn("SMSToMe 分配号码成功：country=" + chosen.slug)
	}
	svc := pyText(service)
	if svc == "" {
		svc = c.defaultService
	}
	return SmsActivation{
		ActivationID: chosen.url,
		PhoneNumber:  chosen.phone,
		Provider:     "smstome",
		Service:      svc,
		Country:      chosen.slug,
		Raw:          chosen.url,
		Metadata:     map[string]any{"detail_url": chosen.url},
	}, nil
}

func (c *smstoMeClient) messages(detailURL string) ([][3]string, error) {
	text, err := c.getHTML(detailURL)
	if err != nil {
		return nil, err
	}
	return parseSmsRows(text), nil
}

func smstomeFingerprint(message [3]string) string {
	return message[0] + "\t" + message[1] + "\t" + message[2]
}

// MarkSMSSent records the current inbox as baseline (Python mark_sms_sent).
func (c *smstoMeClient) MarkSMSSent(activationID string) (string, error) {
	activationID = pyText(activationID)
	messages, err := c.messages(activationID)
	if err != nil {
		return "", err
	}
	seenSet := map[string]bool{}
	for _, message := range messages {
		seenSet[smstomeFingerprint(message)] = true
	}
	c.seenMu.Lock()
	c.seen[activationID] = seenSet
	c.seenMu.Unlock()
	return "BASELINE_RECORDED", nil
}

func (c *smstoMeClient) GetStatus(activationID string) (SmsStatus, error) {
	activationID = pyText(activationID)
	messages, err := c.messages(activationID)
	if err != nil {
		return SmsStatus{}, err
	}
	c.seenMu.Lock()
	seen := c.seen[activationID]
	if seen == nil {
		seen = map[string]bool{}
		c.seen[activationID] = seen
	}
	c.seenMu.Unlock()
	for _, message := range messages {
		fingerprint := smstomeFingerprint(message)
		c.seenMu.Lock()
		already := seen[fingerprint]
		seen[fingerprint] = true
		c.seenMu.Unlock()
		if already {
			continue
		}
		// Python regex allows separators between every digit.
		if code := findSeparatedCode(message[2]); code != "" {
			return SmsStatus{
				Status: "ok", Code: code, Raw: message[2],
				Metadata: map[string]any{"sender": message[0], "received": message[1]},
			}, nil
		}
	}
	return SmsStatus{Status: "waiting", Raw: fmt.Sprintf("messages=%d", len(messages))}, nil
}

func (c *smstoMeClient) SetStatus(activationID string, status string) (string, error) {
	value := strings.TrimSpace(status)
	switch value {
	case "1", "3", "6", "8":
		return "ACKNOWLEDGED", nil
	}
	return "", errors.New("SMSToMe 不支持状态码: " + status)
}

func (c *smstoMeClient) TestConnection() map[string]any {
	slugs := smstoMeCountrySlugs(c.defaultCountry)
	if len(slugs) == 0 {
		slugs = append([]string{}, smstomeDefaultCountries...)
	}
	slug := slugs[0]
	entries, err := c.listPhoneEntries(slug)
	if err != nil {
		return map[string]any{"ok": false, "error": "SMSToMe 连接失败: " + err.Error()}
	}
	count := len(entries)
	label := smstomeCountryLabels[slug]
	if label == "" {
		label = slug
	}
	return map[string]any{
		"message":   fmt.Sprintf("SMSToMe 连接成功，%s 当前发现 %d 个号码", label, count),
		"available": count,
	}
}

func (c *smstoMeClient) ListCountryOptions() ([]map[string]any, error) {
	options := []map[string]any{}
	for _, slug := range smstomeDefaultCountries {
		label := smstomeCountryLabels[slug]
		if label == "" {
			label = slug
		}
		region := smstomeCountryRegions[slug]
		if region == "" {
			region = slug
		}
		options = append(options, map[string]any{
			"value":          slug,
			"label":          fmt.Sprintf("%s (%s)", label, region),
			"english_name":   label,
			"localized_name": "",
			"region_code":    smstomeCountryRegions[slug],
			"dial_code":      "",
		})
	}
	return options, nil
}

func (c *smstoMeClient) ListServiceOptions() ([]map[string]any, error) {
	return []map[string]any{{"value": "openai", "label": "OpenAI / ChatGPT (openai)"}}, nil
}
