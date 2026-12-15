package sqlite

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// A nil proof only preflights. The control plane releases this transaction
// before talking to the Worker and repeats every gate after the ACP round trip.
func (r *Repository) AdoptAGYSession(ctx context.Context, owner, agent string, req domain.AGYSessionAdoption, proof *domain.AGYSessionProof) (*domain.AgentSession, error) {
	if err := domain.ValidateIdentifier("agent_id", agent); err != nil {
		return nil, err
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	tx, err := r.begin(ctx)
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
	if err = sessionGate(ctx, tx, agent, ""); err != nil {
		return nil, err
	}
	if err = requireSessionIdle(ctx, tx, agent); err != nil {
		return nil, err
	}
	w, err := currentInquiryWorker(ctx, tx, agent)
	if err != nil {
		return nil, err
	}
	if w.ID != req.WorkerID || w.Generation != req.Generation || w.Status != domain.WorkerStatusOnline || w.Transport != domain.WorkerTransportUnix || !w.LeaseUntil.After(r.now()) {
		return nil, domain.ErrConflict("需要当前代际的在线本机 Worker 与有效租约")
	}
	backends, err := listWorkerBackends(ctx, tx, w.ID)
	if err != nil {
		return nil, err
	}
	if len(backends) != 1 || backends[0].BackendID != req.BackendID || backends[0].Descriptor.AdapterID != openruntime.AGYACP || backends[0].Health != openruntime.BackendHealthy || backends[0].RuntimeAdmission != "" {
		return nil, domain.ErrConflict("需要唯一、就绪且空闲的 AGY ACP 执行底座")
	}
	var conflict bool
	err = tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM worker_commands WHERE worker_instance_id=? AND generation=? AND kind IN ('drain','stop','force_stop') AND state IN ('pending','claimed')) OR
 EXISTS(SELECT 1 FROM external_session_bindings WHERE state='active' AND (agent_id=? OR thread_id=?)) OR
 EXISTS(SELECT 1 FROM agent_sessions WHERE (provider_session_id=? AND (agent_id<>? OR backend_id<>?)) OR (agent_id=? AND backend_id<>? AND provider_session_id<>'')) OR
 EXISTS(SELECT 1 FROM session_bindings WHERE provider_session_id=? AND (agent_id<>? OR backend_id<>?))`,
		w.ID, w.Generation, agent, req.ConversationID, req.ConversationID, agent, req.BackendID, agent, req.BackendID, req.ConversationID, agent, req.BackendID).Scan(&conflict)
	if err != nil {
		return nil, err
	}
	if conflict {
		return nil, domain.ErrConflict("存在排空请求、其他归属或冲突的会话绑定")
	}
	var workspace string
	if err = tx.QueryRowContext(ctx, `SELECT workspace_root FROM agent_profiles WHERE agent_id=?`, agent).Scan(&workspace); err != nil {
		return nil, err
	}
	s, err := readAgentSession(ctx, tx, agent, req.BackendID)
	if err != nil {
		return nil, err
	}
	if req.Apply && (req.WorkspaceRoot != workspace || (s.ThreadID != req.ConversationID && (s.ThreadID != req.ExpectedThreadID || s.Version != req.ExpectedVersion))) {
		return nil, domain.ErrStaleVersion
	}
	if proof == nil {
		return s, nil
	}
	if proof.ConversationID != req.ConversationID || proof.WorkspaceRoot != workspace || proof.SourceWorkspace == "" ||
		req.Apply && (!proof.HistoryVerified || req.SourceWorkspace != proof.SourceWorkspace) {
		return nil, domain.ErrConflict("AGY 历史会话或工作区未核实")
	}
	if !req.Apply || s.ThreadID == req.ConversationID {
		return s, nil
	}
	now := r.now().UTC()
	if !w.LeaseUntil.After(now) {
		return nil, domain.ErrStaleVersion
	}
	// Preserve old Tasks and their per-Task bindings. Only future work inherits this conversation.
	res, err := tx.ExecContext(ctx, `INSERT INTO agent_sessions(agent_id,backend_id,provider_session_id,context_task_id,version,pending_task_id,updated_at)
 VALUES(?,?,?,NULL,?,NULL,?) ON CONFLICT(agent_id,backend_id) DO UPDATE SET
 provider_session_id=excluded.provider_session_id,context_task_id=NULL,version=excluded.version,updated_at=excluded.updated_at
 WHERE agent_sessions.version=? AND agent_sessions.provider_session_id=? AND agent_sessions.pending_task_id IS NULL`,
		agent, req.BackendID, req.ConversationID, s.Version+1, formatTime(now), s.Version, s.ThreadID)
	if err != nil {
		return nil, err
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return nil, domain.ErrStaleVersion
	}
	if err = r.inject(FaultAfterStateWrite); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{"backend_id": req.BackendID, "worker_id": w.ID, "generation": w.Generation, "session_version": s.Version + 1,
		"previous_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(s.ThreadID))), "conversation_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(req.ConversationID))), "workspace_changed": workspace != proof.SourceWorkspace})
	event := &domain.JournalEvent{ID: uuid.NewString(), OrganizationID: org, AggregateType: "agent", AggregateID: agent, EventType: "agent.session_adopted", ActorPrincipalID: owner, Payload: payload, CreatedAt: now}
	if err = insertJournal(ctx, tx, event); err != nil {
		return nil, err
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return nil, err
	}
	if err = commit(tx); err != nil {
		return nil, err
	}
	s.ThreadID, s.ContextTaskID, s.Version, s.UpdatedAt = req.ConversationID, "", s.Version+1, now
	return s, nil
}
