package controlplane

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"openagentx/internal/api"
	"openagentx/internal/auth/localpeer"
	"openagentx/internal/diagnostics"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/safeoutput"
)

type WorkerState interface {
	ResolveWorkerOperation(context.Context, domain.WorkerWriteGuard, domain.WorkerOperation, bool) (*api.ResolveOperationResponse, error)
	ReconcileExpired(context.Context) error
	RegisterWorker(context.Context, domain.WorkerRegistration, []openruntime.BackendRegistration, *domain.JournalEvent) (*domain.WorkerInstance, []domain.NetworkBinding, error)
	GetWorkerCredential(context.Context, string) (*domain.WorkerCredential, error)
	HeartbeatWorker(context.Context, domain.WorkerWriteGuard, domain.WorkerStatus, map[string]openruntime.BackendHealth, time.Time, time.Time, []domain.NetworkBindingApplication, *domain.JournalEvent) (*domain.WorkerInstance, error)
	TryClaimMailbox(context.Context, domain.WorkerWriteGuard, int, time.Time, *domain.JournalEvent) (*domain.MailboxItem, error)
	AcceptMailboxItem(context.Context, domain.WorkerWriteGuard, string, domain.MailboxState, domain.MailboxState, *domain.JournalEvent) error
	ResolveMailboxPayload(context.Context, domain.WorkerWriteGuard, string) (*domain.MailboxPayload, error)
	GetMailboxItem(context.Context, string) (*domain.MailboxItem, error)
	GetTask(context.Context, string) (*domain.Task, error)
	GetRunAttempt(context.Context, string) (*domain.RunAttempt, error)
	GetSessionBinding(context.Context, string, string, string) (*domain.SessionBinding, error)
	ListMessages(context.Context, string) ([]domain.Message, error)
	ListWorkerBackends(context.Context, string) ([]openruntime.BackendRegistration, error)
	ListWorkerNetworkBindings(context.Context, domain.WorkerWriteGuard) ([]domain.NetworkBinding, error)
	BeginClaimedRunAttempt(context.Context, domain.WorkerWriteGuard, string, int64, *domain.RunAttempt, *domain.SessionBinding, string, *domain.JournalEvent, *domain.JournalEvent, *domain.JournalEvent, *domain.JournalEvent) (*domain.Task, *domain.MailboxItem, error)
	AppendRunEvents(context.Context, domain.WorkerWriteGuard, string, int64, []*domain.JournalEvent) error
	FinishRun(context.Context, domain.WorkerWriteGuard, string, int64, int64, openruntime.TurnResult, *domain.SessionBinding, int64, *domain.JournalEvent, *domain.JournalEvent, *domain.JournalEvent) error
	ClaimWorkerCommand(context.Context, domain.WorkerWriteGuard, time.Time, *domain.JournalEvent) (*domain.WorkerCommand, error)
	AcknowledgeWorkerCommand(context.Context, domain.WorkerWriteGuard, string, domain.WorkerCommandState, string, *domain.JournalEvent) error
	ReleaseWorkerLease(context.Context, domain.WorkerWriteGuard, *domain.JournalEvent) (*domain.WorkerInstance, error)
	AcknowledgeReleasedWorkerCommand(context.Context, domain.WorkerWriteGuard, string, domain.WorkerCommandState, string, *domain.JournalEvent) error
}

type TurnPlan struct {
	Execution            domain.ResolvedExecutionSpec
	SessionBinding       *domain.SessionBinding
	PreflightScopeDigest string
}

type TurnPlanner interface {
	Plan(context.Context, domain.Task, []domain.Message, []openruntime.BackendRegistration) (TurnPlan, error)
}

type WorkerServiceOptions struct {
	Now             func() time.Time
	NewID           func(prefix string) string
	NewSessionToken func() (string, error)
	WorkerLease     time.Duration
	TokenLifetime   time.Duration
	MailboxLease    time.Duration
	RunLease        time.Duration
	Planner         TurnPlanner
	NetworkWorkflow *NetworkWorkflowService
	// StopClaims ends idle long polls with a definitive empty receipt during
	// daemon shutdown. It never cancels a storage operation already in progress.
	StopClaims <-chan struct{}
}

type WorkerService struct {
	state           WorkerState
	broker          WakeupBroker
	now             func() time.Time
	newID           func(string) string
	newSessionToken func() (string, error)
	workerLease     time.Duration
	tokenLifetime   time.Duration
	mailboxLease    time.Duration
	runLease        time.Duration
	planner         TurnPlanner
	networkWorkflow *NetworkWorkflowService
	stopClaims      <-chan struct{}
}

// Reconcile runs the shared startup and periodic lease-expiry recovery.
// Startup callers fail closed; periodic callers retry errors at their next
// interval without changing the conservative unknown-outcome policy.
func (s *WorkerService) Reconcile(ctx context.Context) error {
	return s.state.ReconcileExpired(ctx)
}

func NewWorkerService(state WorkerState, broker WakeupBroker, options WorkerServiceOptions) (*WorkerService, error) {
	if state == nil {
		return nil, fmt.Errorf("WorkerState is required")
	}
	if broker == nil {
		broker = NewMemoryWakeupBroker()
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.NewID == nil {
		options.NewID = func(prefix string) string { return prefix + "-" + uuid.NewString() }
	}
	if options.NewSessionToken == nil {
		options.NewSessionToken = secureWorkerToken
	}
	if options.WorkerLease <= 0 {
		options.WorkerLease = 30 * time.Second
	}
	if options.TokenLifetime <= 0 {
		options.TokenLifetime = 15 * time.Minute
	}
	if options.MailboxLease <= 0 {
		options.MailboxLease = 30 * time.Second
	}
	if options.RunLease <= 0 {
		options.RunLease = 5 * time.Minute
	}
	if options.Planner == nil {
		options.Planner = M1TurnPlanner{Bindings: state}
	}
	return &WorkerService{
		state: state, broker: broker, now: options.Now, newID: options.NewID,
		newSessionToken: options.NewSessionToken, workerLease: options.WorkerLease,
		tokenLifetime: options.TokenLifetime, mailboxLease: options.MailboxLease,
		runLease: options.RunLease, planner: options.Planner, networkWorkflow: options.NetworkWorkflow,
		stopClaims: options.StopClaims,
	}, nil
}

func (s *WorkerService) PullNetworkWork(ctx context.Context, principalID, token string, request api.NetworkWorkPullRequest) (*api.NetworkWorkEnvelope, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return nil, err
	}
	if s.networkWorkflow == nil {
		return nil, nil
	}
	return s.networkWorkflow.PullWork(ctx, guard)
}

func (s *WorkerService) AcknowledgeNetworkWork(ctx context.Context, principalID, token, workID string, request api.NetworkWorkAckRequest) error {
	if err := request.Validate(); err != nil {
		return err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return err
	}
	if s.networkWorkflow == nil {
		return domain.ErrUnsupportedCapability
	}
	return s.networkWorkflow.AcknowledgeWork(ctx, guard, workID, request)
}

func secureWorkerToken() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate Worker Session Token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func workerTokenDigest(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func (s *WorkerService) Register(ctx context.Context, principalID string, request api.RegisterRequest) (*api.WorkerSession, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	if err := domain.ValidateOpaqueID("authenticated principal", principalID); err != nil {
		return nil, err
	}
	token, err := s.newSessionToken()
	if err != nil {
		return nil, err
	}
	if len(token) < 32 {
		return nil, fmt.Errorf("Worker Session Token generator returned insufficient entropy")
	}
	now := s.now().UTC()
	registration := domain.WorkerRegistration{
		WorkerInstanceID: request.WorkerInstanceID, AgentID: request.AgentID,
		Transport: request.Transport, PrincipalID: principalID, Capabilities: request.Capabilities,
		SessionTokenDigest: workerTokenDigest(token), TokenExpiresAt: now.Add(s.tokenLifetime),
		LeaseUntil: now.Add(s.workerLease),
	}
	local := request.Transport == domain.WorkerTransportUnix && localpeer.Authenticated(ctx)
	event := s.event("worker", "worker.registered", principalID, "", request.WorkerInstanceID, map[string]any{
		"agent_id": request.AgentID, "transport": request.Transport, "verified_local": local,
	})
	worker, bindings, err := s.state.RegisterWorker(ctx, registration, request.Backends, event)
	if err != nil {
		return nil, err
	}
	session := &api.WorkerSession{Worker: *worker, SessionToken: token, TokenExpiresAt: registration.TokenExpiresAt}
	if reader, ok := s.state.(agentSessionReader); ok {
		for _, backend := range request.Backends {
			if !backend.Descriptor.SessionHandoff {
				continue
			}
			published, err := reader.ReadAgentSession(ctx, worker.AgentID, backend.BackendID)
			if err != nil {
				return nil, err
			}
			if published != nil && published.Version > 0 {
				session.PublishedSessions = append(session.PublishedSessions, *published)
			}
		}
	}
	// New and unbound backends also need a successful network application
	// before the Worker opens its local mailbox.
	for _, backend := range request.Backends {
		session.ManagedNetworkBackends = append(session.ManagedNetworkBackends, backend.BackendID)
	}
	for i := range bindings {
		if registeredBackendSupportsNetwork(request.Backends, bindings[i].BackendID, bindings[i].Mode) &&
			networkBindingNeedsApply(bindings[i], session.Worker.ID, session.Worker.Generation) {
			session.NetworkBindings = append(session.NetworkBindings, bindings[i])
		}
	}
	return session, nil
}

func (s *WorkerService) Heartbeat(ctx context.Context, principalID string, token string, request api.HeartbeatRequest) error {
	guard, err := s.heartbeatGuard(ctx, principalID, token, request)
	if err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return err
	}
	guard.RuntimeAdmission = request.RuntimeAdmission
	event := s.event("heartbeat", "worker.heartbeat", principalID, "", request.WorkerInstanceID, map[string]any{
		"status": request.Status, "backend_health": request.BackendHealth, "runtime_admission": request.RuntimeAdmission, "heartbeat_format": 2,
	})
	applications := make([]domain.NetworkBindingApplication, 0, len(request.NetworkBindings))
	for backendID, ack := range request.NetworkBindings {
		diagnostic := ""
		if ack.State == "failed" {
			diagnostic = domain.NetworkApplyFailedDiagnostic
			if ack.Policy != nil && domain.ValidNetworkRecheckDiagnostic(ack.Diagnostic) {
				diagnostic = ack.Diagnostic
			}
		}
		application := domain.NetworkBindingApplication{RecoveryStage: ack.RecoveryStage,
			BackendID: backendID, ProfileID: ack.ProfileID, ProfileVersion: ack.ProfileVersion,
			BindingRevision: ack.BindingRevision, State: ack.State, Diagnostic: diagnostic,
			Policy: ack.Policy, SourceWorkerID: ack.SourceWorkerID, SourceGeneration: ack.SourceGeneration,
		}
		application.Event = s.event("network-binding", "network_binding."+ack.State, principalID, "", guard.AgentID+":"+backendID, map[string]any{
			"agent_id": guard.AgentID, "backend_id": backendID, "profile_id": ack.ProfileID,
			"profile_version": ack.ProfileVersion, "binding_revision": ack.BindingRevision,
			"worker_instance_id": guard.WorkerInstanceID, "worker_generation": guard.Generation,
			"state": ack.State, "diagnostic": diagnostic,
			"source_worker_id": ack.SourceWorkerID, "source_generation": ack.SourceGeneration, "recovery_stage": ack.RecoveryStage,
		})
		if ack.Policy != nil {
			application.Event.EventType = "network_binding." + string(ack.Policy.Mode) + "_revalidated." + ack.State
		}
		applications = append(applications, application)
	}
	_, err = s.state.HeartbeatWorker(ctx, guard, request.Status, request.BackendHealth,
		guard.CheckedAt.Add(s.workerLease), guard.CheckedAt.Add(s.tokenLifetime), applications, event)
	return err
}

func (s *WorkerService) heartbeatGuard(ctx context.Context, principalID, token string, request api.HeartbeatRequest) (domain.WorkerWriteGuard, error) {
	if strings.TrimSpace(token) == "" {
		return domain.WorkerWriteGuard{}, domain.ErrUnauthorized
	}
	credential, err := s.state.GetWorkerCredential(ctx, request.WorkerInstanceID)
	if err != nil {
		return domain.WorkerWriteGuard{}, domain.ErrUnauthorized
	}
	tokenDigest := workerTokenDigest(token)
	if credential.Worker.AuthenticatedPrincipal != principalID ||
		subtle.ConstantTimeCompare([]byte(credential.SessionTokenDigest), []byte(tokenDigest)) != 1 {
		return domain.WorkerWriteGuard{}, domain.ErrUnauthorized
	}
	guard := domain.WorkerWriteGuard{
		WorkerInstanceID: request.WorkerInstanceID, AgentID: credential.Worker.AgentID,
		PrincipalID: principalID, SessionTokenDigest: tokenDigest, Generation: request.Generation,
		FencingToken: request.FencingToken, CheckedAt: s.now().UTC(),
	}
	if err := credential.Authorize(guard); err != nil {
		return domain.WorkerWriteGuard{}, err
	}
	guard.Operation = api.WorkerOperationFrom(ctx)
	guard.VerifiedLocal = credential.Worker.Transport == domain.WorkerTransportUnix && localpeer.Authenticated(ctx)
	diagnostics.Worker(ctx, guard.WorkerInstanceID, credential.Worker.LeaseUntil.Sub(guard.CheckedAt))
	return guard, nil
}

func (s *WorkerService) PullNetworkBindings(ctx context.Context, principalID, token string, request api.NetworkBindingPullRequest) ([]domain.NetworkBinding, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return nil, err
	}
	bindings, err := s.state.ListWorkerNetworkBindings(ctx, guard)
	if err != nil {
		return nil, err
	}
	result := make([]domain.NetworkBinding, 0, len(bindings))
	for _, binding := range bindings {
		if networkBindingNeedsApply(binding, guard.WorkerInstanceID, guard.Generation) {
			result = append(result, binding)
		}
	}
	return result, nil
}

func registeredBackendSupportsNetwork(backends []openruntime.BackendRegistration, backendID string, wanted domain.NetworkMode) bool {
	for _, backend := range backends {
		if backend.BackendID != backendID {
			continue
		}
		for _, mode := range backend.Descriptor.NetworkModes {
			if mode == string(wanted) {
				return true
			}
		}
	}
	return false
}

func networkBindingNeedsApply(binding domain.NetworkBinding, workerID string, generation int64) bool {
	if binding.Mode == domain.NetworkInherit || binding.Mode == domain.NetworkDirect {
		return binding.RecoveryStage == domain.InheritApply && binding.InheritPolicy != nil && binding.DesiredStatus == "applied" &&
			binding.AppliedWorkerID != workerID && binding.AppliedGeneration < generation
	}
	// Published profiles must use generation-bound work with transient secrets.
	// Never replay an applied profile across generations via heartbeat.
	return binding.Mode == domain.NetworkNamedProfile && binding.ManifestDigest == "" &&
		(binding.DesiredStatus == "pending" || binding.DesiredStatus == "failed")
}

func (s *WorkerService) Release(ctx context.Context, principalID string, token string, request api.WorkerReleaseRequest) error {
	if err := request.Validate(); err != nil {
		return err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return err
	}
	_, err = s.state.ReleaseWorkerLease(ctx, guard, s.event("worker", "worker.released", principalID, "", request.WorkerInstanceID, nil))
	return err
}

func (s *WorkerService) ClaimMailbox(ctx context.Context, principalID string, token string, request api.ClaimRequest) (*domain.MailboxItem, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, request.AgentID, request.Generation, request.FencingToken)
	if err != nil {
		return nil, err
	}
	wait := time.Duration(request.WaitSeconds) * time.Second
	deadline := time.Now().Add(wait)
	claim := func(payload map[string]any) (*domain.MailboxItem, error) {
		if s.claimsStopped() {
			return nil, nil
		}
		guard.CheckedAt = s.now().UTC()
		return s.state.TryClaimMailbox(ctx, guard, request.WorkCapacity,
			guard.CheckedAt.Add(s.mailboxLease), s.event("mailbox", "mailbox.claimed", principalID, "", "", payload))
	}
	for {
		item, err := claim(map[string]any{"worker_instance_id": guard.WorkerInstanceID})
		if err != nil || item != nil || wait == 0 {
			return item, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, nil
		}
		wakeup, unsubscribe := s.broker.Subscribe(AgentMailboxTopic(guard.AgentID))
		// Recheck after subscribing so a commit between the previous query and
		// subscription cannot be lost.
		item, err = claim(nil)
		if err != nil || item != nil {
			unsubscribe()
			return item, err
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			unsubscribe()
			return nil, nil
		}
		waitStart := time.Now()
		timer := time.NewTimer(remaining)
		select {
		case <-s.stopClaims:
			diagnostics.PollWait(ctx, time.Since(waitStart))
			stopAndDrainTimer(timer)
			unsubscribe()
			return nil, nil
		case <-ctx.Done():
			diagnostics.PollWait(ctx, time.Since(waitStart))
			stopAndDrainTimer(timer)
			unsubscribe()
			return nil, ctx.Err()
		case <-wakeup:
			diagnostics.PollWait(ctx, time.Since(waitStart))
			stopAndDrainTimer(timer)
			unsubscribe()
			continue
		case <-timer.C:
			diagnostics.PollWait(ctx, time.Since(waitStart))
			unsubscribe()
			return claim(nil)
		}
	}
}

func (s *WorkerService) claimsStopped() bool {
	select {
	case <-s.stopClaims:
		return true
	default:
		return false
	}
}

func stopAndDrainTimer(timer *time.Timer) {
	if timer.Stop() {
		return
	}
	select {
	case <-timer.C:
	default:
	}
}

func (s *WorkerService) AcceptMailbox(ctx context.Context, principalID string, token string, itemID string, request api.AcceptRequest) error {
	if err := request.Validate(); err != nil {
		return err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return err
	}
	event := s.event("mailbox", "mailbox."+string(request.Outcome), principalID, "", itemID,
		map[string]any{"result": request.Result})
	return s.state.AcceptMailboxItem(ctx, guard, itemID, request.ExpectedItemState, request.Outcome, event)
}

func (s *WorkerService) ResolveMailboxPayload(ctx context.Context, principalID string, token string, itemID string, request api.MailboxPayloadRequest) (*api.MailboxPayloadResponse, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return nil, err
	}
	payload, err := s.state.ResolveMailboxPayload(ctx, guard, itemID)
	if err != nil {
		return nil, err
	}
	return &api.MailboxPayloadResponse{
		Message: payload.Message, ApprovalDecision: payload.ApprovalDecision,
	}, nil
}

func (s *WorkerService) BeginAttempt(ctx context.Context, principalID string, token string, itemID string, request api.BeginAttemptRequest) (*api.BeginAttemptResponse, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, request.AgentID, request.Generation, request.FencingToken)
	if err != nil {
		return nil, err
	}
	item, err := s.state.GetMailboxItem(ctx, itemID)
	if err != nil {
		return nil, err
	}
	if item.TaskID == "" {
		return nil, domain.ErrInvalidInput("work item has no Task")
	}
	task, err := s.state.GetTask(ctx, item.TaskID)
	if err != nil {
		return nil, err
	}
	messages, err := s.state.ListMessages(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	backends, err := s.state.ListWorkerBackends(ctx, guard.WorkerInstanceID)
	if err != nil {
		return nil, err
	}
	plan, err := s.planner.Plan(ctx, *task, messages, backends)
	if err != nil {
		return nil, err
	}
	if plan.PreflightScopeDigest != "" {
		if err := domain.ValidateOpaqueID("preflight_scope_digest", plan.PreflightScopeDigest); err != nil {
			return nil, err
		}
		preflightCapable := false
		for _, backend := range backends {
			if backend.BackendID == plan.Execution.Spec.BackendID &&
				backend.Descriptor.AdapterID == plan.Execution.Spec.AdapterID &&
				backend.Descriptor.Approval == openruntime.ApprovalPreflight {
				preflightCapable = true
				break
			}
		}
		if !preflightCapable {
			return nil, domain.ErrUnsupportedCapability
		}
	}
	if openruntime.IsAGY(plan.Execution.Spec.AdapterID) || plan.Execution.Spec.AdapterID == "codex-app-server" {
		reader, ok := s.state.(interface {
			GetAgent(context.Context, string) (*domain.AgentIdentity, *domain.AgentProfileRecord, error)
		})
		if !ok {
			return nil, domain.ErrInvalidInput("Runtime execution requires the registered Agent profile")
		}
		_, profile, err := reader.GetAgent(ctx, guard.AgentID)
		if err != nil {
			return nil, fmt.Errorf("load Runtime Agent profile: %w", err)
		}
		input, err := freezeAGYAgentInput(profile)
		if err != nil {
			return nil, err
		}
		plan.Execution.AgentInput = input
		if plan.Execution.Spec.Timeout > 0 {
			plan.Execution.DeadlineAt = guard.CheckedAt.Add(plan.Execution.Spec.Timeout)
		}
		if plan.Execution.Sources == nil {
			plan.Execution.Sources = map[string]string{}
		}
		plan.Execution.Sources["agent_input"] = "agent_profile"
		plan.Execution.Sources["workspace_root"] = "agent_profile"
	}
	requestedJSON, err := json.Marshal(plan.Execution.Spec)
	if err != nil {
		return nil, err
	}
	resolvedJSON, err := json.Marshal(plan.Execution)
	if err != nil {
		return nil, err
	}
	run := &domain.RunAttempt{
		ID: s.newID("run"), TaskID: task.ID, AgentID: guard.AgentID, Version: 1,
		Status: domain.RunAttemptStarting, WorkerInstanceID: guard.WorkerInstanceID,
		FencingToken: guard.FencingToken, LeaseUntil: guard.CheckedAt.Add(s.runLease),
		ExecutionSpecVersion: plan.Execution.Version, RequestedExecutionJSON: string(requestedJSON),
		ResolvedExecutionJSON: string(resolvedJSON), AdapterID: plan.Execution.Spec.AdapterID,
		BackendID: plan.Execution.Spec.BackendID, Model: plan.Execution.Spec.Model,
		ReasoningMode: plan.Execution.Spec.Reasoning.Mode, ReasoningValue: plan.Execution.Spec.Reasoning.Value,
		StartedAt: guard.CheckedAt,
	}
	taskEvent := s.event("task", "task.running", principalID, task.OrganizationID, task.ID, map[string]any{"run_id": run.ID})
	inputs, err := api.BeginInputDigest(messages, plan.SessionBinding)
	if err != nil {
		return nil, err
	}
	runEvent := s.event("run", "run_attempt.started", principalID, task.OrganizationID, run.ID, api.BeginEvidence{TaskID: task.ID, MailboxID: itemID, TaskVersion: task.Version + 1, InputDigest: inputs})
	mailboxEvent := s.event("mailbox", "mailbox.accepted", principalID, task.OrganizationID, itemID, map[string]any{"run_id": run.ID})
	var preflightEvent *domain.JournalEvent
	if plan.PreflightScopeDigest != "" {
		preflightEvent = s.event("approval", "approval.consumed", principalID, task.OrganizationID, "", map[string]any{
			"task_id": task.ID, "scope_digest": plan.PreflightScopeDigest, "run_id": run.ID,
		})
	}
	updatedTask, acceptedItem, err := s.state.BeginClaimedRunAttempt(ctx, guard, itemID,
		task.Version, run, plan.SessionBinding, plan.PreflightScopeDigest, preflightEvent, taskEvent, runEvent, mailboxEvent)
	if err != nil {
		return nil, err
	}
	s.broker.Publish(AgentProgressTopic(guard.AgentID))
	return &api.BeginAttemptResponse{
		MailboxItem: *acceptedItem,
		Turn: openruntime.TurnRequest{
			Task: *updatedTask, RunAttempt: *run, SessionBinding: plan.SessionBinding,
			Messages: messages, Execution: plan.Execution,
		},
	}, nil
}

func (s *WorkerService) AppendEvents(ctx context.Context, principalID string, token string, runID string, batch api.EventBatch) error {
	if err := batch.Validate(); err != nil {
		return err
	}
	guard, err := s.guard(ctx, principalID, token, batch.WorkerInstanceID, "", batch.Generation, batch.FencingToken)
	if err != nil {
		return err
	}
	events := make([]*domain.JournalEvent, 0, len(batch.Events))
	for _, runtimeEvent := range batch.Events {
		publicType, payload, err := publicRuntimeEvent(runtimeEvent, guard.CheckedAt)
		if err != nil {
			return err
		}
		events = append(events, s.event("runtime", "runtime."+publicType, principalID,
			"", runID, json.RawMessage(payload)))
	}
	if err := s.state.AppendRunEvents(ctx, guard, runID, batch.ExpectedRunVersion, events); err != nil {
		return err
	}
	for _, event := range events {
		if event.Sequence == 0 { // replay or capped output
			continue
		}
		switch event.EventType {
		case "runtime.execution.started", "runtime.turn.output", "runtime.turn.heartbeat", "runtime.agy.step_update", "runtime.approval.requested":
			s.broker.Publish(AgentProgressTopic(guard.AgentID))
			return nil
		}
	}
	return nil
}

type publicRuntimeEventEnvelope struct {
	RuntimeEventType string          `json:"runtime_event_type"`
	Payload          json.RawMessage `json:"payload,omitempty"`
	OccurredAt       time.Time       `json:"occurred_at"`
}

func publicRuntimeEvent(event openruntime.RuntimeEvent, now time.Time) (string, []byte, error) {
	publicType := "event"
	var publicPayload json.RawMessage
	if event.Type == openruntime.ExecutionStartedEvent {
		proof, err := openruntime.DecodeExecutionStarted(event.Payload)
		if err != nil {
			return "", nil, err
		}
		publicType = event.Type
		publicPayload, _ = json.Marshal(proof)
	} else if event.Type == "session.bound" {
		binding, err := decodeRuntimeSessionPayload(event.Payload)
		if err != nil {
			return "", nil, err
		}
		publicType = event.Type
		// This internal envelope reaches only AppendRunEvents. The repository
		// replaces it with a safe summary before inserting the Journal record.
		publicPayload, _ = json.Marshal(binding)
	} else if event.Type == "approval.requested" {
		approval, err := decodeNativeApprovalPayload(event.Payload, now)
		if err != nil {
			return "", nil, err
		}
		publicType = event.Type
		publicPayload, _ = json.Marshal(approval)
	} else {
		switch event.Type {
		case "agy.init", "agy.step_update", "agy.result", "agy.error", "agy.event",
			"turn.output", "turn.heartbeat":
			publicType = event.Type
			var err error
			publicPayload, err = safeoutput.ProjectRuntimePayload(event.Payload)
			if err != nil {
				return "", nil, err
			}
		}
	}
	payload, err := json.Marshal(publicRuntimeEventEnvelope{
		RuntimeEventType: publicType, Payload: publicPayload, OccurredAt: event.OccurredAt,
	})
	return publicType, payload, err
}

// Native approval and session binding payloads have control plane semantics.
// The task/run binding is deliberately not accepted from
// the runtime: it is derived from the authenticated active RunAttempt inside
// the repository transaction.
type nativeApprovalPayload struct {
	ApprovalRequestID string    `json:"approval_request_id"`
	ScopeDigest       string    `json:"scope_digest"`
	ExpiresAt         time.Time `json:"expires_at"`
}

type runtimeSessionPayload struct {
	ProviderSessionID string `json:"provider_session_id"`
	Source            string `json:"source,omitempty"`
}

func decodeRuntimeSessionPayload(raw json.RawMessage) (runtimeSessionPayload, error) {
	var payload runtimeSessionPayload
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return payload, domain.ErrInvalidInput("session.bound payload must be strict JSON")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return payload, domain.ErrInvalidInput("session.bound payload must contain one JSON object")
	}
	if err := domain.ValidateOpaqueID("provider_session_id", payload.ProviderSessionID); err != nil {
		return payload, err
	}
	if payload.ProviderSessionID != strings.TrimSpace(payload.ProviderSessionID) {
		return payload, domain.ErrInvalidInput("provider_session_id cannot contain surrounding whitespace")
	}
	if payload.Source != "" && payload.Source != "new" && payload.Source != "resume" && payload.Source != "joined" {
		return payload, domain.ErrInvalidInput("unsupported session.bound source")
	}
	return payload, nil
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

func (s *WorkerService) Finish(ctx context.Context, principalID string, token string, runID string, request api.FinishRunRequest) error {
	if err := request.Validate(); err != nil {
		return err
	}
	request.Result = safeoutput.SanitizeTurnResult(request.Result)
	if err := request.Result.Validate(); err != nil {
		return err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(struct {
		Termination                *openruntime.Termination     `json:"termination,omitempty"`
		RuntimeStatus              openruntime.TurnResultStatus `json:"runtime_status"`
		HasResult                  bool                         `json:"has_result"`
		HasError                   bool                         `json:"has_error"`
		RuntimeSideEffectsKnown    *bool                        `json:"runtime_side_effects_known,omitempty"`
		BusinessVerificationSource string                       `json:"business_verification_source"`
	}{
		Termination:   request.Result.Termination,
		RuntimeStatus: request.Result.Status, HasResult: request.Result.Result != "",
		HasError: request.Result.Error != "", RuntimeSideEffectsKnown: request.Result.RuntimeSideEffectsKnown,
		BusinessVerificationSource: "not_recorded",
	})
	if err != nil {
		return err
	}
	runEvent := s.event("run", "run_attempt.finished", principalID, "", runID, json.RawMessage(payload))
	taskEvent := s.event("task", "task.settled", principalID, "", "", json.RawMessage(payload))
	var binding *domain.SessionBinding
	var expectedBindingVersion int64
	var bindingEvent *domain.JournalEvent
	if request.Result.ProviderSessionID != "" {
		run, loadErr := s.state.GetRunAttempt(ctx, runID)
		if loadErr != nil {
			return loadErr
		}
		var resolved domain.ResolvedExecutionSpec
		if err := json.Unmarshal([]byte(run.ResolvedExecutionJSON), &resolved); err != nil {
			return fmt.Errorf("decode RunAttempt resolved execution for SessionBinding: %w", err)
		}
		contextID := resolved.Spec.Session.ContextID
		if err := domain.ValidateOpaqueID("session context_id", contextID); err != nil {
			return err
		}
		existing, lookupErr := s.state.GetSessionBinding(ctx, contextID, run.AgentID, run.BackendID)
		switch {
		case lookupErr == nil:
			binding = existing
			if (run.AdapterID == "codex-app-server" || run.AdapterID == openruntime.AGYACP) && existing.ProviderSessionID != request.Result.ProviderSessionID {
				return domain.ErrConflict("SessionBinding cannot change provider session")
			}
			expectedBindingVersion = existing.Version
			binding.ProviderSessionID = request.Result.ProviderSessionID
			binding.State = domain.SessionBindingActive
			binding.Version = existing.Version + 1
		case errors.Is(lookupErr, domain.ErrNotFound):
			if run.AdapterID == openruntime.AGYACP {
				return domain.ErrConflict("AGY ACP requires session.bound before completion")
			}
			binding = &domain.SessionBinding{
				ID: s.newID("binding"), ContextID: contextID, AgentID: run.AgentID,
				BackendID: run.BackendID, ProviderSessionID: request.Result.ProviderSessionID,
				State: domain.SessionBindingActive, Version: 1,
			}
		default:
			return lookupErr
		}
		bindingEvent = s.event("session-binding", "session_binding.saved", principalID, "", binding.ID,
			map[string]any{"context_id": contextID, "backend_id": run.BackendID, "run_id": runID})
	}
	// The repository binds the Task aggregate ID from the RunAttempt and rejects
	// mismatches; leave it empty here so the transaction supplies the authority.
	if err := s.state.FinishRun(ctx, guard, runID, request.ExpectedTaskVersion,
		request.ExpectedRunVersion, request.Result, binding, expectedBindingVersion, bindingEvent, taskEvent, runEvent); err != nil {
		return err
	}
	s.broker.Publish(AgentProgressTopic(guard.AgentID))
	// Completion and any collaboration follow-up are already durable. A missed
	// notification must not turn a committed completion into an apparent error;
	// the Worker's bounded mailbox wait will discover the same persisted Task.
	if wake, ok := s.state.(interface {
		ManagedCollaborationWakeTargets(context.Context, string) ([]string, error)
	}); ok {
		if agents, err := wake.ManagedCollaborationWakeTargets(ctx, runID); err == nil {
			for _, agent := range agents {
				s.broker.Publish(AgentMailboxTopic(agent))
				s.broker.Publish("external-inbox:" + agent)
			}
		}
	}
	return nil
}

func (s *WorkerService) ClaimWorkerCommand(ctx context.Context, principalID string, token string, request api.ControlClaimRequest) (*domain.WorkerCommand, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return nil, err
	}
	wait := time.Duration(request.WaitSeconds) * time.Second
	deadline := time.Now().Add(wait)
	claim := func() (*domain.WorkerCommand, error) {
		if s.claimsStopped() {
			return nil, nil
		}
		guard.CheckedAt = s.now().UTC()
		return s.state.ClaimWorkerCommand(ctx, guard, guard.CheckedAt.Add(s.mailboxLease),
			s.event("worker_command", "worker_command.claimed", principalID, "", "", nil))
	}
	for {
		command, err := claim()
		if err != nil || command != nil || wait == 0 {
			return command, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, nil
		}
		wakeup, unsubscribe := s.broker.Subscribe(WorkerControlTopic(guard.WorkerInstanceID))
		// Recheck after subscribing so a commit between the previous query and
		// subscription cannot be lost.
		command, err = claim()
		if err != nil || command != nil {
			unsubscribe()
			return command, err
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			unsubscribe()
			return nil, nil
		}
		waitStart := time.Now()
		timer := time.NewTimer(remaining)
		select {
		case <-s.stopClaims:
			diagnostics.PollWait(ctx, time.Since(waitStart))
			stopAndDrainTimer(timer)
			unsubscribe()
			return nil, nil
		case <-ctx.Done():
			diagnostics.PollWait(ctx, time.Since(waitStart))
			stopAndDrainTimer(timer)
			unsubscribe()
			return nil, ctx.Err()
		case <-wakeup:
			diagnostics.PollWait(ctx, time.Since(waitStart))
			stopAndDrainTimer(timer)
			unsubscribe()
			continue
		case <-timer.C:
			diagnostics.PollWait(ctx, time.Since(waitStart))
			unsubscribe()
			return claim()
		}
	}
}

func (s *WorkerService) AcknowledgeWorkerCommand(ctx context.Context, principalID string, token string, commandID string, request api.ControlAckRequest) error {
	if err := request.Validate(); err != nil {
		return err
	}
	guard, err := s.guard(ctx, principalID, token, request.WorkerInstanceID, "", request.Generation, request.FencingToken)
	if err != nil {
		return err
	}
	return s.state.AcknowledgeWorkerCommand(ctx, guard, commandID, request.State, request.Result, s.event("worker_command", "worker_command.acknowledged", principalID, "", commandID, map[string]any{"state": request.State}))
}

func (s *WorkerService) AcknowledgeReleasedWorkerCommand(ctx context.Context, principalID string, token string, commandID string, request api.ControlAckRequest) error {
	if err := request.Validate(); err != nil {
		return err
	}
	credential, err := s.state.GetWorkerCredential(ctx, request.WorkerInstanceID)
	if err != nil {
		return domain.ErrUnauthorized
	}
	guard := domain.WorkerWriteGuard{WorkerInstanceID: request.WorkerInstanceID, AgentID: credential.Worker.AgentID, PrincipalID: principalID, SessionTokenDigest: workerTokenDigest(token), Generation: request.Generation, FencingToken: request.FencingToken, CheckedAt: s.now().UTC()}
	if err := credential.AuthorizeReleased(guard); err != nil {
		return err
	}
	return s.state.AcknowledgeReleasedWorkerCommand(ctx, guard, commandID, request.State, request.Result, s.event("worker_command", "worker_command.acknowledged", principalID, "", commandID, map[string]any{"state": request.State, "released": true}))
}

func (s *WorkerService) guard(ctx context.Context, principalID string, token string, workerID string, requestedAgentID string, generation int64, fencingToken int64) (domain.WorkerWriteGuard, error) {
	if strings.TrimSpace(token) == "" {
		return domain.WorkerWriteGuard{}, domain.ErrUnauthorized
	}
	credential, err := s.state.GetWorkerCredential(ctx, workerID)
	if err != nil {
		return domain.WorkerWriteGuard{}, domain.ErrUnauthorized
	}
	guard := domain.WorkerWriteGuard{
		WorkerInstanceID: workerID, AgentID: credential.Worker.AgentID, PrincipalID: principalID,
		SessionTokenDigest: workerTokenDigest(token), Generation: generation,
		FencingToken: fencingToken, CheckedAt: s.now().UTC(),
	}
	if err := credential.Authorize(guard); err != nil {
		return domain.WorkerWriteGuard{}, err
	}
	if requestedAgentID != "" && requestedAgentID != guard.AgentID {
		return domain.WorkerWriteGuard{}, domain.ErrForbidden("Worker is not bound to requested Agent")
	}
	guard.Operation = api.WorkerOperationFrom(ctx)
	guard.VerifiedLocal = credential.Worker.Transport == domain.WorkerTransportUnix && localpeer.Authenticated(ctx)
	diagnostics.Worker(ctx, guard.WorkerInstanceID, credential.Worker.LeaseUntil.Sub(guard.CheckedAt))
	return guard, nil
}

func (s *WorkerService) event(prefix string, eventType string, actor string, organization string, aggregateID string, payload any) *domain.JournalEvent {
	payloadJSON := json.RawMessage(`{}`)
	if payload != nil {
		if raw, ok := payload.(json.RawMessage); ok {
			payloadJSON = raw
		} else if encoded, err := json.Marshal(payload); err == nil {
			payloadJSON = encoded
		}
	}
	return &domain.JournalEvent{
		ID: s.newID("event-" + prefix), OrganizationID: organization,
		AggregateID: aggregateID, EventType: eventType, ActorPrincipalID: actor,
		Payload: payloadJSON, CreatedAt: s.now().UTC(),
	}
}

type SessionBindingReader interface {
	GetSessionBinding(context.Context, string, string, string) (*domain.SessionBinding, error)
}

type agentModelPreferenceReader interface {
	ReadAgentModelPreference(context.Context, string) (*domain.AgentModelSettings, error)
}

type M1TurnPlanner struct {
	Bindings SessionBindingReader
}

func (p M1TurnPlanner) Plan(ctx context.Context, task domain.Task, _ []domain.Message, backends []openruntime.BackendRegistration) (TurnPlan, error) {
	if reader, ok := p.Bindings.(interface {
		GetSessionHandoff(context.Context, string) (*domain.AgentSession, error)
	}); ok {
		handoff, err := reader.GetSessionHandoff(ctx, task.ID)
		if err != nil {
			return TurnPlan{}, err
		}
		if handoff != nil {
			for _, backend := range backends {
				if backend.BackendID == handoff.BackendID && backend.Descriptor.AdapterID == "codex-app-server" && backend.Descriptor.SessionHandoff && m1BackendUsable(backend) && containsSession(backend.Descriptor.SessionModes, domain.SessionModeNew) {
					plan, err := p.planForBackend(ctx, task, backend, nil)
					if err != nil {
						return plan, err
					}
					plan.Execution.Spec.Session.ForceNew = true
					plan.Execution.Sources["session"] = "agent_session_handoff"
					return plan, nil
				}
			}
			return TurnPlan{}, domain.ErrUnsupportedCapability
		}
	}
	available := append([]openruntime.BackendRegistration(nil), backends...)
	sort.Slice(available, func(i, j int) bool { return available[i].BackendID < available[j].BackendID })
	// Preserve provider context whenever the currently available Backend can
	// resume an active binding. Backend ordering is only a deterministic
	// fallback for a genuinely new session.
	if p.Bindings != nil {
		for _, backend := range available {
			if !m1BackendUsable(backend) || !containsSession(backend.Descriptor.SessionModes, domain.SessionModeResume) {
				continue
			}
			binding, err := p.Bindings.GetSessionBinding(ctx, task.ID, task.TargetAgentID, backend.BackendID)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return TurnPlan{}, err
			}
			if err == nil && binding.State == domain.SessionBindingActive {
				return p.planForBackend(ctx, task, backend, binding)
			}
		}
	}
	for _, backend := range available {
		if !m1BackendUsable(backend) || !containsSession(backend.Descriptor.SessionModes, domain.SessionModeNew) {
			continue
		}
		return p.planForBackend(ctx, task, backend, nil)
	}
	return TurnPlan{}, domain.ErrUnsupportedCapability
}

func (p M1TurnPlanner) planForBackend(ctx context.Context, task domain.Task, backend openruntime.BackendRegistration, binding *domain.SessionBinding) (TurnPlan, error) {
	plan, err := m1PlanForBackend(task, backend, binding)
	if err != nil {
		return plan, err
	}
	reader, ok := p.Bindings.(agentModelPreferenceReader)
	if !ok {
		return plan, nil
	}
	saved, err := reader.ReadAgentModelPreference(ctx, task.TargetAgentID)
	if err != nil {
		return TurnPlan{}, err
	}
	if saved == nil {
		return plan, nil
	}
	if saved.BackendID != backend.BackendID || backend.Descriptor.AdapterID != "codex-app-server" || !slices.Contains(backend.Descriptor.Models, saved.Model) {
		return TurnPlan{}, domain.ErrInvalidInput("saved Agent model is unavailable on the selected backend; choose a supported model")
	}
	if saved.Effort != "" && !slices.Contains(backend.Descriptor.ModelReasoningEfforts[saved.Model], saved.Effort) {
		return TurnPlan{}, domain.ErrInvalidInput("saved Agent reasoning effort is unavailable; choose a supported effort")
	}
	plan.Execution.Spec.Model = saved.Model
	plan.Execution.Spec.Reasoning = domain.ReasoningSpec{Mode: domain.ReasoningBackendDefault}
	if saved.Effort != "" {
		plan.Execution.Spec.Reasoning = domain.ReasoningSpec{Mode: domain.ReasoningEffort, Value: saved.Effort}
	}
	plan.Execution.Sources["model"] = fmt.Sprintf("agent_model_settings:%d", saved.Version)
	plan.Execution.Sources["reasoning"] = fmt.Sprintf("agent_model_settings:%d", saved.Version)
	return plan, nil
}

func m1BackendUsable(backend openruntime.BackendRegistration) bool {
	return (backend.Health == openruntime.BackendHealthy || backend.Health == openruntime.BackendDegraded) &&
		len(backend.Descriptor.Models) > 0 &&
		len(backend.Descriptor.ReasoningModes) > 0
}

func m1PlanForBackend(task domain.Task, backend openruntime.BackendRegistration, binding *domain.SessionBinding) (TurnPlan, error) {
	reasoning := domain.ReasoningSpec{Mode: domain.ReasoningBackendDefault}
	if !containsReasoning(backend.Descriptor.ReasoningModes, reasoning.Mode) {
		reasoning.Mode = backend.Descriptor.ReasoningModes[0]
		switch reasoning.Mode {
		case domain.ReasoningEffort:
			reasoning.Value = "medium"
		case domain.ReasoningBudgetTokens:
			reasoning.Value = "1024"
		}
	}
	sessionMode := domain.SessionModeNew
	if binding != nil {
		sessionMode = domain.SessionModeResume
	}
	timeout := 30 * time.Minute
	timeoutSource := "m1_default"
	if backend.Descriptor.AdapterID == "codex-app-server" || (openruntime.IsAGY(backend.Descriptor.AdapterID) && backend.Descriptor.DefaultTimeout > 0) {
		timeout = backend.Descriptor.DefaultTimeout
		timeoutSource = "worker_descriptor"
	}
	spec := domain.ExecutionSpec{
		AdapterID: backend.Descriptor.AdapterID, BackendID: backend.BackendID,
		Model: backend.Descriptor.Models[0], Reasoning: reasoning,
		Session: domain.SessionSpec{Mode: sessionMode, ContextID: task.ID},
		Timeout: timeout, BackendOptions: json.RawMessage(`{}`), Network: backend.Network,
	}
	if err := spec.ValidateShape(); err != nil {
		return TurnPlan{}, err
	}
	return TurnPlan{Execution: domain.ResolvedExecutionSpec{
		Version: 1, Spec: spec,
		Sources: map[string]string{"adapter": "worker_descriptor", "backend": "worker_descriptor", "model": "m1_default", "timeout": timeoutSource},
	}, SessionBinding: binding}, nil
}

func containsReasoning(values []domain.ReasoningMode, target domain.ReasoningMode) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func containsSession(values []domain.SessionMode, target domain.SessionMode) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// freezeAGYAgentInput reads only the authoritative local profile. The persisted
// snapshot, never this mutable path, is sent to the Runtime for the active Run.
func freezeAGYAgentInput(profile *domain.AgentProfileRecord) (*domain.AgentExecutionInput, error) {
	if profile == nil {
		return nil, domain.ErrInvalidInput("Runtime Agent profile is missing")
	}
	if profile.Version <= 0 || !filepath.IsAbs(profile.WorkspaceRoot) || !filepath.IsAbs(profile.InstructionsPath) {
		return nil, domain.ErrInvalidInput("Runtime Agent profile requires a positive version and absolute workspace_root and instructions_path")
	}
	root := filepath.Clean(profile.WorkspaceRoot)
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, domain.ErrInvalidInput("Runtime Agent workspace_root is unavailable or not a directory: " + root)
	}
	rolePath := filepath.Clean(profile.InstructionsPath)
	info, err = os.Stat(rolePath)
	if err != nil {
		return nil, domain.ErrInvalidInput(fmt.Sprintf("Runtime instructions file unavailable %q: %v", rolePath, err))
	}
	if !info.Mode().IsRegular() {
		return nil, domain.ErrInvalidInput("Runtime instructions_path must be a regular file: " + rolePath)
	}
	role, err := os.Open(rolePath)
	if err != nil {
		return nil, domain.ErrInvalidInput(fmt.Sprintf("Runtime instructions file unavailable %q: %v", rolePath, err))
	}
	defer role.Close()
	info, err = role.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, domain.ErrInvalidInput("Runtime instructions_path must be a regular file: " + rolePath)
	}
	content, err := io.ReadAll(io.LimitReader(role, (1<<20)+1))
	if err != nil {
		return nil, domain.ErrInvalidInput(fmt.Sprintf("read Runtime instructions file %q: %v", rolePath, err))
	}
	if len(content) > 1<<20 || !utf8.Valid(content) || strings.TrimSpace(string(content)) == "" {
		return nil, domain.ErrInvalidInput("Runtime instructions file must contain non-empty UTF-8 text up to 1 MiB: " + rolePath)
	}
	digest := sha256.Sum256(content)
	return &domain.AgentExecutionInput{ProfileVersion: profile.Version, InstructionsPath: rolePath, InstructionsSHA256: hex.EncodeToString(digest[:]), InstructionsContent: string(content), WorkspaceRoot: root}, nil
}

type agentSessionReader interface {
	ReadAgentSession(context.Context, string, string) (*domain.AgentSession, error)
}

// The handler invokes this only after the same authenticated Finish succeeds.
// Resolve the backend and agent from that Run, never from caller-supplied IDs.
func (s *WorkerService) PublishedSessionForFinishedRun(ctx context.Context, runID string) (*domain.AgentSession, error) {
	run, err := s.state.GetRunAttempt(ctx, runID)
	if err != nil {
		return nil, err
	}
	reader, ok := s.state.(agentSessionReader)
	if !ok {
		return nil, domain.ErrUnsupportedCapability
	}
	return reader.ReadAgentSession(ctx, run.AgentID, run.BackendID)
}
