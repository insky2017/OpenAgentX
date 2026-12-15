package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"openagentx/internal/api"
	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

var errControlledStop = errors.New("controlled Worker stop")

const networkWorkTimeout = 30 * time.Second

type Runner struct {
	config   Config
	client   api.WorkerControlClient
	backends *BackendPool
	resolver ControlPayloadResolver
	lease    *workerLease

	heartbeatMu sync.Mutex
	draining    atomic.Bool
	statusMu    sync.RWMutex
	health      map[string]openruntime.BackendHealth
}

type controlledStop struct {
	command domain.WorkerCommand
	force   bool
}

type networkBindingPullClient interface {
	PullNetworkBindings(context.Context, api.NetworkBindingPullRequest) ([]domain.NetworkBinding, error)
}

func NewRunner(config Config, client api.WorkerControlClient, backends *BackendPool, resolver ControlPayloadResolver) (*Runner, error) {
	config = config.withDefaults()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if client == nil || backends == nil {
		return nil, fmt.Errorf("Worker Control client and Runtime Backend pool are required")
	}
	return &Runner{config: config, client: client, backends: backends, resolver: resolver}, nil
}

func (r *Runner) Run(ctx context.Context) error {
	registrations, health, err := r.backends.Observe(ctx)
	if err != nil {
		return fmt.Errorf("Worker Runtime self-check: %w", err)
	}
	r.setHealth(health)
	registerStarted := time.Now()
	session, err := r.client.RegisterWorker(ctx, api.RegisterRequest{
		ContractVersion: api.ContractVersion, AgentID: r.config.AgentID,
		WorkerInstanceID: r.config.WorkerInstanceID, Transport: r.config.Transport,
		Capabilities: append([]string(nil), r.config.Capabilities...), Backends: registrations,
	})
	if err != nil {
		return fmt.Errorf("register Worker: %w", err)
	}
	if session == nil || session.Worker.ID != r.config.WorkerInstanceID || session.Worker.AgentID != r.config.AgentID || session.Worker.Generation <= 0 || session.Worker.FencingToken <= 0 {
		return errors.New("Worker registration returned an invalid instance identity")
	}
	r.lease, err = newWorkerLease(session.Worker, registerStarted)
	if err != nil {
		return err
	}
	for _, published := range session.PublishedSessions {
		if published.AgentID != session.Worker.AgentID {
			return errors.New("Worker registration returned another agent session")
		}
		if err = r.backends.applyPublishedSession(ctx, published); err != nil {
			return err
		}
	}
	networkAcks := r.applyNetworkBindings(ctx, session.NetworkBindings)
	initialStatus := workerStatusForHealth(health)
	if session.Worker.Status == domain.WorkerStatusDraining {
		r.draining.Store(true)
		initialStatus = domain.WorkerStatusDraining
	}
	if err := r.renew(ctx, session, initialStatus, networkAcks); err != nil {
		return fmt.Errorf("initial Worker heartbeat: %w", err)
	}
	manager, err := NewActiveRunManager(r.client, r.backends, r.resolver, *session,
		&r.draining, r.config.ShutdownTimeout)
	if err != nil {
		return err
	}

	manager.lease = r.lease
	manager.observeWork = r.config.ObserveWork

	runContext, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	group, groupContext := errgroup.WithContext(runContext)
	stopCommands := make(chan controlledStop, 1)
	if recovery := r.recoveryServer(session, manager); recovery != nil {
		group.Go(func() error { return recovery.Start(groupContext) })
	}
	group.Go(func() error { return r.heartbeatLoop(groupContext, session) })
	group.Go(func() error { return r.healthLoop(groupContext) })
	if puller, ok := r.client.(networkBindingPullClient); ok {
		group.Go(func() error { return r.networkBindingLoop(groupContext, session, puller) })
	}
	group.Go(func() error { return r.networkWorkLoop(groupContext, session) })
	group.Go(func() error { return r.mailboxPump(groupContext, session, manager) })
	var managerErr error
	group.Go(func() error {
		managerErr = manager.Run(groupContext)
		return managerErr
	})
	group.Go(func() error { return r.workerControlLoop(groupContext, session, manager, stopCommands) })

	err = group.Wait()
	if ctx.Err() != nil && err == ctx.Err() {
		// A poll may have returned the parent cancellation before the run
		// manager finished reconciling. Never mask a failed final receipt.
		err = managerErr
		if err == ctx.Err() {
			err = nil
		}
	}
	if errors.Is(err, errControlledStop) {
		select {
		case stop := <-stopCommands:
			ackContext, cancel := context.WithTimeout(context.Background(), r.config.ShutdownTimeout)
			defer cancel()
			if releaseErr := r.releaseWorker(ackContext, session); releaseErr != nil {
				return fmt.Errorf("release Worker lease before stop acknowledgement: %w", releaseErr)
			}
			result := "Worker stopped after graceful drain"
			if stop.force {
				result = "Worker force-stopped; active RunAttempt may be uncertain"
			}
			if ackErr := r.client.AcknowledgeReleasedWorkerCommand(ackContext, stop.command.ID, api.ControlAckRequest{
				WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
				FencingToken: session.Worker.FencingToken,
				State:        domain.WorkerCommandApplied, Result: result,
			}); ackErr != nil {
				return fmt.Errorf("acknowledge controlled Worker stop: %w", ackErr)
			}
			return nil
		default:
			return fmt.Errorf("controlled Worker stop lost command context")
		}
	}
	if err == nil && ctx.Err() != nil {
		releaseContext, cancel := context.WithTimeout(context.Background(), r.config.ShutdownTimeout)
		defer cancel()
		if releaseErr := r.releaseWorker(releaseContext, session); releaseErr != nil {
			return fmt.Errorf("release Worker lease during shutdown: %w", releaseErr)
		}
	}
	if err != nil {
		return err
	}
	return nil
}

func (r *Runner) releaseWorker(ctx context.Context, session *api.WorkerSession) error {
	ctx, cancel := r.lease.request(ctx)
	defer cancel()
	if err := r.client.ReleaseWorker(ctx, api.WorkerReleaseRequest{
		WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
		FencingToken: session.Worker.FencingToken,
	}); err != nil {
		return err
	}
	// ReleaseWorker advances the fencing token exactly once in its transaction;
	// carry that value for the narrow released stop acknowledgement.
	session.Worker.FencingToken++
	return nil
}

func (r *Runner) status() domain.WorkerStatus {
	if r.draining.Load() {
		return domain.WorkerStatusDraining
	}
	return workerStatusForHealth(r.getHealth())
}

// A new bare heartbeat under the registered credential verifies identity,
// generation, fence and the still-live lease in the server's transaction.
func (r *Runner) renew(ctx context.Context, session *api.WorkerSession, status domain.WorkerStatus, acks map[string]api.NetworkBindingAck) error {
	backoff := min(100*time.Millisecond, r.lease.ttl/8)
	for {
		until, _, epoch := r.lease.snapshot()
		started := time.Now()
		if !started.Before(until) {
			return domain.ErrLeaseExpired
		}
		err := r.heartbeat(ctx, session, status, acks)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			return r.lease.confirm(started, epoch)
		}
		if err = r.lease.connectionError(err); err != nil {
			return err
		}
		timer := time.NewTimer(min(backoff, time.Until(until)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, 2*time.Second)
		status = r.status()
	}
}

func (r *Runner) heartbeatLoop(ctx context.Context, session *api.WorkerSession) error {
	ticker := time.NewTicker(min(r.config.HeartbeatInterval, r.lease.ttl/3))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-r.lease.wake:
			timer := time.NewTimer(min(100*time.Millisecond, r.lease.ttl/8))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
		}
		if err := r.renew(ctx, session, r.status(), nil); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("Worker heartbeat: %w", err)
		}
	}
}

func (r *Runner) healthLoop(ctx context.Context) error {
	ticker := time.NewTicker(r.config.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		_, health, err := r.backends.Observe(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			continue
		}
		r.setHealth(health)
	}
}

func (r *Runner) networkBindingLoop(ctx context.Context, session *api.WorkerSession, puller networkBindingPullClient) error {
	ticker := time.NewTicker(r.config.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := r.lease.wait(ctx); err != nil {
			return err
		}
		requestCtx, cancel := r.lease.request(ctx)
		bindings, err := puller.PullNetworkBindings(requestCtx, api.NetworkBindingPullRequest{WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation, FencingToken: session.Worker.FencingToken})
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if err = r.lease.connectionError(err); err != nil {
				return fmt.Errorf("pull Worker network bindings: %w", err)
			}
			continue
		}
		if len(bindings) > 0 {
			if err := r.lease.wait(ctx); err != nil {
				return err
			}
			acks := r.applyNetworkBindings(ctx, bindings)
			if err := r.heartbeat(ctx, session, r.status(), acks); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if errors.Is(err, domain.ErrStaleVersion) || workerclient.CanReconnect(err) {
					r.lease.pause()
					continue
				}
				return fmt.Errorf("acknowledge Worker network bindings: %w", err)
			}
		}
	}
}

func (r *Runner) networkWorkLoop(ctx context.Context, session *api.WorkerSession) error {
	ticker := time.NewTicker(r.config.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := r.lease.wait(ctx); err != nil {
			return err
		}
		requestCtx, cancelRequest := r.lease.request(ctx)
		work, err := r.client.PullNetworkWork(requestCtx, api.NetworkWorkPullRequest{
			WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
			FencingToken: session.Worker.FencingToken,
		})
		cancelRequest()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if err = r.lease.connectionError(err); err != nil {
				return fmt.Errorf("pull Worker network work: %w", err)
			}
			continue
		}
		if work == nil {
			continue
		}
		if err := r.lease.wait(ctx); err != nil {
			return err
		}
		workContext, cancel := context.WithTimeout(ctx, networkWorkTimeout)
		ack := r.backends.ProcessNetworkWork(workContext, work)
		cancel()
		ack.WorkerInstanceID = session.Worker.ID
		ack.Generation = session.Worker.Generation
		ack.FencingToken = session.Worker.FencingToken
		requestCtx, cancelRequest = r.lease.request(ctx)
		err = r.client.AcknowledgeNetworkWork(requestCtx, work.Work.ID, ack)
		cancelRequest()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, domain.ErrStaleVersion) {
				// The API also maps generation conflict to stale_version. Validate
				// this Worker again before another claim.
				r.lease.pause()
				continue
			}
			return fmt.Errorf("acknowledge Worker network work: %w", err)
		}
	}
}

func (r *Runner) heartbeat(ctx context.Context, session *api.WorkerSession, status domain.WorkerStatus, networkAcks map[string]api.NetworkBindingAck) error {
	r.heartbeatMu.Lock()
	defer r.heartbeatMu.Unlock()
	if r.draining.Load() {
		status = domain.WorkerStatusDraining
	}
	until, _, _ := r.lease.snapshot()
	budget := min(5*time.Second, r.lease.ttl/4, time.Until(until))
	if budget <= 0 {
		return domain.ErrLeaseExpired
	}
	requestCtx, cancel := context.WithTimeout(workerclient.WithReconciliation(ctx, r.lease.reconcile), budget)
	defer cancel()
	return r.client.Heartbeat(requestCtx, api.HeartbeatRequest{
		WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
		FencingToken: session.Worker.FencingToken, Status: status, BackendHealth: r.getHealth(), NetworkBindings: networkAcks, RuntimeAdmission: r.backends.runtimeAdmission(),
	})
}

func (r *Runner) applyNetworkBindings(ctx context.Context, bindings []domain.NetworkBinding) map[string]api.NetworkBindingAck {
	acks := make(map[string]api.NetworkBindingAck, len(bindings))
	for _, binding := range bindings {
		if binding.Mode == domain.NetworkInherit && binding.InheritPolicy != nil {
			ack := api.NetworkBindingAck{RecoveryStage: binding.RecoveryStage, BackendID: binding.BackendID, BindingRevision: binding.Version, State: "applied", Policy: binding.InheritPolicy, SourceWorkerID: binding.AppliedWorkerID, SourceGeneration: binding.AppliedGeneration}
			probeCtx, cancel := context.WithTimeout(ctx, networkWorkTimeout)
			var err error
			if binding.RecoveryStage == domain.InheritProbe {
				policy := *binding.InheritPolicy
				policy.InheritEvidence, err = r.backends.probeInheritRecovery(probeCtx, binding)
				ack.Policy = &policy
				ack.State = "verified"
			} else {
				err = r.backends.RevalidateInheritBinding(probeCtx, binding)
			}
			cancel()
			if err != nil {
				ack.State = "failed"
				ack.Diagnostic = domain.NetworkApplyFailedDiagnostic
			}
			acks[binding.BackendID] = ack
			continue
		}
		if binding.Mode != domain.NetworkNamedProfile || binding.ProfileID == "" || binding.Profile == nil {
			continue
		}
		ack := api.NetworkBindingAck{BackendID: binding.BackendID, ProfileID: binding.ProfileID, ProfileVersion: binding.ProfileVersion, BindingRevision: binding.Version, State: "applied"}
		if err := r.backends.ApplyNetworkBinding(binding); err != nil {
			ack.State = "failed"
			ack.Diagnostic = domain.NetworkApplyFailedDiagnostic
		}
		acks[binding.BackendID] = ack
	}
	return acks
}

func workerStatusForHealth(health map[string]openruntime.BackendHealth) domain.WorkerStatus {
	for _, backendHealth := range health {
		if backendHealth == openruntime.BackendHealthy || backendHealth == openruntime.BackendDegraded {
			return domain.WorkerStatusOnline
		}
	}
	return domain.WorkerStatusDegraded
}

func (r *Runner) mailboxPump(ctx context.Context, session *api.WorkerSession, manager *ActiveRunManager) error {
	for {
		if err := r.lease.wait(ctx); err != nil {
			return err
		}
		workCapacity := manager.WorkCapacity()
		wait := r.config.MailboxWait
		// A claim can commit while its HTTP response is in flight. Let that
		// request finish; sample capacity again at least once per second while
		// no work can be accepted.
		if workCapacity == 0 {
			wait = min(wait, time.Second)
		}
		claimContext, cancelClaim, seconds := r.lease.poll(ctx, wait)
		request := api.ClaimRequest{
			WorkerInstanceID: session.Worker.ID, AgentID: session.Worker.AgentID,
			Generation: session.Worker.Generation, FencingToken: session.Worker.FencingToken,
			WorkCapacity: workCapacity, WaitSeconds: seconds,
		}
		item, err := r.client.ClaimMailbox(claimContext, request)
		cancelClaim()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if err = r.lease.connectionError(err); err != nil {
				return fmt.Errorf("claim Agent Mailbox: %w", err)
			}
			continue
		}
		if item == nil {
			r.lease.waitAfterEmpty(ctx, seconds)
			continue
		}
		if err := r.lease.wait(ctx); err != nil {
			return err
		}
		if item.Lane == domain.MailboxLaneWork && (manager.WorkCapacity() == 0 || !r.backends.checkClaimReady(ctx)) {
			wait := 50 * time.Millisecond
			if item.LeaseUntil != nil {
				wait = time.Until(*item.LeaseUntil)
				if wait < 0 {
					wait = 0
				}
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					<-timer.C
				}
				return nil
			case <-timer.C:
			case <-manager.CapacityAvailable():
				timer.Stop()
			case <-r.backends.admissionChanged:
				timer.Stop()
			}
			continue
		}
		if err := manager.Submit(ctx, *item); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("deliver Mailbox item to Run Manager: %w", err)
		}
	}
}

func (r *Runner) workerControlLoop(ctx context.Context, session *api.WorkerSession, manager *ActiveRunManager, stopCommands chan<- controlledStop) error {
	if !r.config.EnableControlLoop {
		<-ctx.Done()
		return nil
	}
	var pendingStop *domain.WorkerCommand
	for {
		if err := r.lease.wait(ctx); err != nil {
			return err
		}
		if pendingStop != nil && manager.IsIdle() {
			select {
			case stopCommands <- controlledStop{command: *pendingStop}:
				return errControlledStop
			case <-ctx.Done():
				return nil
			}
		}
		wait := r.config.ControlWait
		if pendingStop != nil {
			wait = min(time.Second, wait)
		}
		claimCtx, cancelClaim, waitSeconds := r.lease.poll(ctx, wait)
		command, err := r.client.ClaimWorkerCommand(claimCtx, api.ControlClaimRequest{
			WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
			FencingToken: session.Worker.FencingToken,
			WaitSeconds:  waitSeconds,
		})
		cancelClaim()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if err = r.lease.connectionError(err); err != nil {
				return fmt.Errorf("claim Worker control command: %w", err)
			}
			continue
		}
		if command == nil {
			r.lease.waitAfterEmpty(ctx, waitSeconds)
			continue
		}
		if err := r.lease.wait(ctx); err != nil {
			return err
		}
		switch command.Kind {
		case domain.WorkerCommandDrain:
			manager.BeginDrain()
			if err := r.heartbeat(ctx, session, domain.WorkerStatusDraining, nil); err != nil {
				return fmt.Errorf("enter Worker draining state: %w", err)
			}
			if err := r.ackCommand(ctx, command.ID, api.ControlAckRequest{
				WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
				FencingToken: session.Worker.FencingToken,
				State:        domain.WorkerCommandApplied, Result: "Worker is draining",
			}); err != nil {
				return fmt.Errorf("acknowledge Worker drain: %w", err)
			}
		case domain.WorkerCommandHealthCheck:
			if err := r.ackCommand(ctx, command.ID, api.ControlAckRequest{
				WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
				FencingToken: session.Worker.FencingToken,
				State:        domain.WorkerCommandApplied, Result: "Worker heartbeat and Runtime Backend probes are active",
			}); err != nil {
				return fmt.Errorf("acknowledge Worker health check: %w", err)
			}
		case domain.WorkerCommandStop:
			manager.BeginDrain()
			if err := r.heartbeat(ctx, session, domain.WorkerStatusDraining, nil); err != nil {
				return fmt.Errorf("enter Worker graceful-stop drain: %w", err)
			}
			if pendingStop != nil {
				if pendingStop.ID == command.ID {
					// A long-running turn can outlive the command claim lease. The
					// repository redelivers the same durable intent so this refreshes
					// its lease without turning the original stop into a failed command.
					pendingStop = command
					continue
				}
				if err := r.ackCommand(ctx, command.ID, api.ControlAckRequest{
					WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
					FencingToken: session.Worker.FencingToken, State: domain.WorkerCommandFailed,
					Result: "A graceful stop is already pending",
				}); err != nil {
					return fmt.Errorf("reject duplicate graceful stop: %w", err)
				}
				continue
			}
			pendingStop = command
		case domain.WorkerCommandForceStop:
			manager.BeginDrain()
			if pendingStop != nil {
				if err := r.ackCommand(ctx, pendingStop.ID, api.ControlAckRequest{
					WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
					FencingToken: session.Worker.FencingToken, State: domain.WorkerCommandFailed,
					Result: "Graceful stop was superseded by an explicit force stop",
				}); err != nil {
					return fmt.Errorf("supersede graceful stop: %w", err)
				}
			}
			select {
			case stopCommands <- controlledStop{command: *command, force: true}:
				return errControlledStop
			case <-ctx.Done():
				return nil
			}
		default:
			if err := r.ackCommand(ctx, command.ID, api.ControlAckRequest{
				WorkerInstanceID: session.Worker.ID, Generation: session.Worker.Generation,
				FencingToken: session.Worker.FencingToken,
				State:        domain.WorkerCommandFailed, Result: "Unsupported Worker command",
			}); err != nil {
				return fmt.Errorf("reject unsupported Worker command: %w", err)
			}
		}
	}
}

func (r *Runner) ackCommand(ctx context.Context, id string, req api.ControlAckRequest) error {
	ctx, cancel := r.lease.request(ctx)
	defer cancel()
	return r.client.AcknowledgeWorkerCommand(ctx, id, req)
}

func (r *Runner) setHealth(health map[string]openruntime.BackendHealth) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	r.health = make(map[string]openruntime.BackendHealth, len(health))
	for backendID, status := range health {
		r.health[backendID] = status
	}
}

func (r *Runner) getHealth() map[string]openruntime.BackendHealth {
	r.statusMu.RLock()
	defer r.statusMu.RUnlock()
	health := make(map[string]openruntime.BackendHealth, len(r.health))
	for backendID, status := range r.health {
		health[backendID] = status
	}
	return health
}
