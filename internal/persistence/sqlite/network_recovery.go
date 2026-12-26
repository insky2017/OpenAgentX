package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func canRevalidateNetwork(status domain.WorkerStatus) bool {
	return status == domain.WorkerStatusOnline || status == domain.WorkerStatusDegraded
}

// A successful owner-selected mode survives generation changes. Its effective
// environment and Runtime proof do not. Recompute this offer at acknowledgement
// under the writer lock, without reading or returning the old network proof.
func networkRecoveryPolicy(ctx context.Context, tx *sql.Tx, id string, generation int64, b domain.NetworkBinding) (*domain.NetworkPolicy, error) {
	if (b.Mode != domain.NetworkInherit && b.Mode != domain.NetworkDirect) || b.DesiredStatus != "applied" ||
		b.AppliedMode != b.Mode || b.AppliedBindingRevision != b.Version || b.AppliedPolicyVersion != b.PolicyVersion ||
		b.AppliedWorkerID == id || b.AppliedGeneration <= 0 || b.AppliedGeneration >= generation {
		return nil, nil
	}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT r.descriptor_json FROM worker_instances w
		JOIN runtime_backend_registrations r ON r.worker_instance_id=w.worker_instance_id AND r.backend_id=?1
		JOIN worker_instances p ON p.agent_id=w.agent_id AND p.authenticated_principal=w.authenticated_principal
		JOIN network_mode_policies m ON m.agent_id=w.agent_id AND m.backend_id=r.backend_id
		WHERE w.worker_instance_id=?2 AND w.generation=?3 AND w.agent_id=?4 AND w.transport='unix'
		AND w.status IN ('bootstrapping','online','degraded')
		AND p.worker_instance_id=?5 AND p.generation=?6 AND p.transport='unix' AND p.status='offline'
		AND m.policy_version=?7 AND m.mode=?8 AND m.manifest_digest=?9
		AND EXISTS (SELECT 1 FROM event_journal WHERE aggregate_type='worker_instance' AND aggregate_id=p.worker_instance_id
			AND event_type='worker.registered' AND json_extract(payload_json,'$.verified_local')=1)
		AND EXISTS (SELECT 1 FROM event_journal WHERE aggregate_type='worker_instance' AND aggregate_id=w.worker_instance_id
			AND event_type='worker.registered' AND json_extract(payload_json,'$.verified_local')=1)`,
		b.BackendID, id, generation, b.AgentID, b.AppliedWorkerID, b.AppliedGeneration, b.PolicyVersion, b.Mode, b.ManifestDigest).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var descriptor openruntime.AdapterDescriptor
	if err := json.Unmarshal([]byte(raw), &descriptor); err != nil {
		return nil, err
	}
	if descriptor.RuntimeIdentity.IsZero() || descriptor.Validate() != nil || !slices.Contains(descriptor.NetworkModes, string(b.Mode)) {
		return nil, nil
	}
	return &domain.NetworkPolicy{Mode: b.Mode, PolicyVersion: b.PolicyVersion, BindingRevision: b.Version,
		ManifestDigest: b.ManifestDigest, RuntimeIdentity: descriptor.RuntimeIdentity}, nil
}

func networkRecoveryPayload(w domain.WorkerInstance, b domain.NetworkBinding, policy domain.NetworkPolicy, state, diagnostic string) map[string]any {
	return map[string]any{
		"agent_id": b.AgentID, "backend_id": b.BackendID, "worker_instance_id": w.ID, "worker_generation": w.Generation,
		"source_worker_id": b.AppliedWorkerID, "source_generation": b.AppliedGeneration,
		"mode": b.Mode, "binding_revision": b.Version, "policy_version": b.PolicyVersion, "manifest_digest": b.ManifestDigest,
		"runtime_identity_changed": b.RuntimeIdentity != policy.RuntimeIdentity, "source_runtime_identity": b.RuntimeIdentity,
		"runtime_identity": policy.RuntimeIdentity, "recovery_stage": domain.InheritApply, "state": state, "diagnostic": diagnostic,
	}
}

func acknowledgeNetworkRecovery(ctx context.Context, tx *sql.Tx, worker domain.WorkerInstance, guard domain.WorkerWriteGuard,
	app domain.NetworkBindingApplication, status domain.WorkerStatus, health openruntime.BackendHealth) error {
	if !guard.VerifiedLocal {
		return domain.ErrForbidden("network revalidation requires a verified local Worker")
	}
	b, err := getNetworkBindingWithQueryer(ctx, tx, guard.AgentID, app.BackendID)
	if err != nil {
		return err
	}
	// A concurrent owner publication wins. Report a stale receipt so that
	// the Worker keeps its local mailbox closed until the new policy applies.
	if b.Version != app.BindingRevision {
		return domain.ErrStaleVersion
	}
	if b.AppliedWorkerID == worker.ID && b.AppliedGeneration == worker.Generation {
		if app.State != "applied" || b.DesiredStatus != "applied" || b.AppliedBindingRevision != b.Version {
			return domain.ErrStaleVersion
		}
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT network_json FROM runtime_backend_registrations
			WHERE worker_instance_id=? AND backend_id=?`, worker.ID, b.BackendID).Scan(&raw); err != nil {
			return err
		}
		var current domain.NetworkPolicy
		if json.Unmarshal([]byte(raw), &current) != nil || !sameNetworkPolicy(current, *app.Policy) || current.InheritEvidence != app.Policy.InheritEvidence {
			return domain.ErrStaleVersion
		}
		return nil
	}
	policy, err := networkRecoveryPolicy(ctx, tx, worker.ID, worker.Generation, *b)
	if err != nil {
		return err
	}
	if policy == nil || !canRevalidateNetwork(worker.Status) || !canRevalidateNetwork(status) ||
		app.SourceWorkerID != b.AppliedWorkerID || app.SourceGeneration != b.AppliedGeneration || !sameNetworkPolicy(*policy, *app.Policy) {
		return domain.ErrStaleVersion
	}
	if err := validateJournalForAggregate(app.Event, "network_binding", b.AgentID+":"+b.BackendID, guard.CheckedAt); err != nil {
		return err
	}
	if app.State == "applied" {
		if status != domain.WorkerStatusOnline || health != openruntime.BackendHealthy || guard.RuntimeAdmission[b.BackendID] != "" {
			return domain.ErrStaleVersion
		}
		identity, err := json.Marshal(policy.RuntimeIdentity)
		if err != nil {
			return err
		}
		now := formatTime(guard.CheckedAt)
		result, err := tx.ExecContext(ctx, `UPDATE network_profile_bindings SET applied_worker_id=?,applied_generation=?,
			runtime_identity_json=?,diagnostic=NULL,updated_at=? WHERE agent_id=? AND backend_id=? AND mode=? AND desired_status='applied'
			AND version=? AND applied_worker_id=? AND applied_generation=? AND applied_binding_revision=? AND policy_version=? AND manifest_digest=?`,
			worker.ID, worker.Generation, string(identity), now, b.AgentID, b.BackendID, b.Mode, b.Version, app.SourceWorkerID,
			app.SourceGeneration, app.BindingRevision, policy.PolicyVersion, policy.ManifestDigest)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return domain.ErrStaleVersion
		}
		encoded, err := json.Marshal(app.Policy)
		if err != nil {
			return err
		}
		result, err = tx.ExecContext(ctx, `UPDATE runtime_backend_registrations SET network_json=?,observed_at=? WHERE worker_instance_id=? AND backend_id=?`,
			string(encoded), now, worker.ID, b.BackendID)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return domain.ErrStaleVersion
		}
	}
	// Failure is retryable. Preserve the last applied generation and the
	// owner's desired binding, including the original revision and mode.
	app.Event.Payload, err = json.Marshal(networkRecoveryPayload(worker, *b, *policy, app.State, app.Diagnostic))
	if err != nil {
		return err
	}
	return insertJournal(ctx, tx, app.Event)
}

// Use the same generation, policy and health projection as the turn planner.
func networkAllowsMailboxWork(ctx context.Context, tx *sql.Tx, worker domain.WorkerInstance) (bool, error) {
	if worker.Status != domain.WorkerStatusOnline {
		return false, nil
	}
	backends, err := listWorkerBackends(ctx, tx, worker.ID)
	if err != nil {
		return false, err
	}
	for _, backend := range backends {
		if backend.Health == openruntime.BackendHealthy && backend.RuntimeAdmission == "" {
			return true, nil
		}
	}
	return false, nil
}
