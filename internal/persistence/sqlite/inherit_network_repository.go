package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

// Normal restart means an explicitly released immediately preceding generation,
// not lease expiry, crash takeover, another credential principal or a move to a
// new host. The Worker-keyed network evidence additionally proves local state.
func inheritBindingEligible(ctx context.Context, tx *sql.Tx, worker domain.WorkerInstance, binding domain.NetworkBinding) bool {
	if binding.Mode != domain.NetworkInherit || binding.InheritPolicy == nil || binding.DesiredStatus != "applied" || binding.AppliedGeneration+1 != worker.Generation || binding.AgentID != worker.AgentID {
		return false
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_instances previous
 WHERE previous.worker_instance_id=? AND previous.agent_id=? AND previous.generation=?
 AND previous.status='offline' AND previous.authenticated_principal=?
 AND EXISTS (SELECT 1 FROM event_journal e WHERE e.aggregate_id=previous.worker_instance_id AND e.aggregate_type='worker_instance' AND e.event_type='worker.released')`, binding.AppliedWorkerID, worker.AgentID, binding.AppliedGeneration, worker.AuthenticatedPrincipal).Scan(&count)
	return err == nil && count == 1
}

func acknowledgeInheritBinding(ctx context.Context, tx *sql.Tx, worker domain.WorkerInstance, guard domain.WorkerWriteGuard, application domain.NetworkBindingApplication) error {
	bindings, err := listNetworkBindings(ctx, tx, guard.AgentID)
	if err != nil {
		return err
	}
	var target *domain.NetworkBinding
	for i := range bindings {
		if bindings[i].BackendID == application.BackendID {
			target = &bindings[i]
			break
		}
	}
	if target == nil {
		return domain.ErrNotFound
	}
	// A concurrent owner rebind wins; a delayed acknowledgement cannot mutate it.
	if target.Version != application.BindingRevision {
		return nil
	}
	if application.State == "applied" && target.AppliedWorkerID == guard.WorkerInstanceID && target.AppliedGeneration == guard.Generation && reflect.DeepEqual(target.InheritPolicy, application.Policy) {
		return nil
	}
	if application.RecoveryStage != "" {
		proceed, err := checkRecoveryAck(ctx, tx, worker, guard, *target, application)
		if err != nil || !proceed {
			return err
		}
	} else if !inheritBindingEligible(ctx, tx, worker, *target) || target.AppliedWorkerID != application.SourceWorkerID || target.AppliedGeneration != application.SourceGeneration || !reflect.DeepEqual(target.InheritPolicy, application.Policy) {
		return domain.ErrStaleVersion
	}
	var descriptorJSON, health string
	if err := tx.QueryRowContext(ctx, `SELECT descriptor_json,health FROM runtime_backend_registrations WHERE worker_instance_id=? AND backend_id=?`, guard.WorkerInstanceID, application.BackendID).Scan(&descriptorJSON, &health); err != nil {
		return err
	}
	var descriptor openruntime.AdapterDescriptor
	if json.Unmarshal([]byte(descriptorJSON), &descriptor) != nil || descriptor.RuntimeIdentity != application.Policy.RuntimeIdentity {
		return domain.ErrStaleVersion
	}
	supported := false
	for _, mode := range descriptor.NetworkModes {
		if mode == string(domain.NetworkInherit) {
			supported = true
		}
	}
	if !supported {
		return domain.ErrUnsupportedCapability
	}
	if application.State == "applied" && health != string(openruntime.BackendHealthy) {
		return domain.ErrAgentNotReady
	}
	if err := validateJournalForAggregate(application.Event, "network_binding", guard.AgentID+":"+application.BackendID, guard.CheckedAt); err != nil {
		return err
	}
	var result sql.Result
	if application.State == "applied" {
		result, err = tx.ExecContext(ctx, `UPDATE network_profile_bindings SET applied_worker_id=?,applied_generation=?,diagnostic=NULL,updated_at=? WHERE agent_id=? AND backend_id=? AND mode='inherit' AND desired_status='applied' AND version=? AND applied_worker_id=? AND applied_generation=? AND applied_binding_revision=? AND policy_version=?`, guard.WorkerInstanceID, guard.Generation, formatTime(guard.CheckedAt), guard.AgentID, application.BackendID, application.BindingRevision, application.SourceWorkerID, application.SourceGeneration, application.BindingRevision, application.Policy.PolicyVersion)
	} else {
		result, err = tx.ExecContext(ctx, `UPDATE network_profile_bindings SET desired_status='failed',diagnostic=?,updated_at=? WHERE agent_id=? AND backend_id=? AND mode='inherit' AND desired_status='applied' AND version=? AND applied_worker_id=? AND applied_generation=?`, domain.NetworkApplyFailedDiagnostic, formatTime(guard.CheckedAt), guard.AgentID, application.BackendID, application.BindingRevision, application.SourceWorkerID, application.SourceGeneration)
	}
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return domain.ErrStaleVersion
	}
	if application.State == "applied" {
		encoded, err := json.Marshal(application.Policy)
		if err != nil {
			return err
		}
		result, err = tx.ExecContext(ctx, `UPDATE runtime_backend_registrations SET network_json=?,observed_at=? WHERE worker_instance_id=? AND backend_id=?`, string(encoded), formatTime(guard.CheckedAt), guard.WorkerInstanceID, application.BackendID)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return domain.ErrStaleVersion
		}
	}
	return insertJournal(ctx, tx, application.Event)
}
