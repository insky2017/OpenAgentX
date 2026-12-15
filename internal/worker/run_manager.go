package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

const unsupportedBeginRetryDelay = time.Second

type ControlPayloadResolver interface {
	ResolveMessage(context.Context, domain.MailboxItem) (domain.Message, error)
	ResolveApprovalDecision(context.Context, domain.MailboxItem) (domain.ApprovalDecision, error)
}

type waitResult struct {
	runID  string
	result openruntime.TurnResult
	err    error
}

type mailboxSubmission struct {
	item domain.MailboxItem
	done chan error
}

type activeTurn struct {
	controlCancelAt time.Time
	shutdownAt      time.Time
	request         openruntime.TurnRequest
	handle          openruntime.TurnHandle
	descriptor      openruntime.AdapterDescriptor
	activity        *workActivity
}

type ActiveRunManager struct {
	client   api.WorkerControlClient
	backends *BackendPool
	resolver ControlPayloadResolver
	session  api.WorkerSession

	items       chan mailboxSubmission
	completions chan waitResult
	active      atomic.Bool
	stateMu     sync.Mutex
	capacity    chan struct{}
	draining    *atomic.Bool
	lease       *workerLease
	shutdown    time.Duration
	observeWork func(bool)
}

func NewActiveRunManager(
	client api.WorkerControlClient,
	backends *BackendPool,
	resolver ControlPayloadResolver,
	session api.WorkerSession,
	draining *atomic.Bool,
	shutdownTimeout time.Duration,
) (*ActiveRunManager, error) {
	if client == nil || backends == nil || draining == nil {
		return nil, fmt.Errorf("Worker client, Backend pool, and draining state are required")
	}
	if shutdownTimeout <= 0 {
		return nil, fmt.Errorf("Worker shutdown timeout must be positive")
	}
	return &ActiveRunManager{
		client: client, backends: backends, resolver: resolver, session: session,
		items: make(chan mailboxSubmission), completions: make(chan waitResult, 1), capacity: make(chan struct{}, 1),
		draining: draining, shutdown: shutdownTimeout,
	}, nil
}

func (m *ActiveRunManager) CapacityAvailable() <-chan struct{} { return m.capacity }

func (m *ActiveRunManager) WorkCapacity() int {
	if m.draining.Load() || m.active.Load() || !m.backends.HasAvailableBackend() {
		return 0
	}
	return 1
}

func (m *ActiveRunManager) IsIdle() bool { return !m.active.Load() }

// BeginDrain closes the work-admission race with beginActive. After it
// returns, no new RunAttempt can become active.
func (m *ActiveRunManager) BeginDrain() bool {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	m.draining.Store(true)
	return !m.active.Load()
}

func (m *ActiveRunManager) Submit(ctx context.Context, item domain.MailboxItem) error {
	submission := mailboxSubmission{item: item, done: make(chan error, 1)}
	select {
	case m.items <- submission:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-submission.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *ActiveRunManager) Run(ctx context.Context) error {
	var active *activeTurn
	if m.observeWork != nil {
		m.observeWork(false)
	}
	defer func() {
		if active != nil {
			active.activity.finish()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return m.shutdownActive(active)
		case submission := <-m.items:
			var err error
			if submission.item.Lane == domain.MailboxLaneWork {
				active, err = m.startWork(ctx, active, submission.item)
			} else {
				err = m.applyControl(ctx, active, submission.item)
			}
			submission.done <- err
			if err != nil {
				return err
			}
		case completion := <-m.completions:
			if active == nil || completion.runID != active.request.RunAttempt.ID {
				continue
			}
			if ctx.Err() != nil {
				// Wait and Worker shutdown can become ready together.
				active.shutdownAt = time.Now()
				finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.shutdown)
				defer cancel()
				if completion.err != nil {
					_ = active.handle.RequestCancel(finishCtx)
				}
				return m.finish(finishCtx, active, completion)
			}
			finishCtx, cancel := m.finalizationContext(ctx)
			err := m.finish(finishCtx, active, completion)
			cancel()
			if err != nil {
				return fmt.Errorf("finish completed turn: %w", err)
			}
			active = nil
			m.releaseCapacity()
		}
	}
}

// A stop can race the receipt even after the server has committed FinishRun.
// Give that single in-flight operation (including receipt lookup) the same
// grace as shutdownActive. The lease still bounds every request. No runtime
// work, new claims or business retries are detached from the runner.
func (m *ActiveRunManager) finalizationContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() {
		timer := time.NewTimer(m.shutdown)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
			cancel()
		}
	})
	return ctx, func() {
		stop()
		cancel()
	}
}

func (m *ActiveRunManager) startWork(ctx context.Context, active *activeTurn, item domain.MailboxItem) (*activeTurn, error) {
	if active != nil && !m.draining.Load() {
		return active, fmt.Errorf("Run Manager received work without capacity")
	}
	admitted, err := m.beginActive(ctx)
	if !admitted {
		return active, err
	}
	request := api.BeginAttemptRequest{
		WorkerInstanceID: m.session.Worker.ID, AgentID: m.session.Worker.AgentID,
		Generation: m.session.Worker.Generation, FencingToken: m.session.Worker.FencingToken,
		ExpectedItemState: domain.MailboxStateClaimed,
	}
	beginCtx, cancel := m.lease.request(ctx)
	begin, err := m.client.BeginAttempt(beginCtx, item.ID, request)
	cancel()
	if err != nil {
		m.releaseCapacity()
		if errors.Is(err, domain.ErrManagedCollaborationPaused) || errors.Is(err, domain.ErrQueuedClaimCanceled) {
			// A guarded terminal disposition for this item. Do not retry it.
			return nil, nil
		}
		if errors.Is(err, domain.ErrUnsupportedCapability) {
			timer := time.NewTimer(unsupportedBeginRetryDelay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
			return nil, nil
		}
		return nil, fmt.Errorf("begin RunAttempt: %w", err)
	}
	if begin.Turn.Execution.Spec.Network.IsZero() {
		return m.failStartedRun(ctx, begin.Turn, domain.ErrUnsupportedCapability)
	}
	prepared, adapter, err := m.backends.PrepareRunNetwork(ctx, begin.Turn)
	if err != nil {
		return m.failStartedRun(ctx, begin.Turn, err)
	}
	begin.Turn = prepared
	if err := adapter.Validate(ctx, begin.Turn.Execution.Spec); err != nil {
		return m.failStartedRun(ctx, begin.Turn, err)
	}
	descriptor, err := adapter.Descriptor(ctx)
	if err != nil {
		return m.failStartedRun(ctx, begin.Turn, err)
	}
	if m.lease != nil {
		if err := m.lease.wait(ctx); err != nil {
			return nil, err
		}
	}
	activity := startWorkActivity(m.observeWork)
	sink := openruntime.EventSinkFunc(func(eventContext context.Context, event openruntime.RuntimeEvent) error {
		eventContext, cancel := m.lease.request(eventContext)
		defer cancel()
		err := m.client.AppendRunEvents(eventContext, begin.Turn.RunAttempt.ID, api.EventBatch{
			WorkerInstanceID: m.session.Worker.ID, Generation: m.session.Worker.Generation,
			FencingToken:       m.session.Worker.FencingToken,
			ExpectedRunVersion: begin.Turn.RunAttempt.Version, Events: []openruntime.RuntimeEvent{event},
		})
		if err == nil {
			activity.event(event)
		}
		return err
	})
	handle, err := adapter.StartTurn(ctx, begin.Turn, sink)
	if err != nil {
		activity.finish()
		return m.failStartedRun(ctx, begin.Turn, err)
	}
	started := &activeTurn{request: begin.Turn, handle: handle, descriptor: descriptor, activity: activity}
	go func() {
		result, waitErr := handle.Wait(ctx)
		activity.finish()
		m.completions <- waitResult{runID: begin.Turn.RunAttempt.ID, result: result, err: waitErr}
	}()
	return started, nil
}

func (m *ActiveRunManager) failStartedRun(ctx context.Context, request openruntime.TurnRequest, cause error) (*activeTurn, error) {
	kind := openruntime.TerminationRuntimeFailure
	if ctx.Err() != nil {
		kind = openruntime.TerminationWorkerShutdown
	} else if deadline := request.Execution.DeadlineAt; !deadline.IsZero() && !time.Now().Before(deadline) {
		kind = openruntime.TerminationExecutionDeadline
	}
	result := openruntime.TurnResult{
		Termination: openruntime.NewTermination(kind, time.Now()),
		Status:      openruntime.TurnResultUncertain, Error: "Runtime Backend could not establish a controlled turn",
		SideEffectsKnown: false,
	}
	ctx, stop := m.finalizationContext(ctx)
	defer stop()
	ctx, cancel := m.lease.request(ctx)
	defer cancel()
	finishErr := m.client.FinishRun(ctx, request.RunAttempt.ID, api.FinishRunRequest{
		WorkerInstanceID: m.session.Worker.ID, Generation: m.session.Worker.Generation,
		FencingToken: m.session.Worker.FencingToken, ExpectedTaskVersion: request.Task.Version,
		ExpectedRunVersion: request.RunAttempt.Version, Result: result,
	})
	m.releaseCapacity()
	if finishErr != nil {
		return nil, errors.Join(fmt.Errorf("start Runtime Backend: %w", cause), fmt.Errorf("reconcile failed start: %w", finishErr))
	}
	return nil, nil
}

func (m *ActiveRunManager) releaseCapacity() {
	m.stateMu.Lock()
	m.active.Store(false)
	m.stateMu.Unlock()
	select {
	case m.capacity <- struct{}{}:
	default:
	}
}

// Retain a known claim through a disconnect. The admission decision is atomic
// with pause and drain; a new pause after wait must be waited out as well.
func (m *ActiveRunManager) beginActive(ctx context.Context) (bool, error) {
	for {
		if m.lease != nil {
			if err := m.lease.wait(ctx); err != nil {
				return false, err
			}
		}
		m.stateMu.Lock()
		if m.lease != nil {
			m.lease.mu.Lock()
			if m.lease.paused != nil {
				m.lease.mu.Unlock()
				m.stateMu.Unlock()
				continue
			}
			defer m.lease.mu.Unlock()
			if !time.Now().Before(m.lease.until) {
				m.stateMu.Unlock()
				return false, domain.ErrLeaseExpired
			}
		}
		defer m.stateMu.Unlock()
		if m.draining.Load() {
			return false, nil
		}
		if m.active.Load() {
			return false, fmt.Errorf("Run Manager already has an active turn")
		}
		m.active.Store(true)
		return true, nil
	}
}

func (m *ActiveRunManager) applyControl(ctx context.Context, active *activeTurn, item domain.MailboxItem) error {
	if m.lease != nil {
		if err := m.lease.wait(ctx); err != nil {
			return err
		}
	}
	ctx, cancel := m.lease.request(ctx)
	defer cancel()
	outcome := domain.MailboxStateAccepted
	result := "applied"
	if active == nil || item.TargetRunID != active.request.RunAttempt.ID ||
		item.ExpectedRunVersion != active.request.RunAttempt.Version {
		outcome, result = domain.MailboxStateSuperseded, "target RunAttempt is no longer active"
	} else {
		var err error
		switch item.Kind {
		case domain.MailboxKindMessage:
			if active.descriptor.Steer != openruntime.SteerNative || m.resolver == nil {
				err = openruntime.ErrSteerUnsupported
			} else {
				var message domain.Message
				message, err = m.resolver.ResolveMessage(ctx, item)
				if err == nil {
					err = active.handle.Steer(ctx, message)
				}
			}
		case domain.MailboxKindApproval:
			if active.descriptor.Approval != openruntime.ApprovalNative || m.resolver == nil {
				err = openruntime.ErrApprovalUnsupported
			} else {
				var decision domain.ApprovalDecision
				decision, err = m.resolver.ResolveApprovalDecision(ctx, item)
				if err == nil {
					err = active.handle.DecideApproval(ctx, decision)
					if err == nil {
						active.activity.decided(decision.ApprovalRequestID)
					}
				}
			}
		case domain.MailboxKindCancel:
			if active.descriptor.Cancel == openruntime.CancelUnsupported {
				err = openruntime.ErrCancelUnsupported
			} else {
				requestedAt := time.Now()
				err = active.handle.RequestCancel(ctx)
				if err == nil && active.controlCancelAt.IsZero() {
					active.controlCancelAt = requestedAt
				}
			}
		default:
			err = fmt.Errorf("unsupported control Mailbox kind")
		}
		if err != nil {
			outcome, result = domain.MailboxStateFailed, "Runtime Backend rejected control input"
		}
	}
	return m.client.AcceptMailboxItem(ctx, item.ID, api.AcceptRequest{
		WorkerInstanceID: m.session.Worker.ID, Generation: m.session.Worker.Generation,
		FencingToken: m.session.Worker.FencingToken, ExpectedItemState: domain.MailboxStateClaimed,
		Outcome: outcome, Result: result,
	})
}

func (m *ActiveRunManager) finish(ctx context.Context, active *activeTurn, completion waitResult) error {
	ctx, cancel := m.lease.request(ctx)
	defer cancel()
	result := completion.result
	if completion.err != nil {
		result.Status = openruntime.TurnResultUncertain
		result.FinalReply = false
		result.SideEffectsKnown = false
		if result.Error == "" {
			result.Error = "Runtime Backend ended without a verifiable result"
		}
	}
	// A queued intent or a late no-op cancellation is not evidence that
	// control stopped this turn. Preserve deadline, disconnect and failure.
	if result.Status == openruntime.TurnResultCanceled && result.Termination != nil &&
		(result.Termination.Kind == openruntime.TerminationNativeInterrupt || result.Termination.Kind == openruntime.TerminationUnknown) {
		at := result.Termination.ObservedAt
		switch {
		case !active.controlCancelAt.IsZero() && !at.Before(active.controlCancelAt):
			result.Termination = openruntime.NewTermination(openruntime.TerminationControlCancel, at)
		case !active.shutdownAt.IsZero() && !at.Before(active.shutdownAt):
			result.Termination = openruntime.NewTermination(openruntime.TerminationWorkerShutdown, at)
		}
	}
	if result.Termination == nil {
		switch result.Status {
		case openruntime.TurnResultCanceled, openruntime.TurnResultFailed, openruntime.TurnResultUncertain:
			kind := openruntime.TerminationUnknown
			if !active.shutdownAt.IsZero() && completion.err != nil {
				kind = openruntime.TerminationWorkerShutdown
			} else if completion.err != nil || result.Status == openruntime.TurnResultFailed {
				kind = openruntime.TerminationRuntimeFailure
			}
			result.Termination = openruntime.NewTermination(kind, time.Now())
		}
	}
	if err := result.Validate(); err != nil {
		result = openruntime.TurnResult{
			Termination: openruntime.NewTermination(openruntime.TerminationRuntimeFailure, time.Now()),
			Status:      openruntime.TurnResultUncertain, Error: "Runtime Backend returned an invalid result",
			SideEffectsKnown: false,
		}
	}
	req := api.FinishRunRequest{
		WorkerInstanceID: m.session.Worker.ID, Generation: m.session.Worker.Generation,
		FencingToken:        m.session.Worker.FencingToken,
		ExpectedTaskVersion: active.request.Task.Version,
		ExpectedRunVersion:  active.request.RunAttempt.Version, Result: result,
	}
	if active.request.Execution.Spec.Session.ForceNew {
		if client, ok := m.client.(interface {
			FinishRunWithSession(context.Context, string, api.FinishRunRequest) (*domain.AgentSession, error)
		}); ok {
			published, err := client.FinishRunWithSession(ctx, active.request.RunAttempt.ID, req)
			if err != nil {
				return err
			}
			if published == nil || published.AgentID != m.session.Worker.AgentID || published.BackendID != active.request.Execution.Spec.BackendID {
				return errors.New("invalid published Agent session receipt")
			}
			return m.backends.applyPublishedSession(ctx, *published)
		}
	}
	return m.client.FinishRun(ctx, active.request.RunAttempt.ID, req)
}

func (m *ActiveRunManager) shutdownActive(active *activeTurn) error {
	if active == nil {
		return nil
	}
	shutdownContext, cancel := context.WithTimeout(context.Background(), m.shutdown)
	defer cancel()
	active.shutdownAt = time.Now()
	_ = active.handle.RequestCancel(shutdownContext)
	select {
	case completion := <-m.completions:
		if completion.runID != active.request.RunAttempt.ID {
			completion = waitResult{runID: active.request.RunAttempt.ID, err: context.Canceled}
		}
		return m.finish(shutdownContext, active, completion)
	case <-shutdownContext.Done():
		finishContext, finishCancel := context.WithTimeout(context.Background(), m.shutdown)
		defer finishCancel()
		return m.finish(finishContext, active, waitResult{
			runID: active.request.RunAttempt.ID, err: context.DeadlineExceeded,
		})
	}
}
