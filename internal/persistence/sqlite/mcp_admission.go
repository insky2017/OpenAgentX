package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/domain"
)

// MCPAgentReadiness projects the same eligibility checks used at admission.
// Reads never start a Worker, request a new session, or publish to a mailbox.
func (r *Repository) MCPAgentReadiness(ctx context.Context, org, target string) (api.AgentReadiness, error) {
	tx, err := r.beginRead(ctx)
	if err != nil {
		return api.AgentReadiness{}, err
	}
	defer tx.Rollback()
	return mcpAgentReadinessTx(ctx, tx, org, target, r.now().UTC())
}

func (c *taskCommandTx) CheckTarget(ctx context.Context, org, target string) error {
	state, err := mcpAgentReadinessTx(ctx, c.tx, org, target, c.repo.now().UTC())
	if err != nil {
		return err
	}
	if !state.Ready {
		return domain.ErrAgentNotReady
	}
	return nil
}

func mcpAgentReadinessTx(ctx context.Context, tx *sql.Tx, org, target string, now time.Time) (api.AgentReadiness, error) {
	if target == "router" || target == "oaxops" || target == "auto" {
		return api.AgentReadiness{}, domain.ErrAgentNotFound
	}
	_, organization, err := externalActiveAgent(ctx, tx, target)
	if errors.Is(err, domain.ErrAgentNotReady) || err == nil && organization != org {
		return api.AgentReadiness{}, domain.ErrAgentNotFound
	}
	if err != nil {
		return api.AgentReadiness{}, err
	}
	worker, err := currentInquiryWorker(ctx, tx, target)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return api.AgentReadiness{}, err
	}
	if worker == nil || (worker.Status != domain.WorkerStatusOnline && worker.Status != domain.WorkerStatusDegraded) || !worker.LeaseUntil.After(now) {
		return api.ProjectAgentReadiness(target, worker, nil, nil, now), nil
	}
	var stopping, external, handoff bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_commands WHERE worker_instance_id=? AND generation=?
	 AND kind IN ('drain','stop','force_stop') AND state IN ('pending','claimed')),
	 EXISTS(SELECT 1 FROM external_session_bindings WHERE agent_id=? AND mode='external' AND state='active'),
	 EXISTS(SELECT 1 FROM agent_sessions WHERE agent_id=? AND pending_task_id IS NOT NULL)`, worker.ID, worker.Generation, target, target).Scan(&stopping, &external, &handoff)
	if err != nil {
		return api.AgentReadiness{}, err
	}
	switch {
	case stopping:
		return api.AgentReadiness{Reason: "正在暂停或排空", ReasonCode: "DRAINING"}, nil
	case external:
		return api.AgentReadiness{Reason: "外部会话不接收托管任务", ReasonCode: "EXTERNAL_SESSION"}, nil
	case handoff:
		return api.AgentReadiness{Reason: "正在交接会话", ReasonCode: "SESSION_TRANSITION"}, nil
	}
	backends, err := listWorkerBackends(ctx, tx, worker.ID)
	if err != nil {
		return api.AgentReadiness{}, err
	}
	var active domain.Task
	var tasks []domain.Task
	err = tx.QueryRowContext(ctx, `SELECT target_agent_id,status FROM tasks WHERE target_agent_id=?
	 AND status IN ('running','waiting_approval','cancel_requested') LIMIT 1`, target).Scan(&active.TargetAgentID, &active.Status)
	if err == nil {
		tasks = []domain.Task{active}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return api.AgentReadiness{}, err
	}
	return api.ProjectAgentReadiness(target, worker, tasks, backends, now), nil
}
