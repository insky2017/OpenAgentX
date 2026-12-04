package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func (r *Repository) CreateInquiry(ctx context.Context, task *domain.Task, message *domain.Message, item *domain.MailboxItem, event *domain.JournalEvent, inquiry *domain.InquiryContext) (*domain.CreateTaskResult, error) {
	if inquiry == nil || task == nil || task.Intent != domain.TaskIntentQuery {
		return nil, domain.ErrInvalidInput("询问必须是 query 任务")
	}
	return r.createTask(ctx, task, message, item, event, nil, nil, inquiry)
}

func currentInquiryWorker(ctx context.Context, tx *sql.Tx, agent string) (*domain.WorkerInstance, error) {
	return scanConsoleWorker(tx.QueryRowContext(ctx, `SELECT worker_instance_id, agent_id,
	 generation, transport, authenticated_principal, capabilities_json, status,
	 last_heartbeat_at, lease_until, fencing_token, started_at, updated_at
	 FROM worker_instances WHERE agent_id=? ORDER BY generation DESC, updated_at DESC, worker_instance_id DESC LIMIT 1`, agent))
}

// Admission, source resolution, ancestry, Task and Mailbox writes share the same
// write transaction. A stale caller hint cannot select a different active parent.
func admitInquiryTx(ctx context.Context, tx *sql.Tx, task *domain.Task, inquiry *domain.InquiryContext, now time.Time, binding **domain.SessionBinding) (bool, error) {
	if inquiry.FromAgentID == task.TargetAgentID {
		return false, domain.ErrConflict("不能向自身询问：调用链会形成自环")
	}
	var org, state string
	if err := tx.QueryRowContext(ctx, `SELECT organization_id,status FROM agents WHERE agent_id=?`, task.TargetAgentID).Scan(&org, &state); errors.Is(err, sql.ErrNoRows) {
		return false, domain.ErrInvalidInput("目标 Agent 未登记")
	} else if err != nil {
		return false, err
	}
	if org != task.OrganizationID || state != "active" {
		return false, domain.ErrConflict("目标 Agent 已停用或不属于本组织")
	}
	w, err := currentInquiryWorker(ctx, tx, task.TargetAgentID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, domain.ErrConflict("目标后台未运行，不能发起询问")
	}
	if err != nil {
		return false, err
	}
	if w.Status != domain.WorkerStatusOnline || !now.Before(w.LeaseUntil) {
		reason := "离线、暂停或尚未就绪"
		if w.Status == domain.WorkerStatusDraining {
			reason = "正在排空"
		}
		return false, domain.ErrConflict("目标" + reason + "，不能发起询问")
	}
	var stopping int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_commands WHERE worker_instance_id=? AND generation=? AND kind IN ('drain','stop','force_stop') AND state IN ('pending','claimed')`, w.ID, w.Generation).Scan(&stopping); err != nil {
		return false, err
	}
	if stopping != 0 {
		return false, domain.ErrConflict("目标正在暂停或排空，不能发起询问")
	}
	backends, err := listWorkerBackends(ctx, tx, w.ID)
	if err != nil {
		return false, err
	}
	var current *domain.AgentSession
	for _, b := range backends {
		if b.Health != openruntime.BackendHealthy || !slices.Contains(b.Descriptor.SessionModes, domain.SessionModeResume) {
			continue
		}
		session, e := readAgentSession(ctx, tx, task.TargetAgentID, b.BackendID)
		if e != nil {
			return false, e
		}
		if session.ThreadID == "" {
			continue
		}
		if current != nil {
			return false, domain.ErrConflict("目标常驻主会话不唯一")
		}
		current = session
	}
	if current == nil {
		return false, domain.ErrConflict("目标 Runtime、网络或常驻主会话未就绪，请先恢复 Agent")
	}
	*binding = &domain.SessionBinding{ID: task.ID + "-inquiry", ContextID: task.ID, AgentID: task.TargetAgentID, BackendID: current.BackendID, ProviderSessionID: current.ThreadID, State: domain.SessionBindingActive, Version: 1, CreatedAt: now, UpdatedAt: now}
	if err = resolveInquiryParentTx(ctx, tx, task, inquiry, now); err != nil {
		return false, err
	}
	var busy int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE target_agent_id=? AND status IN ('queued','running','waiting_input','waiting_approval','cancel_requested')`, task.TargetAgentID).Scan(&busy)
	return busy != 0, err
}

func resolveInquiryParentTx(ctx context.Context, tx *sql.Tx, task *domain.Task, inquiry *domain.InquiryContext, now time.Time) error {
	if inquiry.FromAgentID == "" {
		if task.ParentTaskID != nil || inquiry.RunID != "" {
			return domain.ErrConflict("父任务缺少来源 Agent")
		}
		return nil
	}
	var org, status string
	if err := tx.QueryRowContext(ctx, `SELECT organization_id,status FROM agents WHERE agent_id=?`, inquiry.FromAgentID).Scan(&org, &status); err != nil {
		return domain.ErrConflict("来源 Agent 未登记")
	}
	if status != "active" || org != task.OrganizationID {
		return domain.ErrForbidden("来源 Agent 必须是同组织的有效身份")
	}
	w, err := currentInquiryWorker(ctx, tx, inquiry.FromAgentID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var activeTask, activeRun string
	if err == nil && now.Before(w.LeaseUntil) {
		rows, err := tx.QueryContext(ctx, `SELECT task_id,run_id FROM run_attempts WHERE agent_id=? AND worker_instance_id=? AND fencing_token=? AND lease_until>? AND status IN ('starting','running','waiting_approval','finishing')`, inquiry.FromAgentID, w.ID, w.FencingToken, formatTime(now))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if activeTask != "" {
				return domain.ErrConflict("来源有多个活跃 Run，无法确定父任务")
			}
			if err = rows.Scan(&activeTask, &activeRun); err != nil {
				return err
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		rows.Close()
	}
	if task.ParentTaskID != nil && *task.ParentTaskID != activeTask || inquiry.RunID != "" && inquiry.RunID != activeRun {
		return domain.ErrConflict("来源任务上下文已过期或与当前 Run 不符")
	}
	if activeTask != "" {
		task.ParentTaskID = &activeTask
	}
	return nil
}

func checkTaskAncestorsTx(ctx context.Context, tx *sql.Tx, task *domain.Task) error {
	parent := nullableValue(task.ParentTaskID)
	seen := map[string]bool{task.ID: true}
	for parent != "" {
		if seen[parent] {
			return domain.ErrConflict("任务祖先链已成环，拒绝入队")
		}
		seen[parent] = true
		ancestor, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE task_id=?`, parent))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrConflict("父任务不存在")
		}
		if err != nil {
			return err
		}
		if ancestor.OrganizationID != task.OrganizationID {
			return domain.ErrForbidden("父任务不属于本组织")
		}
		if !ancestor.IsTerminal() && ancestor.TargetAgentID == task.TargetAgentID {
			return domain.ErrConflict(fmt.Sprintf("询问调用链包含目标 %s，拒绝循环等待", task.TargetAgentID))
		}
		parent = nullableValue(ancestor.ParentTaskID)
	}
	return nil
}

// The cancellation transaction clears the claim. Keep its former owner in the
// journal so a late Begin can distinguish its exact canceled item from a bad
// fence or an unrelated 409, without retaining a writable mailbox lease.
func recordCanceledClaimTx(ctx context.Context, tx *sql.Tx, task *domain.Task, event *domain.JournalEvent) error {
	var itemID, workerID string
	var generation int64
	err := tx.QueryRowContext(ctx, `SELECT m.mailbox_item_id,w.worker_instance_id,w.generation
		FROM mailbox_items m JOIN worker_instances w ON w.worker_instance_id=m.worker_instance_id AND w.fencing_token=m.fencing_token
		WHERE m.task_id=? AND m.target_agent_id=? AND w.agent_id=m.target_agent_id
		AND m.kind='task' AND m.lane='work' AND m.state='claimed'`, task.ID, task.TargetAgentID).Scan(&itemID, &workerID, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	fields := map[string]any{}
	if len(event.Payload) > 0 {
		if err = json.Unmarshal(event.Payload, &fields); err != nil {
			return err
		}
	}
	if fields == nil {
		fields = make(map[string]any)
	}
	fields["canceled_claim_id"], fields["claim_worker_id"], fields["claim_generation"] = itemID, workerID, generation
	event.Payload, err = json.Marshal(fields)
	return err
}

func canceledClaimForWorkerTx(ctx context.Context, tx *sql.Tx, guard domain.WorkerWriteGuard, item *domain.MailboxItem, run *domain.RunAttempt) (bool, error) {
	if item.State != domain.MailboxStateSuperseded || item.Lane != domain.MailboxLaneWork || item.Kind != domain.MailboxKindTask ||
		item.TargetAgentID != guard.AgentID || item.TaskID != run.TaskID || run.AgentID != guard.AgentID {
		return false, nil
	}
	var matches bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM tasks t JOIN event_journal e ON e.aggregate_id=t.task_id
		WHERE t.task_id=? AND t.target_agent_id=? AND t.status='canceled'
		AND e.aggregate_type='task' AND e.event_type='task.cancel_requested'
		AND json_extract(e.payload_json,'$.canceled_claim_id')=?
		AND json_extract(e.payload_json,'$.claim_worker_id')=?
		AND json_extract(e.payload_json,'$.claim_generation')=?)`, item.TaskID, guard.AgentID, item.ID, guard.WorkerInstanceID, guard.Generation).Scan(&matches)
	return matches, err
}

// The planner may fall back to a new session when the formerly healthy Backend
// goes offline. Inquiries must run on their original, transactionally pinned
// thread even when an unrelated Backend can handle ordinary queued tasks.
func validateInquiryRunTx(ctx context.Context, tx *sql.Tx, task *domain.Task, run *domain.RunAttempt, session domain.SessionSpec, planned *domain.SessionBinding) error {
	if task.Intent != domain.TaskIntentQuery {
		return nil
	}
	var backend, thread string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(b.backend_id,''),COALESCE(b.provider_session_id,'')
		FROM event_journal e LEFT JOIN session_bindings b ON b.session_binding_id=? AND b.context_id=e.aggregate_id AND b.agent_id=? AND b.state='active'
		AND b.backend_id=COALESCE(json_extract(e.payload_json,'$.inquiry_backend_id'),b.backend_id)
		AND b.provider_session_id=COALESCE(json_extract(e.payload_json,'$.inquiry_thread_id'),b.provider_session_id)
		WHERE e.aggregate_id=? AND e.aggregate_type='task' AND e.event_type='task.created'
		AND json_extract(e.payload_json,'$.inquiry_digest') IS NOT NULL`, task.ID+"-inquiry", task.TargetAgentID, task.ID).Scan(&backend, &thread)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if planned == nil || planned.State != domain.SessionBindingActive || planned.AgentID != task.TargetAgentID ||
		planned.ContextID != task.ID || planned.BackendID != backend || planned.ProviderSessionID != thread || backend == "" || thread == "" ||
		run.BackendID != backend || session.ForceNew || session.Mode != domain.SessionModeResume || session.ContextID != task.ID {
		return domain.ErrUnsupportedCapability
	}
	return nil
}
