package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// Crash recovery never changes the selected policy. Authorization is one
// daemon opt-in per agent/backend, rechecked on each same-UID UDS call. The
// durable grant is scoped to this generation and to the original binding CAS.
const (
	recoveryRequested = "network_binding.recovery_requested"
	recoveryPublished = "network_binding.recovery_published"
	recoveryRejected  = "network_binding.recovery_rejected"
)

func allowInheritRecovery(ctx context.Context, tx *sql.Tx, worker domain.WorkerInstance, b domain.NetworkBinding, allowed map[string]bool) (bool, error) {
	if !allowed[worker.AgentID+"/"+b.BackendID] || worker.Transport != domain.WorkerTransportUnix ||
		(worker.Status != domain.WorkerStatusBootstrapping && worker.Status != domain.WorkerStatusOnline) ||
		b.AgentID != worker.AgentID || b.Mode != domain.NetworkInherit || b.InheritPolicy == nil || b.InheritPolicy.InheritEvidence == "" ||
		b.DesiredStatus != "applied" || b.AppliedGeneration+1 != worker.Generation || b.AppliedBindingRevision != b.Version ||
		b.AppliedPolicyVersion != b.PolicyVersion || b.RuntimeIdentity.AdapterID != "codex-app-server" {
		return false, nil
	}

	var eligible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM worker_instances p JOIN runtime_backend_registrations n ON n.worker_instance_id=?1 AND n.backend_id=?2
 WHERE p.agent_id=?3 AND p.generation=?4 AND p.worker_instance_id=?5 AND p.transport='unix' AND p.authenticated_principal=?6
 AND p.status='offline' AND p.lease_until<=?7 AND n.health='healthy' AND n.runtime_admission=''
 AND json_extract(n.network_json,'$.mode')='inherit'
 AND EXISTS (SELECT 1 FROM event_journal WHERE aggregate_type='worker_instance' AND aggregate_id=p.worker_instance_id
  AND event_type='worker.registered' AND json_extract(payload_json,'$.verified_local')=1)
 AND NOT EXISTS (SELECT 1 FROM event_journal WHERE aggregate_type='worker_instance' AND aggregate_id=p.worker_instance_id AND event_type='worker.released')
 AND NOT EXISTS (SELECT 1 FROM worker_commands WHERE worker_instance_id IN (?1,?5) AND kind IN ('stop','force_stop','drain') AND state IN ('pending','claimed'))
 AND NOT EXISTS (SELECT 1 FROM run_attempts WHERE worker_instance_id IN (?1,?5) AND status IN ('starting','running','waiting_approval','finishing','uncertain'))
 AND NOT EXISTS (SELECT 1 FROM mailbox_items WHERE target_agent_id=?3 AND lane='control' AND state IN ('pending','claimed'))
 AND NOT EXISTS (SELECT 1 FROM network_work_items WHERE agent_id=?3 AND backend_id=?2 AND state IN ('pending','claimed'))
 AND NOT EXISTS (SELECT 1 FROM agent_sessions WHERE agent_id=?3 AND pending_task_id IS NOT NULL)
 AND NOT EXISTS (SELECT 1 FROM external_session_bindings WHERE agent_id=?3 AND mode='external' AND state='active'))`,
		worker.ID, b.BackendID, b.AgentID, b.AppliedGeneration, b.AppliedWorkerID, worker.AuthenticatedPrincipal, formatTime(worker.StartedAt)).Scan(&eligible)
	if err != nil || !eligible {
		return false, err
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT descriptor_json FROM runtime_backend_registrations WHERE worker_instance_id=? AND backend_id=?`, worker.ID, b.BackendID).Scan(&raw); err != nil {
		return false, err
	}
	var d openruntime.AdapterDescriptor
	if json.Unmarshal([]byte(raw), &d) != nil || d.RuntimeIdentity != b.RuntimeIdentity {
		return false, nil
	}
	for _, mode := range d.NetworkModes {
		if mode == string(domain.NetworkInherit) {
			return true, nil
		}
	}
	return false, nil
}

// Record a request once, as part of registration. A forced stop, a missing
// source or a generation gap is never interpreted as lease loss.
func requestInheritRecovery(ctx context.Context, tx *sql.Tx, w domain.WorkerInstance, b domain.NetworkBinding, allowed map[string]bool, expiredID string) error {
	ok, err := allowInheritRecovery(ctx, tx, w, b, allowed)
	if err != nil || !ok {
		return err
	}
	if expiredID != b.AppliedWorkerID {
		var expired bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM event_journal WHERE aggregate_type='worker_instance' AND aggregate_id=?
     AND event_type='worker.offline' AND json_extract(payload_json,'$.reason')='lease_expired'
     AND json_extract(payload_json,'$.from_state')='online')`, b.AppliedWorkerID).Scan(&expired); err != nil || !expired {
			return err
		}
	}
	return appendRecoveryEvent(ctx, tx, w.AuthenticatedPrincipal, "", "network_binding", w.AgentID+":"+b.BackendID, recoveryRequested, map[string]any{
		"agent_id": w.AgentID, "backend_id": b.BackendID, "worker_instance_id": w.ID, "worker_generation": w.Generation,
		"binding_revision": b.Version, "policy_version": b.PolicyVersion, "source_worker_id": b.AppliedWorkerID, "source_generation": b.AppliedGeneration,
	}, w.StartedAt)
}

func inheritRecoveryStage(ctx context.Context, tx *sql.Tx, id string, generation int64, b domain.NetworkBinding) (string, error) {
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT event_type FROM event_journal WHERE aggregate_type='network_binding' AND aggregate_id=?
  AND event_type IN (?,?,?) AND json_extract(payload_json,'$.worker_instance_id')=?
  AND json_extract(payload_json,'$.worker_generation')=? AND json_extract(payload_json,'$.binding_revision')=?
  AND json_extract(payload_json,'$.source_worker_id')=? AND json_extract(payload_json,'$.source_generation')=?
  ORDER BY sequence DESC LIMIT 1`, b.AgentID+":"+b.BackendID, recoveryRequested, recoveryPublished, recoveryRejected, id, generation, b.Version, b.AppliedWorkerID, b.AppliedGeneration).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch kind {
	case recoveryRequested:
		return domain.InheritProbe, nil
	case recoveryPublished:
		return domain.InheritApply, nil
	case recoveryRejected:
		return recoveryRejected, nil
	}
	return "", nil
}

func recoveryOffer(ctx context.Context, tx *sql.Tx, w domain.WorkerInstance, guard domain.WorkerWriteGuard, b domain.NetworkBinding) (string, error) {
	if w.Status != domain.WorkerStatusOnline || !guard.CheckedAt.Before(w.StartedAt.Add(domain.InheritRecoveryWindow)) {
		return "", nil
	}
	if ok, err := allowInheritRecovery(ctx, tx, w, b, guard.RecoverInherit); err != nil || !ok {
		return "", err
	}
	stage, err := inheritRecoveryStage(ctx, tx, w.ID, w.Generation, b)
	if stage == recoveryRejected {
		return "", nil
	}
	return stage, err
}

// Only the exact published generation can proceed to the usual compare and
// swap. A failed test or a different proof ends this request without changing
// the binding. The daemon never sends the old proof to the probing Worker.
func checkRecoveryAck(ctx context.Context, tx *sql.Tx, w domain.WorkerInstance, guard domain.WorkerWriteGuard, b domain.NetworkBinding, app domain.NetworkBindingApplication) (bool, error) {
	stage, err := recoveryOffer(ctx, tx, w, guard, b)
	if err != nil {
		return false, err
	}
	if stage == "" || stage != app.RecoveryStage || app.SourceGeneration != b.AppliedGeneration || app.SourceWorkerID != b.AppliedWorkerID {
		return false, domain.ErrStaleVersion
	}
	match := reflect.DeepEqual(app.Policy, b.InheritPolicy)
	if stage == domain.InheritApply && match && app.State == "applied" {
		return true, nil
	}
	event := app.Event
	if err := validateJournalForAggregate(event, "network_binding", w.AgentID+":"+b.BackendID, guard.CheckedAt); err != nil {
		return false, err
	}
	event.EventType = recoveryRejected
	kind := "failed"
	if stage == domain.InheritProbe && match && app.State == "verified" {
		event.EventType = recoveryPublished
		kind = "verified"
	}
	event.Payload, _ = json.Marshal(map[string]any{
		"agent_id": w.AgentID, "backend_id": b.BackendID, "worker_instance_id": w.ID, "worker_generation": w.Generation,
		"binding_revision": b.Version, "policy_version": b.PolicyVersion, "source_worker_id": b.AppliedWorkerID, "source_generation": b.AppliedGeneration,
		"recovery_stage": stage, "state": kind,
	})
	return false, insertJournal(ctx, tx, event)
}
