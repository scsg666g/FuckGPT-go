package tasks

// Task types mirroring application.tasks constants.
const (
	TypeRegister           = "register"
	TypeAccountCheckAll    = "account_check_all"
	TypePlatformAction     = "platform_action"
	TypeCodexOAuthBatch    = "codex_oauth_batch"
	TypeReloginBatch       = "relogin_batch"
	TypeAccountPush        = "account_push"
	TypeWorkflowStep       = "workflow_step"
	CPAScheduledPushSource = "cpa_schedule"
)

// Task statuses mirroring application.tasks constants.
const (
	StatusPending         = "pending"
	StatusClaimed         = "claimed"
	StatusRunning         = "running"
	StatusSucceeded       = "succeeded"
	StatusFailed          = "failed"
	StatusInterrupted     = "interrupted"
	StatusCancelRequested = "cancel_requested"
	StatusCancelled       = "cancelled"
)

const (
	MaxRegisterConcurrency        = 20
	MaxCodexOAuthBatchConcurrency = 20
	MaxReloginBatchConcurrency    = 10
)

var TerminalTaskStatuses = map[string]bool{
	StatusSucceeded: true, StatusFailed: true, StatusInterrupted: true, StatusCancelled: true,
}
var ActiveTaskStatuses = map[string]bool{
	StatusClaimed: true, StatusRunning: true, StatusCancelRequested: true,
}

// IsStopRequested mirrors STOP_REQUEST_TASK_STATUSES.
func IsStopRequested(status string) bool {
	return TerminalTaskStatuses[status] || status == StatusCancelRequested
}
