// Package bg provides process-wide background service lifecycle hooks without
// import cycles between domain packages and the HTTP layer.
package bg

import "sync"

var (
	mu      sync.Mutex
	startup []func() error
	stops   []func()
	started bool
)

// Register adds a long-running service's start/stop hooks.
func Register(start func() error, stop func()) {
	mu.Lock()
	defer mu.Unlock()
	startup = append(startup, start)
	stops = append(stops, stop)
}

// StartAll runs every registered startup hook once.
func StartAll() error {
	mu.Lock()
	if started {
		mu.Unlock()
		return nil
	}
	started = true
	startFn := append([]func() error{}, startup...)
	mu.Unlock()
	var firstErr error
	for _, fn := range startFn {
		if fn == nil {
			continue
		}
		if err := fn(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// StopAll runs stop hooks in reverse registration order.
func StopAll() {
	mu.Lock()
	stopFns := append([]func(){}, stops...)
	mu.Unlock()
	for i := len(stopFns) - 1; i >= 0; i-- {
		if stopFns[i] != nil {
			stopFns[i]()
		}
	}
}
