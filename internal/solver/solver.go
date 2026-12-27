// Package solver is the Go port of services/turnstile_solver: an HTTP API
// compatible with the Python api_solver (/turnstile, /result, /) backed by
// headless Chrome via chromedp.
package solver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
)

type resultEntry struct {
	status string // processing | ready | fail
	token  string
	meta   map[string]any
}

type Server struct {
	mu      sync.Mutex
	results map[string]*resultEntry
	httpSrv *http.Server
	addr    string
}

var (
	globalOnce sync.Once
	globalSrv  *Server
	globalErr  error
)

// URL returns the default solver URL (SOLVER_PORT or 8889).
func URL() string {
	port := strings.TrimSpace(os.Getenv("SOLVER_PORT"))
	if port == "" {
		port = "8889"
	}
	return "http://localhost:" + port
}

// IsRunning mirrors services.solver_manager.is_running.
func IsRunning() bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(URL() + "/")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode < 500
}

// EnsureStarted starts an in-process solver server if one is not already reachable.
func EnsureStarted() error {
	if IsRunning() {
		return nil
	}
	globalOnce.Do(func() {
		host := os.Getenv("SOLVER_HOST")
		if host == "" {
			host = "127.0.0.1"
		}
		port := os.Getenv("SOLVER_PORT")
		if port == "" {
			port = "8889"
		}
		srv := NewServer()
		listenAddr := host + ":" + port
		srv.addr = listenAddr
		httpSrv := &http.Server{Addr: listenAddr, Handler: srv.Handler()}
		go func() {
			if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				fmt.Printf("[Solver] server error: %v\n", err)
			}
		}()
		globalSrv = srv
	})
	return globalErr
}

// Stop shuts down the in-process solver server if started.
func Stop() {
	if globalSrv != nil && globalSrv.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = globalSrv.httpSrv.Shutdown(ctx)
	}
}

// NewServer constructs a solver server with empty task storage.
func NewServer() *Server {
	return &Server{results: map[string]*resultEntry{}, addr: "127.0.0.1:8889"}
}

// RunStandalone runs the solver HTTP server on given listen address (blocking).
func RunStandalone(addr string) error {
	srv := NewServer()
	srv.addr = addr
	httpSrv := &http.Server{Addr: addr, Handler: srv.Handler()}
	srv.httpSrv = httpSrv
	fmt.Printf("[Solver] listening on http://%s\n", addr)
	return httpSrv.ListenAndServe()
}

// Handler exposes the Quart-compatible routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /turnstile", s.handleTurnstile)
	mux.HandleFunc("GET /result", s.handleResult)
	return mux
}

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Turnstile Solver API</title></head><body><h1>Turnstile Solver API (Go)</h1><p>GET /turnstile?url=...&sitekey=... ; GET /result?id=...</p></body></html>`))
}

func newTaskID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", hex.EncodeToString(b[:4]), hex.EncodeToString(b[4:6]), hex.EncodeToString(b[6:8]), hex.EncodeToString(b[8:10]), hex.EncodeToString(b[10:]))
}

func (s *Server) handleTurnstile(w http.ResponseWriter, r *http.Request) {
	pageURL := r.URL.Query().Get("url")
	siteKey := r.URL.Query().Get("sitekey")
	action := r.URL.Query().Get("action")
	cdata := r.URL.Query().Get("cdata")
	if pageURL == "" || siteKey == "" {
		writeJSON(w, map[string]any{
			"errorId": 1, "errorCode": "ERROR_WRONG_PAGEURL",
			"errorDescription": "Both 'url' and 'sitekey' are required",
		})
		return
	}
	id := newTaskID()
	s.mu.Lock()
	s.results[id] = &resultEntry{status: "processing", meta: map[string]any{
		"url": pageURL, "sitekey": siteKey, "action": action, "cdata": cdata, "createTime": time.Now().Unix(),
	}}
	s.mu.Unlock()
	go s.solve(id, pageURL, siteKey, action, cdata)
	writeJSON(w, map[string]any{"errorId": 0, "taskId": id})
}

func (s *Server) handleResult(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeJSON(w, map[string]any{
			"errorId": 1, "errorCode": "ERROR_WRONG_CAPTCHA_ID",
			"errorDescription": "Invalid task ID/Request parameter",
		})
		return
	}
	s.mu.Lock()
	entry := s.results[id]
	s.mu.Unlock()
	if entry == nil {
		writeJSON(w, map[string]any{
			"errorId": 1, "errorCode": "ERROR_CAPTCHA_UNSOLVABLE", "errorDescription": "Task not found",
		})
		return
	}
	switch entry.status {
	case "processing":
		writeJSON(w, map[string]any{"status": "processing"})
	case "ready":
		writeJSON(w, map[string]any{"errorId": 0, "status": "ready", "solution": map[string]any{"token": entry.token}})
	default:
		writeJSON(w, map[string]any{
			"errorId": 1, "errorCode": "ERROR_CAPTCHA_UNSOLVABLE", "errorDescription": "Workers could not solve the Captcha",
		})
	}
}

func (s *Server) setResult(id, status, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.results[id]; e != nil {
		e.status = status
		e.token = token
	}
}

func chromeExecPath() string {
	if p := strings.TrimSpace(os.Getenv("CHROME_PATH")); p != "" {
		return p
	}
	for _, candidate := range []string{
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
	} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

const injectWidgetJS = `(function(){
  const sitekey = %s;
  const action = %s;
  const cdata = %s;
  let input = document.querySelector('input[name="cf-turnstile-response"], textarea[name="cf-turnstile-response"]');
  if (!input) {
    input = document.createElement('input');
    input.type = 'hidden';
    input.name = 'cf-turnstile-response';
    (document.body || document.documentElement).appendChild(input);
  }
  window.__ts_token = '';
  window._tsCallback = function(t){ window.__ts_token = t; input.value = t; };
  const existing = Array.from(document.querySelectorAll('.cf-turnstile, [data-sitekey]')).find(el => el.getAttribute('data-sitekey') === sitekey);
  if (existing) {
    try { existing.setAttribute('data-callback', '_tsCallback'); } catch(e) {}
    if (window.turnstile && window.turnstile.render && !existing.dataset.tsRendered) {
      try { window.turnstile.render(existing, {sitekey: sitekey, callback: window._tsCallback}); existing.dataset.tsRendered = '1'; } catch(e) {}
    }
    return 'existing';
  }
  document.querySelectorAll('.cf-turnstile').forEach(el => { if (el.getAttribute('data-sitekey') !== sitekey) el.remove(); });
  const div = document.createElement('div');
  div.className = 'cf-turnstile';
  div.setAttribute('data-sitekey', sitekey);
  div.setAttribute('data-callback', '_tsCallback');
  if (action) div.setAttribute('data-action', action);
  if (cdata) div.setAttribute('data-cdata', cdata);
  div.style.position = 'fixed'; div.style.top = '20px'; div.style.left = '20px'; div.style.zIndex = '99999';
  div.style.background = 'white'; div.style.padding = '10px';
  (document.body || document.documentElement).appendChild(div);
  const render = () => {
    if (window.turnstile && window.turnstile.render) {
      try { window.turnstile.render(div, {sitekey: sitekey, callback: window._tsCallback}); } catch(e) {}
    }
  };
  if (window.turnstile) { render(); }
  else {
    const script = document.createElement('script');
    script.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit';
    script.async = true; script.defer = true;
    script.onload = () => setTimeout(render, 800);
    (document.head || document.documentElement).appendChild(script);
  }
  return 'injected';
})()`

const readTokenJS = `(function(){
  if (window.__ts_token) return window.__ts_token;
  const cands = document.querySelectorAll('input[name="cf-turnstile-response"], textarea[name="cf-turnstile-response"]');
  for (const el of cands) { if (el.value) return el.value; }
  return '';
})()`

func jsQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (s *Server) solve(id, pageURL, siteKey, action, cdata string) {
	defer func() {
		if r := recover(); r != nil {
			s.setResult(id, "fail", "")
		}
	}()
	s.setResult(id, "fail", "")
	execPath := chromeExecPath()
	if execPath == "" {
		return
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(execPath),
		chromedp.Flag("headless", "new"),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-blink-features", "AutomationControlled"),
		chromedp.Flag("window-size", "1280,900"),
		chromedp.UserAgent("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36"),
	)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, 120*time.Second)
	defer cancelTimeout()

	if err := chromedp.Run(ctx, chromedp.Navigate(pageURL)); err != nil {
		return
	}
	_ = chromedp.Run(ctx, chromedp.Sleep(2*time.Second))
	inject := fmt.Sprintf(injectWidgetJS, jsQuote(siteKey), jsQuote(action), jsQuote(cdata))
	_ = chromedp.Run(ctx, chromedp.Evaluate(inject, nil))

	deadline := time.Now().Add(100 * time.Second)
	clicked := false
	clickCount := 0
	for time.Now().Before(deadline) {
		var token string
		if err := chromedp.Run(ctx, chromedp.Evaluate(readTokenJS, &token)); err != nil {
			return
		}
		if token != "" {
			s.setResult(id, "ready", token)
			return
		}
		// try clicking the widget checkbox (top-left of the widget iframe)
		if !clicked || clickCount < 8 {
			clickWidget(ctx)
			clicked = true
			clickCount++
		}
		time.Sleep(1500 * time.Millisecond)
	}
}

func clickWidget(ctx context.Context) {
	// Try direct DOM click on the widget container first.
	_ = chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		const el = document.querySelector('.cf-turnstile');
		if (el) { el.click(); }
		const iframe = document.querySelector('iframe[src*="challenges.cloudflare.com"]');
		if (iframe) { try { iframe.dispatchEvent(new MouseEvent('click', {bubbles:true})); } catch(e) {} }
	})()`, nil))
	// Then click the top-left area inside the turnstile iframe via real mouse events.
	var box struct {
		Found bool    `json:"found"`
		X     float64 `json:"x"`
		Y     float64 `json:"y"`
	}
	_ = chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		const iframe = document.querySelector('iframe[src*="challenges.cloudflare.com"]');
		if (!iframe) return {found:false};
		const r = iframe.getBoundingClientRect();
		return {found:true, x: r.left + 28, y: r.top + r.height/2};
	})()`, &box))
	if box.Found {
		_ = chromedp.Run(ctx, chromedp.MouseClickXY(box.X, box.Y))
	}
}
