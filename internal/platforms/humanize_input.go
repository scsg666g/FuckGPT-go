package platforms

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

type browserRect struct {
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	W         float64 `json:"w"`
	H         float64 `json:"h"`
	MaxLength int     `json:"maxLength"`
}

const browserVisibleHelperJS = `
  const isVisible = (el) => {
    if (!el || el.disabled || el.getAttribute('aria-disabled') === 'true') return false;
    const rect = el.getBoundingClientRect();
    if (!(rect.width > 0 && rect.height > 0)) return false;
    const style = window.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse') return false;
    if (parseFloat(style.opacity || '1') < 0.05) return false;
    return true;
  };
  const toRect = (el) => {
    el.scrollIntoView({block: 'center', inline: 'center'});
    const rect = el.getBoundingClientRect();
    if (!(rect.width > 0 && rect.height > 0)) return null;
    return {x: rect.left, y: rect.top, w: rect.width, h: rect.height, maxLength: Number(el.maxLength || 0)};
  };
`

func (p *browserPage) findElementRect(selectors []string) (browserRect, bool) {
	if p == nil || len(selectors) == 0 {
		return browserRect{}, false
	}
	selJSON, _ := json.Marshal(selectors)
	expr := fmt.Sprintf(`(() => {
%s
  const selectors = %s;
  for (const sel of selectors) {
    let list = [];
    try { list = Array.from(document.querySelectorAll(sel)); } catch (e) { continue; }
    for (const el of list) {
      if (!isVisible(el)) continue;
      const rect = toRect(el);
      if (rect) return rect;
    }
  }
  return null;
})()`, browserVisibleHelperJS, string(selJSON))
	var rect browserRect
	if err := p.evalValue(expr, &rect); err != nil {
		return browserRect{}, false
	}
	if rect.W <= 0 || rect.H <= 0 {
		return browserRect{}, false
	}
	return rect, true
}

func (p *browserPage) findVisibleRects(selectors []string) []browserRect {
	if p == nil || len(selectors) == 0 {
		return nil
	}
	selJSON, _ := json.Marshal(selectors)
	expr := fmt.Sprintf(`(() => {
%s
  const selectors = %s;
  const out = [];
  const seen = new Set();
  for (const sel of selectors) {
    let list = [];
    try { list = Array.from(document.querySelectorAll(sel)); } catch (e) { continue; }
    for (const el of list) {
      if (!isVisible(el)) continue;
      const key = el;
      if (seen.has(key)) continue;
      seen.add(key);
      const rect = toRect(el);
      if (rect) out.push(rect);
    }
  }
  return out;
})()`, browserVisibleHelperJS, string(selJSON))
	var rects []browserRect
	if err := p.evalValue(expr, &rects); err != nil {
		return nil
	}
	return rects
}

func (p *browserPage) findTextRect(texts []string) (browserRect, bool) {
	if p == nil || len(texts) == 0 {
		return browserRect{}, false
	}
	textsJSON, _ := json.Marshal(texts)
	expr := fmt.Sprintf(`(() => {
%s
  const texts = %s;
  const candidates = Array.from(document.querySelectorAll('button, a, [role="button"], input[type="submit"]'));
  for (const wanted of texts) {
    for (const el of candidates) {
      if (!isVisible(el)) continue;
      const text = (el.innerText || el.value || el.textContent || '').trim();
      if (text === wanted || text.toLowerCase() === String(wanted).toLowerCase()) {
        const rect = toRect(el);
        if (rect) return rect;
      }
    }
  }
  return null;
})()`, browserVisibleHelperJS, string(textsJSON))
	var rect browserRect
	if err := p.evalValue(expr, &rect); err != nil {
		return browserRect{}, false
	}
	if rect.W <= 0 || rect.H <= 0 {
		return browserRect{}, false
	}
	return rect, true
}

func (p *browserPage) findTextNodeRect(texts []string) (browserRect, bool) {
	if p == nil || len(texts) == 0 {
		return browserRect{}, false
	}
	textsJSON, _ := json.Marshal(texts)
	expr := fmt.Sprintf(`(() => {
%s
  const wanted = %s.map(t => String(t).trim().toLowerCase()).filter(Boolean);
  const walker = document.createTreeWalker(document.body || document.documentElement, NodeFilter.SHOW_TEXT);
  let node;
  while ((node = walker.nextNode())) {
    const value = (node.nodeValue || '').trim();
    if (!value) continue;
    const lower = value.toLowerCase();
    if (!wanted.some(w => lower === w || lower.includes(w))) continue;
    let el = node.parentElement;
    if (!el || !isVisible(el)) continue;
    el = el.closest('button, a, [role="button"], [role="menuitem"], [role="option"], input[type="submit"]') || el;
    if (!isVisible(el)) continue;
    const rect = toRect(el);
    if (rect) return rect;
  }
  return null;
})()`, browserVisibleHelperJS, string(textsJSON))
	var rect browserRect
	if err := p.evalValue(expr, &rect); err != nil {
		return browserRect{}, false
	}
	if rect.W <= 0 || rect.H <= 0 {
		return browserRect{}, false
	}
	return rect, true
}

func (p *browserPage) viewportSize() (float64, float64) {
	var dims struct {
		W float64 `json:"w"`
		H float64 `json:"h"`
	}
	if err := p.evalValue(`({w: window.innerWidth || 1366, h: window.innerHeight || 768})`, &dims); err == nil && dims.W > 0 && dims.H > 0 {
		return dims.W, dims.H
	}
	return 1366, 768
}

func (p *browserPage) dispatchMouse(ev *input.DispatchMouseEventParams) error {
	if p == nil || p.ctx == nil {
		return fmt.Errorf("browser page is nil")
	}
	return chromedp.Run(p.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return ev.Do(ctx)
	}))
}

func (p *browserPage) dispatchKey(ev *input.DispatchKeyEventParams) error {
	if p == nil || p.ctx == nil {
		return fmt.Errorf("browser page is nil")
	}
	return chromedp.Run(p.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return ev.Do(ctx)
	}))
}

func cubicBezier(a, b, c, d, t float64) float64 {
	mt := 1 - t
	return mt*mt*mt*a + 3*mt*mt*t*b + 3*mt*t*t*c + t*t*t*d
}

func (p *browserPage) humanMoveTo(x, y float64) error {
	if p == nil {
		return fmt.Errorf("browser page is nil")
	}
	if p.ctx.Err() != nil {
		return p.ctx.Err()
	}
	startX, startY := p.mouseX, p.mouseY
	if !p.mouseReady {
		startX = 120 + randFloat()*260
		startY = 90 + randFloat()*180
		p.mouseX, p.mouseY, p.mouseReady = startX, startY, true
	}
	targetX, targetY := x, y
	overshoot := randFloat() < 0.35
	if overshoot {
		targetX += (randFloat()*2 - 1) * 16
		targetY += (randFloat()*2 - 1) * 12
	}
	dx, dy := targetX-startX, targetY-startY
	dist := math.Hypot(dx, dy)
	perpX, perpY := -dy, dx
	if dist < 1 {
		perpX, perpY, dist = 0, 1, 1
	}
	bend := (randFloat()*2 - 1) * math.Min(90, dist*0.28)
	c1x := startX + dx*0.3 + perpX/dist*bend
	c1y := startY + dy*0.3 + perpY/dist*bend
	c2x := startX + dx*0.7 - perpX/dist*bend*0.55
	c2y := startY + dy*0.7 - perpY/dist*bend*0.55
	steps := randIntRange(14, 28)
	for i := 1; i <= steps; i++ {
		if p.ctx.Err() != nil {
			return p.ctx.Err()
		}
		t := float64(i) / float64(steps)
		e := t * t * (3 - 2*t)
		curX := cubicBezier(startX, c1x, c2x, targetX, e)
		curY := cubicBezier(startY, c1y, c2y, targetY, e)
		if err := p.dispatchMouse(input.DispatchMouseEvent(input.MouseMoved, curX, curY).WithButton(input.None).WithButtons(0)); err != nil {
			return err
		}
		time.Sleep(time.Duration(randIntRange(7, 20)) * time.Millisecond)
	}
	if overshoot {
		for i := 1; i <= 3; i++ {
			curX := targetX + (x-targetX)*float64(i)/3
			curY := targetY + (y-targetY)*float64(i)/3
			if err := p.dispatchMouse(input.DispatchMouseEvent(input.MouseMoved, curX, curY).WithButton(input.None).WithButtons(0)); err != nil {
				return err
			}
			time.Sleep(time.Duration(randIntRange(12, 28)) * time.Millisecond)
		}
	}
	p.mouseX, p.mouseY = x, y
	return nil
}

func (p *browserPage) humanClickRect(rect browserRect) error {
	if rect.W <= 0 || rect.H <= 0 {
		return fmt.Errorf("empty click rect")
	}
	x := rect.X + rect.W*(0.22+0.56*randFloat())
	y := rect.Y + rect.H*(0.24+0.52*randFloat())
	if err := p.humanMoveTo(x, y); err != nil {
		return err
	}
	humanShortPause(70, 230, nil)
	if err := p.dispatchMouse(input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(input.Left).WithButtons(1).WithClickCount(1)); err != nil {
		return err
	}
	time.Sleep(time.Duration(randIntRange(45, 105)) * time.Millisecond)
	if err := p.dispatchMouse(input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(input.Left).WithButtons(0).WithClickCount(1)); err != nil {
		return err
	}
	humanShortPause(50, 160, nil)
	return nil
}

func (p *browserPage) humanFillRect(rect browserRect, value string) error {
	if err := p.humanClickRect(rect); err != nil {
		return err
	}
	_ = p.evalValue(`(() => {
  const el = document.activeElement;
  if (!el) return false;
  if (typeof el.select === 'function') { el.select(); return true; }
  if (el.isContentEditable) {
    const range = document.createRange();
    range.selectNodeContents(el);
    const sel = window.getSelection();
    if (sel) { sel.removeAllRanges(); sel.addRange(range); }
    return true;
  }
  return false;
})()`, nil)
	humanShortPause(60, 180, nil)
	for _, r := range value {
		if p.ctx.Err() != nil {
			return p.ctx.Err()
		}
		for _, ev := range kb.Encode(r) {
			if err := p.dispatchKey(ev); err != nil {
				return err
			}
		}
		humanActionSleep(humanDelayType, p.humanPace(), nil)
	}
	humanShortPause(70, 200, nil)
	return nil
}

func (p *browserPage) humanScroll(deltaY int) {
	if p == nil || p.ctx.Err() != nil {
		return
	}
	x, y := p.mouseX, p.mouseY
	if !p.mouseReady {
		x, y = 400, 300
	}
	remaining := deltaY
	for remaining != 0 {
		step := remaining
		if step > 180 {
			step = randIntRange(80, 180)
		} else if step < -180 {
			step = -randIntRange(80, 180)
		}
		_ = p.dispatchMouse(input.DispatchMouseEvent(input.MouseWheel, x, y).WithDeltaX(0).WithDeltaY(float64(step)))
		remaining -= step
		humanShortPause(40, 130, nil)
	}
}

func (p *browserPage) humanWarmUp(cancel func() bool) {
	if p == nil || p.ctx.Err() != nil {
		return
	}
	w, h := p.viewportSize()
	if err := p.humanMoveTo(w*(0.25+0.5*randFloat()), h*(0.25+0.5*randFloat())); err == nil {
		humanShortPause(120, 320, cancel)
	}
	scroll := randIntRange(120, 320)
	p.humanScroll(scroll)
	humanShortPause(180, 520, cancel)
	p.humanScroll(-scroll)
	if err := p.humanMoveTo(w*(0.35+0.3*randFloat()), h*(0.35+0.3*randFloat())); err == nil {
		humanShortPause(120, 300, cancel)
	}
}

func (p *browserPage) humanIdleGesture(cancel func() bool) {
	if p == nil || p.ctx.Err() != nil {
		return
	}
	w, h := p.viewportSize()
	if err := p.humanMoveTo(w*(0.2+0.6*randFloat()), h*(0.2+0.6*randFloat())); err == nil {
		humanShortPause(80, 220, cancel)
	}
}

func (p *browserPage) fillFirst(selectors []string, value string) bool {
	if rect, ok := p.findElementRect(selectors); ok {
		if err := p.humanFillRect(rect, value); err == nil {
			return true
		}
	}
	return p.fillFirstJS(selectors, value)
}

func (p *browserPage) clickFirst(selectors []string) bool {
	if rect, ok := p.findElementRect(selectors); ok {
		if err := p.humanClickRect(rect); err == nil {
			return true
		}
	}
	return p.clickFirstJS(selectors)
}

func (p *browserPage) clickText(texts []string) bool {
	if rect, ok := p.findTextRect(texts); ok {
		if err := p.humanClickRect(rect); err == nil {
			return true
		}
	}
	return p.clickTextJS(texts)
}

func (p *browserPage) clickTextNode(texts []string) bool {
	if rect, ok := p.findTextNodeRect(texts); ok {
		if err := p.humanClickRect(rect); err == nil {
			return true
		}
	}
	return false
}

func (p *browserPage) pressEnterOn(selector string) bool {
	if rect, ok := p.findElementRect([]string{selector}); ok {
		if err := p.humanClickRect(rect); err == nil {
			humanShortPause(60, 180, nil)
			for _, ev := range kb.Encode('\r') {
				if err := p.dispatchKey(ev); err != nil {
					return false
				}
			}
			return true
		}
	}
	return p.pressEnterOnJS(selector)
}

func (p *browserPage) fillOTP(selectors []string, code string) bool {
	code = strings.TrimSpace(code)
	if code == "" {
		return false
	}
	rects := p.findVisibleRects(selectors)
	if len(rects) == 0 {
		return false
	}
	runes := []rune(code)
	if len(rects) >= 4 && rects[0].MaxLength == 1 {
		for i, r := range runes {
			if i >= len(rects) {
				break
			}
			if err := p.humanFillRect(rects[i], string(r)); err != nil {
				return false
			}
		}
		return true
	}
	return p.humanFillRect(rects[0], code) == nil
}

func (p *browserPage) fillFirstMatching(finderJS, value string) bool {
	expr := fmt.Sprintf(`(() => {
%s
  const el = (%s);
  if (!isVisible(el)) return null;
  return toRect(el);
})()`, browserVisibleHelperJS, finderJS)
	var rect browserRect
	if err := p.evalValue(expr, &rect); err != nil || rect.W <= 0 || rect.H <= 0 {
		return false
	}
	return p.humanFillRect(rect, value) == nil
}
