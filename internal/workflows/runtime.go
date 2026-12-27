package workflows

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/bg"
)

func init() {
	RegisterBuiltinWorkflowComponents()
	bg.Register(startWorkflowService, stopWorkflowService)
}

func startWorkflowService() error {
	RegisterBuiltinWorkflowComponents()
	SyncRegisteredWorkflowDefinitions()
	return defaultRuntime.Start()
}

func stopWorkflowService() {
	defaultRuntime.Stop()
}

func boundedIntEnv(raw string, def, minimum, maximum int) int {
	text := strings.TrimSpace(raw)
	if text == "" {
		return def
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return def
	}
	if n < minimum {
		n = minimum
	}
	if n > maximum {
		n = maximum
	}
	return n
}

// WorkflowRuntime mirrors services.workflow_runtime.WorkflowRuntime.
type WorkflowRuntime struct {
	PollInterval     time.Duration
	MaxParallelSteps int

	mu      sync.Mutex
	running bool
	stopCh  chan struct{}
	wakeCh  chan struct{}
	wg      *sync.WaitGroup
}

// NewWorkflowRuntime creates a runtime. maxParallelSteps <= 0 reads
// WORKFLOW_MAX_PARALLEL_STEPS (bounded 1..50, default 5) like Python.
func NewWorkflowRuntime(pollInterval time.Duration, maxParallelSteps int) *WorkflowRuntime {
	if pollInterval <= 0 {
		pollInterval = 500 * time.Millisecond
	}
	parallel := maxParallelSteps
	if parallel <= 0 {
		parallel = boundedIntEnv(os.Getenv("WORKFLOW_MAX_PARALLEL_STEPS"), 5, 1, 50)
	}
	parallel = clampInt(parallel, 1, 50)
	return &WorkflowRuntime{PollInterval: pollInterval, MaxParallelSteps: parallel}
}

var defaultRuntime = NewWorkflowRuntime(500*time.Millisecond, 0)

// DefaultWorkflowRuntime returns the process-wide runtime instance.
func DefaultWorkflowRuntime() *WorkflowRuntime { return defaultRuntime }

// WakeUpWorkflowRuntime wakes the process-wide runtime worker loop.
func WakeUpWorkflowRuntime() { defaultRuntime.WakeUp() }

func (r *WorkflowRuntime) isRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

// Start recovers incomplete runs and starts the worker goroutines.
func (r *WorkflowRuntime) Start() error {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return nil
	}
	r.running = true
	r.stopCh = make(chan struct{})
	r.wakeCh = make(chan struct{}, 1)
	stopCh := r.stopCh
	wakeCh := r.wakeCh
	wg := &sync.WaitGroup{}
	r.wg = wg
	workers := r.MaxParallelSteps
	RecoverIncompleteWorkflowRuns()
	for range workers {
		wg.Add(1)
		go r.workerLoop(stopCh, wakeCh, wg)
	}
	r.mu.Unlock()
	println("[WorkflowRuntime] 已启动，并发=" + strconv.Itoa(workers))
	return nil
}

// Stop stops the worker goroutines (waiting up to 2s like Python).
func (r *WorkflowRuntime) Stop() {
	r.mu.Lock()
	if !r.running {
		r.mu.Unlock()
		return
	}
	r.running = false
	stopCh := r.stopCh
	wakeCh := r.wakeCh
	wg := r.wg
	r.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
	if wakeCh != nil {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
	done := make(chan struct{})
	go func() {
		if wg != nil {
			wg.Wait()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	println("[WorkflowRuntime] 停止中")
}

// WakeUp signals workers to check for due steps immediately.
func (r *WorkflowRuntime) WakeUp() {
	r.mu.Lock()
	wakeCh := r.wakeCh
	r.mu.Unlock()
	if wakeCh == nil {
		return
	}
	select {
	case wakeCh <- struct{}{}:
	default:
	}
}

func (r *WorkflowRuntime) workerLoop(stopCh, wakeCh chan struct{}, wg *sync.WaitGroup) {
	defer wg.Done()
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		if !r.isRunning() {
			return
		}
		progressed := false
		for r.isRunning() {
			if !RunDueWorkflowOnce() {
				break
			}
			progressed = true
		}
		if progressed {
			continue
		}
		select {
		case <-stopCh:
			return
		case <-wakeCh:
		case <-time.After(r.PollInterval):
		}
	}
}
