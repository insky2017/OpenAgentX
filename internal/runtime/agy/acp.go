package agy

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	runtimenetwork "openagentx/internal/runtime/network"
)

// The model name includes the effort. Never accept a provider default after
// resuming: AGY can reset both selections when it reloads a conversation.
const DefaultACPModel = "gemini-4-hydrogen-low"

// Keep the transport warm for consecutive work, not a second session owner.
// Closing idle transports also lets deploy verify an empty worker cgroup.
const acpIdleTime = 15 * time.Second

type ACPAdapter struct {
	base       *Adapter
	healthMu   sync.Mutex
	mu         sync.Mutex
	active     *acpTurn
	idle       *acpProcess
	timer      *time.Timer
	closed     bool
	verified   bool
	needsLogin bool
	agentID    string
	socket     string
}

func NewACPAdapter(cfg Config) (*ACPAdapter, error) {
	if len(cfg.Models) == 0 {
		cfg.Models = []string{DefaultACPModel}
	}
	for _, m := range cfg.Models {
		if m == "default" || m != strings.TrimSpace(m) || domain.ValidateIdentifier("model", m) != nil {
			return nil, domain.ErrInvalidInput("AGY ACP requires an explicit model ID")
		}
	}
	base, err := newAdapter(cfg, openruntime.AGYACP)
	if err != nil {
		return nil, err
	}
	return &ACPAdapter{base: base}, nil
}

func (a *ACPAdapter) Descriptor(ctx context.Context) (openruntime.AdapterDescriptor, error) {
	d, err := a.base.Descriptor(ctx)
	d.LaunchProtocol = "acp-stdio"
	d.Cancel = openruntime.CancelNative
	d.Approval = openruntime.ApprovalNative
	d.ReasoningModes = []domain.ReasoningMode{domain.ReasoningBackendDefault}
	return d, err
}

// A transport can outlive its first Task. Export only the stable source and
// local socket. Inquiry admission resolves the current fenced Run in SQLite.
func (a *ACPAdapter) ConfigureInquiryContext(agentID, socket string) error {
	if err := domain.ValidateIdentifier("agent_id", agentID); err != nil {
		return err
	}
	if socket != "" && !filepath.IsAbs(socket) {
		return errors.New("inquiry control socket must be absolute")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active != nil || a.idle != nil || a.closed || a.agentID != "" {
		return errors.New("AGY ACP inquiry context already initialized")
	}
	a.agentID, a.socket = agentID, socket
	return nil
}

func (a *ACPAdapter) VerifyRuntimeIdentity(ctx context.Context, expected domain.RuntimeIdentity) (bool, error) {
	return a.base.VerifyRuntimeIdentity(ctx, expected)
}

func (a *ACPAdapter) NetworkProbeEnvironment(ctx context.Context, mode domain.NetworkMode) ([]string, string, error) {
	return a.base.NetworkProbeEnvironment(ctx, mode)
}

func (a *ACPAdapter) CloneForNetworkProbe(policy domain.NetworkPolicy) (openruntime.AgentRuntimeAdapter, error) {
	a.base.networkMu.RLock()
	cfg := a.base.config
	a.base.networkMu.RUnlock()
	cfg.Network = policy
	return NewACPAdapter(cfg)
}

func (a *ACPAdapter) ApplyNetworkPolicy(policy domain.NetworkPolicy) error {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active != nil || a.closed {
		return errors.New("AGY ACP network change requires an idle adapter")
	}
	if err := a.base.ApplyNetworkPolicy(policy); err != nil {
		return err
	}
	a.verified = false
	if p := a.takeIdle(); p != nil {
		return p.close()
	}
	return nil
}

func (a *ACPAdapter) Validate(ctx context.Context, spec domain.ExecutionSpec) error {
	if spec.Reasoning.Mode != domain.ReasoningBackendDefault {
		return domain.ErrUnsupportedCapability
	}
	return a.base.Validate(ctx, spec)
}

func (a *ACPAdapter) authState(required bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if required && !a.needsLogin {
		slog.Warn(errACPAuth.Error())
	}
	a.needsLogin = required
}

// No session/new or model calls on a heartbeat. Validate account and the
// actual protocol once per network configuration, then check local sign-in.
func (a *ACPAdapter) Health(ctx context.Context) error {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errACPClosed
	}
	if a.active != nil {
		a.mu.Unlock()
		return nil
	}
	verified := a.verified
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, a.base.config.HealthTimeout)
	defer cancel()
	env, err := a.base.environment(domain.NetworkPolicy{})
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, a.base.config.Binary, "login", "--status")
	cmd.Dir, cmd.Env = a.base.config.WorkingDir, env
	cmd.WaitDelay = a.base.config.CancelGrace
	out, diag := &boundedCaptureWriter{limit: 1024}, &boundedCaptureWriter{limit: 1024}
	cmd.Stdout, cmd.Stderr = out, diag
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	controller := newProcessCancelController(cmd, a.base.config.CancelGrace)
	cmd.Cancel = func() error { return controller.cancel(true) }
	if err := cmd.Run(); err != nil {
		_ = controller.wait()
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 &&
			strings.Contains(strings.ToLower(diag.buffer.String()), "not signed in") {
			a.authState(true)
			return errACPAuth
		}
		return errors.New("AGY login status unavailable")
	}
	if out.truncated || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(out.buffer.String())), "signed in") {
		return errors.New("AGY login status unverified")
	}
	a.authState(false)
	if verified {
		return nil
	}
	p, err := openACP(ctx, a.base.config.Binary, a.base.config.WorkingDir, env, a.base.config.CancelGrace)
	if err != nil {
		return err
	}
	if err = errors.Join(p.initialize(ctx), p.close()); err != nil {
		return err
	}
	a.mu.Lock()
	a.verified = true
	a.mu.Unlock()
	return nil
}

func (a *ACPAdapter) StartTurn(ctx context.Context, req openruntime.TurnRequest, sink openruntime.EventSink) (openruntime.TurnHandle, error) {
	spec := req.Execution.Spec
	if err := a.Validate(ctx, spec); err != nil {
		return nil, err
	}
	dir, deadline, err := a.base.turnContext(req)
	if err != nil {
		return nil, err
	}
	if sink == nil || req.Execution.AgentInput == nil || !filepath.IsAbs(dir) || spec.Session.ContextID != req.Task.ID || req.Task.ID != req.RunAttempt.TaskID || req.RunAttempt.AgentID != req.Task.TargetAgentID {
		return nil, domain.ErrInvalidInput("AGY ACP requires a bound Run and frozen Agent input")
	}
	if cfg := a.base.config.WorkingDir; cfg != "" && filepath.Clean(cfg) != filepath.Clean(dir) {
		return nil, domain.ErrConflict("AGY ACP workspace differs from the registered workspace")
	}
	b := req.SessionBinding
	if (spec.Session.Mode == domain.SessionModeResume) != (b != nil) || b != nil &&
		(b.State != domain.SessionBindingActive || b.ContextID != req.Task.ID || b.AgentID != req.Task.TargetAgentID || b.BackendID != spec.BackendID || !validACPID(b.ProviderSessionID)) {
		return nil, domain.ErrConflict("AGY ACP requires the exact planned session binding")
	}
	expected := spec.Network.RuntimeIdentity
	if expected.IsZero() {
		expected = a.base.config.RuntimeIdentity
	}
	changed, err := a.VerifyRuntimeIdentity(ctx, expected)
	if err != nil {
		return nil, err
	}
	if changed {
		if err := runtimenetwork.EmitExecutableChangeWarning(ctx, sink); err != nil {
			return nil, err
		}
	}
	env, err := a.base.environment(spec.Network)
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active != nil || a.closed {
		return nil, errors.New("AGY ACP is busy or closed")
	}
	if a.agentID != "" {
		if a.agentID != req.RunAttempt.AgentID {
			return nil, domain.ErrConflict("AGY ACP Worker identity mismatch")
		}
		env = append(env, "OPENAGENTX_AGENT_ID="+a.agentID)
		if a.socket == "" {
			env = append(env, "OPENAGENTX_ASK_TRANSPORT=unavailable")
		} else {
			env = append(env, "OPENAGENTX_SOCKET_PATH="+a.socket)
		}
	}
	deadlineCtx, stop := context.WithDeadline(ctx, deadline)
	turnCtx, cancel := context.WithCancelCause(deadlineCtx)
	h := &acpTurn{ctx: turnCtx, cancel: cancel, done: make(chan struct{}), req: req, sink: sink, approvals: make(chan acpDecision, 1)}
	p := a.takeIdle()
	a.active = h
	go func() {
		defer stop()
		if p != nil && (changed || !p.alive() || p.dir != dir || !slices.Equal(p.env, env)) {
			_ = p.close()
			p = nil
		}
		h.run(a, p, dir, env)
	}()
	return h, nil
}

// Caller holds mu. A timer for a previous lease must not close a transport
// already checked out by a later turn.
func (a *ACPAdapter) takeIdle() *acpProcess {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	p := a.idle
	a.idle = nil
	return p
}

func (a *ACPAdapter) release(h *acpTurn, p *acpProcess) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p != nil {
		if !a.closed && p.alive() {
			a.idle = p
			var timer *time.Timer
			timer = time.AfterFunc(acpIdleTime, func() {
				a.mu.Lock()
				defer a.mu.Unlock()
				if a.timer == timer {
					_ = a.takeIdle().close()
				}
			})
			a.timer = timer
		} else {
			_ = p.close()
		}
	}
	a.active = nil
	close(h.done)
}

func (a *ACPAdapter) Close() error {
	a.mu.Lock()
	a.closed = true
	h, p := a.active, a.takeIdle()
	a.mu.Unlock()
	if h != nil {
		h.cancel(context.Canceled)
		<-h.done
	}
	if p != nil {
		return p.close()
	}
	return nil
}

var _ openruntime.AgentRuntimeAdapter = (*ACPAdapter)(nil)
