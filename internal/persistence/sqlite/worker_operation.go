package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"openagentx/internal/api"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// The per-instance head serves two purposes: exact confirmation of the only
// outstanding request on each serial lane, and a floor that fences late
// duplicates even after a more recent receipt has replaced the original.
func operationHead(ctx context.Context, tx *sql.Tx, worker string, op domain.WorkerOperation) (domain.WorkerOperationReceipt, error) {
	got := domain.WorkerOperationReceipt{WorkerOperation: op, State: domain.OpUnknown}
	if err := op.Validate(); err != nil {
		return got, err
	}
	var ordinal int64
	var digest, state, id string
	err := tx.QueryRowContext(ctx, `SELECT ordinal,request_digest,state,resource_id FROM worker_operation_receipts
 WHERE worker_instance_id=? AND kind=?`, worker, op.Kind).Scan(&ordinal, &digest, &state, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return got, nil
	}
	if err != nil {
		return got, err
	}
	if ordinal > op.Ordinal {
		return got, domain.ErrStaleVersion
	}
	if ordinal == op.Ordinal {
		if digest != op.Digest {
			return got, domain.ErrConflict("Worker operation digest mismatch")
		}
		got.State, got.ResourceID = state, id
	}
	return got, nil
}

func saveOperation(ctx context.Context, tx *sql.Tx, guard domain.WorkerWriteGuard, op domain.WorkerOperation, state, resourceID string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO worker_operation_receipts(worker_instance_id,kind,ordinal,request_digest,state,resource_id,recorded_at)
 VALUES (?,?,?,?,?,?,?) ON CONFLICT(worker_instance_id,kind) DO UPDATE SET
 ordinal=excluded.ordinal,request_digest=excluded.request_digest,state=excluded.state,
 resource_id=excluded.resource_id,recorded_at=excluded.recorded_at
 WHERE worker_operation_receipts.ordinal<excluded.ordinal`, guard.WorkerInstanceID, op.Kind, op.Ordinal, op.Digest, state, resourceID, formatTime(guard.CheckedAt))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return domain.ErrStaleVersion
	}
	return nil
}

// Never commit a business effect without its receipt. Internal calls without
// a wire operation still observe all credential/lease checks.
func commitWorker(ctx context.Context, tx *sql.Tx, guard domain.WorkerWriteGuard, kind, resourceID string) error {
	if op := guard.Operation; op != nil {
		if op.Kind != kind {
			return domain.ErrInvalidState
		}
		if err := saveOperation(ctx, tx, guard, *op, domain.OpCommitted, resourceID); err != nil {
			return err
		}
	}
	return commit(tx)
}

// ResolveWorkerOperation never executes the original command. The read-only
// form can report unknown. Sealing takes the same IMMEDIATE write lock as the
// original request, re-authorizes after acquisition and installs a negative
// receipt before returning not_committed. Either the caller or the seal wins.
func (r *Repository) ResolveWorkerOperation(ctx context.Context, guard domain.WorkerWriteGuard, op domain.WorkerOperation, seal bool) (*api.ResolveOperationResponse, error) {
	if err := op.Validate(); err != nil {
		return nil, err
	}
	begin := r.beginRead
	if seal {
		begin = r.begin
	}
	tx, err := begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	guard.Operation = nil
	if _, err = r.loadGuardedWorker(ctx, tx, &guard); err != nil {
		return nil, err
	}
	got, err := operationHead(ctx, tx, guard.WorkerInstanceID, op)
	if err != nil {
		return nil, err
	}
	if got.State == domain.OpUnknown && seal {
		if err = saveOperation(ctx, tx, guard, op, domain.OpNotCommitted, ""); err != nil {
			return nil, err
		}
		if err = commit(tx); err != nil {
			return nil, err
		}
		got.State = domain.OpNotCommitted
	}
	reply := &api.ResolveOperationResponse{Receipt: got}
	if got.State != domain.OpCommitted {
		return reply, nil
	}
	// Act only on a still-current resource. Never rebuild a turn from today's
	// defaults or infer an old request's result from a different task.
	id := got.ResourceID
	switch op.Kind {
	case domain.OpMailboxClaim:
		reply.Mailbox, err = scanMailbox(tx.QueryRowContext(ctx, `SELECT `+mailboxColumns+` FROM mailbox_items WHERE mailbox_item_id=?
		AND state='claimed' AND target_agent_id=? AND worker_instance_id=? AND fencing_token=? AND lease_until>?`,
			id, guard.AgentID, guard.WorkerInstanceID, guard.FencingToken, formatTime(guard.CheckedAt)))
	case domain.OpControlClaim:
		reply.Command, err = scanWorkerCommand(tx.QueryRowContext(ctx, `SELECT `+workerCommandColumns+` FROM worker_commands
		WHERE worker_command_id=? AND worker_instance_id=? AND generation=? AND state='claimed' AND lease_until>?`, id, guard.WorkerInstanceID, guard.Generation, formatTime(guard.CheckedAt)))
	case domain.OpBegin:
		if id == "" {
			return nil, domain.ErrManagedCollaborationPaused
		}
		reply.Begin, err = restoreUnstartedTurn(ctx, tx, guard, id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrStaleVersion
	}
	if err != nil {
		return nil, err
	}
	return reply, nil
}

func restoreUnstartedTurn(ctx context.Context, tx *sql.Tx, guard domain.WorkerWriteGuard, runID string) (*api.BeginAttemptResponse, error) {
	run, err := scanProjectedRunAttempt(tx.QueryRowContext(ctx, `SELECT `+projectedRunColumns+` FROM run_attempts WHERE run_id=?`, runID))
	if err != nil {
		return nil, err
	}
	if run.Status != domain.RunAttemptStarting || run.WorkerInstanceID != guard.WorkerInstanceID || run.AgentID != guard.AgentID ||
		run.FencingToken != guard.FencingToken || !guard.CheckedAt.Before(run.LeaseUntil) || run.Version != 1 {
		return nil, domain.ErrStaleVersion
	}
	var payload string
	if err = tx.QueryRowContext(ctx, `SELECT payload_json FROM event_journal WHERE aggregate_type='run_attempt' AND aggregate_id=? AND event_type='run_attempt.started'`, runID).Scan(&payload); err != nil {
		return nil, err
	}
	var evidence api.BeginEvidence
	if json.Unmarshal([]byte(payload), &evidence) != nil || evidence.TaskID != run.TaskID || evidence.MailboxID == "" {
		return nil, domain.ErrStaleVersion
	}
	task, err := getTask(ctx, tx, evidence.TaskID)
	if err != nil {
		return nil, err
	}
	if task.Version != evidence.TaskVersion || task.Status != domain.TaskStatusRunning || task.TargetAgentID != guard.AgentID {
		return nil, domain.ErrStaleVersion
	}
	item, err := scanMailbox(tx.QueryRowContext(ctx, `SELECT `+mailboxColumns+` FROM mailbox_items WHERE mailbox_item_id=? AND task_id=?
	AND worker_instance_id=? AND fencing_token=? AND state='accepted'`, evidence.MailboxID, task.ID, guard.WorkerInstanceID, guard.FencingToken))
	if err != nil {
		return nil, err
	}
	turn := openruntime.TurnRequest{Task: *task, RunAttempt: *run}
	if err = json.Unmarshal([]byte(run.ResolvedExecutionJSON), &turn.Execution); err != nil {
		return nil, domain.ErrInvalidState
	}
	if err = validateRunNetworkSnapshot(ctx, tx, guard, run); err != nil {
		return nil, err
	}
	if turn.Execution.Spec.Session.Mode == domain.SessionModeResume {
		turn.SessionBinding, err = readTaskBinding(ctx, tx, turn.Execution.Spec.Session.ContextID, task.TargetAgentID, run.BackendID)
		if err != nil {
			return nil, err
		}
	}
	if err = checkSessionAttempt(ctx, tx, task, run, turn.SessionBinding, true); err != nil {
		return nil, err
	}
	turn.Messages, err = readTaskMessages(ctx, tx, task.ID)
	if err != nil {
		return nil, err
	}
	if proof, e := api.BeginInputDigest(turn.Messages, turn.SessionBinding); e != nil || proof != evidence.InputDigest {
		return nil, domain.ErrStaleVersion
	}
	return &api.BeginAttemptResponse{MailboxItem: *item, Turn: turn}, nil
}
