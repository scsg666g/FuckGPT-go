package api

import "fuckgpt-go/internal/bg"

// RegisterBackgroundService registers lifecycle hooks for a long-running service.
func RegisterBackgroundService(start func() error, stop func()) { bg.Register(start, stop) }

// StartBackgroundServices runs every registered startup hook.
func StartBackgroundServices() error { return bg.StartAll() }

// StopBackgroundServices runs stop hooks in reverse registration order.
func StopBackgroundServices() { bg.StopAll() }
