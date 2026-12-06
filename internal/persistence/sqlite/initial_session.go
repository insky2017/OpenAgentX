package sqlite

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"openagentx/internal/domain"
)

// InitializeAgentSession is an owner command, not a Run or a synthetic Task.
// Both preview and commit repeat authorization in the same state transaction.
func (r *Repository) InitializeAgentSession(ctx context.Context, owner, agent string, req domain.InitialSessionRequest) (*domain.AgentSession, error) {
	if domain.ValidateIdentifier("agent_id", agent) != nil || domain.ValidateIdentifier("backend_id", req.BackendID) != nil || domain.ValidateOpaqueID("worker_id", req.WorkerID) != nil || req.Generation < 1 {
		return nil, domain.ErrInvalidInput("invalid initial session identity")
	}
	if req.ThreadID != "" && domain.ValidateOpaqueID("thread_id", req.ThreadID) != nil {
		return nil, domain.ErrInvalidInput("invalid thread identity")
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
	now := r.now().UTC()
	var workers int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_instances w JOIN runtime_backend_registrations b ON b.worker_instance_id=w.worker_instance_id WHERE w.agent_id=? AND w.worker_instance_id=? AND w.generation=? AND w.generation=(SELECT MAX(generation) FROM worker_instances WHERE agent_id=?) AND w.status IN ('online','degraded') AND w.lease_until>? AND b.backend_id=? AND b.adapter_id='codex-app-server' AND b.health IN ('healthy','degraded')`, agent, req.WorkerID, req.Generation, agent, formatTime(now), req.BackendID).Scan(&workers)
	if err != nil {
		return nil, err
	}
	if workers != 1 {
		return nil, domain.ErrForbidden("current online Worker identity and lease required")
	}
	s, err := readAgentSession(ctx, tx, agent, req.BackendID)
	if err != nil {
		return nil, err
	}
	if s.PendingTaskID != "" {
		return nil, domain.ErrConflict("session handoff is pending")
	}
	if s.ThreadID != "" {
		if req.ThreadID == "" || req.ThreadID == s.ThreadID {
			return s, nil
		}
		return nil, domain.ErrConflict("Agent already has an authoritative session")
	}
	if s.Version != 0 {
		return nil, domain.ErrStaleVersion
	}
	var busy int
	err = tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM tasks WHERE target_agent_id=? AND status NOT IN ('succeeded','failed','canceled','uncertain'))+(SELECT COUNT(*) FROM run_attempts WHERE agent_id=? AND status IN ('starting','running','waiting_approval','finishing'))+(SELECT COUNT(*) FROM mailbox_items WHERE target_agent_id=? AND state IN ('pending','claimed'))`, agent, agent, agent).Scan(&busy)
	if err != nil {
		return nil, err
	}
	if busy != 0 {
		return nil, domain.ErrConflict("Agent has active or queued work")
	}
	if req.ThreadID == "" {
		return s, nil
	}
	s.ThreadID = req.ThreadID
	s.Version = 1
	s.UpdatedAt = now
	result, err := tx.ExecContext(ctx, `INSERT INTO agent_sessions(agent_id,backend_id,provider_session_id,context_task_id,version,pending_task_id,updated_at) VALUES(?,?,?,NULL,1,NULL,?) ON CONFLICT(agent_id,backend_id) DO UPDATE SET provider_session_id=excluded.provider_session_id,context_task_id=NULL,version=1,updated_at=excluded.updated_at WHERE agent_sessions.version=0 AND agent_sessions.provider_session_id='' AND agent_sessions.pending_task_id IS NULL`, agent, req.BackendID, req.ThreadID, formatTime(now))
	if err != nil {
		return nil, err
	}
	if count, e := result.RowsAffected(); e != nil || count != 1 {
		return nil, domain.ErrStaleVersion
	}
	if err = r.inject(FaultAfterStateWrite); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{"backend_id": req.BackendID, "worker_id": req.WorkerID, "generation": req.Generation, "session_version": 1})
	event := &domain.JournalEvent{ID: uuid.NewString(), OrganizationID: org, AggregateType: "agent", AggregateID: agent, EventType: "agent.session_initialized", ActorPrincipalID: owner, Payload: payload, CreatedAt: now}
	if err = insertJournal(ctx, tx, event); err != nil {
		return nil, err
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return nil, err
	}
	if err = commit(tx); err != nil {
		return nil, err
	}
	return s, nil
}
