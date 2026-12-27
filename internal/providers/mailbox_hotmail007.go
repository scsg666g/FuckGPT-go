package providers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
)

const defaultHotmail007BaseURL = "https://hotmail007.com/api"

var defaultHotmail007Folders = []string{"inbox", "junkemail"}
var permanentMailboxErrorMarkers = []string{"code=27006", "mail authentication failed"}

// Hotmail007BuyError mirrors core.hotmail007_mailbox.Hotmail007BuyError.
type Hotmail007BuyError struct {
	ProductID string
	Message   string
}

func (e *Hotmail007BuyError) Error() string { return e.Message }

// Hotmail007AccountEntry mirrors core.hotmail007_mailbox.Hotmail007AccountEntry.
type Hotmail007AccountEntry struct {
	Email        string
	Password     string
	RefreshToken string
	ClientID     string
	Raw          string
}

func (e Hotmail007AccountEntry) Key() string { return strings.ToLower(strings.TrimSpace(e.Email)) }

func (e Hotmail007AccountEntry) APIAccount() string {
	return e.Email + ":" + e.Password + ":" + e.RefreshToken + ":" + e.ClientID
}

func (e Hotmail007AccountEntry) credentials() map[string]any {
	return map[string]any{
		"email":         e.Email,
		"password":      e.Password,
		"refresh_token": e.RefreshToken,
		"client_id":     e.ClientID,
		"api_account":   e.APIAccount(),
	}
}

// ParseHotmail007Account mirrors parse_hotmail007_account.
func ParseHotmail007Account(value any) (Hotmail007AccountEntry, error) {
	raw := strings.Trim(strings.TrimSpace(strAny(value)), "\ufeff")
	if raw == "" {
		return Hotmail007AccountEntry{}, errors.New("Hotmail007 返回了空账号")
	}
	separators := []string{"|", "\t", ",", "，"}
	var parts []string
	if strings.Contains(raw, "----") {
		for _, p := range strings.Split(raw, "----") {
			parts = append(parts, strings.TrimSpace(p))
		}
	} else {
		for _, sep := range separators {
			if strings.Contains(raw, sep) {
				for _, p := range strings.Split(raw, sep) {
					parts = append(parts, strings.TrimSpace(p))
				}
				break
			}
		}
		if len(parts) == 0 {
			for _, p := range strings.SplitN(raw, ":", 4) {
				parts = append(parts, strings.TrimSpace(p))
			}
		}
	}
	if len(parts) < 4 || !strings.Contains(parts[0], "@") {
		return Hotmail007AccountEntry{}, errors.New("Hotmail007 账号格式无效，应为 email:password:refreshToken:clientId")
	}
	return Hotmail007AccountEntry{
		Email:        parts[0],
		Password:     parts[1],
		RefreshToken: parts[2],
		ClientID:     parts[3],
		Raw:          raw,
	}, nil
}

var hotmailSplitRe = regexp.MustCompile(`[,，\s]+`)

func splitProductIDs(value any) []string {
	out := []string{}
	for _, item := range hotmailSplitRe.Split(strings.TrimSpace(strAny(value)), -1) {
		productID := strings.TrimSpace(item)
		if productID == "" {
			continue
		}
		seen := false
		for _, existing := range out {
			if existing == productID {
				seen = true
				break
			}
		}
		if !seen {
			out = append(out, productID)
		}
	}
	return out
}

func splitFolders(value any) []string {
	raw := strings.TrimSpace(strAny(value))
	if raw == "" {
		return append([]string{}, defaultHotmail007Folders...)
	}
	folders := []string{}
	for _, item := range hotmailSplitRe.Split(raw, -1) {
		folder := strings.ToLower(strings.TrimSpace(item))
		if folder != "inbox" && folder != "junkemail" {
			continue
		}
		seen := false
		for _, existing := range folders {
			if existing == folder {
				seen = true
				break
			}
		}
		if !seen {
			folders = append(folders, folder)
		}
	}
	if len(folders) == 0 {
		return append([]string{}, defaultHotmail007Folders...)
	}
	return folders
}

func isPermanentMailboxError(err error) bool {
	if err == nil {
		return false
	}
	value := strings.ToLower(strings.TrimSpace(err.Error()))
	if value == "" {
		return false
	}
	for _, marker := range permanentMailboxErrorMarkers {
		if strings.Contains(value, marker) {
			return true
		}
	}
	return false
}

// Hotmail007Mailbox mirrors core.hotmail007_mailbox.Hotmail007Mailbox.
type Hotmail007Mailbox struct {
	cancelState
	ClientKey      string
	ProductIDs     []string
	ProductID      string
	BaseURL        string
	BuyQuantity    int
	BuyMaxAttempts int
	RequestTimeout float64
	Folders        []string
	Proxy          string
	client         *http.Client

	mu                  sync.Mutex
	wakeCh              chan struct{}
	cache               []Hotmail007AccountEntry
	prefetchEnabled     bool
	prefetchTotal       int
	prefetchReserved    int
	prefetchDelivered   int
	prefetchQueueMax    int
	prefetchConcurrency int
	prefetchStop        bool
	prefetchActive      int
	prefetchErrors      []string
	prefetchWorkers     int
	prefetchWG          sync.WaitGroup
}

// NewHotmail007Mailbox constructs a Hotmail007 driver from resolved config.
func NewHotmail007Mailbox(clientKey, productID, baseURL string, buyQuantity, buyMaxAttempts int, requestTimeout float64, folders, includeJunk any, proxy string, logFn func(string)) *Hotmail007Mailbox {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultHotmail007BaseURL
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/"
	if buyQuantity < 1 {
		buyQuantity = 1
	}
	if buyQuantity > 50 {
		buyQuantity = 50
	}
	if buyMaxAttempts < 1 {
		buyMaxAttempts = 1
	}
	if requestTimeout < 0.5 {
		requestTimeout = 0.5
	}
	productIDs := splitProductIDs(productID)
	firstProduct := ""
	if len(productIDs) > 0 {
		firstProduct = productIDs[0]
	}
	resolvedFolders := splitFolders(folders)
	if !truthyAny(includeJunk) {
		filtered := []string{}
		for _, folder := range resolvedFolders {
			if folder != "junkemail" {
				filtered = append(filtered, folder)
			}
		}
		if len(filtered) == 0 {
			filtered = []string{"inbox"}
		}
		resolvedFolders = filtered
	}
	m := &Hotmail007Mailbox{
		ClientKey:      strings.TrimSpace(clientKey),
		ProductIDs:     productIDs,
		ProductID:      firstProduct,
		BaseURL:        base,
		BuyQuantity:    buyQuantity,
		BuyMaxAttempts: buyMaxAttempts,
		RequestTimeout: requestTimeout,
		Folders:        resolvedFolders,
		Proxy:          proxy,
		client:         newProxyHTTPClient(proxy, 0, nil),
		wakeCh:         make(chan struct{}),
	}
	m.logFn = logFn
	return m
}

func (m *Hotmail007Mailbox) broadcastLocked() {
	close(m.wakeCh)
	m.wakeCh = make(chan struct{})
}

func (m *Hotmail007Mailbox) urlFor(path string) string {
	return m.BaseURL + strings.TrimLeft(path, "/")
}

func (m *Hotmail007Mailbox) getJSON(path string, params url.Values) (map[string]any, error) {
	u := m.urlFor(path)
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(m.RequestTimeout*float64(time.Second)))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "FuckGPT/hotmail007")
	client := m.client
	if client == nil {
		client = newProxyHTTPClient(m.Proxy, 0, nil)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil || payload == nil {
		return nil, errors.New("Hotmail007 返回的内容不是 JSON 对象")
	}
	return payload, nil
}

func hotmailEnsureSuccess(payload map[string]any, action string) (any, error) {
	codeDisplay := any(0)
	codeIsZero := true
	if rawCode, ok := payload["code"]; ok && rawCode != nil {
		text := strings.TrimSpace(core.Str(rawCode))
		if text != "" {
			if n, err := strconv.Atoi(text); err == nil {
				codeDisplay = n
				codeIsZero = n == 0
			} else if f, err := strconv.ParseFloat(text, 64); err == nil {
				codeDisplay = rawCode
				codeIsZero = int(f) == 0 && f == float64(int(f))
			} else {
				codeDisplay = rawCode
				codeIsZero = false
			}
		}
	}
	if truthyAny(payload["success"]) && codeIsZero {
		return payload["data"], nil
	}
	message := strings.TrimSpace(strAny(payload["message"]))
	if message == "" {
		message = "unknown"
	}
	return nil, fmt.Errorf("Hotmail007 %s失败: code=%v, message=%s", action, codeDisplay, message)
}

func (m *Hotmail007Mailbox) buyOnce(quantity int) (string, []Hotmail007AccountEntry, error) {
	if m.ClientKey == "" {
		return "", nil, &Hotmail007BuyError{ProductID: "", Message: "Hotmail007 clientKey 未配置"}
	}
	if len(m.ProductIDs) == 0 {
		return "", nil, &Hotmail007BuyError{ProductID: "", Message: "Hotmail007 productId 未配置"}
	}
	productID := m.ProductIDs[rand.IntN(len(m.ProductIDs))]
	if quantity < 1 {
		quantity = 1
	}
	if quantity > 50 {
		quantity = 50
	}
	params := url.Values{}
	params.Set("clientKey", m.ClientKey)
	params.Set("productId", productID)
	params.Set("quantity", strconv.Itoa(quantity))
	payload, err := m.getJSON("/open/buy", params)
	if err != nil {
		return "", nil, &Hotmail007BuyError{ProductID: productID, Message: strings.TrimSpace(err.Error())}
	}
	data, err := hotmailEnsureSuccess(payload, "购买")
	if err != nil {
		return "", nil, &Hotmail007BuyError{ProductID: productID, Message: err.Error()}
	}
	rawAccounts := []any{}
	switch node := data.(type) {
	case map[string]any:
		if list, ok := node["accounts"].([]any); ok {
			rawAccounts = list
		}
	case []any:
		rawAccounts = node
	}
	if len(rawAccounts) == 0 {
		return "", nil, &Hotmail007BuyError{ProductID: productID, Message: "Hotmail007 购买成功但未返回账号"}
	}
	accounts := []Hotmail007AccountEntry{}
	for _, item := range rawAccounts {
		entry, perr := ParseHotmail007Account(item)
		if perr != nil {
			return "", nil, &Hotmail007BuyError{ProductID: productID, Message: perr.Error()}
		}
		accounts = append(accounts, entry)
	}
	return productID, accounts, nil
}

func (m *Hotmail007Mailbox) buyBatchUntilSuccess(quantity *int) ([]Hotmail007AccountEntry, error) {
	requestedQuantity := m.BuyQuantity
	if quantity != nil {
		requestedQuantity = *quantity
	}
	if requestedQuantity < 1 {
		requestedQuantity = 1
	}
	if requestedQuantity > 50 {
		requestedQuantity = 50
	}
	lastError := ""
	attemptsMade := 0
	if err := m.raiseIfCancelled(); err != nil {
		return nil, err
	}
	timeoutText := strconv.FormatFloat(m.RequestTimeout, 'g', -1, 64)
	m.log(fmt.Sprintf("Hotmail007 开始循环购买邮箱（productId=%s, quantity=%d, max_attempts=%d, request_timeout=%ss）",
		strings.Join(m.ProductIDs, ","), requestedQuantity, m.BuyMaxAttempts, timeoutText))
	for attempt := 1; attempt <= m.BuyMaxAttempts; attempt++ {
		if err := m.raiseIfCancelled(); err != nil {
			return nil, err
		}
		attemptsMade = attempt
		productID, entries, err := m.buyOnce(requestedQuantity)
		if err == nil && len(entries) == 0 {
			err = errors.New("Hotmail007 购买成功但未返回账号")
		}
		if err == nil {
			returned := entries
			if len(returned) > requestedQuantity {
				returned = returned[:requestedQuantity]
			}
			if len(returned) == 1 {
				m.log(fmt.Sprintf("Hotmail007 购买成功：第 %d 次尝试，productId=%s，获得邮箱 %s", attempt, productID, returned[0].Email))
			} else {
				m.log(fmt.Sprintf("Hotmail007 购买成功：第 %d 次尝试，productId=%s，获得 %d 个邮箱", attempt, productID, len(returned)))
			}
			return returned, nil
		}
		lastError = strings.TrimSpace(err.Error())
		if lastError == "" {
			lastError = "error"
		}
		productPart := ""
		var buyErr *Hotmail007BuyError
		if errors.As(err, &buyErr) && buyErr.ProductID != "" {
			productPart = "，productId=" + buyErr.ProductID
		}
		if attempt <= 3 || attempt%25 == 0 {
			m.log(fmt.Sprintf("Hotmail007 第 %d 次购买未成功%s：%s", attempt, productPart, lastError))
		}
	}
	m.log(fmt.Sprintf("Hotmail007 循环购买失败：已达到最大尝试次数 %d 次，最后错误：%s", attemptsMade, firstNonEmptyStr(lastError, "none")))
	return nil, fmt.Errorf("Hotmail007 循环购买失败: attempts=%d, last_error=%s", attemptsMade, firstNonEmptyStr(lastError, "none"))
}

func (m *Hotmail007Mailbox) buyUntilSuccess() (Hotmail007AccountEntry, error) {
	entries, err := m.buyBatchUntilSuccess(&m.BuyQuantity)
	if err != nil {
		return Hotmail007AccountEntry{}, err
	}
	entry := entries[0]
	if len(entries) > 1 {
		m.mu.Lock()
		m.cache = append(m.cache, entries[1:]...)
		m.mu.Unlock()
	}
	extra := ""
	if len(entries) > 1 {
		extra = fmt.Sprintf("，缓存剩余 %d 个", len(entries)-1)
	}
	m.log(fmt.Sprintf("Hotmail007 获得邮箱 %s%s", entry.Email, extra))
	return entry, nil
}

func (m *Hotmail007Mailbox) prefetchInflightLocked() int {
	v := m.prefetchReserved - m.prefetchDelivered - len(m.cache)
	if v < 0 {
		return 0
	}
	return v
}

func (m *Hotmail007Mailbox) prefetchAvailableSlotsLocked() int {
	v := m.prefetchQueueMax - len(m.cache) - m.prefetchInflightLocked()
	if v < 0 {
		return 0
	}
	return v
}

// ConfigurePrefetch mirrors Hotmail007Mailbox.configure_prefetch.
func (m *Hotmail007Mailbox) ConfigurePrefetch(totalNeeded, buyConcurrency, queueMax int) {
	if totalNeeded <= 1 {
		return
	}
	if buyConcurrency < 1 {
		buyConcurrency = 1
	}
	if buyConcurrency > 20 {
		buyConcurrency = 20
	}
	if queueMax <= 0 {
		queueMax = buyConcurrency
	}
	if queueMax < 1 {
		queueMax = 1
	}
	if queueMax > 100 {
		queueMax = 100
	}
	workerCount := buyConcurrency
	if totalNeeded < workerCount {
		workerCount = totalNeeded
	}
	m.mu.Lock()
	if m.prefetchEnabled {
		m.mu.Unlock()
		return
	}
	m.prefetchEnabled = true
	m.prefetchTotal = totalNeeded
	m.prefetchReserved = 0
	m.prefetchDelivered = 0
	m.prefetchQueueMax = queueMax
	m.prefetchConcurrency = workerCount
	m.prefetchStop = false
	m.prefetchActive = 0
	m.prefetchErrors = nil
	m.log(fmt.Sprintf("Hotmail007 预取已启用：需求 %d 个，买号并发 %d，队列上限 %d", totalNeeded, workerCount, queueMax))
	m.ensurePrefetchWorkersLocked()
	m.mu.Unlock()
}

func (m *Hotmail007Mailbox) ensurePrefetchWorkersLocked() {
	desired := 0
	if m.prefetchTotal > 0 {
		remaining := m.prefetchTotal - m.prefetchDelivered
		if remaining < 1 {
			remaining = 1
		}
		desired = m.prefetchConcurrency
		if desired < 1 {
			desired = 1
		}
		if desired > remaining {
			desired = remaining
		}
	}
	for m.prefetchWorkers < desired {
		m.prefetchWorkers++
		m.prefetchWG.Add(1)
		go m.prefetchWorker()
	}
}

func (m *Hotmail007Mailbox) prefetchWorker() {
	defer m.prefetchWG.Done()
	defer func() {
		m.mu.Lock()
		m.prefetchWorkers--
		m.broadcastLocked()
		m.mu.Unlock()
	}()
	for {
		quantity := 0
		for {
			m.mu.Lock()
			if m.prefetchStop || m.isCancelRequested() {
				m.mu.Unlock()
				return
			}
			remaining := m.prefetchTotal - m.prefetchReserved
			slots := m.prefetchAvailableSlotsLocked()
			if remaining > 0 && slots > 0 {
				quantity = m.BuyQuantity
				if remaining < quantity {
					quantity = remaining
				}
				if slots < quantity {
					quantity = slots
				}
				m.prefetchReserved += quantity
				m.prefetchActive++
				m.mu.Unlock()
				break
			}
			ch := m.wakeCh
			m.mu.Unlock()
			select {
			case <-ch:
			case <-time.After(time.Second):
			}
		}
		entries, err := m.buyBatchUntilSuccess(&quantity)
		if err != nil {
			errorText := strings.TrimSpace(err.Error())
			if errorText == "" {
				errorText = "error"
			}
			m.mu.Lock()
			m.prefetchReserved -= quantity
			m.prefetchActive--
			m.prefetchErrors = append(m.prefetchErrors, errorText)
			m.log("Hotmail007 预取失败：" + errorText)
			m.broadcastLocked()
			m.mu.Unlock()
			return
		}
		if len(entries) > quantity {
			entries = entries[:quantity]
		}
		missing := quantity - len(entries)
		if missing < 0 {
			missing = 0
		}
		m.mu.Lock()
		if missing > 0 {
			m.prefetchReserved -= missing
		}
		m.cache = append(m.cache, entries...)
		m.prefetchActive--
		if len(entries) > 0 {
			m.log(fmt.Sprintf("Hotmail007 预取入队 %d 个，当前队列 %d 个", len(entries), len(m.cache)))
		}
		m.broadcastLocked()
		m.mu.Unlock()
	}
}

// ShutdownPrefetch mirrors Hotmail007Mailbox.shutdown_prefetch.
func (m *Hotmail007Mailbox) ShutdownPrefetch() {
	m.mu.Lock()
	m.prefetchStop = true
	m.broadcastLocked()
	m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		m.prefetchWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

// SetLogger mirrors Hotmail007Mailbox.set_logger.
func (m *Hotmail007Mailbox) SetLogger(logFn func(string)) {
	m.cancelState.mu.Lock()
	m.logFn = logFn
	m.cancelState.mu.Unlock()
}

// PeekEmail implements PeekableMailbox.
func (m *Hotmail007Mailbox) PeekEmail() (string, error) {
	return "Hotmail007 将在注册开始时循环购买邮箱", nil
}

// GetEmail implements Mailbox.
func (m *Hotmail007Mailbox) GetEmail() (MailboxAccount, error) {
	var entry Hotmail007AccountEntry
	m.mu.Lock()
	if m.prefetchEnabled {
		for len(m.cache) == 0 {
			if err := m.raiseIfCancelled(); err != nil {
				m.mu.Unlock()
				return MailboxAccount{}, err
			}
			if m.prefetchStop {
				m.mu.Unlock()
				return MailboxAccount{}, errors.New("Hotmail007 预取已停止")
			}
			if m.prefetchActive == 0 && len(m.prefetchErrors) > 0 {
				last := m.prefetchErrors[len(m.prefetchErrors)-1]
				m.mu.Unlock()
				return MailboxAccount{}, fmt.Errorf("Hotmail007 预取失败: %s", last)
			}
			if m.prefetchDelivered >= m.prefetchTotal && m.prefetchInflightLocked() <= 0 {
				m.prefetchTotal++
			}
			m.ensurePrefetchWorkersLocked()
			m.broadcastLocked()
			ch := m.wakeCh
			m.mu.Unlock()
			select {
			case <-ch:
			case <-time.After(time.Second):
			}
			m.mu.Lock()
		}
		entry = m.cache[0]
		m.cache = m.cache[1:]
		m.prefetchDelivered++
		m.broadcastLocked()
		m.mu.Unlock()
	} else {
		if len(m.cache) > 0 {
			entry = m.cache[0]
			m.cache = m.cache[1:]
			m.mu.Unlock()
		} else {
			m.mu.Unlock()
			var err error
			entry, err = m.buyUntilSuccess()
			if err != nil {
				return MailboxAccount{}, err
			}
		}
	}
	issuedAt := time.Now().Unix()
	m.log(fmt.Sprintf("Hotmail007 邮箱已分配：%s", entry.Email))
	credentials := entry.credentials()
	providerMeta := map[string]any{
		"source":     "hotmail007",
		"product_id": m.ProductID,
		"issued_at":  issuedAt,
	}
	return MailboxAccount{
		Email:     entry.Email,
		AccountID: entry.Key(),
		Extra: map[string]any{
			"provider_account": map[string]any{
				"provider_type":    "mailbox",
				"provider_name":    "hotmail007",
				"login_identifier": entry.Email,
				"display_name":     entry.Email,
				"credentials":      credentials,
				"metadata":         copyAnyMap(providerMeta),
			},
			"provider_resource": map[string]any{
				"provider_type":       "mailbox",
				"provider_name":       "hotmail007",
				"resource_type":       "mailbox",
				"resource_identifier": entry.Key(),
				"handle":              entry.Email,
				"display_name":        entry.Email,
				"metadata": map[string]any{
					"email":      entry.Email,
					"source":     "hotmail007",
					"product_id": m.ProductID,
					"issued_at":  issuedAt,
				},
			},
		},
	}, nil
}

func copyAnyMap(src map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range src {
		out[k] = v
	}
	return out
}

func (m *Hotmail007Mailbox) entryForAccount(account MailboxAccount) (Hotmail007AccountEntry, error) {
	providerAccount := mapFromAny(account.Extra["provider_account"])
	credentials := mapFromAny(providerAccount["credentials"])
	if len(credentials) > 0 {
		apiAccount := strings.TrimSpace(textAny(credentials["api_account"]))
		if apiAccount != "" {
			return ParseHotmail007Account(apiAccount)
		}
		raw := strings.Join([]string{
			strAny(credentials["email"]), strAny(credentials["password"]),
			strAny(credentials["refresh_token"]), strAny(credentials["client_id"]),
		}, ":")
		return ParseHotmail007Account(raw)
	}
	return Hotmail007AccountEntry{}, fmt.Errorf("Hotmail007 未找到账号凭据: %s", account.Email)
}

func hotmailMailText(m map[string]any) string {
	return strings.Join([]string{strAny(m["subject"]), strAny(m["text"]), html.UnescapeString(strAny(m["html"]))}, " ")
}

func hotmailMailSignature(m map[string]any) string {
	material := strings.Join([]string{
		strAny(m["receivedAt"]), strAny(m["from"]), strAny(m["subject"]), strAny(m["text"]), strAny(m["html"]),
	}, "|")
	sum := sha256.Sum256([]byte(material))
	return hex.EncodeToString(sum[:])
}

func (m *Hotmail007Mailbox) latestMail(entry Hotmail007AccountEntry, folder string, startTimestamp int64) map[string]any {
	params := url.Values{}
	params.Set("clientKey", m.ClientKey)
	params.Set("account", entry.APIAccount())
	params.Set("folder", folder)
	if startTimestamp > 0 {
		params.Set("start_timestamp", strconv.FormatInt(startTimestamp, 10))
	}
	payload, err := m.getJSON("/open/mail/latest", params)
	if err != nil {
		return map[string]any{"__error": err.Error()}
	}
	data, err := hotmailEnsureSuccess(payload, "取件")
	if err != nil {
		return map[string]any{"__error": err.Error()}
	}
	if mm, ok := data.(map[string]any); ok && len(mm) > 0 {
		return mm
	}
	return nil
}

func (m *Hotmail007Mailbox) latestMails(entry Hotmail007AccountEntry, startTimestamp int64, logAttempt bool) ([]map[string]any, error) {
	mails := []map[string]any{}
	lastError := ""
	for _, folder := range m.Folders {
		if logAttempt {
			m.log(fmt.Sprintf("Hotmail007 正在取件：%s / %s", entry.Email, folder))
		}
		mail := m.latestMail(entry, folder, startTimestamp)
		if mail != nil {
			if errText, hasErr := mail["__error"].(string); hasErr {
				lastError = strings.TrimSpace(errText)
				if logAttempt {
					m.log(fmt.Sprintf("Hotmail007 取件失败：%s / %s，%s", entry.Email, folder, lastError))
				}
				continue
			}
			copied := copyAnyMap(mail)
			copied["_folder"] = folder
			mails = append(mails, copied)
			subject := strings.TrimSpace(strAny(mail["subject"]))
			extra := ""
			if subject != "" {
				runes := []rune(subject)
				if len(runes) > 80 {
					subject = string(runes[:80])
				}
				extra = "，主题：" + subject
			}
			if logAttempt {
				m.log(fmt.Sprintf("Hotmail007 取件成功：%s / %s%s", entry.Email, folder, extra))
			}
		}
	}
	if len(mails) == 0 && lastError != "" {
		return nil, errors.New(lastError)
	}
	return mails, nil
}

func issuedAtOf(account MailboxAccount) int64 {
	providerAccount := mapFromAny(account.Extra["provider_account"])
	metadata := mapFromAny(providerAccount["metadata"])
	return int64(intValueAny(metadata["issued_at"], 0, 0, nil))
}

// GetCurrentIDs implements Mailbox.
func (m *Hotmail007Mailbox) GetCurrentIDs(account MailboxAccount) (map[string]bool, error) {
	out := map[string]bool{}
	entry, err := m.entryForAccount(account)
	if err != nil {
		return out, nil
	}
	mails, err := m.latestMails(entry, issuedAtOf(account), false)
	if err != nil {
		return out, nil
	}
	for _, mail := range mails {
		out[hotmailMailSignature(mail)] = true
	}
	return out, nil
}

// ListMessages implements Mailbox.
func (m *Hotmail007Mailbox) ListMessages(account MailboxAccount, limit int) ([]map[string]any, error) {
	if limit < 1 || limit > 50 {
		if limit < 1 {
			limit = 1
		} else {
			limit = 50
		}
	}
	entry, err := m.entryForAccount(account)
	if err != nil {
		return nil, err
	}
	mails, err := m.latestMails(entry, issuedAtOf(account), true)
	if err != nil {
		return nil, err
	}
	messages := []map[string]any{}
	for _, mail := range mails {
		text := hotmailMailText(mail)
		previewRunes := []rune(text)
		if len(previewRunes) > 1000 {
			previewRunes = previewRunes[:1000]
		}
		code := ExtractCode(map[string]any{
			"subject": mail["subject"], "text": mail["text"], "html": mail["html"],
		}, text, "")
		to := []any{}
		if account.Email != "" {
			to = []any{account.Email}
		}
		messages = append(messages, map[string]any{
			"id":          hotmailMailSignature(mail),
			"subject":     strAny(mail["subject"]),
			"from":        strAny(mail["from"]),
			"to":          to,
			"received_at": firstNonEmptyStr(strAny(mail["receivedAt"]), strAny(mail["received_at"])),
			"preview":     string(previewRunes),
			"code":        code,
			"link":        ExtractVerificationLink(text, ""),
			"folder":      strAny(mail["_folder"]),
			"provider":    "hotmail007",
		})
		if len(messages) >= limit {
			break
		}
	}
	return messages, nil
}

// WaitForCode implements Mailbox.
func (m *Hotmail007Mailbox) WaitForCode(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool, codePattern string) (string, error) {
	entry, err := m.entryForAccount(account)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for k, v := range beforeIDs {
		if v {
			seen[k] = true
		}
	}
	if timeout < 1 {
		timeout = 1
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	lastError := ""
	startTimestamp := issuedAtOf(account)
	attempt := 0
	pattern := codePattern
	if pattern == "" {
		pattern = DefaultCodePattern
	}
	m.log(fmt.Sprintf("Hotmail007 开始等待验证码：%s，文件夹=%s", account.Email, strings.Join(m.Folders, ",")))
	for time.Now().Before(deadline) {
		if cerr := m.raiseIfCancelled(); cerr != nil {
			return "", cerr
		}
		attempt++
		logAttempt := attempt <= 3 || attempt%25 == 0
		mails, merr := m.latestMails(entry, startTimestamp, logAttempt)
		if merr != nil {
			lastError = strings.TrimSpace(merr.Error())
			if logAttempt {
				m.log(fmt.Sprintf("Hotmail007 第 %d 次取验证码未成功：%s", attempt, lastError))
			}
			if isPermanentMailboxError(merr) {
				m.log(fmt.Sprintf("Hotmail007 邮箱认证已失效，停止等待验证码：%s", account.Email))
				return "", fmt.Errorf("Hotmail007 邮箱认证失败: %s", lastError)
			}
			remaining := time.Until(deadline)
			if remaining > 0 {
				sleep := time.Second
				if remaining < sleep {
					sleep = remaining
				}
				time.Sleep(sleep)
			}
			continue
		}
		for _, mail := range mails {
			signature := hotmailMailSignature(mail)
			if seen[signature] {
				continue
			}
			seen[signature] = true
			text := hotmailMailText(mail)
			if keyword != "" && !strings.Contains(strings.ToLower(text), strings.ToLower(keyword)) {
				continue
			}
			code := ExtractCode(map[string]any{
				"subject": mail["subject"], "text": mail["text"], "html": mail["html"],
			}, text, pattern)
			if code != "" {
				m.log(fmt.Sprintf("Hotmail007 获取验证码成功：%s", account.Email))
				return code, nil
			}
		}
		if logAttempt {
			m.log(fmt.Sprintf("Hotmail007 第 %d 次取验证码未发现新验证码", attempt))
		}
		remaining := time.Until(deadline)
		if remaining > 0 {
			sleep := time.Second
			if remaining < sleep {
				sleep = remaining
			}
			time.Sleep(sleep)
		}
	}
	m.log(fmt.Sprintf("Hotmail007 等待验证码超时：%s，最后错误：%s", account.Email, firstNonEmptyStr(lastError, "none")))
	suffix := ""
	if lastError != "" {
		suffix = "，最后错误: " + lastError
	}
	return "", &MailboxCodeTimeoutError{Message: fmt.Sprintf("等待 Hotmail007 验证码超时 (%ds)%s", timeout, suffix)}
}

// WaitForLink implements Mailbox.
func (m *Hotmail007Mailbox) WaitForLink(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool) (string, error) {
	entry, err := m.entryForAccount(account)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for k, v := range beforeIDs {
		if v {
			seen[k] = true
		}
	}
	if timeout < 1 {
		timeout = 1
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	lastError := ""
	startTimestamp := issuedAtOf(account)
	attempt := 0
	m.log(fmt.Sprintf("Hotmail007 开始等待验证链接：%s，文件夹=%s", account.Email, strings.Join(m.Folders, ",")))
	for time.Now().Before(deadline) {
		if cerr := m.raiseIfCancelled(); cerr != nil {
			return "", cerr
		}
		attempt++
		logAttempt := attempt <= 3 || attempt%25 == 0
		mails, merr := m.latestMails(entry, startTimestamp, logAttempt)
		if merr != nil {
			lastError = strings.TrimSpace(merr.Error())
			if logAttempt {
				m.log(fmt.Sprintf("Hotmail007 第 %d 次取验证链接未成功：%s", attempt, lastError))
			}
			if isPermanentMailboxError(merr) {
				m.log(fmt.Sprintf("Hotmail007 邮箱认证已失效，停止等待验证链接：%s", account.Email))
				return "", fmt.Errorf("Hotmail007 邮箱认证失败: %s", lastError)
			}
			remaining := time.Until(deadline)
			if remaining > 0 {
				sleep := time.Second
				if remaining < sleep {
					sleep = remaining
				}
				time.Sleep(sleep)
			}
			continue
		}
		for _, mail := range mails {
			signature := hotmailMailSignature(mail)
			if seen[signature] {
				continue
			}
			seen[signature] = true
			link := ExtractVerificationLink(hotmailMailText(mail), keyword)
			if link != "" {
				m.log(fmt.Sprintf("Hotmail007 获取验证链接成功：%s", account.Email))
				return link, nil
			}
		}
		if logAttempt {
			m.log(fmt.Sprintf("Hotmail007 第 %d 次取验证链接未发现新链接", attempt))
		}
		remaining := time.Until(deadline)
		if remaining > 0 {
			sleep := time.Second
			if remaining < sleep {
				sleep = remaining
			}
			time.Sleep(sleep)
		}
	}
	m.log(fmt.Sprintf("Hotmail007 等待验证链接超时：%s，最后错误：%s", account.Email, firstNonEmptyStr(lastError, "none")))
	suffix := ""
	if lastError != "" {
		suffix = "，最后错误: " + lastError
	}
	return "", fmt.Errorf("等待 Hotmail007 验证链接超时 (%ds)%s", timeout, suffix)
}

func init() {
	RegisterMailboxFactory("hotmail007", func(extra map[string]any, proxy string) (Mailbox, error) {
		buyQty := intValueAny(extra["hotmail007_buy_quantity"], 1, 1, intPtr(50))
		maxAttempts := intValueAny(extra["hotmail007_buy_max_attempts"], 200, 1, nil)
		timeout := floatValueAny(extra["hotmail007_request_timeout"], 8, 0.5)
		includeJunk := extra["hotmail007_include_junk"]
		if includeJunk == nil {
			includeJunk = "true"
		}
		var logFn func(string)
		if fn, ok := extra["_log_fn"].(func(string)); ok {
			logFn = fn
		}
		return NewHotmail007Mailbox(
			textAny(extra["hotmail007_client_key"]),
			textAny(extra["hotmail007_product_id"]),
			firstNonEmptyStr(textAny(extra["hotmail007_base_url"]), defaultHotmail007BaseURL),
			buyQty, maxAttempts, timeout,
			extra["hotmail007_folders"], includeJunk, proxy, logFn,
		), nil
	})
}

func intPtr(v int) *int { return &v }

var _ = core.NowISO
