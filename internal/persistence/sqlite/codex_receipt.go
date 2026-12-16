package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"openagentx/internal/api"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/safeoutput"
)

// This is a supplemental delivery, never another finish, retry, approval or
// assertion that a mutation worked. The original Run and error stay immutable.
const recoveredEvent = "task.reply_recovered"

type replyAudit struct {
	RunID       string `json:"run_id"`
	WorkerID    string `json:"worker_id"`
	Generation  int64  `json:"generation"`
	InputSHA256 string `json:"input_sha256"`
	ReplySHA256 string `json:"reply_sha256"`
	TurnSHA256  string `json:"turn_sha256"`
}

func replyDigest(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func matchReplyAudit(payload string, run string, body *string) bool {
	var audit replyAudit
	return body != nil && *body != "" && run != "" && json.Unmarshal([]byte(payload), &audit) == nil && audit.RunID == run && audit.ReplySHA256 == replyDigest(*body)
}

func (r *Repository) HasRecoveredReply(ctx context.Context, t domain.Task, run string) (bool, error) {
	if t.Status != domain.TaskStatusUncertain || t.Result == nil || *t.Result == "" {
		return false, nil
	}
	var raw string
	err := r.readDB().QueryRowContext(ctx, `SELECT payload_json FROM event_journal WHERE aggregate_type='task' AND aggregate_id=? AND organization_id=? AND event_type=?`, t.ID, t.OrganizationID, recoveredEvent).Scan(&raw)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return matchReplyAudit(raw, run, t.Result), err
}

// Validate the frozen input in the same transaction as publication. In
// particular, reject a newer attempt, changed session, new messages or stale
// Worker. Never use the last answer from a thread as an identification hint.
func codexInput(ctx context.Context, tx *sql.Tx, t *domain.Task, req domain.CodexReceiptRequest) error {
	run, err := scanProjectedRunAttempt(tx.QueryRowContext(ctx, `SELECT `+projectedRunColumns+` FROM run_attempts WHERE task_id=? ORDER BY `+sqliteTimeKeyFunction+`(started_at) DESC,run_id DESC LIMIT 1`, t.ID))
	if err != nil {
		return err
	}
	if run.ID != req.RunID || run.AgentID != t.TargetAgentID || run.BackendID != req.BackendID || run.AdapterID != "codex-app-server" || run.Status != domain.RunAttemptUncertain || run.FinishedAt == nil {
		return domain.ErrConflict("原 Run 身份或终态不符")
	}
	var result openruntime.TurnResult
	if json.Unmarshal([]byte(run.ResultJSON), &result) != nil || result.Status != openruntime.TurnResultUncertain || result.ProviderSessionID != req.ThreadID || result.FinalReply || result.Result != "" || result.ResultTruncated {
		return domain.ErrConflict("原 Run 不符合遗失回执条件")
	}
	binding, err := readTaskBinding(ctx, tx, t.ID, t.TargetAgentID, req.BackendID)
	if err != nil {
		return err
	}
	if binding.State != domain.SessionBindingActive || binding.ProviderSessionID != req.ThreadID {
		return domain.ErrConflict("原任务会话绑定不符")
	}
	var payload string
	if err = tx.QueryRowContext(ctx, `SELECT payload_json FROM event_journal WHERE aggregate_type='run_attempt' AND aggregate_id=? AND event_type='run_attempt.started'`, run.ID).Scan(&payload); err != nil {
		return err
	}
	var begin api.BeginEvidence
	turn := openruntime.TurnRequest{Task: *t, RunAttempt: *run}
	if json.Unmarshal([]byte(payload), &begin) != nil || begin.TaskID != t.ID || begin.InputDigest == "" || json.Unmarshal([]byte(run.ResolvedExecutionJSON), &turn.Execution) != nil || turn.Execution.Spec.Session.ContextID != t.ID {
		return domain.ErrConflict("缺少原派单凭据")
	}
	if turn.Execution.Spec.Session.Mode == domain.SessionModeResume {
		turn.SessionBinding = binding
	}
	turn.Messages, err = readTaskMessages(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	digest, err := api.BeginInputDigest(turn.Messages, turn.SessionBinding)
	if err != nil || begin.InputDigest != digest || replyDigest(openruntime.CodexPrompt(turn)) != req.InputSHA256 {
		return domain.ErrConflict("原派单、角色或完整输入摘要不符")
	}
	return nil
}

// A nil proof is a read-only preflight. Never wait for the native provider
// while holding a SQL transaction. All gates are repeated before commit.
func (r *Repository) ReconcileCodexReply(ctx context.Context, owner, agent string, req domain.CodexReceiptRequest, proof *domain.CodexReceiptProof) (*domain.CodexReceiptResult, error) {
	if domain.ValidateIdentifier("agent_id", agent) != nil || domain.ValidateIdentifier("backend_id", req.BackendID) != nil || req.Generation < 1 || req.PID <= 0 || req.TurnID == "" || req.ThreadID == "" || len(req.InputSHA256) != 64 || (req.ReplySHA256 != "" && len(req.ReplySHA256) != 64) {
		return nil, domain.ErrInvalidInput("invalid recovery identity")
	}
	begin := r.beginRead
	if proof != nil && req.Confirm {
		begin = r.begin
	}
	tx, err := begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = externalOwner(ctx, tx, owner); err != nil {
		return nil, err
	}
	_, org, err := externalActiveAgent(ctx, tx, agent)
	if err != nil {
		return nil, err
	}
	w, err := currentInquiryWorker(ctx, tx, agent)
	if err != nil {
		return nil, err
	}
	if w.ID != req.WorkerID || w.Generation != req.Generation || w.Transport != domain.WorkerTransportUnix || !w.LeaseUntil.After(r.now()) || (w.Status != domain.WorkerStatusDegraded && w.Status != domain.WorkerStatusOnline) {
		return nil, domain.ErrConflict("Worker 代际或租约已变化")
	}
	var allowed bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM runtime_backend_registrations WHERE worker_instance_id=? AND backend_id=? AND adapter_id='codex-app-server' AND runtime_admission='unresolved')
 AND NOT EXISTS (SELECT 1 FROM worker_commands WHERE worker_instance_id=? AND generation=? AND kind IN ('drain','stop','force_stop') AND state IN ('pending','claimed'))`, w.ID, req.BackendID, w.ID, w.Generation).Scan(&allowed); err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.ErrConflict("当前 Worker 未处于待恢复状态或正在排空")
	}
	if err = requireSessionIdle(ctx, tx, agent); err != nil {
		return nil, err
	}
	if err = sessionGate(ctx, tx, agent, ""); err != nil {
		return nil, err
	}
	session, err := readAgentSession(ctx, tx, agent, req.BackendID)
	if err != nil {
		return nil, err
	}
	if session.ThreadID != req.ThreadID {
		return nil, domain.ErrConflict("当前主会话不符")
	}
	t, err := getTask(ctx, tx, req.TaskID)
	if err != nil {
		return nil, err
	}
	if t.OrganizationID != org || t.TargetAgentID != agent || t.Status != domain.TaskStatusUncertain || t.CancelRequestedBy != nil || t.CompletionBasis != "" {
		return nil, domain.ErrConflict("原 Task 身份或终态不符")
	}
	if err = codexInput(ctx, tx, t, req); err != nil {
		return nil, err
	}
	out := &domain.CodexReceiptResult{Version: t.Version}
	if err = tx.QueryRowContext(ctx, `SELECT workspace_root FROM agent_profiles WHERE agent_id=?`, agent).Scan(&out.Workspace); err != nil {
		return nil, err
	}
	var old string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM event_journal WHERE aggregate_type='task' AND aggregate_id=? AND organization_id=? AND event_type=?`, t.ID, org, recoveredEvent).Scan(&old)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil || t.Result != nil {
		var previous replyAudit
		if !matchReplyAudit(old, req.RunID, t.Result) || json.Unmarshal([]byte(old), &previous) != nil || previous.InputSHA256 != req.InputSHA256 || previous.ReplySHA256 != req.ReplySHA256 || previous.TurnSHA256 != replyDigest(req.TurnID) {
			return nil, domain.ErrConflict("原任务已有其他结果或恢复记录")
		}
		out.Recorded = true
		return out, nil
	}
	if proof == nil || !req.Confirm {
		return out, nil
	}
	if proof.Workspace != out.Workspace || proof.ThreadID != req.ThreadID || proof.TurnID != req.TurnID || proof.RunID != req.RunID ||
		proof.InputSHA256 != req.InputSHA256 || proof.ReplySHA256 != req.ReplySHA256 {
		return nil, domain.ErrConflict("复核时原会话或答复已变化")
	}
	if req.ReplySHA256 == "" && proof.Reply == "" {
		return out, nil
	}
	projected := safeoutput.ProjectResultText(proof.Reply)
	if projected.Truncated || projected.Text == "" || projected.Text != proof.Reply || replyDigest(proof.Reply) != req.ReplySHA256 {
		return nil, domain.ErrConflict("最终答复未通过校验")
	}
	now := r.now().UTC()
	if !w.LeaseUntil.After(now) {
		return nil, domain.ErrLeaseExpired
	}
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET result=?, version=version+1, updated_at=? WHERE task_id=? AND version=? AND status='uncertain' AND result IS NULL`, proof.Reply, formatTime(now), t.ID, t.Version)
	if err != nil {
		return nil, err
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return nil, domain.ErrStaleVersion
	}
	if err = r.inject(FaultAfterStateWrite); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(replyAudit{req.RunID, w.ID, w.Generation, req.InputSHA256, req.ReplySHA256, replyDigest(req.TurnID)})
	if err = insertJournal(ctx, tx, &domain.JournalEvent{ID: uuid.NewString(), OrganizationID: org, AggregateType: "task", AggregateID: t.ID, EventType: recoveredEvent, ActorPrincipalID: owner, Payload: raw, CreatedAt: now}); err != nil {
		return nil, err
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return nil, err
	}
	if err = commit(tx); err != nil {
		return nil, err
	}
	out.Recorded = true
	out.Version++
	return out, nil
}
