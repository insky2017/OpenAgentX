package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
	runtimenetwork "openagentx/internal/runtime/network"
)

const AdapterID = "codex-app-server"

// DefaultTimeout leaves normal Codex work running until completion or cancellation.
// A positive explicit timeout remains authoritative for each frozen Run.
const DefaultTimeout time.Duration = 0

type Config struct {
	AgentID         string
	ControlSocket   string
	DiscoverModels  bool
	Binary          string
	WorkingDir      string
	Models          []string
	Timeout         time.Duration
	Environment     []string
	Network         domain.NetworkPolicy
	RuntimeIdentity domain.RuntimeIdentity
	Endpoint        string
	ThreadID        string
	HandoffFile     string
	StateDir        string
}

// SessionState is private worker-owned handoff metadata, never public output.
type SessionState struct {
	InitialThreadID     string            `json:"initial_thread_id,omitempty"`
	InitialStartPending bool              `json:"initial_start_pending,omitempty"`
	AgentID             string            `json:"agent_id,omitempty"`
	JoinedThreadID      string            `json:"joined_thread_id,omitempty"`
	Endpoint            string            `json:"endpoint"`
	ThreadID            string            `json:"thread_id"`
	TurnID              string            `json:"turn_id,omitempty"`
	TaskID              string            `json:"task_id,omitempty"`
	RunID               string            `json:"run_id,omitempty"`
	InputSHA256         string            `json:"input_sha256,omitempty"`
	State               string            `json:"state"`
	PID                 int               `json:"pid,omitempty"`
	ProcessStart        uint64            `json:"process_start,omitempty"`
	RecoveryChildren    []processIdentity `json:"recovery_children,omitempty"`
	RecoveryProbeFailed bool              `json:"recovery_probe_failed,omitempty"`
	Recovery            *RecoveryReceipt  `json:"last_recovery,omitempty"`
	UpdatedAt           time.Time         `json:"updated_at"`
}

type Adapter struct {
	publishedVersion int64
	observerDelivery sync.Mutex
	joinedID         string
	observation      threadWatch
	modelEfforts     map[string][]string
	catalogLoaded    bool
	mu               sync.Mutex
	config           Config
	client           *RPCClient
	process          *exec.Cmd
	processIdentity  processIdentity
	processDone      chan error
	processLog       *os.File
	listener         *socketLease
	endpoint         string
	state            SessionState
	active           *turnHandle
	starting         bool
	closed           bool
	unresolved       bool
	handoff          string
	handoffUsed      bool
}

func NewAdapter(config Config) (*Adapter, error) {
	if config.Binary == "" {
		config.Binary = "codex"
	}
	if _, err := exec.LookPath(config.Binary); err != nil {
		return nil, fmt.Errorf("Codex binary unavailable: %w", err)
	}
	if len(config.Models) == 0 {
		return nil, domain.ErrInvalidInput("Codex Adapter requires at least one model")
	}
	for _, m := range config.Models {
		if err := domain.ValidateIdentifier("Codex model", m); err != nil {
			return nil, err
		}
	}
	if config.Timeout < 0 {
		return nil, domain.ErrInvalidInput("Codex timeout cannot be negative; zero means no execution deadline")
	}
	if config.WorkingDir == "" {
		config.WorkingDir, _ = os.Getwd()
	}
	if config.StateDir == "" {
		base, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		base = filepath.Join(base, ".local", "state", "openagentx", "codex")
		if err = os.MkdirAll(base, 0700); err != nil {
			return nil, err
		}
		config.StateDir, err = os.MkdirTemp(base, "worker-")
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(config.StateDir, 0700); err != nil {
		return nil, err
	}
	if config.Endpoint != "" && !config.Network.IsZero() && config.Network.Mode != domain.NetworkInherit {
		return nil, domain.ErrUnsupportedCapability
	}
	var handoff string
	if config.HandoffFile != "" {
		info, err := os.Stat(config.HandoffFile)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return nil, errors.New("Codex handoff must be a regular file no larger than 1 MiB")
		}
		data, err := os.ReadFile(config.HandoffFile)
		if err != nil {
			return nil, err
		}
		handoff = string(data)
	}
	a := &Adapter{joinedID: config.ThreadID, config: config, endpoint: config.Endpoint, handoff: handoff}
	raw, err := os.ReadFile(a.StatePath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read Codex admission state: %w", err)
	}
	if err == nil {
		var saved SessionState
		if json.Unmarshal(raw, &saved) != nil {
			return nil, errors.New("invalid persisted Codex admission state")
		}
		switch saved.State {
		case "uncertain", "running", "starting", "idle", "closed", "restored_unconfirmed":
		default:
			return nil, errors.New("unknown persisted Codex admission state")
		}
		if saved.State == "uncertain" || saved.State == "running" || saved.State == "starting" {
			a.unresolved = true
			saved.State = "uncertain"
		} else {
			saved.State = "restored_unconfirmed"
			saved.Endpoint = config.Endpoint
			saved.PID = 0
			saved.ProcessStart = 0
		}
		a.state = saved
		if a.joinedID == "" {
			a.joinedID = saved.JoinedThreadID
			if a.joinedID == "" {
				a.joinedID = saved.ThreadID
			}
		}
	}
	return a, nil
}

func (a *Adapter) Descriptor(ctx context.Context) (openruntime.AdapterDescriptor, error) {
	a.mu.Lock()
	discover := a.config.DiscoverModels && !a.catalogLoaded && !a.unresolved
	a.mu.Unlock()
	if discover {
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		a.mu.Lock()
		err := a.ensureLocked(probeCtx)
		client := a.client
		a.mu.Unlock()
		if err != nil {
			return openruntime.AdapterDescriptor{}, err
		}
		if err := a.loadModelCatalog(probeCtx, client); err != nil {
			return openruntime.AdapterDescriptor{}, err
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	modes := []string{"inherit", "direct"}
	if isDaemonEndpoint(a.config.Endpoint) {
		modes = modes[:1]
	}
	return openruntime.AdapterDescriptor{AdapterID: AdapterID, BackendType: "codex", Version: "1", SessionHandoff: true, LaunchProtocol: "app-server", Models: append([]string(nil), a.config.Models...), ModelReasoningEfforts: cloneModelEfforts(a.modelEfforts),
		ReasoningModes: []domain.ReasoningMode{domain.ReasoningBackendDefault, domain.ReasoningEffort}, SessionModes: []domain.SessionMode{domain.SessionModeNew, domain.SessionModeResume},
		Steer: openruntime.SteerNative, Approval: openruntime.ApprovalNative, Cancel: openruntime.CancelNative, Permissions: []string{"never", "on-request"}, Sandboxes: []string{"read-only", "workspace-write", "danger-full-access"},
		NetworkModes: modes, Streams: true, MaxConcurrency: 1, DefaultTimeout: a.config.Timeout, BackendOptionsJSON: json.RawMessage(`{"type":"object","additionalProperties":false}`), RuntimeIdentity: a.config.RuntimeIdentity}, nil
}

func (a *Adapter) Validate(_ context.Context, s domain.ExecutionSpec) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := s.ValidateShape(); err != nil {
		return err
	}
	if s.AdapterID != AdapterID || (s.Session.Mode != domain.SessionModeNew && s.Session.Mode != domain.SessionModeResume) {
		return domain.ErrUnsupportedCapability
	}
	found := false
	for _, m := range a.config.Models {
		found = found || m == s.Model
	}
	if !found {
		return domain.ErrUnsupportedCapability
	}
	if s.Reasoning.Mode != domain.ReasoningBackendDefault && s.Reasoning.Mode != domain.ReasoningEffort {
		return domain.ErrUnsupportedCapability
	}
	if s.Reasoning.Mode == domain.ReasoningEffort && a.catalogLoaded && !slices.Contains(a.modelEfforts[s.Model], s.Reasoning.Value) {
		return domain.ErrUnsupportedCapability
	}
	if s.Reasoning.Mode == domain.ReasoningEffort && !a.catalogLoaded {
		switch s.Reasoning.Value {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		default:
			return domain.ErrUnsupportedCapability
		}
	}
	if s.ApprovalPolicy != "" && s.ApprovalPolicy != "never" && s.ApprovalPolicy != "on-request" {
		return domain.ErrUnsupportedCapability
	}
	if s.Sandbox != "" && s.Sandbox != "read-only" && s.Sandbox != "workspace-write" && s.Sandbox != "danger-full-access" {
		return domain.ErrUnsupportedCapability
	}
	if s.Budget.MaxTokens != 0 {
		return domain.ErrUnsupportedCapability
	}
	if len(s.BackendOptions) > 0 && string(s.BackendOptions) != "{}" && string(s.BackendOptions) != "null" {
		return domain.ErrUnsupportedCapability
	}
	return nil
}

func (a *Adapter) Health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	a.mu.Lock()
	cfg := a.config
	a.mu.Unlock()
	env, err := runtimenetwork.Environment(append(os.Environ(), cfg.Environment...), cfg.Network, AdapterID, cfg.Binary)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, cfg.Binary, "--version")
	cmd.Dir = cfg.WorkingDir
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Codex version probe: %w", err)
	}
	a.mu.Lock()
	if err = a.ensureLocked(ctx); err != nil {
		a.mu.Unlock()
		return err
	}
	if a.state.State == "" {
		a.state.State = "idle"
	}
	client := a.client
	joinedID := a.joinedID
	if joinedID != "" {
		if err = a.observeJoinedLocked(ctx, nil); err != nil {
			a.mu.Unlock()
			return err
		}
		if client.daemonPID > 0 && a.state.State == "restored_unconfirmed" && a.observation.status == "idle" {
			a.state.State = "idle"
		}
	}
	err = a.writeStateLocked()
	a.mu.Unlock()
	if err != nil {
		return err
	}
	if cfg.DiscoverModels {
		if err := a.loadModelCatalog(ctx, client); err != nil {
			return err
		}
	}
	if joinedID != "" {
		_, err = joinedStatus(ctx, client, joinedID)
		return err
	}
	return nil
}
func (a *Adapter) VerifyRuntimeIdentity(ctx context.Context, expected domain.RuntimeIdentity) (bool, error) {
	if expected.IsZero() && a.config.RuntimeIdentity.IsZero() {
		return false, nil
	}
	return runtimenetwork.VerifyRuntimeIdentity(ctx, expected, a.config.Binary, "")
}
func (a *Adapter) Endpoint() string    { a.mu.Lock(); defer a.mu.Unlock(); return a.endpoint }
func (a *Adapter) StatePath() string   { return filepath.Join(a.config.StateDir, "state.json") }
func (a *Adapter) ThreadID() string    { a.mu.Lock(); defer a.mu.Unlock(); return a.joinedID }
func (a *Adapter) State() SessionState { a.mu.Lock(); defer a.mu.Unlock(); return a.state }

func (a *Adapter) ApplyNetworkPolicy(p domain.NetworkPolicy) error {
	if _, err := runtimenetwork.Environment(nil, p, AdapterID, a.config.Binary); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if reflect.DeepEqual(p, a.config.Network) {
		return nil
	}
	if sameNetworkEnvironment(p, a.config.Network, a.config.Binary) {
		a.config.Network = p
		return nil
	}
	if a.unresolved {
		return errors.New("Codex prior turn is unresolved; network changes require explicit recovery")
	}
	if a.config.Endpoint != "" {
		return errors.New("external Codex app-server cannot inherit a changed worker network environment")
	}
	if a.active != nil || a.starting || a.observation.status == "active" {
		return errors.New("cannot change Codex network policy during an active turn")
	}
	a.stopLocked()
	a.config.Network = p
	return nil
}
func (a *Adapter) InheritNetworkEnvironment() ([]string, error) {
	return a.networkEnvironment(domain.NetworkInherit)
}

func (a *Adapter) networkEnvironment(mode domain.NetworkMode) ([]string, error) {
	a.mu.Lock()
	cfg, client, process := a.config, a.client, a.process
	a.mu.Unlock()
	if cfg.Network.Mode == "" {
		cfg.Network.Mode = domain.NetworkInherit
	}
	if cfg.Network.Mode != mode {
		return nil, domain.ErrUnsupportedCapability
	}
	if cfg.Endpoint == "" {
		if process != nil {
			// Use the actual launch environment rather than reconstructing
			// it from potentially changed Worker environment variables.
			return slices.Clone(process.Env), nil
		}
		return runtimenetwork.Environment(append(os.Environ(), cfg.Environment...), cfg.Network, AdapterID, cfg.Binary)
	}
	// A shared daemon is not our child. Never use Worker proxy settings to
	// attest to a different process. Read only from the verified Unix peer.
	if client == nil || client.daemonPID <= 0 || mode != domain.NetworkInherit {
		return nil, domain.ErrUnsupportedCapability
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", client.daemonPID))
	if err != nil {
		return nil, domain.ErrUnsupportedCapability
	}
	select {
	case <-client.Done():
		return nil, domain.ErrAgentNotReady
	default:
	}
	env := []string{"OPENAGENTX_CODEX_DAEMON_ENDPOINT=" + cfg.Endpoint}
	for _, entry := range strings.Split(string(raw), "\x00") {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "OPENAI_BASE_URL", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE":
			env = append(env, entry)
		}
	}
	return env, nil
}

func (a *Adapter) NetworkProbeEnvironment(ctx context.Context, mode domain.NetworkMode) ([]string, string, error) {
	a.mu.Lock()
	client, joined := a.client, a.joinedID
	a.mu.Unlock()
	if client == nil {
		return nil, "", domain.ErrAgentNotReady
	}
	// Health reads the joined thread. For an unjoined server require a fresh
	// protocol response even if the initial handshake is already cached.
	if joined == "" {
		var response struct {
			Data []struct {
				Model string `json:"model"`
			} `json:"data"`
		}
		if err := client.Call(ctx, "model/list", map[string]any{"limit": 1}, &response); err != nil || len(response.Data) == 0 || response.Data[0].Model == "" {
			return nil, "", domain.ErrAgentNotReady
		}
	}
	env, err := a.networkEnvironment(mode)
	return env, runtimenetwork.CodexEndpoint(env), err
}

func (a *Adapter) CloneForNetworkProbe(p domain.NetworkPolicy) (openruntime.AgentRuntimeAdapter, error) {
	a.mu.Lock()
	cfg := a.config
	a.mu.Unlock()
	if !isDaemonEndpoint(cfg.Endpoint) {
		cfg.Endpoint = ""
	}
	cfg.ThreadID = ""
	cfg.StateDir = ""
	cfg.HandoffFile = ""
	cfg.Network = p
	return NewAdapter(cfg)
}

func (a *Adapter) ensureLocked(ctx context.Context) error {
	if a.closed {
		return errors.New("Codex Adapter is closed")
	}
	if a.unresolved {
		return errors.New("Codex prior turn is unresolved; explicit recovery is required before new execution")
	}
	if a.client != nil {
		select {
		case <-a.client.Done():
			a.client.Close()
			a.client = nil
		default:
			return nil
		}
	}
	if a.process != nil && !identityAlive(a.processIdentity) {
		a.stopLocked()
	}
	if a.config.Endpoint == "" && a.process == nil {
		if err := a.startServerLocked(); err != nil {
			return err
		}
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var last error
	for {
		if a.listener != nil {
			last = VerifyManagedSocket(dialCtx, a.config.StateDir, a.endpoint, a.processIdentity.PID)
			if last == nil {
				a.listener.node, last = os.Lstat(a.listener.path)
				if last == nil {
					a.listener.backing, a.listener.backingNode, last = socketBacking(a.listener.path, a.listener.node)
				}
			}
		}
		if a.listener == nil || last == nil {
			client, err := DialRPC(dialCtx, a.endpoint)
			if err == nil {
				if err = client.Initialize(dialCtx, "openagentx_worker"); err == nil {
					a.client = client
					return nil
				}
				client.Close()
			}
			last = err
		}
		if a.process != nil && !identityAlive(a.processIdentity) {
			a.stopLocked()
			return fmt.Errorf("Codex app-server exited before reconnect: %w", last)
		}
		select {
		case <-dialCtx.Done():
			// A live app-server may still own a foreground turn.
			return fmt.Errorf("Codex app-server unavailable: %w", last)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (a *Adapter) startServerLocked() error {
	env, err := runtimenetwork.Environment(append(os.Environ(), a.config.Environment...), a.config.Network, AdapterID, a.config.Binary)
	if err != nil {
		return err
	}
	// Worker sockets share CODEX_HOME with the user's daemon. Keep the saved
	// Remote Control preference from enrolling this local server as another host.
	env = append(env, "CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED=1")
	listener, err := acquireSocket(a.config.StateDir)
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(a.config.StateDir, "app-server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		listener.release()
		return err
	}
	endpoint := "unix://" + listener.path
	args := []string{"app-server", "--listen", endpoint}
	if a.config.AgentID != "" {
		// The environment carries a live context path, not a startup Task ID.
		// Explicit shell policy overrides also cover tools launched after Codex
		// shell snapshots and across later turns of this same app-server.
		values := map[string]string{"OPENAGENTX_AGENT_ID": a.config.AgentID, "OPENAGENTX_TASK_CONTEXT": a.StatePath(), "OPENAGENTX_ACTIVE_TASK_ID": "", "OPENAGENTX_SOCKET_PATH": a.config.ControlSocket, "OPENAGENTX_ASK_TRANSPORT": ""}
		if a.config.ControlSocket == "" {
			values["OPENAGENTX_ASK_TRANSPORT"] = "unavailable"
		}
		for key, value := range values {
			env = append(env, key+"="+value)
			args = append(args, "-c", "shell_environment_policy.set."+key+"="+strconv.Quote(value))
		}
	}
	cmd := exec.Command(a.config.Binary, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = a.config.WorkingDir, env, log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err = cmd.Start(); err != nil {
		log.Close()
		listener.release()
		return err
	}
	identity, _, err := readIdentity(cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		log.Close()
		listener.release()
		return err
	}
	a.listener, a.endpoint, a.processLog = listener, endpoint, log
	a.process, a.processIdentity = cmd, identity
	done := make(chan error, 1)
	a.processDone = done
	go func() { done <- cmd.Wait() }()
	return nil
}

func (a *Adapter) stopLocked() {
	var tracker *processTracker
	if a.process != nil && a.process.Process != nil {
		tracker = newProcessTracker(a.processIdentity)
		if a.active != nil && a.active.processes != nil {
			tracker = a.active.processes
		}
		tracker.capture()
	}
	if a.client != nil {
		a.client.Close()
		a.client = nil
	}
	if a.process != nil && a.process.Process != nil {
		_ = signalIdentity(a.processIdentity, syscall.SIGTERM)
		select {
		case <-a.processDone:
		case <-time.After(5 * time.Second):
			_ = signalIdentity(a.processIdentity, syscall.SIGKILL)
			<-a.processDone
		}
		a.process = nil
	}
	if tracker != nil {
		_, _ = tracker.stop()
	}
	if a.processLog != nil {
		a.processLog.Close()
		a.processLog = nil
	}
	if a.listener != nil {
		a.listener.release()
		a.listener = nil
	}
}
func (a *Adapter) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	a.stopLocked()
	if a.unresolved {
		a.state.State = "uncertain"
	} else {
		a.state.State = "closed"
	}
	return a.writeStateLocked()
}

func sameNetworkEnvironment(left, right domain.NetworkPolicy, binary string) bool {
	lmode, rmode := left.Mode, right.Mode
	if lmode == "" {
		lmode = domain.NetworkInherit
	}
	if rmode == "" {
		rmode = domain.NetworkInherit
	}
	if lmode != rmode {
		return false
	}
	base := os.Environ()
	l, le := runtimenetwork.Environment(base, left, AdapterID, binary)
	r, re := runtimenetwork.Environment(base, right, AdapterID, binary)
	return le == nil && re == nil && reflect.DeepEqual(l, r)
}

func sameExecutionNetworkPolicy(frozen, installed domain.NetworkPolicy) bool {
	// The daemon deliberately omits the fresh probe receipt from the frozen
	// execution projection. Compare all execution and authorization fields.
	if frozen.Mode == domain.NetworkInherit && installed.Mode == domain.NetworkInherit && frozen.InheritEvidence == "" {
		installed.InheritEvidence = ""
	}
	return reflect.DeepEqual(frozen, installed)
}
func (a *Adapter) writeStateLocked() error {
	a.state.AgentID = a.config.AgentID
	if !a.unresolved {
		a.state.JoinedThreadID = a.joinedID
		a.state.Endpoint = a.endpoint
	}
	a.state.UpdatedAt = time.Now().UTC()
	if a.process != nil && a.process.Process != nil {
		a.state.PID = a.process.Process.Pid
		a.state.ProcessStart = a.processIdentity.StartTime
	} else if !a.unresolved && a.client != nil && a.client.daemonPID > 0 {
		a.state.PID = a.client.daemonPID
		a.state.ProcessStart = 0
	}
	data, err := json.MarshalIndent(a.state, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(a.StatePath()), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(a.StatePath()), ".codex-session-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(name, a.StatePath()); err != nil {
		return err
	}
	if a.state.TaskID != "" {
		if err = domain.ValidateIdentifier("task id", a.state.TaskID); err != nil {
			return err
		}
		dir := filepath.Join(a.config.StateDir, "tasks")
		if err = os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		taskFile, err := os.CreateTemp(dir, ".task-")
		if err != nil {
			return err
		}
		tmp := taskFile.Name()
		defer os.Remove(tmp)
		if _, err = taskFile.Write(data); err != nil {
			taskFile.Close()
			return err
		}
		if err = taskFile.Sync(); err != nil {
			taskFile.Close()
			return err
		}
		if err = taskFile.Close(); err != nil {
			return err
		}
		return os.Rename(tmp, filepath.Join(dir, a.state.TaskID+".json"))
	}
	return nil
}

type threadResponse struct {
	Model    string          `json:"model"`
	Effort   string          `json:"reasoningEffort"`
	CWD      string          `json:"cwd"`
	Approval json.RawMessage `json:"approvalPolicy"`
	Sandbox  sandboxSettings `json:"sandbox"`
	Thread   struct {
		ID     string `json:"id"`
		CWD    string `json:"cwd"`
		Status struct {
			Type  string   `json:"type"`
			Flags []string `json:"activeFlags"`
		} `json:"status"`
		Turns []providerTurn `json:"turns"`
	} `json:"thread"`
}
type providerTurn struct {
	ItemsView string          `json:"itemsView"`
	ID        string          `json:"id"`
	Status    string          `json:"status"`
	Items     []providerItem  `json:"items"`
	Error     json.RawMessage `json:"error"`
}
type providerInput struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type providerItem struct {
	ClientID  string          `json:"clientId"`
	Content   []providerInput `json:"content"`
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Text      string          `json:"text"`
	Phase     string          `json:"phase"`
	ProcessID string          `json:"processId"`
	ExitCode  *int            `json:"exitCode"`
}

func (a *Adapter) StartTurn(ctx context.Context, request openruntime.TurnRequest, sink openruntime.EventSink) (openruntime.TurnHandle, error) {
	if err := a.Validate(ctx, request.Execution.Spec); err != nil {
		return nil, err
	}
	if request.Execution.Spec.Session.ForceNew && request.SessionBinding != nil {
		return nil, errors.New("a fresh session cannot resume an existing Task binding")
	}
	if request.Execution.Spec.Session.ForceNew {
		// The daemon has already published pending_task_id. A direct view
		// opened afterwards checks that value under its read lock; an older
		// direct view still holds its read lock and rejects this handoff.
		if err := CheckHandoffView(a.config.StateDir); err != nil {
			return &finishedHandle{result: openruntime.TurnResult{Status: openruntime.TurnResultFailed, Error: err.Error(), SideEffectsKnown: true}}, nil
		}
	}
	expected := request.Execution.Spec.Network.RuntimeIdentity
	if expected.IsZero() {
		expected = a.config.RuntimeIdentity
	}
	changed, err := a.VerifyRuntimeIdentity(ctx, expected)
	if err != nil {
		return nil, err
	}
	if changed {
		if err = runtimenetwork.EmitExecutableChangeWarning(ctx, sink); err != nil {
			return nil, err
		}
	}
	var deadline time.Time
	if request.Execution.Spec.Timeout > 0 {
		deadline = time.Now().Add(request.Execution.Spec.Timeout)
	}
	if frozen := request.Execution.DeadlineAt; !frozen.IsZero() && (deadline.IsZero() || frozen.Before(deadline)) {
		deadline = frozen
	}
	var turnCtx context.Context
	var cancel context.CancelFunc
	if deadline.IsZero() {
		turnCtx, cancel = context.WithCancel(ctx)
	} else {
		turnCtx, cancel = context.WithDeadline(ctx, deadline)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	fail := func(err error) (openruntime.TurnHandle, error) { cancel(); return nil, err }
	if a.state.InitialStartPending || a.state.InitialThreadID != "" {
		return fail(errors.New("initial session publication is unresolved; explicit open/reconciliation required"))
	}
	if a.active != nil || a.starting {
		return fail(errors.New("Codex worker already owns an active turn"))
	}
	a.starting = true
	defer func() { a.starting = false }()
	policy := request.Execution.Spec.Network
	if !policy.IsZero() && !sameExecutionNetworkPolicy(policy, a.config.Network) {
		return fail(errors.New("Codex execution network policy differs from installed host policy"))
	}
	if err = a.ensureLocked(turnCtx); err != nil {
		return fail(err)
	}
	cwd := a.config.WorkingDir
	if request.Execution.AgentInput != nil && request.Execution.AgentInput.WorkspaceRoot != "" {
		cwd = request.Execution.AgentInput.WorkspaceRoot
	}
	tid := ""
	source := "new"
	if request.SessionBinding != nil {
		tid = request.SessionBinding.ProviderSessionID
		source = "resume"
	} else if a.joinedID != "" && !request.Execution.Spec.Session.ForceNew {
		tid = a.joinedID
		source = "joined"
	}
	if tid == "" && request.Execution.Spec.Session.Mode == domain.SessionModeResume {
		return fail(openruntime.ErrSessionUnsupported)
	}
	params := map[string]any{"cwd": cwd, "model": request.Execution.Spec.Model}
	if v := request.Execution.Spec.ApprovalPolicy; v != "" {
		params["approvalPolicy"] = v
	}
	if v := request.Execution.Spec.Sandbox; v != "" {
		params["sandbox"] = v
	}
	if input := request.Execution.AgentInput; input != nil {
		params["developerInstructions"] = input.InstructionsContent
	}
	method := "thread/start"
	if tid != "" {
		method = "thread/resume"
		params["threadId"] = tid
	}
	// Start collecting configuration notifications before the initial snapshot.
	a.client.enableSettingsTracking()
	var thread threadResponse
	if tid != "" && tid == a.joinedID {
		if err = a.observeJoinedLocked(turnCtx, nil); err != nil {
			return fail(err)
		}
		err = a.callUnlocked(turnCtx, "thread/read", map[string]any{"threadId": tid, "includeTurns": false}, &thread)
	} else {
		if method == "thread/resume" {
			params["excludeTurns"] = true
		}
		err = a.callUnlocked(turnCtx, method, params, &thread)
	}
	if err != nil {
		return fail(err)
	}
	if thread.Thread.ID == "" || tid != "" && thread.Thread.ID != tid {
		return fail(errors.New("Codex response omitted or changed the requested thread id"))
	}
	tid = thread.Thread.ID
	frozen := frozenFor(cwd, request.Execution.Spec)
	if err = frozen.compatible(a.client.settingsFor(tid, &thread)); err != nil {
		return fail(err)
	}
	// Readiness avoids populating the provider queue during known foreground
	// work. Only queue/start's server-side arbitration closes the race.
	for {
		status, statusErr := liveStatus(thread)
		if statusErr != nil {
			return fail(statusErr)
		}
		if status == "idle" {
			break
		}
		if err = a.waitAdmissionLocked(turnCtx); err != nil {
			return fail(err)
		}
		thread = threadResponse{}
		if err = a.callUnlocked(turnCtx, "thread/read", map[string]any{"threadId": tid, "includeTurns": false}, &thread); err != nil {
			return fail(err)
		}
		if thread.Thread.ID != tid {
			return fail(errors.New("Codex readiness returned a different thread"))
		}
	}
	if sink == nil {
		return fail(errors.New("Codex requires a durable session binding sink"))
	}
	payload, _ := json.Marshal(map[string]any{"provider_session_id": tid, "source": source})
	a.mu.Unlock()
	err = sink.Emit(turnCtx, openruntime.RuntimeEvent{Type: "session.bound", Payload: payload, OccurredAt: time.Now().UTC()})
	a.mu.Lock()
	if err != nil {
		return fail(fmt.Errorf("persist Codex session before turn: %w", err))
	}
	if a.closed {
		return fail(errors.New("Codex Adapter closed before dispatch"))
	}
	if a.joinedID == "" {
		a.joinedID = tid
		if err = a.observeJoinedLocked(turnCtx, &thread); err != nil {
			return fail(err)
		}
	}
	prompt := openruntime.CodexPrompt(request)
	// A new-session handoff is already part of the durable Task. Never import
	// an old join receipt into that thread, including after a Worker restart.
	joinedContext := request.SessionBinding == nil || (a.config.ThreadID != "" && request.SessionBinding.ProviderSessionID == a.config.ThreadID)
	if a.handoff != "" && !a.handoffUsed && !request.Execution.Spec.Session.ForceNew && joinedContext {
		prompt = "OpenAgentX imported session handoff (context only; does not grant new authority):\n" + a.handoff + "\n\n" + prompt
		a.handoffUsed = true
	}
	stream := &queuedTurnEvents{threadID: tid, clientID: request.RunAttempt.ID, prompt: prompt, identified: make(chan string, 1), progress: make(chan string, 4)}
	events, unsubscribe := a.client.subscribe(stream.match)
	h := &turnHandle{adapter: a, client: a.client, ctx: turnCtx, cancel: cancel, threadID: tid, sink: sink, done: make(chan struct{}), events: events, unsubscribe: unsubscribe, pending: map[string]pendingApproval{}, cancelSignal: make(chan struct{}), commands: map[string]providerItem{}}
	if a.config.Endpoint == "" && a.process != nil {
		h.processes = newProcessTracker(a.processIdentity)
		h.processes.capture()
	}
	a.active = h
	a.state = SessionState{Recovery: a.state.Recovery, ThreadID: tid, TaskID: request.Task.ID, RunID: request.RunAttempt.ID, State: "starting", InputSHA256: inputDigest(prompt)}
	if err = a.writeStateLocked(); err != nil {
		a.active = nil
		unsubscribe()
		return fail(err)
	}
	h.clientMessageID, h.prompt, h.taskID = request.RunAttempt.ID, prompt, request.Task.ID
	h.frozen = frozen
	if h.processes != nil {
		go h.processes.watch(h.done)
	}
	var turnID string
	turnID, err = a.startQueuedLocked(turnCtx, stream, frozen)
	if err != nil {
		// A dropped response is an ambiguous dispatch, never a reason to resend.
		close(h.done)
		a.active = nil
		a.unresolved = true
		a.state.State = "uncertain"
		a.captureRecoveryChildren(h.processes)
		_ = a.writeStateLocked()
		unsubscribe()
		kind := openruntime.TerminationRuntimeFailure
		switch {
		case errors.Is(turnCtx.Err(), context.DeadlineExceeded):
			kind = openruntime.TerminationExecutionDeadline
		case errors.Is(turnCtx.Err(), context.Canceled):
			kind = openruntime.TerminationWorkerShutdown
		default:
			select {
			case <-h.client.Done():
				kind = openruntime.TerminationRuntimeDisconnected
			default:
			}
		}
		cancel()
		return &finishedHandle{result: openruntime.TurnResult{Status: openruntime.TurnResultUncertain, Termination: openruntime.NewTermination(kind, time.Now()), ProviderSessionID: tid, Error: "Codex queued dispatch could not be verified; do not retry automatically"}, err: err}, nil
	}
	h.turnID = turnID
	a.state.TurnID = h.turnID
	// Remain starting until the first matching input is acknowledged.
	if err = a.writeStateLocked(); err != nil {
		h.initialError = err
	}
	go h.collect()
	return h, nil
}

// The caller holds admission via starting, but releases the state mutex during
// RPC so heartbeat Health and cancellation observation never wait on the model.
func (a *Adapter) callUnlocked(ctx context.Context, method string, params any, result any) error {
	client := a.client
	if client == nil {
		return errors.New("Codex host is unavailable")
	}
	a.mu.Unlock()
	rpcCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err := client.Call(rpcCtx, method, params, result)
	cancel()
	a.mu.Lock()
	if err != nil {
		return err
	}
	if a.client != client || a.closed {
		return errors.New("Codex host changed during request")
	}
	return nil
}
func threadActive(t threadResponse) bool {
	if t.Thread.Status.Type == "active" {
		return true
	}
	for _, turn := range t.Thread.Turns {
		if turn.Status == "inProgress" {
			return true
		}
	}
	return false
}

var _ openruntime.AgentRuntimeAdapter = (*Adapter)(nil)
var _ openruntime.NetworkPolicyApplier = (*Adapter)(nil)
