package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"openagentx/internal/domain"
)

const approvalRequestColumns = `approval_request_id, task_id, mode, target_run_id, expected_run_version,
	scope_digest, state, expires_at, created_at`

func scanApprovalRequest(scanner rowScanner) (*domain.ApprovalRequest, error) {
	var request domain.ApprovalRequest
	var targetRun sql.NullString
	var expected sql.NullInt64
	var expires, created string
	if err := scanner.Scan(&request.ID, &request.TaskID, &request.Mode, &targetRun, &expected,
		&request.ScopeDigest, &request.State, &expires, &created); err != nil {
		return nil, err
	}
	request.TargetRunID = targetRun.String
	request.ExpectedRunVersion = expected.Int64
	var err error
	if request.ExpiresAt, err = parseTime(expires); err != nil {
		return nil, err
	}
	if request.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}
	return &request, nil
}

func (r *Repository) CreateApprovalRequest(ctx context.Context, request *domain.ApprovalRequest, event *domain.JournalEvent) error {
	if request == nil {
		return domain.ErrInvalidInput("approval request is required")
	}
	now := r.now().UTC()
	request.CreatedAt = normalizeTime(request.CreatedAt, now)
	if request.State == "" {
		request.State = domain.ApprovalRequestPending
	}
	if err := request.Validate(); err != nil {
		return err
	}
	if event == nil {
		return domain.ErrInvalidInput("approval event is required")
	}
	if err := validateJournalForAggregate(event, "approval_request", request.ID, now); err != nil {
		return err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskStatus domain.TaskStatus
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE task_id=?`, request.TaskID).Scan(&taskStatus); errors.Is(err, sql.ErrNoRows) {
		return domain.ErrTaskNotFound
	} else if err != nil {
		return fmt.Errorf("load Approval Task: %w", err)
	}
	if (&domain.Task{Status: taskStatus}).IsTerminal() || taskStatus == domain.TaskStatusCancelRequested {
		return domain.ErrInvalidTransition
	}
	if request.Mode == domain.ApprovalModeNative {
		var runTaskID string
		var runStatus domain.RunAttemptStatus
		var runVersion int64
		if err := tx.QueryRowContext(ctx, `SELECT task_id, status, version FROM run_attempts WHERE run_id=?`, request.TargetRunID).
			Scan(&runTaskID, &runStatus, &runVersion); errors.Is(err, sql.ErrNoRows) {
			return domain.ErrApprovalStale
		} else if err != nil {
			return fmt.Errorf("load native Approval RunAttempt: %w", err)
		}
		if runTaskID != request.TaskID || !runStatus.Active() || runVersion != request.ExpectedRunVersion {
			return domain.ErrApprovalStale
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO approval_requests (
		approval_request_id, task_id, mode, target_run_id, expected_run_version, scope_digest, state, expires_at, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, request.ID, request.TaskID, request.Mode,
		nullableText(request.TargetRunID), nullablePositive(request.ExpectedRunVersion), request.ScopeDigest,
		request.State, formatTime(request.ExpiresAt), formatTime(request.CreatedAt))
	if err != nil {
		return fmt.Errorf("create approval request: %w", err)
	}
	if err := insertJournal(ctx, tx, event); err != nil {
		return err
	}
	return commit(tx)
}

func (r *Repository) GetApprovalRequest(ctx context.Context, id string) (*domain.ApprovalRequest, error) {
	request, err := scanApprovalRequest(r.readDB().QueryRowContext(ctx, `SELECT `+approvalRequestColumns+` FROM approval_requests WHERE approval_request_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get approval request: %w", err)
	}
	return request, nil
}

func (r *Repository) GetApprovalDecision(ctx context.Context, id string) (*domain.ApprovalDecision, error) {
	var decision domain.ApprovalDecision
	var createdAt string
	err := r.readDB().QueryRowContext(ctx, `SELECT approval_decision_id, approval_request_id, decided_by,
		decision, state, idempotency_key, created_at FROM approval_decisions WHERE approval_decision_id=?`, id).Scan(
		&decision.ID, &decision.ApprovalRequestID, &decision.DecidedBy, &decision.Decision,
		&decision.State, &decision.IdempotencyKey, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get ApprovalDecision: %w", err)
	}
	decision.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return nil, err
	}
	return &decision, nil
}

// RequestTaskCancel is the Task-level cancellation linearization point. The
// optional control item is only a best-effort interrupt for the active run.
func (r *Repository) RequestTaskCancel(ctx context.Context, taskID string, expectedVersion int64, requestedBy string,
	item *domain.MailboxItem, taskEvent *domain.JournalEvent, mailboxEvent *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error) {
	return r.requestTaskCancel(ctx, taskID, expectedVersion, requestedBy, item, taskEvent, mailboxEvent, false)
}

// CancelQueuedTask is a compare-and-cancel, never an interrupt of a running turn.
func (r *Repository) CancelQueuedTask(ctx context.Context, taskID string, version int64, actor string, item *domain.MailboxItem, event, mailboxEvent *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error) {
	return r.requestTaskCancel(ctx, taskID, version, actor, item, event, mailboxEvent, true)
}

func (r *Repository) requestTaskCancel(ctx context.Context, taskID string, expectedVersion int64, requestedBy string,
	item *domain.MailboxItem, taskEvent, mailboxEvent *domain.JournalEvent, onlyQueued bool) (*domain.Task, *domain.MailboxItem, error) {
	c, err := r.beginTaskCommand(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer c.tx.Rollback()
	result, createdItem, err := c.requestTaskCancel(ctx, taskID, expectedVersion, requestedBy, item, taskEvent, mailboxEvent, onlyQueued)
	if err != nil {
		return nil, nil, err
	}
	if err := c.commit(); err != nil {
		return nil, nil, err
	}
	return result, createdItem, nil
}

func (c *taskCommandTx) requestTaskCancel(ctx context.Context, taskID string, expectedVersion int64, requestedBy string,
	item *domain.MailboxItem, taskEvent, mailboxEvent *domain.JournalEvent, onlyQueued bool) (*domain.Task, *domain.MailboxItem, error) {
	r, tx := c.repo, c.tx
	if expectedVersion <= 0 {
		return nil, nil, domain.ErrInvalidInput("expected task version is required")
	}
	now := r.now().UTC()

	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE task_id=?`, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, domain.ErrTaskNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if onlyQueued {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM run_attempts WHERE task_id=? AND status IN ('starting','running','waiting_approval','finishing')`, taskID).Scan(&active); err != nil {
			return nil, nil, err
		}
		if task.Status != domain.TaskStatusQueued || active != 0 {
			return nil, nil, domain.ErrConflict("任务已开始或已结束；仅撤销排队中的询问")
		}
	}
	if task.Status == domain.TaskStatusCancelRequested || (task.Status == domain.TaskStatusCanceled && task.CancelRequestedBy != nil) {
		if task.CancelRequestedBy != nil && *task.CancelRequestedBy == requestedBy {
			return task, nil, nil
		}
		return nil, nil, domain.ErrConflict("task cancellation already requested by another principal")
	}
	if task.Version != expectedVersion {
		return nil, nil, domain.ErrStaleVersion
	}
	if task.IsTerminal() {
		return nil, nil, domain.ErrTerminalState
	}
	if taskEvent == nil {
		return nil, nil, domain.ErrInvalidInput("cancel task event is required")
	}
	if onlyQueued {
		if err := recordCanceledClaimTx(ctx, tx, task, taskEvent); err != nil {
			return nil, nil, err
		}
	}
	task.Version++
	task.Status = domain.TaskStatusCancelRequested
	task.CancelRequestedBy = &requestedBy
	at := formatTime(now)
	task.CancelRequestedAt = &at
	task.UpdatedAt = at
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET version=?, status=?, cancel_requested_by=?, cancel_requested_at=?, updated_at=? WHERE task_id=? AND version=?`,
		task.Version, task.Status, requestedBy, at, at, task.ID, expectedVersion)
	if err != nil {
		return nil, nil, fmt.Errorf("request task cancel: %w", err)
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return nil, nil, domain.ErrStaleVersion
	}
	if err := validateJournalForAggregate(taskEvent, "task", task.ID, now); err != nil {
		return nil, nil, err
	}
	if err := insertJournal(ctx, tx, taskEvent); err != nil {
		return nil, nil, err
	}
	var active *domain.RunAttempt
	var createdItem *domain.MailboxItem
	active, err = scanRunAttempt(tx.QueryRowContext(ctx, `SELECT run_id, task_id, agent_id, version, status, worker_instance_id, fencing_token, lease_until,
		execution_spec_version, requested_execution_json, resolved_execution_json, adapter_id, backend_id, model, reasoning_mode, reasoning_value,
		started_at, finished_at, result_json, created_at, updated_at FROM run_attempts WHERE task_id=? AND status IN ('starting','running','waiting_approval','finishing') LIMIT 1`, task.ID))
	if err == nil && item != nil {
		item.TargetAgentID = task.TargetAgentID
		item.TaskID = task.ID
		item.Kind = domain.MailboxKindCancel
		item.Lane = domain.MailboxLaneControl
		item.TargetRunID = active.ID
		item.ExpectedRunVersion = active.Version
		item.State = domain.MailboxStatePending
		item.CreatedAt = now
		if err := item.ValidateForInsert(); err != nil {
			return nil, nil, err
		}
		if mailboxEvent == nil {
			return nil, nil, domain.ErrInvalidInput("cancel mailbox event is required")
		}
		if err := insertMailbox(ctx, tx, item); err != nil {
			return nil, nil, err
		}
		if err := validateJournalForAggregate(mailboxEvent, "mailbox_item", item.ID, now); err != nil {
			return nil, nil, err
		}
		if err := insertJournal(ctx, tx, mailboxEvent); err != nil {
			return nil, nil, err
		}
		createdItem = item
	} else if errors.Is(err, domain.ErrNotFound) {
		// No physical turn is active. Cancel the durable work in this same
		// transaction so an existing claim or a later poll cannot start it.
		if err := settleInactiveCancellation(ctx, tx, task, taskEvent, now); err != nil {
			return nil, nil, err
		}
	} else if err != nil {
		return nil, nil, fmt.Errorf("find active run for cancel: %w", err)
	}
	c.changed = true
	return task, createdItem, nil
}

func settleInactiveCancellation(ctx context.Context, tx *sql.Tx, task *domain.Task, source *domain.JournalEvent, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT mailbox_item_id, state FROM mailbox_items WHERE task_id=? AND state IN ('pending','claimed') ORDER BY sequence`, task.ID)
	if err != nil {
		return fmt.Errorf("find canceled task mailbox: %w", err)
	}
	type pendingItem struct{ id, state string }
	var items []pendingItem
	for rows.Next() {
		var item pendingItem
		if err := rows.Scan(&item.id, &item.state); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	appendEvent := func(aggregateType, id, eventType, from, to string) error {
		payload, err := json.Marshal(map[string]string{"from_state": from, "to_state": to, "task_id": task.ID, "reason": "cancel_without_active_run"})
		if err != nil {
			return err
		}
		event := &domain.JournalEvent{ID: "event-cancel-" + uuid.NewString(), OrganizationID: task.OrganizationID,
			AggregateType: aggregateType, AggregateID: id, EventType: eventType, ActorPrincipalID: source.ActorPrincipalID,
			Payload: payload, CreatedAt: now}
		if err := validateJournalForAggregate(event, aggregateType, id, now); err != nil {
			return err
		}
		return insertJournal(ctx, tx, event)
	}
	for _, item := range items {
		result, err := tx.ExecContext(ctx, `UPDATE mailbox_items SET state='superseded', worker_instance_id=NULL, fencing_token=NULL, lease_until=NULL
			WHERE mailbox_item_id=? AND state=?`, item.id, item.state)
		if err != nil {
			return fmt.Errorf("supersede canceled task mailbox: %w", err)
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			return domain.ErrConflict("canceled task mailbox changed")
		}
		if err := appendEvent("mailbox_item", item.id, "mailbox.superseded", item.state, "superseded"); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET status='canceled' WHERE task_id=? AND version=? AND status='cancel_requested'`, task.ID, task.Version)
	if err != nil {
		return fmt.Errorf("settle inactive task cancel: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return domain.ErrStaleVersion
	}
	task.Status = domain.TaskStatusCanceled
	if err := settleSessionHandoffTx(ctx, tx, task, now); err != nil {
		return err
	}
	return appendEvent("task", task.ID, "task.canceled", "cancel_requested", "canceled")
}

func (r *Repository) DecideApproval(ctx context.Context, requestID string, decision *domain.ApprovalDecision, item *domain.MailboxItem,
	decisionEvent *domain.JournalEvent, mailboxEvent *domain.JournalEvent) (*domain.ApprovalDecision, *domain.MailboxItem, error) {
	return r.decideApproval(ctx, requestID, 0, decision, item, decisionEvent, mailboxEvent)
}

// DecideApprovalAtVersion enforces the caller's task snapshot in the same
// transaction as the decision, mailbox delivery and journal. A persisted replay
// is resolved before CAS so retrying the original command stays idempotent.
func (r *Repository) DecideApprovalAtVersion(ctx context.Context, requestID string, expectedVersion int64, decision *domain.ApprovalDecision, item *domain.MailboxItem,
	decisionEvent *domain.JournalEvent, mailboxEvent *domain.JournalEvent) (*domain.ApprovalDecision, *domain.MailboxItem, error) {
	if expectedVersion <= 0 {
		return nil, nil, domain.ErrInvalidInput("expected task version is required")
	}
	return r.decideApproval(ctx, requestID, expectedVersion, decision, item, decisionEvent, mailboxEvent)
}

func (r *Repository) decideApproval(ctx context.Context, requestID string, expectedVersion int64, decision *domain.ApprovalDecision, item *domain.MailboxItem,
	decisionEvent *domain.JournalEvent, mailboxEvent *domain.JournalEvent) (*domain.ApprovalDecision, *domain.MailboxItem, error) {
	if decision == nil {
		return nil, nil, domain.ErrInvalidInput("approval decision is required")
	}
	if decision.State == "" {
		decision.State = domain.ApprovalDecisionPersisted
	}
	if err := decision.Validate(); err != nil {
		return nil, nil, err
	}
	now := r.now().UTC()
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	request, err := scanApprovalRequest(tx.QueryRowContext(ctx, `SELECT `+approvalRequestColumns+` FROM approval_requests WHERE approval_request_id=?`, requestID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if decision.ApprovalRequestID != request.ID {
		return nil, nil, domain.ErrInvalidInput("decision request mismatch")
	}
	var existing domain.ApprovalDecision
	var existingCreatedAt string
	err = tx.QueryRowContext(ctx, `SELECT approval_decision_id, approval_request_id, decided_by, decision, state, idempotency_key, created_at FROM approval_decisions WHERE decided_by=? AND idempotency_key=?`, decision.DecidedBy, decision.IdempotencyKey).Scan(&existing.ID, &existing.ApprovalRequestID, &existing.DecidedBy, &existing.Decision, &existing.State, &existing.IdempotencyKey, &existingCreatedAt)
	if err == nil {
		if existing.ApprovalRequestID != request.ID || existing.Decision != decision.Decision {
			return nil, nil, domain.ErrIdempotencyConflict
		}
		existing.CreatedAt, err = parseTime(existingCreatedAt)
		if err != nil {
			return nil, nil, err
		}
		return &existing, nil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if expectedVersion > 0 {
		var taskVersion int64
		if err := tx.QueryRowContext(ctx, `SELECT version FROM tasks WHERE task_id=?`, request.TaskID).Scan(&taskVersion); err != nil {
			return nil, nil, err
		}
		if taskVersion != expectedVersion {
			return nil, nil, domain.ErrStaleVersion
		}
	}
	if request.State != domain.ApprovalRequestPending {
		return nil, nil, domain.ErrApprovalStale
	}
	if !now.Before(request.ExpiresAt) {
		if _, err := tx.ExecContext(ctx, `UPDATE approval_requests SET state=? WHERE approval_request_id=? AND state='pending'`, domain.ApprovalRequestExpired, request.ID); err != nil {
			return nil, nil, err
		}
		if decisionEvent == nil {
			return nil, nil, domain.ErrInvalidInput("expired approval event is required")
		}
		decisionEvent.EventType = "approval.expired"
		if err := validateJournalForAggregate(decisionEvent, "approval_request", request.ID, now); err != nil {
			return nil, nil, err
		}
		if err := insertJournal(ctx, tx, decisionEvent); err != nil {
			return nil, nil, err
		}
		if err := commit(tx); err != nil {
			return nil, nil, err
		}
		return nil, nil, domain.ErrApprovalStale
	}
	var targetAgentID string
	var taskStatus domain.TaskStatus
	if err := tx.QueryRowContext(ctx, `SELECT target_agent_id, status FROM tasks WHERE task_id=?`, request.TaskID).Scan(&targetAgentID, &taskStatus); err != nil {
		return nil, nil, fmt.Errorf("load Approval target Agent: %w", err)
	}
	markStale := func() error {
		if _, err := tx.ExecContext(ctx, `UPDATE approval_requests SET state=? WHERE approval_request_id=? AND state='pending'`, domain.ApprovalRequestStale, request.ID); err != nil {
			return err
		}
		if decisionEvent == nil {
			return domain.ErrInvalidInput("stale approval event is required")
		}
		decisionEvent.EventType = "approval.stale"
		if err := validateJournalForAggregate(decisionEvent, "approval_request", request.ID, now); err != nil {
			return err
		}
		if err := insertJournal(ctx, tx, decisionEvent); err != nil {
			return err
		}
		return commit(tx)
	}
	if taskStatus == domain.TaskStatusCancelRequested || (&domain.Task{Status: taskStatus}).IsTerminal() {
		if err := markStale(); err != nil {
			return nil, nil, err
		}
		return nil, nil, domain.ErrApprovalStale
	}
	if request.Mode == domain.ApprovalModeNative {
		var runTaskID string
		var status string
		var version int64
		runErr := tx.QueryRowContext(ctx, `SELECT task_id, status, version FROM run_attempts WHERE run_id=?`, request.TargetRunID).Scan(&runTaskID, &status, &version)
		if runErr != nil && !errors.Is(runErr, sql.ErrNoRows) {
			return nil, nil, fmt.Errorf("load native Approval RunAttempt: %w", runErr)
		}
		if errors.Is(runErr, sql.ErrNoRows) || runTaskID != request.TaskID || version != request.ExpectedRunVersion || !domain.RunAttemptStatus(status).Active() {
			if err := markStale(); err != nil {
				return nil, nil, err
			}
			return nil, nil, domain.ErrApprovalStale
		}
	}
	decision.State = domain.ApprovalDecisionPersisted
	decision.CreatedAt = now
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_decisions (approval_decision_id, approval_request_id, decided_by, decision, state, idempotency_key, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, decision.ID, request.ID, decision.DecidedBy, decision.Decision, decision.State, decision.IdempotencyKey, formatTime(now)); err != nil {
		return nil, nil, fmt.Errorf("persist approval decision: %w", err)
	}
	newState := domain.ApprovalRequestRejected
	if decision.Decision == domain.ApprovalDecisionApprove {
		newState = domain.ApprovalRequestApproved
	}
	if _, err := tx.ExecContext(ctx, `UPDATE approval_requests SET state=? WHERE approval_request_id=? AND state='pending'`, newState, request.ID); err != nil {
		return nil, nil, err
	}
	if decisionEvent == nil {
		return nil, nil, domain.ErrInvalidInput("approval decision event is required")
	}
	if err := validateJournalForAggregate(decisionEvent, "approval_request", request.ID, now); err != nil {
		return nil, nil, err
	}
	if err := insertJournal(ctx, tx, decisionEvent); err != nil {
		return nil, nil, err
	}
	var createdItem *domain.MailboxItem
	if request.Mode == domain.ApprovalModeNative {
		if item == nil {
			return nil, nil, domain.ErrInvalidInput("native approval mailbox item is required")
		}
		item.TargetAgentID = targetAgentID
		item.Kind = domain.MailboxKindApproval
		item.Lane = domain.MailboxLaneControl
		item.TaskID = request.TaskID
		item.TargetRunID = request.TargetRunID
		item.ExpectedRunVersion = request.ExpectedRunVersion
		item.ApprovalRequestID = request.ID
		item.ApprovalDecisionID = decision.ID
		item.State = domain.MailboxStatePending
		item.CreatedAt = now
		if err := insertMailbox(ctx, tx, item); err != nil {
			return nil, nil, err
		}
		if mailboxEvent == nil {
			return nil, nil, domain.ErrInvalidInput("approval mailbox event is required")
		}
		if err := validateJournalForAggregate(mailboxEvent, "mailbox_item", item.ID, now); err != nil {
			return nil, nil, err
		}
		if err := insertJournal(ctx, tx, mailboxEvent); err != nil {
			return nil, nil, err
		}
		createdItem = item
	}
	if err := r.inject(FaultBeforeCommit); err != nil {
		return nil, nil, err
	}
	if err := commit(tx); err != nil {
		return nil, nil, err
	}
	return decision, createdItem, nil
}

func (r *Repository) ConsumePreflightApproval(ctx context.Context, taskID string, scopeDigest string, event *domain.JournalEvent) (*domain.ApprovalRequest, error) {
	now := r.now().UTC()
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	request, err := scanApprovalRequest(tx.QueryRowContext(ctx, `SELECT `+approvalRequestColumns+` FROM approval_requests WHERE task_id=? AND mode='preflight' AND state='approved' AND scope_digest=? ORDER BY created_at ASC LIMIT 1`, taskID, scopeDigest))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !now.Before(request.ExpiresAt) {
		_, _ = tx.ExecContext(ctx, `UPDATE approval_requests SET state='expired' WHERE approval_request_id=?`, request.ID)
		_ = tx.Commit()
		return nil, domain.ErrApprovalStale
	}
	if event == nil {
		return nil, domain.ErrInvalidInput("approval consume event is required")
	}
	result, err := tx.ExecContext(ctx, `UPDATE approval_requests SET state='consumed' WHERE approval_request_id=? AND state='approved'`, request.ID)
	if err != nil {
		return nil, err
	}
	affected, err := result.RowsAffected()
	if err != nil || affected != 1 {
		return nil, domain.ErrApprovalStale
	}
	if err := validateJournalForAggregate(event, "approval_request", request.ID, now); err != nil {
		return nil, err
	}
	if err := insertJournal(ctx, tx, event); err != nil {
		return nil, err
	}
	if err := r.inject(FaultBeforeCommit); err != nil {
		return nil, err
	}
	if err := commit(tx); err != nil {
		return nil, err
	}
	request.State = domain.ApprovalRequestConsumed
	return request, nil
}
