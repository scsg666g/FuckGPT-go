package providers

import (
	"errors"
	"fmt"
	"html"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fuckgpt-go/internal/core"
)

// Mailbox availability hooks are wired by the mailboxes lifecycle package to
// avoid an import cycle between providers and mailboxes.
var MailboxIsAvailable = func(providerName, resourceIdentifier string) bool { return true }
var MailboxUnavailableIdentifiers = func(providerName string) map[string]bool { return map[string]bool{} }
var MailboxAllocatedIdentifiers = func(providerName string) map[string]bool { return map[string]bool{} }

// MailboxCodeTimeoutError mirrors core.base_mailbox.MailboxCodeTimeout.
type MailboxCodeTimeoutError struct{ Message string }

func (e *MailboxCodeTimeoutError) Error() string { return e.Message }

func (e *MailboxCodeTimeoutError) Is(target error) bool { return target == ErrMailboxCodeTimeout }

// MailboxInvalidError marks provider-revoked/invalid mailboxes.
type MailboxInvalidError struct{ Message string }

func (e *MailboxInvalidError) Error() string { return e.Message }

// MailboxTransientError marks retryable transient mailbox failures.
type MailboxTransientError struct{ Message string }

func (e *MailboxTransientError) Error() string { return e.Message }

// IsMailboxInvalid mirrors getattr(exc, "mailbox_invalid", False).
func IsMailboxInvalid(err error) bool {
	var target *MailboxInvalidError
	return errors.As(err, &target)
}

// IsMailboxTransient mirrors getattr(exc, "mailbox_transient", False).
func IsMailboxTransient(err error) bool {
	var target *MailboxTransientError
	return errors.As(err, &target)
}

// IsMailboxCodeTimeout reports whether err is a mailbox code timeout.
func IsMailboxCodeTimeout(err error) bool { return errors.Is(err, ErrMailboxCodeTimeout) }

// cancelState provides BaseMailbox.set_cancel_checker semantics.
type cancelState struct {
	mu    sync.RWMutex
	check func() bool
	logFn func(string)
}

func (c *cancelState) SetCancelChecker(fn func() bool) {
	c.mu.Lock()
	c.check = fn
	c.mu.Unlock()
}

func (c *cancelState) isCancelRequested() bool {
	c.mu.RLock()
	fn := c.check
	c.mu.RUnlock()
	if fn == nil {
		return false
	}
	defer func() { _ = recover() }()
	return fn()
}

func (c *cancelState) raiseIfCancelled() error {
	if c.isCancelRequested() {
		return errors.New("任务已取消")
	}
	return nil
}

func (c *cancelState) log(message string) {
	if c.logFn == nil {
		return
	}
	defer func() { _ = recover() }()
	c.logFn(message)
}

func (c *cancelState) sleepInterruptibly(seconds float64) error {
	deadline := time.Now().Add(time.Duration(seconds * float64(time.Second)))
	for {
		if err := c.raiseIfCancelled(); err != nil {
			return err
		}
		remaining := time.Until(deadline).Seconds()
		if remaining <= 0 {
			return nil
		}
		chunk := remaining
		if chunk > 0.25 {
			chunk = 0.25
		}
		time.Sleep(time.Duration(chunk * float64(time.Second)))
	}
}

func truthyAny(v any) bool {
	if v == nil {
		return false
	}
	if b, ok := v.(bool); ok {
		return b
	}
	switch strings.ToLower(strings.TrimSpace(core.Str(v))) {
	case "1", "true", "yes", "on", "y":
		return true
	}
	return false
}

func textAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(core.Str(v))
}

func strAny(v any) string {
	if v == nil {
		return ""
	}
	return core.Str(v)
}

func intValueAny(v any, def, minimum int, maximum *int) int {
	result := def
	if v != nil && strings.TrimSpace(core.Str(v)) != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(core.Str(v))); err == nil {
			result = n
		} else if f, ferr := strconv.ParseFloat(strings.TrimSpace(core.Str(v)), 64); ferr == nil {
			result = int(f)
		}
	}
	if result < minimum {
		result = minimum
	}
	if maximum != nil && result > *maximum {
		result = *maximum
	}
	return result
}

func floatValueAny(v any, def, minimum float64) float64 {
	result := def
	if v != nil && strings.TrimSpace(core.Str(v)) != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(core.Str(v)), 64); err == nil {
			result = f
		}
	}
	if result < minimum {
		result = minimum
	}
	return result
}

func positiveFloatAny(v any, def, minimum float64) float64 {
	result := def
	if v != nil {
		if f, err := strconv.ParseFloat(strings.TrimSpace(core.Str(v)), 64); err == nil {
			result = f
		}
	}
	if result < minimum {
		result = minimum
	}
	return result
}

func newProxyHTTPClient(proxy string, timeout time.Duration, jar http.CookieJar) *http.Client {
	transport := &http.Transport{}
	if text := strings.TrimSpace(proxy); text != "" {
		if parsed, err := url.Parse(text); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	client := &http.Client{Transport: transport, Jar: jar}
	if timeout > 0 {
		client.Timeout = timeout
	}
	return client
}

var verificationLinkRe = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)

// ExtractVerificationLink mirrors core.base_mailbox._extract_verification_link.
func ExtractVerificationLink(text, keyword string) string {
	combined := strAny(text)
	if keyword != "" && !strings.Contains(strings.ToLower(combined), strings.ToLower(keyword)) {
		return ""
	}
	raw := verificationLinkRe.FindString(combined)
	if raw == "" {
		return ""
	}
	link := html.UnescapeString(raw)
	link = strings.TrimRight(link, ").,;")
	return link
}

// ---------- code regex handling with Python-style fixed lookarounds ----------

// DefaultCodePattern mirrors core.api_mailbox.DEFAULT_CODE_PATTERN.
const DefaultCodePattern = `(?<!#)(?<!\d)(\d{6})(?!\d)`

type codeRegex struct {
	re     *regexp.Regexp
	before *regexp.Regexp
	after  *regexp.Regexp
	group1 bool
}

func extractLookaround(pattern string, marker string, bodies *[]string) string {
	for {
		idx := strings.Index(pattern, marker)
		if idx < 0 {
			return pattern
		}
		start := idx + len(marker)
		depth := 1
		inClass := false
		escaped := false
		end := -1
		for i := start; i < len(pattern); i++ {
			ch := pattern[i]
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if inClass {
				if ch == ']' {
					inClass = false
				}
				continue
			}
			if ch == '[' {
				inClass = true
				continue
			}
			if ch == '(' {
				depth++
			} else if ch == ')' {
				depth--
				if depth == 0 {
					end = i
					break
				}
			}
		}
		if end < 0 {
			return pattern
		}
		*bodies = append(*bodies, pattern[start:end])
		pattern = pattern[:idx] + pattern[end+1:]
	}
}

func compileCodeRegex(pattern string) (*codeRegex, error) {
	if pattern == "" {
		pattern = DefaultCodePattern
	}
	bodiesBefore := []string{}
	bodiesAfter := []string{}
	stripped := extractLookaround(pattern, "(?<!", &bodiesBefore)
	stripped = extractLookaround(stripped, "(?!", &bodiesAfter)
	re, err := regexp.Compile(stripped)
	if err != nil {
		return nil, fmt.Errorf("验证码正则无效: %v", err)
	}
	result := &codeRegex{re: re, group1: re.NumSubexp() >= 1}
	if len(bodiesBefore) > 0 {
		// Python lookbehind asserts the fixed-width substring immediately before the match.
		parts := make([]string, 0, len(bodiesBefore))
		for _, body := range bodiesBefore {
			parts = append(parts, "(?:"+body+")")
		}
		result.before = regexp.MustCompile("^(?:" + strings.Join(parts, "|") + ")$")
	}
	if len(bodiesAfter) > 0 {
		parts := make([]string, 0, len(bodiesAfter))
		for _, body := range bodiesAfter {
			parts = append(parts, "(?:"+body+")")
		}
		result.after = regexp.MustCompile("^(?:" + strings.Join(parts, "|") + ")$")
	}
	return result, nil
}

func (c *codeRegex) find(text string) (string, bool) {
	matches := c.re.FindAllStringSubmatchIndex(text, -1)
	for _, m := range matches {
		start, end := m[0], m[1]
		if c.before != nil && start > 0 {
			_, size := utf8.DecodeLastRuneInString(text[:start])
			prev := text[start-size : start]
			if c.before.MatchString(prev) {
				continue
			}
		}
		if c.after != nil && end < len(text) {
			r, size := utf8.DecodeRuneInString(text[end:])
			next := string(r)
			_ = size
			if c.after.MatchString(next) {
				continue
			}
		}
		if c.group1 && len(m) >= 4 && m[2] >= 0 {
			return text[m[2]:m[3]], true
		}
		return text[start:end], true
	}
	return "", false
}

// MatchCode mirrors ApiMailboxPool._match_code with Python-compatible lookarounds.
func MatchCode(pattern, value string) (string, bool, error) {
	compiled, err := compileCodeRegex(pattern)
	if err != nil {
		return "", false, err
	}
	code, ok := compiled.find(strAny(value))
	return code, ok, nil
}

// ---------- FallbackMailbox ----------

// NamedMailbox pairs a provider key with a driver instance.
type NamedMailbox struct {
	Key     string
	Mailbox Mailbox
}

// FallbackMailbox mirrors core.base_mailbox.FallbackMailbox.
type FallbackMailbox struct {
	cancelState
	Providers []NamedMailbox
	mu        sync.Mutex
	accounts  map[string]Mailbox
}

// NewFallbackMailbox creates a fallback wrapper.
func NewFallbackMailbox(providers []NamedMailbox) *FallbackMailbox {
	return &FallbackMailbox{Providers: providers, accounts: map[string]Mailbox{}}
}

func (f *FallbackMailbox) resolve(account MailboxAccount) (Mailbox, error) {
	extra := account.Extra
	providerKey := textAny(extra["mailbox_provider_key"])
	if providerKey == "" {
		for _, ctxKey := range []string{"provider_account", "provider_resource"} {
			ctx, ok := extra[ctxKey].(map[string]any)
			if !ok {
				continue
			}
			providerKey = textAny(ctx["provider_name"])
			if providerKey == "" {
				providerKey = textAny(ctx["provider_key"])
			}
			if providerKey != "" {
				break
			}
		}
	}
	for _, item := range f.Providers {
		if item.Key == providerKey {
			return item.Mailbox, nil
		}
	}
	f.mu.Lock()
	mailbox := f.accounts[account.Email]
	f.mu.Unlock()
	if mailbox == nil {
		return nil, fmt.Errorf("未找到邮箱 provider 上下文: %s", account.Email)
	}
	return mailbox, nil
}

func (f *FallbackMailbox) SetCancelChecker(fn func() bool) {
	f.cancelState.SetCancelChecker(fn)
	for _, item := range f.Providers {
		if c, ok := item.Mailbox.(CancellableMailbox); ok {
			c.SetCancelChecker(fn)
		}
	}
}

func (f *FallbackMailbox) GetEmail() (MailboxAccount, error) {
	errorsList := []string{}
	for _, item := range f.Providers {
		account, err := item.Mailbox.GetEmail()
		if err != nil {
			errorsList = append(errorsList, fmt.Sprintf("%s: %v", item.Key, err))
			continue
		}
		extra := map[string]any{}
		for k, v := range account.Extra {
			extra[k] = v
		}
		extra["mailbox_provider_key"] = item.Key
		account.Extra = extra
		f.mu.Lock()
		if f.accounts == nil {
			f.accounts = map[string]Mailbox{}
		}
		f.accounts[account.Email] = item.Mailbox
		f.mu.Unlock()
		return account, nil
	}
	return MailboxAccount{}, fmt.Errorf("所有邮箱 provider 均创建失败: %s", strings.Join(errorsList, " | "))
}

func (f *FallbackMailbox) GetCurrentIDs(account MailboxAccount) (map[string]bool, error) {
	mailbox, err := f.resolve(account)
	if err != nil {
		return nil, err
	}
	return mailbox.GetCurrentIDs(account)
}

func (f *FallbackMailbox) WaitForCode(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool, codePattern string) (string, error) {
	mailbox, err := f.resolve(account)
	if err != nil {
		return "", err
	}
	return mailbox.WaitForCode(account, keyword, timeout, beforeIDs, codePattern)
}

func (f *FallbackMailbox) ListMessages(account MailboxAccount, limit int) ([]map[string]any, error) {
	mailbox, err := f.resolve(account)
	if err != nil {
		return nil, err
	}
	return mailbox.ListMessages(account, limit)
}

func (f *FallbackMailbox) WaitForLink(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool) (string, error) {
	mailbox, err := f.resolve(account)
	if err != nil {
		return "", err
	}
	return mailbox.WaitForLink(account, keyword, timeout, beforeIDs)
}

// CreateMailbox mirrors core.base_mailbox.create_mailbox.
func CreateMailbox(provider string, extra map[string]any, proxy string) (Mailbox, error) {
	providerKey := strings.TrimSpace(provider)
	if providerKey == "" {
		return nil, errors.New("未选择邮箱 provider，请先在设置页配置并启用默认邮箱 provider")
	}
	orderedKeys := []string{providerKey}
	for _, item := range ListEnabledSettings("mailbox") {
		key := strings.TrimSpace(item.ProviderKey)
		if key == "" {
			continue
		}
		seen := false
		for _, existing := range orderedKeys {
			if existing == key {
				seen = true
				break
			}
		}
		if !seen {
			orderedKeys = append(orderedKeys, key)
		}
	}
	resolvedProviders := []NamedMailbox{}
	for _, key := range orderedKeys {
		def, _ := GetDefinition("mailbox", key)
		if def == nil || !def.Enabled {
			continue
		}
		driver := strings.TrimSpace(def.DriverType)
		if driver == "" {
			driver = key
		}
		factory := MailboxFactoryByName(driver)
		if factory == nil {
			continue
		}
		overrides := map[string]any{}
		for k, v := range extra {
			overrides[k] = v
		}
		resolved := ResolveRuntimeSettings("mailbox", key, overrides)
		mailbox, err := factory(resolved, proxy)
		if err != nil {
			return nil, err
		}
		resolvedProviders = append(resolvedProviders, NamedMailbox{Key: key, Mailbox: mailbox})
	}
	if len(resolvedProviders) == 0 {
		return nil, fmt.Errorf("邮箱 provider 不存在、未启用或不受支持: %s", providerKey)
	}
	if len(resolvedProviders) == 1 {
		return resolvedProviders[0].Mailbox, nil
	}
	return NewFallbackMailbox(resolvedProviders), nil
}

// ---------- shared helpers for drivers ----------

func randomDigits(n int) string {
	var b strings.Builder
	for range n {
		b.WriteByte(byte('0' + rand.IntN(10)))
	}
	return b.String()
}

func randomLowerAlnum(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var b strings.Builder
	for range n {
		b.WriteByte(alphabet[rand.IntN(len(alphabet))])
	}
	return b.String()
}

func randomLower(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	for range n {
		b.WriteByte(alphabet[rand.IntN(len(alphabet))])
	}
	return b.String()
}

func randomLocalPart(letters, digits int) string {
	return randomLower(letters) + randomDigits(digits)
}

// PrefetchMailbox is implemented by hotmail007 for bounded buy prefetching.
type PrefetchMailbox interface {
	ConfigurePrefetch(totalNeeded, buyConcurrency, queueMax int)
	ShutdownPrefetch()
}

// ConfigureMailboxPrefetch configures prefetch on a driver (unwrapping fallbacks).
func ConfigureMailboxPrefetch(m Mailbox, totalNeeded, buyConcurrency, queueMax int) bool {
	if m == nil {
		return false
	}
	if fb, ok := m.(*FallbackMailbox); ok {
		configured := false
		for _, item := range fb.Providers {
			if ConfigureMailboxPrefetch(item.Mailbox, totalNeeded, buyConcurrency, queueMax) {
				configured = true
			}
		}
		return configured
	}
	if pm, ok := m.(PrefetchMailbox); ok {
		pm.ConfigurePrefetch(totalNeeded, buyConcurrency, queueMax)
		return true
	}
	return false
}

// ShutdownMailboxPrefetch stops prefetch workers on a driver.
func ShutdownMailboxPrefetch(m Mailbox) {
	if m == nil {
		return
	}
	if fb, ok := m.(*FallbackMailbox); ok {
		for _, item := range fb.Providers {
			ShutdownMailboxPrefetch(item.Mailbox)
		}
		return
	}
	if pm, ok := m.(PrefetchMailbox); ok {
		pm.ShutdownPrefetch()
	}
}
