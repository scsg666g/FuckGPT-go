package providers

import (
	"errors"
	"sync"
)

// ErrMailboxCodeTimeout signals the polling deadline elapsed without a new code.
var ErrMailboxCodeTimeout = errors.New("mailbox code timeout")

// MailboxAccount is the identity material handed to mailbox drivers.
type MailboxAccount struct {
	Email     string         `json:"email"`
	AccountID string         `json:"account_id,omitempty"`
	Extra     map[string]any `json:"extra,omitempty"`
}

// Mailbox mirrors core.base_mailbox.BaseMailbox.
type Mailbox interface {
	GetEmail() (MailboxAccount, error)
	GetCurrentIDs(account MailboxAccount) (map[string]bool, error)
	WaitForCode(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool, codePattern string) (string, error)
	ListMessages(account MailboxAccount, limit int) ([]map[string]any, error)
	WaitForLink(account MailboxAccount, keyword string, timeout int, beforeIDs map[string]bool) (string, error)
}

// CancellableMailbox is optional cancel-checker support.
type CancellableMailbox interface {
	SetCancelChecker(fn func() bool)
}

// PeekableMailbox is optional non-consuming mailbox allocation.
type PeekableMailbox interface {
	PeekEmail() (string, error)
}

// MailboxFactory constructs a driver from merged runtime config.
type MailboxFactory func(extra map[string]any, proxy string) (Mailbox, error)

// SmsActivation mirrors core.base_sms.SmsActivation.
type SmsActivation struct {
	ActivationID string         `json:"activation_id"`
	PhoneNumber  string         `json:"phone_number"`
	Provider     string         `json:"provider"`
	Service      string         `json:"service"`
	Country      string         `json:"country"`
	Raw          string         `json:"raw"`
	Metadata     map[string]any `json:"metadata,omitempty"`
}

// SmsStatus mirrors core.base_sms.SmsStatus.
type SmsStatus struct {
	Status   string         `json:"status"`
	Code     string         `json:"code"`
	LastCode string         `json:"last_code"`
	Raw      string         `json:"raw"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// SMSProvider mirrors BaseSmsProvider + balance/options used by provider testing.
type SMSProvider interface {
	ConfigurationError() string
	GetBalance() (float64, error)
	ListServiceOptions() ([]map[string]any, error)
	ListCountryOptions() ([]map[string]any, error)
	GetNumber(service, country string, options map[string]any) (SmsActivation, error)
	GetStatus(activationID string) (SmsStatus, error)
	SetStatus(activationID string, status string) (string, error)
}

// PushResponse mirrors push providers' PushResponse.
type PushResponse struct {
	OK         bool   `json:"ok"`
	HTTPStatus int    `json:"http_status"`
	Error      string `json:"error"`
}

// PushProvider mirrors push providers.
type PushProvider interface {
	ConfigurationError() string
	Push(payload map[string]any) (PushResponse, error)
}

// TestableProvider is optional TestConnection support used by provider test endpoint.
type TestableProvider interface {
	TestConnection() map[string]any
}

// CaptchaSolver mirrors BaseCaptcha.
type CaptchaSolver interface {
	SolveTurnstile(pageURL, siteKey string) (string, error)
	SolveImage(imageB64 string) (string, error)
}

// CaptchaV2Solver is optional reCAPTCHA v2 support.
type CaptchaV2Solver interface {
	SolveRecaptchaV2(pageURL, siteKey string) (string, error)
}

// HCaptchaSolver is optional hCaptcha support.
type HCaptchaSolver interface {
	SolveHCaptcha(pageURL, siteKey string) (string, error)
}

// ProxyProvider mirrors BaseProxyProvider.
type ProxyProvider interface {
	GetProxy() (string, error)
}

type registry struct {
	mu      sync.RWMutex
	mailbox map[string]MailboxFactory
	sms     map[string]func(config map[string]any) (SMSProvider, error)
	push    map[string]func(config map[string]any) (PushProvider, error)
	captcha map[string]func(config map[string]any) (CaptchaSolver, error)
	proxy   map[string]func(config map[string]any) (ProxyProvider, error)
}

var reg = &registry{
	mailbox: map[string]MailboxFactory{},
	sms:     map[string]func(map[string]any) (SMSProvider, error){},
	push:    map[string]func(map[string]any) (PushProvider, error){},
	captcha: map[string]func(map[string]any) (CaptchaSolver, error){},
	proxy:   map[string]func(map[string]any) (ProxyProvider, error){},
}

// RegisterMailboxFactory registers a mailbox driver factory.
func RegisterMailboxFactory(driver string, f MailboxFactory) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.mailbox[driver] = f
}

// RegisterSMSFactory registers an SMS provider factory.
func RegisterSMSFactory(driver string, f func(config map[string]any) (SMSProvider, error)) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.sms[driver] = f
}

// RegisterPushFactory registers a push provider factory.
func RegisterPushFactory(driver string, f func(config map[string]any) (PushProvider, error)) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.push[driver] = f
}

// RegisterCaptchaFactory registers a captcha solver factory.
func RegisterCaptchaFactory(driver string, f func(config map[string]any) (CaptchaSolver, error)) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.captcha[driver] = f
}

// RegisterProxyFactory registers a proxy provider factory.
func RegisterProxyFactory(driver string, f func(config map[string]any) (ProxyProvider, error)) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.proxy[driver] = f
}

// MailboxFactoryByName returns a registered mailbox factory.
func MailboxFactoryByName(driver string) MailboxFactory {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.mailbox[driver]
}

func CreateSMSProvider(driver string, config map[string]any) (SMSProvider, error) {
	reg.mu.RLock()
	f := reg.sms[driver]
	reg.mu.RUnlock()
	if f == nil {
		return nil, errors.New("未注册的 provider: sms/" + driver)
	}
	return f(config)
}

func HasSMSProvider(driver string) bool {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.sms[driver] != nil
}

func CreatePushProvider(driver string, config map[string]any) (PushProvider, error) {
	reg.mu.RLock()
	f := reg.push[driver]
	reg.mu.RUnlock()
	if f == nil {
		return nil, errors.New("未注册的 provider: push/" + driver)
	}
	return f(config)
}

func CreateCaptchaSolver(driver string, config map[string]any) (CaptchaSolver, error) {
	reg.mu.RLock()
	f := reg.captcha[driver]
	reg.mu.RUnlock()
	if f == nil {
		return nil, errors.New("未注册的 provider: captcha/" + driver)
	}
	return f(config)
}

func CreateProxyProvider(driver string, config map[string]any) (ProxyProvider, error) {
	reg.mu.RLock()
	f := reg.proxy[driver]
	reg.mu.RUnlock()
	if f == nil {
		return nil, errors.New("未注册的 provider: proxy/" + driver)
	}
	return f(config)
}

// LoadAll is kept for parity with providers.registry.load_all; drivers register via init().
func LoadAll() {}
