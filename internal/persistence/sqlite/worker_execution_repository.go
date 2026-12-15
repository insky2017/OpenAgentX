package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func (r *Repository) ListWorkerBackends(ctx context.Context, workerID string) ([]openruntime.BackendRegistration, error) {
	tx, err := r.beginRead(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return listWorkerBackends(ctx, tx, workerID)
}

func listWorkerBackends(ctx context.Context, tx *sql.Tx, workerID string) ([]openruntime.BackendRegistration, error) {
	var agentID string
	var generation int64
	if err := tx.QueryRowContext(ctx, `SELECT agent_id, generation FROM worker_instances WHERE worker_instance_id=?`, workerID).Scan(&agentID, &generation); err != nil {
		return nil, fmt.Errorf("resolve Worker Agent: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT backend_id, descriptor_json, network_json, health,runtime_admission
		FROM runtime_backend_registrations WHERE worker_instance_id=? ORDER BY backend_id ASC`, workerID)
	if err != nil {
		return nil, fmt.Errorf("list Worker Backends: %w", err)
	}
	defer rows.Close()
	registrations := make([]openruntime.BackendRegistration, 0)
	for rows.Next() {
		var registration openruntime.BackendRegistration
		var descriptorJSON, networkJSON string
		if err := rows.Scan(&registration.BackendID, &descriptorJSON, &networkJSON, &registration.Health, &registration.RuntimeAdmission); err != nil {
			return nil, fmt.Errorf("scan Worker Backend: %w", err)
		}
		if err := json.Unmarshal([]byte(descriptorJSON), &registration.Descriptor); err != nil {
			return nil, fmt.Errorf("decode Worker Backend descriptor: %w", err)
		}
		if err := json.Unmarshal([]byte(networkJSON), &registration.Network); err != nil {
			return nil, fmt.Errorf("decode Worker Backend network policy: %w", err)
		}
		if registration.Network.IsZero() || !trustedNetworkPolicy(registration.Network) {
			// '{}' is the migration sentinel for a pre-N1 registration whose
			// actual YAML policy is unknown. It must re-register before scheduling.
			registration.Health = openruntime.BackendUnavailable
		}
		if err := registration.Validate(); err != nil {
			return nil, fmt.Errorf("invalid persisted Worker Backend registration: %w", err)
		}
		registrations = append(registrations, registration)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Worker Backends: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close Worker Backend rows: %w", err)
	}
	bindings, err := listNetworkBindings(ctx, tx, agentID)
	if err != nil {
		return nil, fmt.Errorf("list Worker Backend network bindings: %w", err)
	}
	bound := make(map[string]domain.NetworkBinding, len(bindings))
	for _, binding := range bindings {
		bound[binding.BackendID] = binding
	}
	// The Worker serializes its mailbox across all local backends.
	for _, reg := range registrations {
		if reg.RuntimeAdmission == domain.RuntimeUnresolved {
			for i := range registrations {
				registrations[i].Health = openruntime.BackendUnavailable
				registrations[i].ReadinessCode = openruntime.RuntimeUnresolved
			}
			return registrations, nil
		}
	}
	for i := range registrations {
		registration := &registrations[i]
		binding, exists := bound[registration.BackendID]
		if !exists {
			registration.Health = openruntime.BackendUnavailable
			registration.ReadinessCode = openruntime.NetworkMissing
			continue
		}
		registration.ReadinessCode = openruntime.NetworkOwnerRequired
		if binding.DesiredStatus != "applied" || binding.AppliedMode != binding.Mode || binding.AppliedBindingRevision != binding.Version {
			registration.Health = openruntime.BackendUnavailable
			continue
		}
		if binding.AppliedWorkerID != workerID || binding.AppliedGeneration != generation {
			registration.Health = openruntime.BackendUnavailable
			registration.ReadinessCode = openruntime.NetworkGenerationMismatch
			if binding.Mode == domain.NetworkInherit {
				stage, err := inheritRecoveryStage(ctx, tx, workerID, generation, binding)
				if err != nil {
					return nil, err
				}
				if stage == domain.InheritProbe || stage == domain.InheritApply {
					registration.ReadinessCode = openruntime.NetworkRevalidating
				} else if stage == recoveryRejected {
					registration.ReadinessCode = openruntime.NetworkOwnerRequired
				}
			}
			continue
		}
		var policy domain.NetworkPolicy
		if binding.Mode == domain.NetworkNamedProfile {
			if binding.Profile == nil || binding.AppliedProfileID != binding.ProfileID || binding.AppliedProfileVersion != binding.ProfileVersion {
				registration.Health = openruntime.BackendUnavailable
				continue
			}
			policy = domain.NetworkPolicy{Mode: domain.NetworkNamedProfile, ProfileID: binding.ProfileID, ProfileVersion: binding.ProfileVersion,
				ProxyMode: binding.Profile.Mode, DirectDestinations: append([]string(nil), binding.Profile.DirectIPs...), BindingRevision: binding.Version,
				ManifestDigest: binding.ManifestDigest, SecretVersion: binding.Profile.SecretRef, RuntimeIdentity: binding.RuntimeIdentity}
			if binding.ManifestDigest != "" {
				policy.MaterializationDigest = registration.Network.MaterializationDigest
			}
		} else {
			if binding.AppliedPolicyVersion != binding.PolicyVersion {
				registration.Health = openruntime.BackendUnavailable
				continue
			}
			policy = domain.NetworkPolicy{Mode: binding.Mode, PolicyVersion: binding.PolicyVersion, BindingRevision: binding.Version,
				ManifestDigest: binding.ManifestDigest, RuntimeIdentity: binding.RuntimeIdentity}
		}
		if err := policy.Validate(); err != nil || !trustedNetworkPolicy(policy) || !sameNetworkPolicy(policy, registration.Network) {
			registration.Health = openruntime.BackendUnavailable
			continue
		}
		registration.ReadinessCode = ""
		registration.Network = policy
	}
	return registrations, nil
}

func (r *Repository) SaveSessionBinding(ctx context.Context, binding *domain.SessionBinding, expectedVersion int64, event *domain.JournalEvent) error {
	if binding == nil {
		return domain.ErrInvalidInput("session binding is required")
	}
	now := r.now().UTC()
	if expectedVersion < 0 {
		return domain.ErrInvalidInput("expected SessionBinding version cannot be negative")
	}
	binding.UpdatedAt = normalizeTime(binding.UpdatedAt, now)
	if binding.CreatedAt.IsZero() {
		binding.CreatedAt = now
	}
	if binding.Version == 0 {
		binding.Version = 1
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if expectedVersion == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO session_bindings
			(session_binding_id, context_id, agent_id, backend_id, provider_session_id, state, version, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, binding.ID, binding.ContextID, binding.AgentID, binding.BackendID,
			binding.ProviderSessionID, binding.State, binding.Version, formatTime(binding.CreatedAt), formatTime(binding.UpdatedAt))
	} else {
		binding.Version = expectedVersion + 1
		var result sql.Result
		result, err = tx.ExecContext(ctx, `UPDATE session_bindings SET provider_session_id=?, state=?, version=?, updated_at=?
			WHERE context_id=? AND agent_id=? AND backend_id=? AND version=?`, binding.ProviderSessionID, binding.State,
			binding.Version, formatTime(binding.UpdatedAt), binding.ContextID, binding.AgentID, binding.BackendID, expectedVersion)
		if err == nil {
			if affected, affectedErr := result.RowsAffected(); affectedErr != nil || affected != 1 {
				return domain.ErrStaleVersion
			}
		}
	}
	if err != nil {
		return fmt.Errorf("save SessionBinding: %w", err)
	}
	if event == nil {
		return domain.ErrInvalidInput("SessionBinding event is required")
	}
	if event.AggregateID == "" {
		event.AggregateID = binding.ID
	}
	if err := validateJournalForAggregate(event, "session_binding", binding.ID, now); err != nil {
		return err
	}
	if err := insertJournal(ctx, tx, event); err != nil {
		return err
	}
	return commit(tx)
}

func (r *Repository) BeginClaimedRunAttempt(
	ctx context.Context,
	guard domain.WorkerWriteGuard,
	mailboxItemID string,
	expectedTaskVersion int64,
	run *domain.RunAttempt,
	planned *domain.SessionBinding,
	preflightScopeDigest string,
	preflightEvent *domain.JournalEvent,
	taskEvent *domain.JournalEvent,
	runEvent *domain.JournalEvent,
	mailboxEvent *domain.JournalEvent,
) (*domain.Task, *domain.MailboxItem, error) {
	if run == nil || expectedTaskVersion <= 0 {
		return nil, nil, domain.ErrInvalidInput("RunAttempt and expected Task version are required")
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	credential, err := r.loadGuardedWorker(ctx, tx, &guard)
	if err != nil {
		return nil, nil, err
	}
	if err := validateRunNetworkSnapshot(ctx, tx, guard, run); err != nil {
		return nil, nil, err
	}
	item, err := scanMailbox(tx.QueryRowContext(ctx, `SELECT `+mailboxColumns+`
		FROM mailbox_items WHERE mailbox_item_id=?`, mailboxItemID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load claimed work item: %w", err)
	}
	if item.Lane != domain.MailboxLaneWork || item.State != domain.MailboxStateClaimed ||
		item.WorkerInstanceID != guard.WorkerInstanceID || item.FencingToken != guard.FencingToken {
		if canceled, err := canceledClaimForWorkerTx(ctx, tx, guard, item, run); err != nil {
			return nil, nil, err
		} else if canceled {
			return nil, nil, domain.ErrQueuedClaimCanceled
		}
		return nil, nil, domain.ErrConflict("work item is not claimed by Worker")
	}
	if item.LeaseUntil == nil || !guard.CheckedAt.Before(*item.LeaseUntil) {
		return nil, nil, domain.ErrLeaseExpired
	}
	if item.TaskID == "" || item.TaskID != run.TaskID {
		return nil, nil, domain.ErrInvalidInput("work item Task does not match RunAttempt")
	}
	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE task_id=?`, item.TaskID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, domain.ErrTaskNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if task.Version != expectedTaskVersion {
		return nil, nil, domain.ErrStaleVersion
	}
	if task.TargetAgentID != guard.AgentID || run.AgentID != guard.AgentID {
		return nil, nil, domain.ErrForbidden("work item is not addressed to Worker Agent")
	}
	if !task.CanBeginAttempt() {
		if task.Status == domain.TaskStatusCancelRequested {
			return nil, nil, domain.ErrTaskCancelRequested
		}
		return nil, nil, domain.ErrInvalidTransition
	}
	if err := validateSessionRunAdmissionTx(ctx, tx, task, run, planned); err != nil {
		return nil, nil, err
	}
	if admissionErr := validateManagedTaskAdmissionTx(ctx, tx, task, run, guard.CheckedAt); admissionErr != nil {
		if !managedAdmissionReviewable(admissionErr) {
			return nil, nil, admissionErr
		}
		if err := r.pauseManagedAdmissionTx(ctx, tx, task, item, guard, admissionErr.Error()); err != nil {
			return nil, nil, err
		}
		if err := r.inject(FaultBeforeCommit); err != nil {
			return nil, nil, err
		}
		if err := commitWorker(ctx, tx, guard, domain.OpBegin, ""); err != nil {
			return nil, nil, err
		}
		return nil, nil, domain.ErrManagedCollaborationPaused
	}
	var preflightRequest *domain.ApprovalRequest
	if preflightScopeDigest != "" {
		preflightRequest, err = scanApprovalRequest(tx.QueryRowContext(ctx, `SELECT `+approvalRequestColumns+`
			FROM approval_requests WHERE task_id=? AND mode='preflight' AND state='approved'
			AND scope_digest=? AND expires_at>? ORDER BY created_at ASC LIMIT 1`,
			task.ID, preflightScopeDigest, formatTime(guard.CheckedAt)))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, domain.ErrApprovalStale
		}
		if err != nil {
			return nil, nil, fmt.Errorf("load preflight Approval for RunAttempt: %w", err)
		}
		if preflightEvent == nil {
			return nil, nil, domain.ErrInvalidInput("preflight Approval consume event is required")
		}
		if err := validateJournalForAggregate(preflightEvent, "approval_request", preflightRequest.ID, guard.CheckedAt); err != nil {
			return nil, nil, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE approval_requests SET state='consumed'
			WHERE approval_request_id=? AND mode='preflight' AND state='approved' AND scope_digest=? AND expires_at>?`,
			preflightRequest.ID, preflightScopeDigest, formatTime(guard.CheckedAt))
		if err != nil {
			return nil, nil, fmt.Errorf("consume preflight Approval for RunAttempt: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil || affected != 1 {
			return nil, nil, domain.ErrApprovalStale
		}
	}
	run.WorkerInstanceID = guard.WorkerInstanceID
	run.FencingToken = guard.FencingToken
	run.AgentID = guard.AgentID
	run.CreatedAt = normalizeTime(run.CreatedAt, guard.CheckedAt)
	run.UpdatedAt = normalizeTime(run.UpdatedAt, guard.CheckedAt)
	run.StartedAt = normalizeTime(run.StartedAt, guard.CheckedAt)
	if run.LeaseUntil.After(credential.Worker.LeaseUntil) {
		run.LeaseUntil = credential.Worker.LeaseUntil
	}
	if !run.Status.Active() {
		return nil, nil, domain.ErrInvalidInput("new RunAttempt must be active")
	}
	if err := run.Validate(); err != nil {
		return nil, nil, err
	}
	if err := validateJournalForAggregate(taskEvent, "task", task.ID, guard.CheckedAt); err != nil {
		return nil, nil, err
	}
	if err := validateJournalForAggregate(runEvent, "run_attempt", run.ID, guard.CheckedAt); err != nil {
		return nil, nil, err
	}
	if err := validateJournalForAggregate(mailboxEvent, "mailbox_item", item.ID, guard.CheckedAt); err != nil {
		return nil, nil, err
	}
	task.Version++
	task.Status = domain.TaskStatusRunning
	task.UpdatedAt = formatTime(guard.CheckedAt)
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET version=?, status='running', updated_at=?
		WHERE task_id=? AND version=?`, task.Version, task.UpdatedAt, task.ID, expectedTaskVersion)
	if err != nil {
		return nil, nil, fmt.Errorf("mark claimed Task running: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil || affected != 1 {
		return nil, nil, domain.ErrStaleVersion
	}
	if err := insertRunAttempt(ctx, tx, run); err != nil {
		return nil, nil, err
	}
	result, err = tx.ExecContext(ctx, `UPDATE mailbox_items SET state='accepted', accepted_at=?
		WHERE mailbox_item_id=? AND state='claimed' AND worker_instance_id=? AND fencing_token=? AND lease_until>?`,
		formatTime(guard.CheckedAt), item.ID, guard.WorkerInstanceID, guard.FencingToken, formatTime(guard.CheckedAt))
	if err != nil {
		return nil, nil, fmt.Errorf("accept work item for RunAttempt: %w", err)
	}
	affected, err = result.RowsAffected()
	if err != nil || affected != 1 {
		return nil, nil, domain.ErrConflict("work item accept CAS lost")
	}
	item.State = domain.MailboxStateAccepted
	acceptedAt := guard.CheckedAt
	item.AcceptedAt = &acceptedAt
	if err := r.inject(FaultAfterDelivery); err != nil {
		return nil, nil, err
	}
	events := []*domain.JournalEvent{taskEvent, runEvent, mailboxEvent}
	if preflightRequest != nil {
		events = append(events, preflightEvent)
	}
	for _, event := range events {
		if err := insertJournal(ctx, tx, event); err != nil {
			return nil, nil, err
		}
	}
	if err := r.inject(FaultBeforeCommit); err != nil {
		return nil, nil, err
	}
	if err := commitWorker(ctx, tx, guard, domain.OpBegin, run.ID); err != nil {
		return nil, nil, err
	}
	return task, item, nil
}

func validateRunNetworkSnapshot(ctx context.Context, tx *sql.Tx, guard domain.WorkerWriteGuard, run *domain.RunAttempt) error {
	var resolved domain.ResolvedExecutionSpec
	if err := json.Unmarshal([]byte(run.ResolvedExecutionJSON), &resolved); err != nil {
		return domain.ErrInvalidInput("RunAttempt resolved execution is invalid")
	}
	var persistedJSON string
	if err := tx.QueryRowContext(ctx, `SELECT network_json FROM runtime_backend_registrations
		WHERE worker_instance_id=? AND backend_id=? AND adapter_id=?`, guard.WorkerInstanceID,
		run.BackendID, run.AdapterID).Scan(&persistedJSON); errors.Is(err, sql.ErrNoRows) {
		return domain.ErrUnsupportedCapability
	} else if err != nil {
		return fmt.Errorf("load persisted Worker Backend network policy: %w", err)
	}
	var expected domain.NetworkPolicy
	if err := json.Unmarshal([]byte(persistedJSON), &expected); err != nil {
		return fmt.Errorf("decode persisted Worker Backend network policy: %w", err)
	}
	if expected.IsZero() {
		return domain.ErrUnsupportedCapability
	}
	if !trustedNetworkPolicy(expected) || !trustedNetworkPolicy(resolved.Spec.Network) {
		return domain.ErrUnsupportedCapability
	}
	binding, err := getNetworkBindingWithQueryer(ctx, tx, guard.AgentID, run.BackendID)
	if err == nil {
		if binding.AppliedWorkerID != guard.WorkerInstanceID || binding.AppliedGeneration != guard.Generation ||
			binding.AppliedMode != expected.Mode || binding.AppliedBindingRevision != expected.BindingRevision {
			return domain.ErrUnsupportedCapability
		}
		if expected.Mode == domain.NetworkNamedProfile {
			if binding.AppliedProfileID != expected.ProfileID || binding.AppliedProfileVersion != expected.ProfileVersion {
				return domain.ErrUnsupportedCapability
			}
		} else if binding.AppliedPolicyVersion != expected.PolicyVersion {
			return domain.ErrUnsupportedCapability
		}
	} else if errors.Is(err, domain.ErrNotFound) {
		return domain.ErrUnsupportedCapability
	} else {
		return fmt.Errorf("load current network binding for RunAttempt: %w", err)
	}
	if err := expected.Validate(); err != nil || !sameNetworkPolicy(expected, resolved.Spec.Network) {
		return domain.ErrUnsupportedCapability
	}
	return nil
}

func trustedNetworkPolicy(policy domain.NetworkPolicy) bool {
	if policy.RuntimeIdentity.IsZero() || policy.ManifestDigest == "" {
		return false
	}
	if policy.Mode == domain.NetworkNamedProfile {
		return policy.ProfileID != "" && policy.ProfileVersion > 0 && policy.MaterializationDigest != "" && policy.ConfigFile == ""
	}
	return (policy.Mode == domain.NetworkInherit || policy.Mode == domain.NetworkDirect) && policy.PolicyVersion > 0
}

func sameNetworkPolicy(left, right domain.NetworkPolicy) bool {
	if left.Mode != right.Mode || left.PolicyVersion != right.PolicyVersion || left.ProfileID != right.ProfileID || left.ProfileVersion != right.ProfileVersion ||
		left.ProxyMode != right.ProxyMode || left.ConfigFile != right.ConfigFile || left.BindingRevision != right.BindingRevision ||
		left.ManifestDigest != right.ManifestDigest || left.SecretVersion != right.SecretVersion || left.RuntimeIdentity != right.RuntimeIdentity ||
		left.MaterializationDigest != right.MaterializationDigest || left.BlackIPFile != right.BlackIPFile ||
		len(left.DirectDestinations) != len(right.DirectDestinations) {
		return false
	}
	for i := range left.DirectDestinations {
		if left.DirectDestinations[i] != right.DirectDestinations[i] {
			return false
		}
	}
	return true
}

func (r *Repository) AppendRunEvents(
	ctx context.Context,
	guard domain.WorkerWriteGuard,
	runID string,
	expectedRunVersion int64,
	events []*domain.JournalEvent,
) error {
	if expectedRunVersion <= 0 || len(events) == 0 {
		return domain.ErrInvalidInput("run version and events are required")
	}
	for _, event := range events {
		if err := validateJournalForAggregate(event, "run_attempt", runID, guard.CheckedAt); err != nil {
			return err
		}
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := r.loadGuardedWorker(ctx, tx, &guard); err != nil {
		return err
	}
	run, err := scanRunAttempt(tx.QueryRowContext(ctx, `SELECT run_id, task_id, agent_id, version,
		status, worker_instance_id, fencing_token, lease_until, execution_spec_version,
		requested_execution_json, resolved_execution_json, adapter_id, backend_id, model,
		reasoning_mode, reasoning_value, started_at, finished_at, result_json, created_at, updated_at
		FROM run_attempts WHERE run_id=?`, runID))
	if err != nil {
		return err
	}
	if run.WorkerInstanceID != guard.WorkerInstanceID || run.AgentID != guard.AgentID || run.FencingToken != guard.FencingToken {
		return domain.ErrFencingRejected
	}
	if run.Version != expectedRunVersion {
		return domain.ErrStaleVersion
	}
	if !run.Status.Active() || !guard.CheckedAt.Before(run.LeaseUntil) {
		return domain.ErrLeaseExpired
	}
	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE task_id=?`, run.TaskID))
	if err != nil {
		return err
	}
	var publicEventCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM event_journal
		WHERE aggregate_type='run_attempt' AND aggregate_id=?
		AND event_type LIKE 'runtime.%' AND event_type NOT IN ('runtime.approval.requested', 'runtime.session.bound')`, runID).Scan(&publicEventCount); err != nil {
		return fmt.Errorf("count persisted Runtime output events: %w", err)
	}
	approvalSeen := false
	for _, event := range events {
		var envelope struct {
			RuntimeEventType string          `json:"runtime_event_type"`
			Payload          json.RawMessage `json:"payload"`
		}
		decodeErr := json.Unmarshal(event.Payload, &envelope)
		if event.EventType == "runtime.execution.started" || envelope.RuntimeEventType == openruntime.ExecutionStartedEvent {
			if decodeErr != nil || event.EventType != "runtime.execution.started" || envelope.RuntimeEventType != openruntime.ExecutionStartedEvent {
				return domain.ErrInvalidInput("invalid execution.started envelope")
			}
			if err := appendExecutionStarted(ctx, tx, guard, run, task, event, envelope.Payload); err != nil {
				return err
			}
			continue
		}
		if event.EventType == "run_attempt.running" {
			return domain.ErrInvalidInput("running requires execution.started")
		}
		if event.EventType == "runtime.session.bound" || envelope.RuntimeEventType == "session.bound" {
			if decodeErr != nil || event.EventType != "runtime.session.bound" || envelope.RuntimeEventType != "session.bound" {
				return domain.ErrInvalidInput("invalid session.bound envelope")
			}
			if err := appendRuntimeSessionBinding(ctx, tx, guard, run, task, event, envelope.Payload); err != nil {
				return err
			}
			continue
		}
		if err := json.Unmarshal(event.Payload, &envelope); err == nil && envelope.RuntimeEventType == "approval.requested" {
			if approvalSeen {
				return domain.ErrConflict("event batch contains multiple approval.requested events")
			}
			approvalSeen = true
			payload, err := decodeNativeApprovalPayload(envelope.Payload, guard.CheckedAt)
			if err != nil {
				return err
			}
			var existing *domain.ApprovalRequest
			existing, err = scanApprovalRequest(tx.QueryRowContext(ctx, `SELECT `+approvalRequestColumns+` FROM approval_requests WHERE approval_request_id=?`, payload.ApprovalRequestID))
			if err == nil {
				if existing.TaskID != run.TaskID || existing.Mode != domain.ApprovalModeNative || existing.TargetRunID != run.ID || existing.ExpectedRunVersion != run.Version || existing.ScopeDigest != payload.ScopeDigest || !existing.ExpiresAt.Equal(payload.ExpiresAt) {
					return domain.ErrIdempotencyConflict
				}
				// Identical Runtime retry is a no-op. Do not duplicate Journal or
				// advance the Task version a second time.
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if task.IsTerminal() || task.Status == domain.TaskStatusCancelRequested {
				return domain.ErrInvalidTransition
			}
			if task.Status == domain.TaskStatusWaitingApproval {
				return domain.ErrConflict("another native Approval is already pending for Task")
			}
			request := &domain.ApprovalRequest{ID: payload.ApprovalRequestID, TaskID: run.TaskID, Mode: domain.ApprovalModeNative, TargetRunID: run.ID, ExpectedRunVersion: run.Version, ScopeDigest: payload.ScopeDigest, State: domain.ApprovalRequestPending, ExpiresAt: payload.ExpiresAt, CreatedAt: guard.CheckedAt}
			if err := request.Validate(); err != nil {
				return err
			}
			task.Version++
			task.Status = domain.TaskStatusWaitingApproval
			task.UpdatedAt = formatTime(guard.CheckedAt)
			result, err := tx.ExecContext(ctx, `UPDATE tasks SET version=?, status=?, updated_at=? WHERE task_id=? AND version=?`, task.Version, task.Status, task.UpdatedAt, task.ID, task.Version-1)
			if err != nil {
				return err
			}
			affected, _ := result.RowsAffected()
			if affected != 1 {
				return domain.ErrStaleVersion
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO approval_requests (approval_request_id, task_id, mode, target_run_id, expected_run_version, scope_digest, state, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, request.ID, request.TaskID, request.Mode, request.TargetRunID, request.ExpectedRunVersion, request.ScopeDigest, request.State, formatTime(request.ExpiresAt), formatTime(request.CreatedAt)); err != nil {
				return err
			}
			approvalEvent := &domain.JournalEvent{ID: event.ID + "-approval", OrganizationID: task.OrganizationID, AggregateType: "approval_request", AggregateID: request.ID, EventType: "approval.created", ActorPrincipalID: guard.PrincipalID, Payload: event.Payload, CreatedAt: guard.CheckedAt}
			taskEvent := &domain.JournalEvent{ID: event.ID + "-task", OrganizationID: task.OrganizationID, AggregateType: "task", AggregateID: task.ID, EventType: "task.waiting_approval", ActorPrincipalID: guard.PrincipalID, Payload: event.Payload, CreatedAt: guard.CheckedAt}
			if err := validateJournalForAggregate(approvalEvent, "approval_request", request.ID, guard.CheckedAt); err != nil {
				return err
			}
			if err := validateJournalForAggregate(taskEvent, "task", task.ID, guard.CheckedAt); err != nil {
				return err
			}
			if err := insertJournal(ctx, tx, event); err != nil {
				return err
			}
			if err := insertJournal(ctx, tx, approvalEvent); err != nil {
				return err
			}
			if err := insertJournal(ctx, tx, taskEvent); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(event.EventType, "runtime.") {
			if publicEventCount >= openruntime.MaxPublicOutputEvents {
				continue
			}
			publicEventCount++
		}
		if err := insertJournal(ctx, tx, event); err != nil {
			return err
		}
	}
	if err := r.inject(FaultBeforeCommit); err != nil {
		return err
	}
	return commitWorker(ctx, tx, guard, domain.OpEvents, runID)
}

// A phase advance is a guarded, one-way change. It does not invalidate
// pending controls, approval decisions or Finish carrying this Run version.
func appendExecutionStarted(ctx context.Context, tx *sql.Tx, guard domain.WorkerWriteGuard, run *domain.RunAttempt, task *domain.Task, event *domain.JournalEvent, raw json.RawMessage) error {
	proof, err := openruntime.DecodeExecutionStarted(raw)
	if err != nil {
		return err
	}
	if proof.RunID != run.ID || proof.TaskID != task.ID || task.TargetAgentID != run.AgentID {
		return domain.ErrFencingRejected
	}
	switch task.Status {
	case domain.TaskStatusRunning, domain.TaskStatusWaitingApproval, domain.TaskStatusCancelRequested:
	default:
		return domain.ErrInvalidTransition
	}
	switch run.AdapterID {
	case "codex-app-server", openruntime.AGYACP:
		expected := openruntime.CodexQueuedInput
		if run.AdapterID == openruntime.AGYACP {
			expected = openruntime.AGYACPUpdate
		}
		if proof.Evidence != expected {
			return domain.ErrUnsupportedCapability
		}
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM session_bindings
			WHERE context_id=? AND agent_id=? AND backend_id=? AND state='active' AND provider_session_id=?)`,
			task.ID, run.AgentID, run.BackendID, proof.ProviderSessionID).Scan(&bound); err != nil {
			return err
		}
		if !bound {
			return domain.ErrConflict("execution.started requires the bound Runtime session")
		}
	case openruntime.AGYBatch:
		if proof.Evidence != openruntime.AGYStepUpdate {
			return domain.ErrUnsupportedCapability
		}
	default:
		return domain.ErrUnsupportedCapability
	}
	if run.Status == domain.RunAttemptRunning {
		return nil
	}
	if run.Status != domain.RunAttemptStarting {
		return domain.ErrInvalidTransition
	}
	result, err := tx.ExecContext(ctx, `UPDATE run_attempts SET status='running', updated_at=?
		WHERE run_id=? AND version=? AND status='starting' AND worker_instance_id=? AND fencing_token=? AND lease_until>?`,
		formatTime(guard.CheckedAt), run.ID, run.Version, guard.WorkerInstanceID, guard.FencingToken, formatTime(guard.CheckedAt))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return domain.ErrStaleVersion
	}
	safe := *event
	safe.OrganizationID, safe.EventType, safe.CreatedAt = task.OrganizationID, "run_attempt.running", guard.CheckedAt
	safe.Payload, _ = json.Marshal(map[string]any{"task_id": task.ID, "version": run.Version, "evidence": proof.Evidence})
	if err := insertJournal(ctx, tx, &safe); err != nil {
		return err
	}
	run.Status, event.Sequence = domain.RunAttemptRunning, safe.Sequence
	return nil
}

// appendRuntimeSessionBinding runs after the Worker/run guard and before the
// Journal commit. Provider identity is private state, never a public payload.
func appendRuntimeSessionBinding(ctx context.Context, tx *sql.Tx, guard domain.WorkerWriteGuard, run *domain.RunAttempt, task *domain.Task, event *domain.JournalEvent, raw json.RawMessage) error {
	if run.AdapterID != "codex-app-server" && run.AdapterID != openruntime.AGYACP {
		return domain.ErrUnsupportedCapability
	}
	var payload struct {
		ProviderSessionID string `json:"provider_session_id"`
		Source            string `json:"source,omitempty"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return domain.ErrInvalidInput("session.bound payload must be strict JSON")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return domain.ErrInvalidInput("session.bound payload must contain one JSON object")
	}
	if payload.Source != "" && payload.Source != "new" && payload.Source != "resume" && payload.Source != "joined" {
		return domain.ErrInvalidInput("unsupported session.bound source")
	}
	if err := domain.ValidateOpaqueID("provider_session_id", payload.ProviderSessionID); err != nil {
		return err
	}
	if payload.ProviderSessionID != strings.TrimSpace(payload.ProviderSessionID) {
		return domain.ErrInvalidInput("provider_session_id cannot contain surrounding whitespace")
	}
	var resolved domain.ResolvedExecutionSpec
	if err := json.Unmarshal([]byte(run.ResolvedExecutionJSON), &resolved); err != nil || resolved.Spec.Session.ContextID != run.TaskID {
		return domain.ErrConflict("session.bound requires the RunAttempt Task context")
	}
	if run.AdapterID == openruntime.AGYACP && (payload.Source != string(resolved.Spec.Session.Mode) ||
		(payload.Source != "new" && payload.Source != "resume")) {
		return domain.ErrConflict("AGY ACP binding does not match the planned session mode")
	}
	if task.IsTerminal() {
		return domain.ErrInvalidTransition
	}
	var prior, backend string
	if err := tx.QueryRowContext(ctx, `SELECT provider_session_id,backend_id FROM agent_sessions WHERE pending_task_id=?`, task.ID).Scan(&prior, &backend); err == nil {
		if prior == payload.ProviderSessionID || backend != run.BackendID {
			return domain.ErrConflict("handoff must bind a genuinely new thread on its selected backend")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var provider, state string
	err := tx.QueryRowContext(ctx, `SELECT provider_session_id, state FROM session_bindings WHERE context_id=? AND agent_id=? AND backend_id=?`, run.TaskID, run.AgentID, run.BackendID).Scan(&provider, &state)
	if err == nil {
		if provider != payload.ProviderSessionID || state != string(domain.SessionBindingActive) {
			return domain.ErrConflict("SessionBinding conflicts with the active provider session")
		}
		return nil // A repeated acknowledgement must not duplicate the Journal.
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if run.AdapterID == openruntime.AGYACP && payload.Source == "resume" {
		return domain.ErrConflict("AGY ACP cannot resume without an active SessionBinding")
	}
	bindingID := "binding-" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_bindings (session_binding_id, context_id, agent_id, backend_id, provider_session_id, state, version, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`, bindingID, run.TaskID, run.AgentID, run.BackendID, payload.ProviderSessionID, domain.SessionBindingActive, formatTime(guard.CheckedAt), formatTime(guard.CheckedAt)); err != nil {
		return fmt.Errorf("persist Runtime session binding: %w", err)
	}
	safe := *event
	safe.OrganizationID = task.OrganizationID
	safe.Payload, _ = json.Marshal(map[string]any{
		"runtime_event_type": "session.bound", "payload": map[string]any{"stage": "session", "status": "bound", "text": "Runtime session bound"},
		"occurred_at": guard.CheckedAt,
	})
	return insertJournal(ctx, tx, &safe)
}

func (r *Repository) FinishRun(
	ctx context.Context,
	guard domain.WorkerWriteGuard,
	runID string,
	expectedTaskVersion int64,
	expectedRunVersion int64,
	turnResult openruntime.TurnResult,
	binding *domain.SessionBinding,
	expectedBindingVersion int64,
	bindingEvent *domain.JournalEvent,
	taskEvent *domain.JournalEvent,
	runEvent *domain.JournalEvent,
) error {
	if err := turnResult.Validate(); err != nil {
		return err
	}
	if expectedTaskVersion <= 0 || expectedRunVersion <= 0 {
		return domain.ErrInvalidInput("finish requires expected Task and Run versions")
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := r.loadGuardedWorker(ctx, tx, &guard); err != nil {
		return err
	}
	run, err := scanRunAttempt(tx.QueryRowContext(ctx, `SELECT run_id, task_id, agent_id, version,
		status, worker_instance_id, fencing_token, lease_until, execution_spec_version,
		requested_execution_json, resolved_execution_json, adapter_id, backend_id, model,
		reasoning_mode, reasoning_value, started_at, finished_at, result_json, created_at, updated_at
		FROM run_attempts WHERE run_id=?`, runID))
	if err != nil {
		return err
	}
	if run.WorkerInstanceID != guard.WorkerInstanceID || run.AgentID != guard.AgentID || run.FencingToken != guard.FencingToken {
		return domain.ErrFencingRejected
	}
	resultJSON, err := json.Marshal(turnResult)
	if err != nil {
		return fmt.Errorf("encode TurnResult: %w", err)
	}
	if !run.Status.Active() {
		if run.ResultJSON == string(resultJSON) {
			return commitWorker(ctx, tx, guard, domain.OpFinish, runID)
		}
		return domain.ErrConflict("RunAttempt already finished with a different result")
	}
	if run.Version != expectedRunVersion {
		return domain.ErrStaleVersion
	}
	if !guard.CheckedAt.Before(run.LeaseUntil) {
		return domain.ErrLeaseExpired
	}
	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE task_id=?`, run.TaskID))
	if err != nil {
		return err
	}
	if turnResult.Termination != nil {
		switch turnResult.Termination.Kind {
		case openruntime.TerminationLeaseExpired:
			// Only the recovery transaction can attest to an expired lease.
			return domain.ErrInvalidTransition
		case openruntime.TerminationControlCancel:
			var accepted bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mailbox_items WHERE
				task_id=? AND kind='cancel' AND lane='control' AND state='accepted' AND target_run_id=?
				AND expected_run_version=? AND worker_instance_id=? AND fencing_token=?)`,
				task.ID, run.ID, run.Version, guard.WorkerInstanceID, guard.FencingToken).Scan(&accepted); err != nil {
				return err
			}
			if !accepted || task.Status != domain.TaskStatusCancelRequested || task.CancelRequestedBy == nil || *task.CancelRequestedBy == "" {
				return domain.ErrInvalidTransition
			}
		}
	}
	// Control-plane inputs may advance the Task version while the physical turn
	// is still running. Message/finish races are safe to reconcile against the
	// latest non-terminal Task; cancellation is handled as a durable intent.
	cancelVersionDelta := task.Status == domain.TaskStatusCancelRequested && task.Version >= expectedTaskVersion+1
	messageVersionDelta := task.Version != expectedTaskVersion && !cancelVersionDelta &&
		(task.Status == domain.TaskStatusRunning || task.Status == domain.TaskStatusWaitingApproval || task.Status == domain.TaskStatusWaitingInput) && task.Version > expectedTaskVersion
	if task.Version != expectedTaskVersion && !cancelVersionDelta && !messageVersionDelta {
		return domain.ErrStaleVersion
	}
	hasPendingMessage := false
	hasPendingQueuedMessage := false
	if run.AdapterID == openruntime.AGYACP && turnResult.Status == openruntime.TurnResultSucceeded &&
		(run.Status != domain.RunAttemptRunning || binding == nil || binding.ProviderSessionID != turnResult.ProviderSessionID) {
		return domain.ErrConflict("AGY ACP completion requires a bound, running session")
	}
	if messageVersionDelta {
		var pending, queued int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM mailbox_items
			WHERE task_id=? AND kind='message' AND state IN ('pending', 'claimed')
		), EXISTS(
			SELECT 1 FROM mailbox_items
			WHERE task_id=? AND kind='message' AND lane='work' AND state IN ('pending', 'claimed')
		)`, task.ID, task.ID).Scan(&pending, &queued); err != nil {
			return fmt.Errorf("check pending Message at finish: %w", err)
		}
		hasPendingMessage = pending == 1
		hasPendingQueuedMessage = queued == 1
	}
	runStatus, taskStatus := terminalStatuses(turnResult.Status)
	var basis domain.TaskCompletionBasis
	var reason string
	if turnResult.Status == openruntime.TurnResultSucceeded {
		taskStatus, basis, reason = domain.AssessTaskSuccess(task.Intent, domain.TaskCompletionEvidence{
			FinalReply: turnResult.FinalReply, HasResult: strings.TrimSpace(turnResult.Result) != "",
			Truncated: turnResult.ResultTruncated, HasError: turnResult.Error != "" || turnResult.ErrorTruncated,
			SideEffectsKnown: turnResult.SideEffectsKnown,
		})
	}
	// A cancellation intent must not hide an uncertain physical outcome. Other
	// determinate finish/cancel ordering semantics remain unchanged.
	completedUnverifiedMutation := task.Status != domain.TaskStatusCancelRequested &&
		taskStatus == domain.TaskStatusUncertain && reason == "business_effect_unverified" &&
		turnResult.Status == openruntime.TurnResultSucceeded && turnResult.FinalReply &&
		strings.TrimSpace(turnResult.Result) != "" && !turnResult.ResultTruncated &&
		turnResult.Error == "" && !turnResult.ErrorTruncated
	if task.Status == domain.TaskStatusCancelRequested && taskStatus != domain.TaskStatusUncertain {
		taskStatus = domain.TaskStatusCanceled
	} else if (hasPendingMessage && (taskStatus == domain.TaskStatusSucceeded || taskStatus == domain.TaskStatusFailed)) ||
		(hasPendingQueuedMessage && completedUnverifiedMutation) {
		// A message committed before finish is a durable follow-up. Keep the
		// Task open so the next turn consumes that new input. A complete reply
		// with unverified mutation effects retains its reason and original Run
		// evidence; this is not success or an automatic retry of the old work.
		taskStatus = domain.TaskStatusWaitingInput
	}
	var isHandoff int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_sessions WHERE pending_task_id=?`, task.ID).Scan(&isHandoff); err != nil {
		return err
	}
	if isHandoff != 0 && taskStatus == domain.TaskStatusWaitingInput {
		taskStatus = domain.TaskStatusFailed
		reason = "session handoff did not return a complete query result"
	}
	finishedAt := guard.CheckedAt
	run.Version++
	run.Status = runStatus
	run.FinishedAt = &finishedAt
	run.ResultJSON = string(resultJSON)
	run.UpdatedAt = guard.CheckedAt
	task.Version++
	task.Status = taskStatus
	task.CompletionBasis = ""
	if taskStatus == domain.TaskStatusSucceeded {
		task.CompletionBasis = basis
	}
	task.UpdatedAt = formatTime(guard.CheckedAt)
	if turnResult.Result != "" {
		task.Result = &turnResult.Result
	}
	task.Error = nil
	if reason != "" {
		task.Error = &reason
	} else if turnResult.Error != "" {
		task.Error = &turnResult.Error
	}
	if binding != nil {
		var resolved domain.ResolvedExecutionSpec
		if err := json.Unmarshal([]byte(run.ResolvedExecutionJSON), &resolved); err != nil {
			return fmt.Errorf("decode RunAttempt resolved execution for SessionBinding: %w", err)
		}
		binding.CreatedAt = normalizeTime(binding.CreatedAt, guard.CheckedAt)
		binding.UpdatedAt = normalizeTime(binding.UpdatedAt, guard.CheckedAt)
		if expectedBindingVersion == 0 {
			binding.Version = 1
		} else {
			binding.Version = expectedBindingVersion + 1
		}
		if err := binding.Validate(); err != nil {
			return err
		}
		if binding.ContextID != resolved.Spec.Session.ContextID || binding.AgentID != run.AgentID || binding.BackendID != run.BackendID {
			return domain.ErrConflict("SessionBinding does not match RunAttempt")
		}
		if run.AdapterID == "codex-app-server" || run.AdapterID == openruntime.AGYACP {
			var provider, state string
			err := tx.QueryRowContext(ctx, `SELECT provider_session_id, state FROM session_bindings WHERE context_id=? AND agent_id=? AND backend_id=?`, binding.ContextID, binding.AgentID, binding.BackendID).Scan(&provider, &state)
			if run.AdapterID == openruntime.AGYACP && (errors.Is(err, sql.ErrNoRows) || err == nil && state != string(domain.SessionBindingActive)) {
				return domain.ErrConflict("AGY ACP requires an active binding before completion")
			}
			if err == nil && provider != binding.ProviderSessionID {
				return domain.ErrConflict("SessionBinding cannot change provider session")
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if err := validateJournalForAggregate(bindingEvent, "session_binding", binding.ID, guard.CheckedAt); err != nil {
			return err
		}
		if expectedBindingVersion == 0 {
			result, err := tx.ExecContext(ctx, `INSERT INTO session_bindings
				(session_binding_id, context_id, agent_id, backend_id, provider_session_id, state, version, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(context_id, agent_id, backend_id) DO NOTHING`, binding.ID, binding.ContextID,
				binding.AgentID, binding.BackendID, binding.ProviderSessionID, binding.State, binding.Version,
				formatTime(binding.CreatedAt), formatTime(binding.UpdatedAt))
			if err != nil {
				return fmt.Errorf("create SessionBinding while finishing RunAttempt: %w", err)
			}
			affected, err := result.RowsAffected()
			if err != nil || affected != 1 {
				return domain.ErrStaleVersion
			}
		} else {
			result, err := tx.ExecContext(ctx, `UPDATE session_bindings
				SET provider_session_id=?, state=?, version=?, updated_at=?
				WHERE session_binding_id=? AND context_id=? AND agent_id=? AND backend_id=? AND version=?`,
				binding.ProviderSessionID, binding.State, binding.Version, formatTime(binding.UpdatedAt), binding.ID,
				binding.ContextID, binding.AgentID, binding.BackendID, expectedBindingVersion)
			if err != nil {
				return fmt.Errorf("update SessionBinding while finishing RunAttempt: %w", err)
			}
			affected, err := result.RowsAffected()
			if err != nil || affected != 1 {
				return domain.ErrStaleVersion
			}
		}
		if err := insertJournal(ctx, tx, bindingEvent); err != nil {
			return err
		}
	}
	if err := validateJournalForAggregate(taskEvent, "task", task.ID, guard.CheckedAt); err != nil {
		return err
	}
	var taskPayload map[string]json.RawMessage
	if err := json.Unmarshal(taskEvent.Payload, &taskPayload); err != nil {
		return fmt.Errorf("decode Task settlement journal payload: %w", err)
	}
	if taskPayload == nil {
		taskPayload = make(map[string]json.RawMessage)
	}
	taskPayload["intent"], _ = json.Marshal(task.Intent)
	taskPayload["completion_basis"], _ = json.Marshal(task.CompletionBasis)
	taskEvent.Payload, err = json.Marshal(taskPayload)
	if err != nil {
		return fmt.Errorf("encode Task settlement journal payload: %w", err)
	}
	if err := validateJournalForAggregate(runEvent, "run_attempt", run.ID, guard.CheckedAt); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE run_attempts SET version=?, status=?, finished_at=?,
		result_json=?, updated_at=? WHERE run_id=? AND version=? AND worker_instance_id=? AND fencing_token=?`,
		run.Version, run.Status, formatTime(finishedAt), run.ResultJSON, formatTime(run.UpdatedAt),
		run.ID, expectedRunVersion, guard.WorkerInstanceID, guard.FencingToken)
	if err != nil {
		return fmt.Errorf("finish RunAttempt: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil || affected != 1 {
		return domain.ErrStaleVersion
	}
	currentTaskVersion := expectedTaskVersion
	if cancelVersionDelta || messageVersionDelta {
		currentTaskVersion = task.Version - 1
	}
	result, err = tx.ExecContext(ctx, `UPDATE tasks SET version=?, status=?, result=?, error=?, completion_basis=?, updated_at=?
		WHERE task_id=? AND version=?`, task.Version, task.Status, nullableString(task.Result), nullableString(task.Error),
		task.CompletionBasis, task.UpdatedAt, task.ID, currentTaskVersion)
	if err != nil {
		return fmt.Errorf("settle Task from RunAttempt: %w", err)
	}
	affected, err = result.RowsAffected()
	if err != nil || affected != 1 {
		return domain.ErrStaleVersion
	}
	if err := settleSessionHandoffTx(ctx, tx, task, guard.CheckedAt); err != nil {
		return err
	}
	if err := r.completeManagedCollaborationTx(ctx, tx, task, run); err != nil {
		return err
	}
	for _, event := range []*domain.JournalEvent{runEvent, taskEvent} {
		if err := insertJournal(ctx, tx, event); err != nil {
			return err
		}
	}
	if err := r.inject(FaultBeforeCommit); err != nil {
		return err
	}
	return commitWorker(ctx, tx, guard, domain.OpFinish, runID)
}

func terminalStatuses(status openruntime.TurnResultStatus) (domain.RunAttemptStatus, domain.TaskStatus) {
	switch status {
	case openruntime.TurnResultSucceeded:
		return domain.RunAttemptSucceeded, domain.TaskStatusSucceeded
	case openruntime.TurnResultFailed:
		return domain.RunAttemptFailed, domain.TaskStatusFailed
	case openruntime.TurnResultCanceled:
		return domain.RunAttemptCanceled, domain.TaskStatusCanceled
	case openruntime.TurnResultWaitingInput:
		return domain.RunAttemptSucceeded, domain.TaskStatusWaitingInput
	default:
		return domain.RunAttemptUncertain, domain.TaskStatusUncertain
	}
}

type nativeApprovalPayload struct {
	ApprovalRequestID string    `json:"approval_request_id"`
	ScopeDigest       string    `json:"scope_digest"`
	ExpiresAt         time.Time `json:"expires_at"`
}

func decodeNativeApprovalPayload(raw json.RawMessage, now time.Time) (nativeApprovalPayload, error) {
	var payload nativeApprovalPayload
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return nativeApprovalPayload{}, domain.ErrInvalidInput("approval.requested payload must be strict JSON")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nativeApprovalPayload{}, domain.ErrInvalidInput("approval.requested payload must contain one JSON object")
	}
	if err := domain.ValidateOpaqueID("approval_request_id", payload.ApprovalRequestID); err != nil {
		return nativeApprovalPayload{}, err
	}
	if payload.ApprovalRequestID != strings.TrimSpace(payload.ApprovalRequestID) {
		return nativeApprovalPayload{}, domain.ErrInvalidInput("approval_request_id cannot contain surrounding whitespace")
	}
	if err := domain.ValidateOpaqueID("scope_digest", payload.ScopeDigest); err != nil {
		return nativeApprovalPayload{}, err
	}
	if payload.ScopeDigest != strings.TrimSpace(payload.ScopeDigest) {
		return nativeApprovalPayload{}, domain.ErrInvalidInput("scope_digest cannot contain surrounding whitespace")
	}
	if payload.ExpiresAt.IsZero() || !payload.ExpiresAt.After(now) {
		return nativeApprovalPayload{}, domain.ErrInvalidInput("approval expires_at must be in the future")
	}
	return payload, nil
}
