package kakaopipe

import (
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
	"fuckgpt-go/internal/tasks"
)

var (
	taskPendingStatuses = map[string]bool{"pending": true, "claimed": true}
	taskRunningStatuses = map[string]bool{"running": true, "cancel_requested": true}
	taskActiveStatuses  = map[string]bool{
		"pending": true, "claimed": true, "running": true, "cancel_requested": true,
	}
	taskFailedStatuses = map[string]bool{"failed": true, "cancelled": true, "interrupted": true}
)

type codexAuth struct {
	AccountID       int
	LastRefresh     sql.NullString
	CreatedAt       sql.NullString
	HasAccessToken  bool
	HasRefreshToken bool
}

type pushDelivery struct {
	AccountID     int
	TargetKey     string
	Status        string
	LastError     string
	LastAttemptAt sql.NullString
	PushedAt      sql.NullString
	UpdatedAt     sql.NullString
}

type postActionsContext struct {
	pushSetting       map[string]any
	authByAccount     map[int]*codexAuth
	taskByID          map[string]*tasks.TaskRow
	deliveryByAccount map[int]*pushDelivery
}

func loadCodexAuth(accountID int) *codexAuth {
	row, err := core.QueryOne(`SELECT account_id, last_refresh, created_at, has_access_token, has_refresh_token
		FROM account_codex_auth WHERE account_id=?`, accountID)
	if err != nil || row == nil {
		return nil
	}
	return &codexAuth{
		AccountID:       rowInt(row, "account_id"),
		LastRefresh:     rowNullStr(row, "last_refresh"),
		CreatedAt:       rowNullStr(row, "created_at"),
		HasAccessToken:  rowBool(row, "has_access_token"),
		HasRefreshToken: rowBool(row, "has_refresh_token"),
	}
}

func loadPushDelivery(accountID int, onlySuccess bool) *pushDelivery {
	query := `SELECT account_id, target_key, status, last_error, last_attempt_at, pushed_at, updated_at
		FROM account_push_deliveries WHERE account_id=? AND target_key=?`
	args := []any{accountID, "nvtokens"}
	if onlySuccess {
		query += ` AND status=?`
		args = append(args, "success")
		query += ` ORDER BY pushed_at DESC LIMIT 1`
	} else {
		query += ` ORDER BY updated_at DESC LIMIT 1`
	}
	row, err := core.QueryOne(query, args...)
	if err != nil || row == nil {
		return nil
	}
	return deliveryFromRow(row)
}

func deliveryFromRow(row map[string]any) *pushDelivery {
	return &pushDelivery{
		AccountID:     rowInt(row, "account_id"),
		TargetKey:     rowStr(row, "target_key"),
		Status:        rowStr(row, "status"),
		LastError:     rowStr(row, "last_error"),
		LastAttemptAt: rowNullStr(row, "last_attempt_at"),
		PushedAt:      rowNullStr(row, "pushed_at"),
		UpdatedAt:     rowNullStr(row, "updated_at"),
	}
}

func inAnySet(value string, sets ...map[string]bool) bool {
	for _, set := range sets {
		if set[value] {
			return true
		}
	}
	return false
}

func hasValidCodexAuth(auth *codexAuth) bool {
	return auth != nil && auth.HasAccessToken && auth.HasRefreshToken
}

func taskStartTime(task *tasks.TaskRow) (time.Time, bool) {
	if task == nil {
		return time.Time{}, false
	}
	if t, ok := parseDateTime(task.StartedAt); ok {
		return t, true
	}
	if t, ok := parseDateTime(task.CreatedAt); ok {
		return t, true
	}
	return time.Time{}, false
}

func codexAuthWasSavedForTask(auth *codexAuth, task *tasks.TaskRow) bool {
	if !hasValidCodexAuth(auth) || task == nil || !isValidNullString(auth.LastRefresh) {
		return false
	}
	refreshed, ok := parseDateTime(auth.LastRefresh.String)
	if !ok {
		return false
	}
	taskStart, ok := taskStartTime(task)
	if !ok {
		return false
	}
	return !refreshed.Before(taskStart)
}

func deliveryCoversCodexAuth(delivery *pushDelivery, auth *codexAuth, notBefore *time.Time) bool {
	if delivery == nil || auth == nil || delivery.Status != "success" || !isValidNullString(delivery.PushedAt) {
		return false
	}
	var credentialAt time.Time
	var ok bool
	if isValidNullString(auth.LastRefresh) {
		credentialAt, ok = parseDateTime(auth.LastRefresh.String)
	} else if isValidNullString(auth.CreatedAt) {
		credentialAt, ok = parseDateTime(auth.CreatedAt.String)
	}
	if !ok {
		return false
	}
	required := credentialAt
	if notBefore != nil && notBefore.After(required) {
		required = *notBefore
	}
	pushed, ok := parseDateTime(delivery.PushedAt.String)
	if !ok {
		return false
	}
	return !pushed.Before(required)
}

func taskAccountResult(task *tasks.TaskRow, accountID int) map[string]any {
	if task == nil {
		return map[string]any{}
	}
	result := task.Result()
	data := asAnyMap(result["data"])
	accounts := asAnyList(data["accounts"])
	for _, raw := range accounts {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if pyInt(item["account_id"]) == accountID {
			return item
		}
	}
	return map[string]any{}
}

func safeTaskError(task *tasks.TaskRow, accountID int) string {
	var accountResult map[string]any
	if accountID > 0 {
		accountResult = taskAccountResult(task, accountID)
	}
	message := text(accountResult["error"])
	if message == "" && task != nil {
		message = task.Error
	}
	return redactSensitiveError(message)
}

func pushTaskAccountOK(task *tasks.TaskRow, accountID int) bool {
	if task == nil {
		return false
	}
	result := task.Result()
	data := asAnyMap(result["data"])
	items := asAnyList(data["results"])
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if pyInt(item["account_id"]) == accountID && pyTruthy(item["ok"]) {
			return true
		}
	}
	return false
}

// NVTokensAutoPushState mirrors application.tasks.get_nvtokens_auto_push_state.
func NVTokensAutoPushState() map[string]any {
	setting := providers.GetSettingByKey("push", "nvtokens")
	if setting == nil || !setting.Enabled {
		return map[string]any{"enabled": false, "reason": "target_disabled"}
	}
	runtime := providers.ResolveRuntimeSettings("push", "nvtokens", nil)
	autoPush := strings.ToLower(strings.TrimSpace(core.Str(runtime["nvtokens_auto_push_after_codex_oauth"])))
	switch autoPush {
	case "1", "true", "yes", "on", "是", "开启", "启用":
	default:
		return map[string]any{"enabled": false, "reason": "auto_push_disabled"}
	}
	endpoint := strings.TrimSpace(core.Str(runtime["nvtokens_endpoint"]))
	if endpoint == "" {
		endpoint = "https://nvtokens.com/api/inventory/cards/import"
	}
	apiKey := strings.TrimSpace(core.Str(runtime["nvtokens_api_key"]))
	if apiKey == "" {
		return map[string]any{"enabled": false, "reason": "target_not_configured"}
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return map[string]any{"enabled": false, "reason": "target_not_configured"}
	}
	return map[string]any{"enabled": true, "reason": ""}
}

func enqueueNVTokensPushAfterCodexOAuth(accountID int, platform, taskID, source string) map[string]any {
	if accountID <= 0 {
		return map[string]any{"enqueued": false, "reason": "invalid_account"}
	}
	state := NVTokensAutoPushState()
	if !pyTruthy(state["enabled"]) {
		reason := text(state["reason"])
		if reason == "" {
			reason = "target_disabled"
		}
		return map[string]any{"enqueued": false, "reason": reason}
	}
	if platform == "" {
		platform = "chatgpt"
	}
	if source == "" {
		source = "codex_oauth"
	}
	task := tasks.CreateAccountPushTask(platform, []int{accountID}, "nvtokens", "codex", source, taskID, nil)
	if task == nil {
		return map[string]any{"enqueued": false, "reason": "enqueue_failed", "error": "Failed to create NexusVault push task"}
	}
	return map[string]any{"enqueued": true, "task_id": core.Str(task["id"])}
}

// loadPostActionsContext mirrors KakaoPipelineService._load_post_actions_context.
func loadPostActionsContext(accountIDs []int, pipelines map[int]*Pipeline) *postActionsContext {
	normalizedSet := map[int]bool{}
	for _, id := range accountIDs {
		if id > 0 {
			normalizedSet[id] = true
		}
	}
	taskIDSet := map[string]bool{}
	for _, p := range pipelines {
		if p == nil {
			continue
		}
		if p.CodexTaskID != "" {
			taskIDSet[p.CodexTaskID] = true
		}
		if p.CodexPushTaskID != "" {
			taskIDSet[p.CodexPushTaskID] = true
		}
	}
	ctx := &postActionsContext{
		pushSetting:       NVTokensAutoPushState(),
		authByAccount:     map[int]*codexAuth{},
		taskByID:          map[string]*tasks.TaskRow{},
		deliveryByAccount: map[int]*pushDelivery{},
	}
	ids := make([]int, 0, len(normalizedSet))
	for id := range normalizedSet {
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return ctx
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	inClause := strings.Join(placeholders, ",")
	if rows, err := core.QueryAll("SELECT account_id, last_refresh, created_at, has_access_token, has_refresh_token FROM account_codex_auth WHERE account_id IN ("+inClause+")", args...); err == nil {
		for _, row := range rows {
			auth := &codexAuth{
				AccountID:       rowInt(row, "account_id"),
				LastRefresh:     rowNullStr(row, "last_refresh"),
				CreatedAt:       rowNullStr(row, "created_at"),
				HasAccessToken:  rowBool(row, "has_access_token"),
				HasRefreshToken: rowBool(row, "has_refresh_token"),
			}
			ctx.authByAccount[auth.AccountID] = auth
		}
	}
	for taskID := range taskIDSet {
		if t := tasks.LoadTaskRow(taskID); t != nil {
			ctx.taskByID[taskID] = t
		}
	}
	if rows, err := core.QueryAll("SELECT account_id, target_key, status, last_error, last_attempt_at, pushed_at, updated_at FROM account_push_deliveries WHERE account_id IN ("+inClause+") AND target_key=?", append(args, "nvtokens")...); err == nil {
		for _, row := range rows {
			d := deliveryFromRow(row)
			ctx.deliveryByAccount[d.AccountID] = d
		}
	}
	return ctx
}

// serializePostActions mirrors KakaoPipelineService._serialize_post_actions.
func serializePostActions(model *Pipeline, accountID int, ctx *postActionsContext) map[string]any {
	pushSetting := map[string]any{}
	if ctx != nil && ctx.pushSetting != nil {
		for k, v := range ctx.pushSetting {
			pushSetting[k] = v
		}
	} else {
		pushSetting = NVTokensAutoPushState()
	}
	pushEnabled := pyTruthy(pushSetting["enabled"])

	loadAuth := func(id int) *codexAuth {
		if ctx != nil {
			return ctx.authByAccount[id]
		}
		return loadCodexAuth(id)
	}
	loadTask := func(id string) *tasks.TaskRow {
		if id == "" {
			return nil
		}
		if ctx != nil {
			return ctx.taskByID[id]
		}
		return tasks.LoadTaskRow(id)
	}
	loadDelivery := func(id int) *pushDelivery {
		if ctx != nil {
			return ctx.deliveryByAccount[id]
		}
		return loadPushDelivery(id, false)
	}

	if model == nil {
		var authorized bool
		if ctx != nil {
			authorized = hasValidCodexAuth(loadAuth(accountID))
		} else if accountID > 0 {
			authorized = hasValidCodexAuth(loadAuth(accountID))
		}
		pushStatus := "skipped"
		if pushEnabled {
			pushStatus = "waiting"
		}
		return map[string]any{
			"codex": map[string]any{
				"status":     "waiting",
				"task_id":    nil,
				"authorized": authorized,
				"error":      "",
			},
			"push": map[string]any{
				"status":     pushStatus,
				"task_id":    nil,
				"enabled":    pushEnabled,
				"error":      "",
				"target_key": "nvtokens",
			},
		}
	}

	accID := model.AccountID
	auth := loadAuth(accID)
	codexTask := loadTask(model.CodexTaskID)
	pushTask := loadTask(model.CodexPushTaskID)
	delivery := loadDelivery(accID)

	authorized := hasValidCodexAuth(auth)
	codexTaskStatus := ""
	if codexTask != nil {
		codexTaskStatus = codexTask.Status
	}
	codexResult := taskAccountResult(codexTask, accID)
	codexStatus := "waiting"
	codexError := ""
	switch {
	case isValidNullString(model.CodexSkippedAt) && authorized:
		codexStatus = "skipped"
	case codexTaskStatus == "interrupted" && codexAuthWasSavedForTask(auth, codexTask):
		codexStatus = "skipped"
	case taskPendingStatuses[codexTaskStatus]:
		codexStatus = "pending"
	case taskRunningStatuses[codexTaskStatus]:
		codexStatus = "running"
	case codexTaskStatus == "succeeded":
		if pyTruthy(codexResult["ok"]) && codexAuthWasSavedForTask(auth, codexTask) {
			codexStatus = "success"
		} else {
			codexStatus = "failed"
			codexError = safeTaskError(codexTask, accID)
			if codexError == "" {
				codexError = "Codex authorization did not save complete credentials"
			}
		}
	case codexTaskStatus == "interrupted" || codexTaskStatus == "cancelled":
		codexStatus = "paused"
		codexError = safeTaskError(codexTask, accID)
		if codexError == "" {
			codexError = "Codex authorization paused"
		}
	case codexTaskStatus == "failed":
		codexStatus = "failed"
		codexError = safeTaskError(codexTask, accID)
		if codexError == "" {
			codexError = "Codex authorization failed"
		}
	case model.CodexEnqueueError != "":
		codexStatus = "failed"
		codexError = redactSensitiveError(model.CodexEnqueueError)
	}

	pushTaskStatus := ""
	if pushTask != nil {
		pushTaskStatus = pushTask.Status
	}
	var completedAt *time.Time
	if t, ok := parseDateTime(model.CompletedAt.String); ok && isValidNullString(model.CompletedAt) {
		completedAt = &t
	} else if t, ok := parseDateTime(model.CompletedAt); ok {
		completedAt = &t
	}
	unlinkedCurrentDelivery := pushTask == nil && authorized && deliveryCoversCodexAuth(delivery, auth, completedAt)
	pushStatus := "waiting"
	pushError := ""
	switch {
	case taskPendingStatuses[pushTaskStatus]:
		pushStatus = "pending"
	case taskRunningStatuses[pushTaskStatus]:
		pushStatus = "running"
	case pushTaskStatus == "succeeded":
		if pushTaskAccountOK(pushTask, accID) {
			pushStatus = "success"
		} else {
			pushStatus = "failed"
			pushError = safeTaskError(pushTask, accID)
			if pushError == "" {
				pushError = "NexusVault push result is incomplete"
			}
		}
	case taskFailedStatuses[pushTaskStatus]:
		var taskStarted time.Time
		startedOK := false
		if pushTask != nil {
			if t, ok := parseDateTime(pushTask.StartedAt); ok {
				taskStarted, startedOK = t, true
			} else if t, ok := parseDateTime(pushTask.CreatedAt); ok {
				taskStarted, startedOK = t, true
			}
		}
		var deliveryUpdated time.Time
		updatedOK := false
		if delivery != nil {
			if t, ok := parseDateTime(delivery.LastAttemptAt); ok {
				deliveryUpdated, updatedOK = t, true
			} else if t, ok := parseDateTime(delivery.UpdatedAt); ok {
				deliveryUpdated, updatedOK = t, true
			}
		}
		manualRetrySucceeded := delivery != nil && deliveryCoversCodexAuth(delivery, auth, nil) && updatedOK && startedOK && !deliveryUpdated.Before(taskStarted)
		if manualRetrySucceeded {
			pushStatus = "success"
		} else if pushTaskStatus == "interrupted" || pushTaskStatus == "cancelled" {
			pushStatus = "paused"
			pushError = safeTaskError(pushTask, accID)
			if pushError == "" {
				pushError = "NexusVault push paused"
			}
		} else {
			pushStatus = "failed"
			pushError = safeTaskError(pushTask, accID)
			if pushError == "" {
				fallback := ""
				if delivery != nil {
					fallback = delivery.LastError
				}
				if fallback == "" {
					fallback = "NexusVault push failed"
				}
				pushError = redactSensitiveError(fallback)
			}
		}
	case unlinkedCurrentDelivery:
		pushStatus = "success"
	case model.CodexPushSkipReason == "already_delivered":
		pushStatus = "success"
	case model.CodexPushSkipReason != "":
		pushStatus = "skipped"
	case model.CodexPushEnqueueError != "":
		pushStatus = "failed"
		pushError = redactSensitiveError(model.CodexPushEnqueueError)
	case !pushEnabled:
		pushStatus = "skipped"
	default:
		pushStatus = "waiting"
	}

	var codexTaskID any
	if model.CodexTaskID != "" {
		codexTaskID = model.CodexTaskID
	}
	var pushTaskID any
	if model.CodexPushTaskID != "" {
		pushTaskID = model.CodexPushTaskID
	}
	var pushedAt any
	if delivery != nil {
		pushedAt = formatDBISO(delivery.PushedAt)
	}
	return map[string]any{
		"codex": map[string]any{
			"status":        codexStatus,
			"task_id":       codexTaskID,
			"authorized":    authorized,
			"error":         codexError,
			"attempt_count": model.CodexAttemptCount,
		},
		"push": map[string]any{
			"status":        pushStatus,
			"task_id":       pushTaskID,
			"enabled":       pushEnabled,
			"error":         pushError,
			"target_key":    "nvtokens",
			"attempt_count": model.CodexPushAttemptCount,
			"pushed_at":     pushedAt,
		},
	}
}

func postActionsNeedBackground(p *Pipeline) bool {
	if p == nil || isValidNullString(p.ArchivedAt) || isValidNullString(p.PurgedAt) ||
		p.State != "completed" || p.FinalResult != "plus" || !p.CodexPostActionArmed {
		return false
	}
	auth := loadCodexAuth(p.AccountID)
	authorized := hasValidCodexAuth(auth)
	var codexTask *tasks.TaskRow
	if p.CodexTaskID != "" {
		codexTask = tasks.LoadTaskRow(p.CodexTaskID)
	}
	codexReady := false
	if isValidNullString(p.CodexSkippedAt) && authorized {
		codexReady = true
	} else if p.CodexTaskID == "" || codexTask == nil {
		return true
	} else if taskActiveStatuses[codexTask.Status] {
		return true
	} else if codexTask.Status == "interrupted" {
		if codexAuthWasSavedForTask(auth, codexTask) {
			return true
		}
		_, started := parseDateTime(codexTask.StartedAt)
		return !started && p.CodexInterruptedRetryCount < maxCodexInterruptedRetries
	} else if codexTask.Status == "succeeded" {
		codexReady = pyTruthy(taskAccountResult(codexTask, p.AccountID)["ok"]) && codexAuthWasSavedForTask(auth, codexTask)
	}
	if !codexReady {
		return false
	}
	if p.CodexPushSkipReason != "" {
		return false
	}
	if p.CodexPushTaskID == "" {
		return true
	}
	pushTask := tasks.LoadTaskRow(p.CodexPushTaskID)
	return pushTask == nil || taskActiveStatuses[pushTask.Status]
}

func postActionRunKey(p *Pipeline) string {
	var anchor time.Time
	ok := false
	if t, valid := parseDateTime(p.CompletedAt); valid && isValidNullString(p.CompletedAt) {
		anchor, ok = t, true
	} else if t, valid := parseDateTime(p.CompletedAt); valid {
		anchor, ok = t, true
	}
	if !ok {
		if t, valid := parseDateTime(p.CreatedAt); valid {
			anchor, ok = t, true
		}
	}
	if !ok {
		anchor = nowUTC()
	}
	stamp := anchor.UTC().UnixMicro()
	return fmt.Sprintf("%d_%d_%d", p.AccountID, p.ID, stamp)
}

func codexPostActionTaskID(p *Pipeline, attempt int) string {
	if attempt < 1 {
		attempt = 1
	}
	return fmt.Sprintf("kakao_codex_%s_%d", postActionRunKey(p), attempt)
}

func pushPostActionTaskID(p *Pipeline, attempt int) string {
	if attempt < 1 {
		attempt = 1
	}
	return fmt.Sprintf("kakao_push_%s_%d", postActionRunKey(p), attempt)
}

const maxCodexInterruptedRetries = 1

// ensureKakaoPushIfReadyLocked mirrors KakaoPipelineService._ensure_kakao_push_if_ready.
func (s *Service) ensureKakaoPushIfReadyLocked(accountID int) (map[string]any, error) {
	candidateTaskID := ""
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil || p.State != "completed" || p.FinalResult != "plus" || !p.CodexPostActionArmed {
		return serializePipeline(p, true, 0, nil), nil
	}
	auth := loadCodexAuth(accountID)
	if !hasValidCodexAuth(auth) {
		return serializePipeline(p, true, 0, nil), nil
	}
	var codexTask *tasks.TaskRow
	if p.CodexTaskID != "" {
		codexTask = tasks.LoadTaskRow(p.CodexTaskID)
	}
	codexReady := false
	if isValidNullString(p.CodexSkippedAt) {
		codexReady = true
	} else if codexTask != nil && codexTask.Status == "succeeded" {
		codexReady = pyTruthy(taskAccountResult(codexTask, accountID)["ok"]) && codexAuthWasSavedForTask(auth, codexTask)
	} else if codexTask != nil && codexTask.Status == "interrupted" && codexAuthWasSavedForTask(auth, codexTask) {
		p.CodexSkippedAt = nullDBTime(nowUTC())
		p.CodexEnqueueError = ""
		p.UpdatedAt = dbTimeString(nowUTC())
		p.appendEvent("Codex credentials survived the interrupted task; browser retry skipped", "info", nil)
		if err := p.Save(); err != nil {
			return nil, err
		}
		codexReady = true
	}
	if !codexReady {
		return serializePipeline(p, true, 0, nil), nil
	}
	var linked *tasks.TaskRow
	if p.CodexPushTaskID != "" {
		linked = tasks.LoadTaskRow(p.CodexPushTaskID)
	}
	if linked != nil {
		return serializePipeline(p, true, 0, nil), nil
	}
	delivery := loadPushDelivery(accountID, true)
	var completedAt *time.Time
	if t, ok := parseDateTime(p.CompletedAt); ok && isValidNullString(p.CompletedAt) {
		completedAt = &t
	} else if t, ok := parseDateTime(p.CompletedAt); ok {
		completedAt = &t
	}
	if deliveryCoversCodexAuth(delivery, auth, completedAt) {
		p.CodexPushTaskID = ""
		p.CodexPushSkipReason = "already_delivered"
		p.CodexPushEnqueueError = ""
		p.CodexPostActionDoneAt = nullDBTime(nowUTC())
		p.UpdatedAt = dbTimeString(nowUTC())
		p.appendEvent("NexusVault already received the current Codex credentials", "info", nil)
		if err := p.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(p, true, 0, nil), nil
	}
	if p.CodexPushSkipReason != "" {
		return serializePipeline(p, true, 0, nil), nil
	}
	if p.CodexPushTaskID != "" {
		candidateTaskID = p.CodexPushTaskID
	} else {
		pushSetting := NVTokensAutoPushState()
		if !pyTruthy(pushSetting["enabled"]) {
			reason := text(pushSetting["reason"])
			if reason == "" {
				reason = "auto_push_disabled"
			}
			p.CodexPushSkipReason = truncateRunes(reason, 120)
			p.CodexPushEnqueueError = ""
			p.CodexPostActionDoneAt = nullDBTime(nowUTC())
			p.UpdatedAt = dbTimeString(nowUTC())
			p.appendEvent("NexusVault automatic push is disabled; push stage skipped", "info", nil)
			if err := p.Save(); err != nil {
				return nil, err
			}
			return serializePipeline(p, true, 0, nil), nil
		}
		p.CodexPushAttemptCount++
		candidateTaskID = pushPostActionTaskID(p, p.CodexPushAttemptCount)
		p.CodexPushTaskID = candidateTaskID
		p.CodexPushEnqueueError = ""
		p.CodexPostActionDoneAt = sql.NullString{}
		p.UpdatedAt = dbTimeString(nowUTC())
		if err := p.Save(); err != nil {
			return nil, err
		}
	}
	outcome := enqueueNVTokensPushAfterCodexOAuth(accountID, "chatgpt", candidateTaskID, "kakao_pipeline")
	p, err = loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return serializePipeline(nil, true, accountID, nil), nil
	}
	if pyTruthy(outcome["enqueued"]) {
		taskID := text(outcome["task_id"])
		if taskID == "" {
			taskID = candidateTaskID
		}
		p.CodexPushTaskID = taskID
		p.CodexPushEnqueueError = ""
		p.CodexPostActionDoneAt = sql.NullString{}
		p.appendEvent("NexusVault background push task created", "info", nil)
	} else if text(outcome["reason"]) != "enqueue_failed" {
		reason := text(outcome["reason"])
		if reason == "" {
			reason = "auto_push_disabled"
		}
		p.CodexPushTaskID = ""
		p.CodexPushSkipReason = truncateRunes(reason, 120)
		p.CodexPushEnqueueError = ""
		p.CodexPostActionDoneAt = nullDBTime(nowUTC())
		p.appendEvent("NexusVault automatic push is unavailable; push stage skipped", "info", nil)
	} else {
		errText := text(outcome["error"])
		if errText == "" {
			errText = "Failed to create NexusVault push task"
		}
		p.CodexPushEnqueueError = redactSensitiveError(errText)
		p.appendWarning(p.CodexPushEnqueueError)
	}
	p.UpdatedAt = dbTimeString(nowUTC())
	if err := p.Save(); err != nil {
		return nil, err
	}
	if pyTruthy(outcome["enqueued"]) {
		tasks.WakeUpTaskRuntime()
	}
	return s.getAccountPipelineLocked(accountID)
}

// startCodexLocked mirrors KakaoPipelineService.start_codex.
func (s *Service) startCodexLocked(accountID int, automatic bool, repair bool) (map[string]any, error) {
	pipeline, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	pipelinePlus := pipeline != nil && pipeline.State == "completed" && pipeline.FinalResult == "plus"
	if !pipelinePlus && !s.accountIsPlus(accountID) {
		return nil, fmt.Errorf("Codex authorization can only start after the account is Plus")
	}
	candidateTaskID := ""
	p, err := loadPipeline(accountID, true, false)
	if err != nil {
		return nil, err
	}
	if p.ID == 0 {
		if err := p.Save(); err != nil {
			return nil, err
		}
	}
	if !pipelinePlus {
		p.State = "completed"
		p.PlusStatus = "plus"
		p.FinalResult = "plus"
		if p.CompletionSource == "" {
			p.CompletionSource = "existing_account_plus"
		}
		if !isValidNullString(p.CompletedAt) {
			p.CompletedAt = nullDBTime(nowUTC())
		}
	}
	p.CodexPostActionArmed = true

	auth := loadCodexAuth(accountID)
	var linked *tasks.TaskRow
	if p.CodexTaskID != "" {
		linked = tasks.LoadTaskRow(p.CodexTaskID)
	}
	existingAuthCanSkip := hasValidCodexAuth(auth) &&
		(linked == nil || (linked.Status == "interrupted" && codexAuthWasSavedForTask(auth, linked)))
	if existingAuthCanSkip {
		if !isValidNullString(p.CodexSkippedAt) {
			p.CodexSkippedAt = nullDBTime(nowUTC())
		}
		p.CodexEnqueueError = ""
		p.UpdatedAt = dbTimeString(nowUTC())
		p.appendEvent("Existing valid Codex authorization found; browser authorization skipped", "info", nil)
		if err := p.Save(); err != nil {
			return nil, err
		}
		return s.ensureKakaoPushIfReadyLocked(accountID)
	}
	if linked != nil && taskActiveStatuses[linked.Status] {
		if err := p.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(p, true, 0, nil), nil
	}
	if linked != nil && linked.Status == "succeeded" {
		linkedOK := pyTruthy(taskAccountResult(linked, accountID)["ok"]) && codexAuthWasSavedForTask(auth, linked)
		if err := p.Save(); err != nil {
			return nil, err
		}
		if linkedOK {
			return s.ensureKakaoPushIfReadyLocked(accountID)
		}
		if automatic {
			return serializePipeline(p, true, 0, nil), nil
		}
	}
	missingLinkedTask := p.CodexTaskID != "" && linked == nil
	interruptedRetry := linked != nil && linked.Status == "interrupted"
	if linked != nil && (linked.Status == "failed" || linked.Status == "cancelled") && automatic {
		if err := p.Save(); err != nil {
			return nil, err
		}
		return serializePipeline(p, true, 0, nil), nil
	}
	if interruptedRetry && automatic {
		_, started := parseDateTime(linked.StartedAt)
		if !repair || started || p.CodexInterruptedRetryCount >= maxCodexInterruptedRetries {
			if err := p.Save(); err != nil {
				return nil, err
			}
			return serializePipeline(p, true, 0, nil), nil
		}
		p.CodexInterruptedRetryCount++
	}
	if missingLinkedTask {
		candidateTaskID = p.CodexTaskID
	} else {
		p.CodexAttemptCount++
		candidateTaskID = codexPostActionTaskID(p, p.CodexAttemptCount)
		p.CodexTaskID = candidateTaskID
	}
	p.CodexSkippedAt = sql.NullString{}
	p.CodexEnqueueError = ""
	p.CodexPushTaskID = ""
	p.CodexPushAttemptCount = 0
	p.CodexPushSkipReason = ""
	p.CodexPushEnqueueError = ""
	p.CodexPostActionDoneAt = sql.NullString{}
	p.UpdatedAt = dbTimeString(nowUTC())
	if err := p.Save(); err != nil {
		return nil, err
	}

	task := tasks.CreateCodexOAuthBatchTask("chatgpt", []int{accountID}, nil, 1, candidateTaskID, "kakao_pipeline", map[string]any{"auto_push_after_oauth": false})
	if task == nil {
		p, _ := loadPipeline(accountID, false, false)
		if p != nil {
			p.CodexEnqueueError = redactSensitiveError("Failed to create Codex authorization task")
			p.UpdatedAt = dbTimeString(nowUTC())
			p.appendWarning(p.CodexEnqueueError)
			_ = p.Save()
		}
		return s.getAccountPipelineLocked(accountID)
	}
	taskID := text(task["id"])
	if taskID == "" {
		taskID = candidateTaskID
	}
	p, err = loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p != nil {
		p.CodexTaskID = taskID
		p.CodexEnqueueError = ""
		p.UpdatedAt = dbTimeString(nowUTC())
		p.appendEvent("Codex authorization task created", "info", nil)
		if err := p.Save(); err != nil {
			return nil, err
		}
	}
	tasks.WakeUpTaskRuntime()
	return s.getAccountPipelineLocked(accountID)
}

// StartCodex starts or retries the single-account Codex stage.
func (s *Service) StartCodex(accountID int) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	return s.startCodexLocked(accountID, false, false)
}

// reconcileCodexPostActionsLocked mirrors KakaoPipelineService.reconcile_codex_post_actions.
func (s *Service) reconcileCodexPostActionsLocked(accountID int) (map[string]any, error) {
	p, err := loadPipeline(accountID, false, false)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return serializePipeline(p, true, 0, nil), nil
	}
	if !postActionsNeedBackground(p) {
		if p.CodexPostActionArmed && !isValidNullString(p.CodexPostActionDoneAt) {
			p.CodexPostActionDoneAt = nullDBTime(nowUTC())
			p.UpdatedAt = dbTimeString(nowUTC())
			if err := p.Save(); err != nil {
				return nil, err
			}
		}
		return serializePipeline(p, true, 0, nil), nil
	}
	var task *tasks.TaskRow
	if p.CodexTaskID != "" {
		task = tasks.LoadTaskRow(p.CodexTaskID)
	}
	auth := loadCodexAuth(accountID)
	codexReady := (isValidNullString(p.CodexSkippedAt) && hasValidCodexAuth(auth)) ||
		(task != nil && task.Status == "succeeded" && pyTruthy(taskAccountResult(task, accountID)["ok"]) && codexAuthWasSavedForTask(auth, task)) ||
		(task != nil && task.Status == "interrupted" && codexAuthWasSavedForTask(auth, task))

	var result map[string]any
	if codexReady {
		result, err = s.ensureKakaoPushIfReadyLocked(accountID)
	} else {
		result, err = s.startCodexLocked(accountID, true, true)
	}
	if err != nil {
		return nil, err
	}
	p, loadErr := loadPipeline(accountID, false, false)
	if loadErr == nil && p != nil {
		if postActionsNeedBackground(p) {
			if result == nil {
				result = map[string]any{}
			}
			result["_background_state"] = codexPostActionState
		} else if !isValidNullString(p.CodexPostActionDoneAt) {
			p.CodexPostActionDoneAt = nullDBTime(nowUTC())
			p.UpdatedAt = dbTimeString(nowUTC())
			if err := p.Save(); err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

// ReconcileCodexPostActions repairs and advances an armed Codex/push post-action chain.
func (s *Service) ReconcileCodexPostActions(accountID int) (map[string]any, error) {
	lock := accountLock(accountID)
	lock.Lock()
	defer lock.Unlock()
	return s.reconcileCodexPostActionsLocked(accountID)
}
