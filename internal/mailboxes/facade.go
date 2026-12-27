// Package mailboxes owns the canonical mailbox allocation lifecycle, mailbox
// store, provider pools and mailbox resource HTTP API.
// FACADE CONTRACT: exported functions below are consumed by tasks/auto-register.
package mailboxes

import (
	"database/sql"

	"fuckgpt-go/internal/providers"
)

// Resource status constants mirroring core.mailbox_lifecycle.
const (
	ResourceAvailable     = "available"
	ResourceAllocated     = "allocated"
	ResourceBound         = "bound"
	ResourceExpired       = "expired"
	ResourceArchived      = "archived"
	ResourcePendingReview = "pending_review"
)

// Allocation outcome constants.
const (
	AllocationActive      = "active"
	AllocationSucceeded   = "succeeded"
	AllocationFailed      = "failed"
	AllocationCodeTimeout = "code_timeout"
	AllocationCancelled   = "cancelled"
	AllocationInterrupted = "interrupted"
)

// Allocation mirrors core.mailbox_lifecycle.MailboxAllocation.
type Allocation struct {
	ID           string
	ResourceID   int
	AttemptID    string
	Address      string
	ProviderName string
}

// ReleaseOptions mirrors the keyword arguments of MailboxAllocationLifecycle.release.
type ReleaseOptions struct {
	Outcome         string
	Reason          string
	RetryLimit      *int
	CooldownSeconds *int
	CountFailure    bool // default true semantics via NewReleaseOptions
}

// NewReleaseOptions returns defaults with CountFailure=true.
func NewReleaseOptions(outcome, reason string, retryLimit, cooldownSeconds *int) ReleaseOptions {
	return ReleaseOptions{Outcome: outcome, Reason: reason, RetryLimit: retryLimit, CooldownSeconds: cooldownSeconds, CountFailure: true}
}

// Allocate mirrors MailboxAllocationLifecycle.allocate.
func Allocate(mailboxAccount providers.MailboxAccount, provider, platform, attemptID, taskID, subtaskID string) (*Allocation, error) {
	return allocateHook(mailboxAccount, provider, platform, attemptID, taskID, subtaskID)
}

// Succeed mirrors MailboxAllocationLifecycle.succeed.
func Succeed(allocationID string, accountID int, accountEmail, platform string) error {
	return succeedHook(nil, allocationID, accountID, accountEmail, platform)
}

// SucceedTx marks an allocation succeeded inside a caller-owned transaction.
func SucceedTx(tx *sql.Tx, allocationID string, accountID int, accountEmail, platform string) error {
	return succeedHook(tx, allocationID, accountID, accountEmail, platform)
}

// Release mirrors MailboxAllocationLifecycle.release.
func Release(allocationID string, opts ReleaseOptions) (bool, error) {
	return releaseHook(allocationID, opts)
}

// InterruptActive mirrors interrupt_active (returns count updated).
func InterruptActive() int { return interruptActiveHook() }

// ArchiveAccountMailbox archives the mailbox linked to a deleted/disabled account.
func ArchiveAccountMailbox(accountID int) int { return archiveAccountHook(accountID) }

// ArchiveAccountMailboxes archives mailboxes linked to several accounts.
func ArchiveAccountMailboxes(accountIDs []int) int {
	total := 0
	for _, id := range accountIDs {
		total += archiveAccountHook(id)
	}
	return total
}

// ParsePublicResourceID parses "mbx_<id>" style public ids.
func ParsePublicResourceID(value string) int { return parsePublicResourceHook(value) }

// PublicResourceID formats a resource's public id.
func PublicResourceID(resourceID int) string { return publicResourceHook(resourceID) }

// AllocationIDFromAccount returns the active/succeeded allocation id for an account.
func AllocationIDFromAccount(accountID int) string { return allocationFromAccountHook(accountID) }

var (
	allocateHook = func(mailboxAccount providers.MailboxAccount, provider, platform, attemptID, taskID, subtaskID string) (*Allocation, error) {
		return nil, nil
	}
	succeedHook               = func(tx *sql.Tx, allocationID string, accountID int, accountEmail, platform string) error { return nil }
	releaseHook               = func(allocationID string, opts ReleaseOptions) (bool, error) { return false, nil }
	interruptActiveHook       = func() int { return 0 }
	archiveAccountHook        = func(accountID int) int { return 0 }
	parsePublicResourceHook   = func(value string) int { return 0 }
	publicResourceHook        = func(resourceID int) string { return "" }
	allocationFromAccountHook = func(accountID int) string { return "" }
)

// RegisterHooks lets the mailboxes implementation override facade stubs.
func RegisterHooks(
	allocate func(providers.MailboxAccount, string, string, string, string, string) (*Allocation, error),
	succeed func(*sql.Tx, string, int, string, string) error,
	release func(string, ReleaseOptions) (bool, error),
	interrupt func() int,
	archive func(int) int,
	parsePublic func(string) int,
	public func(int) string,
	allocFromAccount func(int) string,
) {
	if allocate != nil {
		allocateHook = allocate
	}
	if succeed != nil {
		succeedHook = succeed
	}
	if release != nil {
		releaseHook = release
	}
	if interrupt != nil {
		interruptActiveHook = interrupt
	}
	if archive != nil {
		archiveAccountHook = archive
	}
	if parsePublic != nil {
		parsePublicResourceHook = parsePublic
	}
	if public != nil {
		publicResourceHook = public
	}
	if allocFromAccount != nil {
		allocationFromAccountHook = allocFromAccount
	}
}
