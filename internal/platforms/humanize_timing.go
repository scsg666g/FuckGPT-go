package platforms

import (
	"math"
	mrand "math/rand/v2"
	"time"
)

// humanDelayKind classifies browser/protocol actions so pacing is not a flat
// uniform distribution. Real users have a fast median, continuous millisecond
// jitter, and an occasional long pause (reading, thinking, waiting for a page).
type humanDelayKind int

const (
	humanDelayStep humanDelayKind = iota
	humanDelayNavigate
	humanDelayRead
	humanDelayClick
	humanDelayType
	humanDelaySubmit
	humanDelayPoll
	humanDelayRetry
	humanDelayOTP
)

type humanDelaySpec struct {
	medianMS  float64
	sigma     float64
	minMS     float64
	maxMS     float64
	longTail  float64
	longMinMS float64
	longMaxMS float64
}

func humanDelaySpecFor(kind humanDelayKind) humanDelaySpec {
	switch kind {
	case humanDelayNavigate:
		return humanDelaySpec{medianMS: 2400, sigma: 0.36, minMS: 1000, maxMS: 5000, longTail: 0.08, longMinMS: 6000, longMaxMS: 11000}
	case humanDelayRead:
		return humanDelaySpec{medianMS: 1650, sigma: 0.40, minMS: 700, maxMS: 4500, longTail: 0.07, longMinMS: 5000, longMaxMS: 9000}
	case humanDelayClick:
		return humanDelaySpec{medianMS: 420, sigma: 0.32, minMS: 160, maxMS: 950}
	case humanDelayType:
		return humanDelaySpec{medianMS: 105, sigma: 0.35, minMS: 45, maxMS: 260, longTail: 0.02, longMinMS: 300, longMaxMS: 520}
	case humanDelaySubmit:
		return humanDelaySpec{medianMS: 1250, sigma: 0.35, minMS: 450, maxMS: 3000, longTail: 0.05, longMinMS: 3500, longMaxMS: 6500}
	case humanDelayPoll:
		return humanDelaySpec{medianMS: 1100, sigma: 0.30, minMS: 500, maxMS: 2200}
	case humanDelayRetry:
		return humanDelaySpec{medianMS: 3200, sigma: 0.42, minMS: 1200, maxMS: 8000, longTail: 0.10, longMinMS: 8000, longMaxMS: 15000}
	case humanDelayOTP:
		return humanDelaySpec{medianMS: 1400, sigma: 0.30, minMS: 700, maxMS: 2800, longTail: 0.03, longMinMS: 3200, longMaxMS: 5000}
	default:
		return humanDelaySpec{medianMS: 1850, sigma: 0.34, minMS: 1000, maxMS: 3800, longTail: 0.06, longMinMS: 4500, longMaxMS: 7000}
	}
}

// newHumanBaseline returns a per-session pacing multiplier so different tasks
// do not share one identical timing distribution.
func newHumanBaseline() float64 {
	return 0.82 + randFloat()*0.42
}

func sampleHumanDelay(kind humanDelayKind, baseline float64) time.Duration {
	if baseline <= 0 {
		baseline = 1
	}
	spec := humanDelaySpecFor(kind)
	if spec.longTail > 0 && randFloat() < spec.longTail {
		ms := spec.longMinMS + randFloat()*(spec.longMaxMS-spec.longMinMS)
		ms *= baseline
		return time.Duration(ms * float64(time.Millisecond))
	}
	ms := spec.medianMS * math.Exp(spec.sigma*mrand.NormFloat64())
	if ms < spec.minMS {
		ms = spec.minMS
	}
	if ms > spec.maxMS {
		ms = spec.maxMS
	}
	ms *= baseline
	// Sub-100ms continuous jitter avoids a quantized 100ms grid.
	ms += randFloat()*40 - 20
	if ms < spec.minMS*0.85 {
		ms = spec.minMS * 0.85
	}
	if ms > spec.maxMS*1.15 {
		ms = spec.maxMS * 1.15
	}
	return time.Duration(ms * float64(time.Millisecond))
}

func humanActionSleep(kind humanDelayKind, baseline float64, cancelCheck func() bool) {
	sleepInterruptible(sampleHumanDelay(kind, baseline).Seconds(), cancelCheck)
}

func humanShortPause(minMS, maxMS int, cancelCheck func() bool) {
	if maxMS <= minMS {
		maxMS = minMS + 1
	}
	d := time.Duration(randIntRange(minMS, maxMS)) * time.Millisecond
	sleepInterruptible(d.Seconds(), cancelCheck)
}

func (c *registerContext) humanPace() float64 {
	if c == nil {
		return 1
	}
	if c.humanBaseline <= 0 {
		c.humanBaseline = newHumanBaseline()
	}
	return c.humanBaseline
}

func (p *browserPage) humanPace() float64 {
	if p == nil {
		return 1
	}
	if p.humanBaseline <= 0 {
		p.humanBaseline = newHumanBaseline()
	}
	return p.humanBaseline
}

func browserActionDelay(ctx *registerContext, kind humanDelayKind) {
	humanActionSleep(kind, ctx.humanPace(), func() bool {
		return ctx != nil && ctx.cancelled()
	})
}

func (w *chatGPTProtocolRegister) humanPace() float64 {
	if w == nil {
		return 1
	}
	if w.humanBaseline <= 0 {
		w.humanBaseline = newHumanBaseline()
	}
	return w.humanBaseline
}
