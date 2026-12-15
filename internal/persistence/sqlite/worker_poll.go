package sqlite

import (
	"context"

	"openagentx/internal/domain"
)

// The read snapshot can only rule out work. It cannot grant a claim. Any
// candidate is checked again after taking the writer lock. Subscribe/recheck
// in WorkerService closes the gap before a long poll goes to sleep.
func (r *Repository) hasWorkerCandidate(ctx context.Context, guard domain.WorkerWriteGuard, lane string, capacity int) (bool, error) {
	tx, err := r.beginRead(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	credential, err := r.loadGuardedWorker(ctx, tx, &guard)
	if err != nil {
		return false, err
	}
	var candidate bool
	switch lane {
	case "mailbox":
		if credential.Worker.Status == domain.WorkerStatusBootstrapping {
			return false, domain.ErrAgentNotReady
		}
		if credential.Worker.Status == domain.WorkerStatusDraining {
			capacity = 0
		}
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM mailbox_items WHERE target_agent_id=? AND state='claimed'
			AND worker_instance_id=? AND fencing_token=? AND lease_until>?
		) OR EXISTS(SELECT 1 FROM mailbox_items WHERE `+availableMailbox+`)`,
			guard.AgentID, guard.WorkerInstanceID, guard.FencingToken, formatTime(guard.CheckedAt),
			guard.AgentID, formatTime(guard.CheckedAt), capacity, guard.AgentID).Scan(&candidate)
	case "control":
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_commands WHERE `+availableCommand+`)`,
			guard.WorkerInstanceID, guard.Generation, formatTime(r.now())).Scan(&candidate)
	case "network":
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM network_work_items WHERE `+availableNetworkWork+`)`,
			guard.WorkerInstanceID, guard.Generation).Scan(&candidate)
	default:
		return false, domain.ErrInvalidInput("unknown Worker queue")
	}
	return candidate, err
}
