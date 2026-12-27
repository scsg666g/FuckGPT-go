package platforms

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Simple cookie jar mirroring curl_cffi's permissive cookie handling.
// ---------------------------------------------------------------------------

type cookieEntry struct {
	Name     string
	Value    string
	Domain   string // lowercase, no leading dot
	Path     string
	HostOnly bool
	Secure   bool
	Expires  time.Time
}

type simpleJar struct {
	mu      sync.Mutex
	entries []*cookieEntry
}

func newSimpleJar() *simpleJar { return &simpleJar{} }

func defaultCookiePath(reqPath string) string {
	if reqPath == "" || !strings.HasPrefix(reqPath, "/") {
		return "/"
	}
	idx := strings.LastIndex(reqPath, "/")
	if idx <= 0 {
		return "/"
	}
	return reqPath[:idx]
}

func cookieDomainMatch(host string, e *cookieEntry) bool {
	host = strings.ToLower(host)
	if e.HostOnly {
		return host == e.Domain
	}
	return host == e.Domain || strings.HasSuffix(host, "."+e.Domain)
}

func cookiePathMatch(reqPath, cookiePath string) bool {
	if cookiePath == "" || cookiePath == "/" {
		return true
	}
	if reqPath == cookiePath {
		return true
	}
	if strings.HasPrefix(reqPath, strings.TrimSuffix(cookiePath, "/")+"/") {
		return true
	}
	return false
}

func (j *simpleJar) removeLocked(name, domain, path string) {
	out := j.entries[:0]
	for _, e := range j.entries {
		if e.Name == name && e.Domain == domain && e.Path == path {
			continue
		}
		out = append(out, e)
	}
	j.entries = out
}

func (j *simpleJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if u == nil {
		return
	}
	host := strings.ToLower(u.Hostname())
	now := time.Now()
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		domain := host
		hostOnly := true
		if d := strings.ToLower(strings.TrimSpace(c.Domain)); d != "" {
			hostOnly = false
			domain = strings.TrimPrefix(d, ".")
		}
		path := c.Path
		if path == "" {
			path = defaultCookiePath(u.Path)
		}
		expired := (!c.Expires.IsZero() && c.Expires.Before(now)) || c.MaxAge < 0
		j.removeLocked(c.Name, domain, path)
		if expired {
			continue
		}
		secure := c.Secure || strings.EqualFold(u.Scheme, "https")
		if c.Secure {
			secure = true
		}
		j.entries = append(j.entries, &cookieEntry{
			Name: c.Name, Value: c.Value, Domain: domain, Path: path,
			HostOnly: hostOnly, Secure: secure, Expires: c.Expires,
		})
	}
}

func (j *simpleJar) Cookies(u *url.URL) []*http.Cookie {
	if u == nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	reqPath := u.Path
	if reqPath == "" {
		reqPath = "/"
	}
	isHTTPS := strings.EqualFold(u.Scheme, "https")
	now := time.Now()
	j.mu.Lock()
	defer j.mu.Unlock()
	out := []*http.Cookie{}
	for _, e := range j.entries {
		if !cookieDomainMatch(host, e) {
			continue
		}
		if !cookiePathMatch(reqPath, e.Path) {
			continue
		}
		if e.Secure && !isHTTPS {
			continue
		}
		if !e.Expires.IsZero() && e.Expires.Before(now) {
			continue
		}
		out = append(out, &http.Cookie{Name: e.Name, Value: e.Value, Path: e.Path})
	}
	return out
}

// set stores a cookie. A leading dot in domain marks a domain cookie.
func (j *simpleJar) set(name, value, domain, path string) {
	if name == "" {
		return
	}
	if path == "" {
		path = "/"
	}
	hostOnly := true
	clean := strings.ToLower(strings.TrimSpace(domain))
	if strings.HasPrefix(clean, ".") {
		hostOnly = false
	}
	clean = strings.TrimPrefix(clean, ".")
	j.mu.Lock()
	defer j.mu.Unlock()
	j.removeLocked(name, clean, path)
	j.entries = append(j.entries, &cookieEntry{
		Name: name, Value: value, Domain: clean, Path: path, HostOnly: hostOnly,
	})
}

func (j *simpleJar) delete(name, domain, path string) {
	clean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "."))
	if path == "" {
		path = "/"
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	out := j.entries[:0]
	for _, e := range j.entries {
		if e.Name == name && e.Domain == clean && e.Path == path {
			continue
		}
		out = append(out, e)
	}
	j.entries = out
}

func (j *simpleJar) deleteByName(name string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := j.entries[:0]
	for _, e := range j.entries {
		if e.Name == name {
			continue
		}
		out = append(out, e)
	}
	j.entries = out
}

// value returns the last value for a cookie name.
func (j *simpleJar) value(name string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := len(j.entries) - 1; i >= 0; i-- {
		if j.entries[i].Name == name {
			return j.entries[i].Value
		}
	}
	return ""
}

func (j *simpleJar) valueInDomain(name, domainPart string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := len(j.entries) - 1; i >= 0; i-- {
		if j.entries[i].Name == name && strings.Contains(j.entries[i].Domain, domainPart) {
			return j.entries[i].Value
		}
	}
	return ""
}

func (j *simpleJar) dict() map[string]string {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]string{}
	for _, e := range j.entries {
		out[e.Name] = e.Value
	}
	return out
}

type cookieSnapshot struct {
	Name     string
	Value    string
	Domain   string
	Path     string
	HostOnly bool
}

func (j *simpleJar) list() []cookieSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]cookieSnapshot, 0, len(j.entries))
	for _, e := range j.entries {
		out = append(out, cookieSnapshot{Name: e.Name, Value: e.Value, Domain: e.Domain, Path: e.Path, HostOnly: e.HostOnly})
	}
	return out
}

// removeDomainCookies deletes domain cookies (non host-only) matching domainPart.
func (j *simpleJar) removeDomainCookies(domainPart string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	removed := 0
	out := j.entries[:0]
	for _, e := range j.entries {
		if !e.HostOnly && strings.Contains(e.Domain, domainPart) {
			removed++
			continue
		}
		out = append(out, e)
	}
	j.entries = out
	return removed
}

// removeDotDomainCookies deletes domain cookies whose domain starts with part (case-insensitive).
func (j *simpleJar) removeDomainCookiesExact(domains ...string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	removed := 0
	out := j.entries[:0]
	for _, e := range j.entries {
		drop := false
		if !e.HostOnly {
			for _, d := range domains {
				if e.Domain == strings.TrimPrefix(d, ".") {
					drop = true
				}
			}
		}
		if drop {
			removed++
			continue
		}
		out = append(out, e)
	}
	j.entries = out
	return removed
}

func (j *simpleJar) headerFor(host string) string {
	host = strings.ToLower(host)
	now := time.Now()
	j.mu.Lock()
	defer j.mu.Unlock()
	parts := []string{}
	seen := map[string]bool{}
	for _, e := range j.entries {
		if !cookieDomainMatch(host, e) || e.Secure {
			continue
		}
		if !e.Expires.IsZero() && e.Expires.Before(now) {
			continue
		}
		if seen[e.Name] {
			continue
		}
		seen[e.Name] = true
		parts = append(parts, e.Name+"="+e.Value)
	}
	return strings.Join(parts, "; ")
}

// ---------------------------------------------------------------------------
// HTTP client
// ---------------------------------------------------------------------------

type httpResponse struct {
	StatusCode int
	URL        string
	Headers    http.Header
	Text       string
	Body       []byte
}

func (r *httpResponse) header(name string) string {
	if r == nil || r.Headers == nil {
		return ""
	}
	return r.Headers.Get(name)
}

func (r *httpResponse) jsonMap() map[string]any {
	out := map[string]any{}
	if r == nil || len(r.Body) == 0 {
		return out
	}
	dec := json.NewDecoder(bytes.NewReader(r.Body))
	if err := dec.Decode(&out); err != nil {
		return map[string]any{}
	}
	if out == nil {
		return map[string]any{}
	}
	return out
}

func (r *httpResponse) jsonAny() any {
	if r == nil || len(r.Body) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(r.Body, &v); err != nil {
		return nil
	}
	return v
}

func (r *httpResponse) ok() bool {
	return r != nil && r.StatusCode >= 200 && r.StatusCode < 400
}

type httpClient struct {
	jar        *simpleJar
	client     *http.Client
	noRedirect *http.Client
	proxy      string
	timeout    time.Duration
	ua         string
}

func newHTTPClient(proxy string, timeout time.Duration, insecure bool) *httpClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	jar := newSimpleJar()
	transport := &http.Transport{
		MaxIdleConns:        100,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 20 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	if insecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	if strings.TrimSpace(proxy) != "" {
		if pu, err := url.Parse(proxy); err == nil && pu.Host != "" {
			transport.Proxy = http.ProxyURL(pu)
		}
	}
	base := &http.Client{Transport: transport, Jar: jar, Timeout: timeout + 5*time.Second}
	nr := &http.Client{
		Transport: transport,
		Jar:       jar,
		Timeout:   timeout + 5*time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &httpClient{jar: jar, client: base, noRedirect: nr, proxy: strings.TrimSpace(proxy), timeout: timeout, ua: ""}
}

func (c *httpClient) doRequest(method, rawurl string, headers map[string]string, body []byte, contentType string, follow bool, timeout time.Duration) (*httpResponse, error) {
	if timeout <= 0 {
		timeout = c.timeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawurl, reader)
	if err != nil {
		return nil, err
	}
	if contentType != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.ua != "" && req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", c.ua)
	}
	for k, v := range headers {
		if strings.EqualFold(k, "host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	client := c.noRedirect
	if follow {
		client = c.client
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(resp.Body)
	if readErr != nil && len(raw) == 0 {
		return nil, readErr
	}
	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return &httpResponse{
		StatusCode: resp.StatusCode,
		URL:        finalURL,
		Headers:    resp.Header.Clone(),
		Text:       string(raw),
		Body:       raw,
	}, nil
}

func (c *httpClient) get(rawurl string, headers map[string]string, follow bool) (*httpResponse, error) {
	return c.doRequest(http.MethodGet, rawurl, headers, nil, "", follow, c.timeout)
}

func (c *httpClient) getTimeout(rawurl string, headers map[string]string, follow bool, timeout time.Duration) (*httpResponse, error) {
	return c.doRequest(http.MethodGet, rawurl, headers, nil, "", follow, timeout)
}

func (c *httpClient) postJSON(rawurl string, payload any, headers map[string]string, follow bool) (*httpResponse, error) {
	var body []byte
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = encoded
	}
	h := map[string]string{}
	for k, v := range headers {
		h[k] = v
	}
	if payload != nil && h["Content-Type"] == "" && h["content-type"] == "" {
		h["Content-Type"] = "application/json"
	}
	return c.doRequest(http.MethodPost, rawurl, h, body, "", follow, c.timeout)
}

func (c *httpClient) postForm(rawurl string, form url.Values, headers map[string]string, follow bool) (*httpResponse, error) {
	h := map[string]string{}
	for k, v := range headers {
		h[k] = v
	}
	if h["Content-Type"] == "" && h["content-type"] == "" {
		h["Content-Type"] = "application/x-www-form-urlencoded"
	}
	return c.doRequest(http.MethodPost, rawurl, h, []byte(form.Encode()), "", follow, c.timeout)
}

func (c *httpClient) postRaw(rawurl string, body []byte, contentType string, headers map[string]string, follow bool) (*httpResponse, error) {
	return c.doRequest(http.MethodPost, rawurl, headers, body, contentType, follow, c.timeout)
}

func (c *httpClient) request(method, rawurl string, headers map[string]string, body []byte, contentType string, follow bool) (*httpResponse, error) {
	return c.doRequest(method, rawurl, headers, body, contentType, follow, c.timeout)
}

// ---------------------------------------------------------------------------
// JSON / URL / misc helpers
// ---------------------------------------------------------------------------

func jsonObjectFromString(raw string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	if err := dec.Decode(&out); err != nil {
		return map[string]any{}
	}
	if out == nil {
		return map[string]any{}
	}
	return out
}

func marshalCompact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

func urlJoin(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

func parseURLQuery(rawurl string) url.Values {
	if u, err := url.Parse(rawurl); err == nil {
		return u.Query()
	}
	return url.Values{}
}

func queryFirst(values url.Values, key string) string {
	if values == nil {
		return ""
	}
	if items, ok := values[key]; ok && len(items) > 0 {
		return items[0]
	}
	return ""
}

func base64URLEncode(data []byte) string {
	return strings.TrimRight(base64.URLEncoding.EncodeToString(data), "=")
}

func base64URLDecode(text string) []byte {
	s := strings.TrimRight(strings.TrimSpace(text), "=")
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b
	}
	if b, err := base64.URLEncoding.DecodeString(s + strings.Repeat("=", (4-len(s)%4)%4)); err == nil {
		return b
	}
	return nil
}

func decodeJWTPayload(token string) map[string]any {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) < 2 {
		return map[string]any{}
	}
	raw := base64URLDecode(parts[1])
	if len(raw) == 0 {
		return map[string]any{}
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func randBytes(n int) []byte {
	if n <= 0 {
		n = 16
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = byte(mrand.IntN(256))
		}
	}
	return b
}

func randHex(n int) string {
	return hex.EncodeToString(randBytes(n))
}

func uuidV4() string {
	b := randBytes(16)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func tokenURLSafe(n int) string {
	return base64URLEncode(randBytes(n))
}

func randomChoiceString(list string) string {
	if list == "" {
		return ""
	}
	return string(list[mrand.IntN(len(list))])
}

func randomCharFrom(list string) rune {
	if list == "" {
		return 'a'
	}
	return rune(list[mrand.IntN(len(list))])
}

func randomFrom(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[mrand.IntN(len(list))]
}

// randomChoiceBytes picks n bytes from charset (for passwords).
func randomCharset(n int, charset string) string {
	if n <= 0 || charset == "" {
		return ""
	}
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteByte(charset[mrand.IntN(len(charset))])
	}
	return sb.String()
}

func shuffleRunes(items []rune) {
	for i := len(items) - 1; i > 0; i-- {
		j := mrand.IntN(i + 1)
		items[i], items[j] = items[j], items[i]
	}
}

func randFloat() float64 { return mrand.Float64() }

func randIntRange(min, max int) int {
	if max <= min {
		return min
	}
	return min + mrand.IntN(max-min+1)
}

func utcnowISO() string {
	now := time.Now().UTC()
	if now.Nanosecond()/1000 == 0 {
		return now.Format("2006-01-02T15:04:05Z")
	}
	formatted := now.Format("2006-01-02T15:04:05.999999Z")
	return formatted
}

func utcnowISOSec() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

func sleepInterruptible(seconds float64, cancel func() bool) bool {
	if seconds <= 0 {
		return cancel != nil && cancel()
	}
	deadline := time.Now().Add(time.Duration(seconds * float64(time.Second)))
	for time.Now().Before(deadline) {
		if cancel != nil && cancel() {
			return true
		}
		remaining := time.Until(deadline)
		step := 250 * time.Millisecond
		if remaining < step {
			step = remaining
		}
		if step > 0 {
			time.Sleep(step)
		}
	}
	return cancel != nil && cancel()
}

func roundTo(v float64, digits int) float64 {
	pow := math.Pow(10, float64(digits))
	return math.Round(v*pow) / pow
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func stringListAny(values ...string) []any {
	out := make([]any, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	return out
}
