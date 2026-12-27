package kakaopipe

import (
	"log"
	"sync"
	"time"

	"fuckgpt-go/internal/bg"
)

var (
	remotePollDelay      = 3 * time.Second
	errorRetryDelays     = []time.Duration{3 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 60 * time.Second}
	defaultBackgroundSvc = NewService()
)

type reconcileSchedule struct {
	nextPollAt time.Time
	failures   int
}

// Reconciler mirrors features.kakao_pipeline.reconciler.KakaoPipelineReconciler.
type Reconciler struct {
	Service      *Service
	ScanInterval time.Duration
	MaxWorkers   int
	WorkLimit    int

	mu        sync.Mutex
	running   bool
	stopCh    chan struct{}
	loopDone  chan struct{}
	inflight  map[int]bool
	schedules map[int]*reconcileSchedule
}

// NewReconciler constructs a reconciler with Python defaults.
func NewReconciler(service *Service) *Reconciler {
	return &Reconciler{
		Service:      service,
		ScanInterval: time.Second,
		MaxWorkers:   4,
		WorkLimit:    500,
		inflight:     map[int]bool{},
		schedules:    map[int]*reconcileSchedule{},
	}
}

func (r *Reconciler) service() *Service {
	if r.Service != nil {
		return r.Service
	}
	return defaultBackgroundSvc
}

func (r *Reconciler) scanInterval() time.Duration {
	interval := r.ScanInterval
	if interval <= 0 {
		interval = time.Second
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	return interval
}

func (r *Reconciler) maxWorkers() int {
	workers := r.MaxWorkers
	if workers <= 0 {
		workers = 4
	}
	if workers > 16 {
		workers = 16
	}
	return workers
}

func (r *Reconciler) workLimit() int {
	limit := r.WorkLimit
	if limit <= 0 {
		limit = 500
	}
	workers := r.maxWorkers()
	if limit < workers {
		limit = workers
	}
	if limit > 500 {
		limit = 500
	}
	return limit
}

// Running reports whether the reconciler loop is active.
func (r *Reconciler) Running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

// Start launches the background loop idempotently.
func (r *Reconciler) Start() {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return
	}
	r.running = true
	r.stopCh = make(chan struct{})
	r.loopDone = make(chan struct{})
	stopCh := r.stopCh
	done := r.loopDone
	r.mu.Unlock()
	go r.loop(stopCh, done)
	log.Printf("Kakao 后台流水线已启动，并发=%d", r.maxWorkers())
}

// Stop halts the reconciler loop and waits up to timeout for in-flight work.
func (r *Reconciler) Stop(timeout time.Duration) {
	if timeout < 0 {
		timeout = 0
	}
	deadline := time.Now().Add(timeout)
	r.mu.Lock()
	if r.stopCh == nil && !r.running {
		r.mu.Unlock()
		return
	}
	stopCh := r.stopCh
	done := r.loopDone
	r.stopCh = nil
	r.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
	if done != nil {
		remaining := time.Until(deadline)
		if remaining < 0 {
			remaining = 0
		}
		select {
		case <-done:
		case <-time.After(remaining):
		}
	}
	for time.Now().Before(deadline) {
		r.mu.Lock()
		busy := len(r.inflight) > 0
		r.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.mu.Lock()
	r.running = false
	r.loopDone = nil
	r.mu.Unlock()
	log.Printf("Kakao 后台流水线已停止")
}

func (r *Reconciler) loop(stopCh, done chan struct{}) {
	defer close(done)
	interval := r.scanInterval()
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("Kakao 后台流水线扫描失败: %v", rec)
				}
			}()
			r.RunOnce()
		}()
		timer := time.NewTimer(interval)
		select {
		case <-stopCh:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// RunOnce schedules one scan. Exposed for deterministic tests and diagnostics.
func (r *Reconciler) RunOnce() int {
	r.mu.Lock()
	running := r.running
	r.mu.Unlock()
	if !running {
		return 0
	}
	service := r.service()
	work := service.ListBackgroundWork(r.workLimit())
	activeIDs := map[int]bool{}
	for _, item := range work {
		if id := pyInt(item["account_id"]); id > 0 {
			activeIDs[id] = true
		}
	}
	now := time.Now()
	scheduled := 0
	r.mu.Lock()
	for id := range r.schedules {
		if !activeIDs[id] && !r.inflight[id] {
			delete(r.schedules, id)
		}
	}
	available := r.maxWorkers() - len(r.inflight)
	if available <= 0 {
		r.mu.Unlock()
		return 0
	}
	for _, item := range work {
		if scheduled >= available {
			break
		}
		accountID := pyInt(item["account_id"])
		state := text(item["state"])
		if accountID <= 0 || !backgroundPollStates[state] || r.inflight[accountID] {
			continue
		}
		schedule, ok := r.schedules[accountID]
		if !ok {
			schedule = &reconcileSchedule{}
			r.schedules[accountID] = schedule
		}
		if schedule.nextPollAt.After(now) {
			continue
		}
		r.inflight[accountID] = true
		scheduled++
		go func(id int, selectedState string) {
			result, err := service.AdvanceBackground(id, selectedState)
			r.complete(id, result, err)
		}(accountID, state)
	}
	r.mu.Unlock()
	return scheduled
}

func (r *Reconciler) complete(accountID int, result map[string]any, err error) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inflight, accountID)
	if err != nil {
		schedule, ok := r.schedules[accountID]
		if !ok {
			schedule = &reconcileSchedule{}
			r.schedules[accountID] = schedule
		}
		schedule.failures++
		index := schedule.failures - 1
		if index >= len(errorRetryDelays) {
			index = len(errorRetryDelays) - 1
		}
		if index < 0 {
			index = 0
		}
		schedule.nextPollAt = now.Add(errorRetryDelays[index])
		log.Printf("Kakao 后台刷新失败 account_id=%d: %v", accountID, err)
		return
	}
	state := ""
	if result != nil {
		state = text(result["_background_state"])
		if state == "" {
			state = text(result["state"])
		}
	}
	if !backgroundPollStates[state] {
		delete(r.schedules, accountID)
		return
	}
	schedule, ok := r.schedules[accountID]
	if !ok {
		schedule = &reconcileSchedule{}
		r.schedules[accountID] = schedule
	}
	schedule.failures = 0
	schedule.nextPollAt = now.Add(remotePollDelay)
}

// DefaultReconciler is the process-wide reconciler started via bg.Register.
var DefaultReconciler = NewReconciler(nil)

func init() {
	bg.Register(func() error {
		DefaultReconciler.Start()
		return nil
	}, func() {
		DefaultReconciler.Stop(5 * time.Second)
	})
}
