// Package nativeterminal opens the official Codex client on the verified Worker
// app-server socket. It does not proxy requests or synthesize runtime events.
package nativeterminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"openagentx/internal/api"
	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/credentialstore"
	"openagentx/internal/domain"
	"openagentx/internal/fleet"
	"openagentx/internal/runtime/codex"
	"openagentx/internal/worker"
)

type Options struct {
	LocalPeer                                  bool
	AgentID, WorkerConfig, Socket, Credentials string
	In                                         io.Reader
	Out, Err                                   io.Writer
	// StartInPane binds the caller's pane around exec.Start after all native checks.
	// Wait happens outside it: a child that exits has already used the binding.
	StartInPane func(start func() error) error
}
type engineState struct {
	JoinedThreadID string `json:"joined_thread_id,omitempty"`
	PID            int    `json:"pid"`
	Endpoint       string `json:"endpoint"`
	ThreadID       string `json:"thread_id"`
	State          string `json:"state"`
}

func readState(path string) (engineState, error) {
	var s engineState
	raw, err := fleet.ReadSecureFile(path, fleet.SecureFileOptions{MaximumBytes: 1 << 20, RequirePrivate: true})
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(raw, &s)
	return s, err
}

func Open(ctx context.Context, o Options) error { return open(ctx, o, false) }

// Check validates the same authority, publication lock and live endpoint as Open,
// without starting a client or modifying a tmux window. Open checks again in the
// destination pane, so this preview never grants authority across a race.
func Check(ctx context.Context, o Options) error { return open(ctx, o, true) }

func open(ctx context.Context, o Options, checkOnly bool) error {
	cfg, err := worker.LoadProcessConfig(o.WorkerConfig)
	if err != nil {
		return err
	}
	if cfg.AgentID != o.AgentID {
		return errors.New("Worker 配置与选定 Agent 不一致")
	}
	if cfg.Transport != domain.WorkerTransportUnix || filepath.Clean(cfg.UnixSocket) != filepath.Clean(o.Socket) {
		return errors.New("原生直连需要此 Worker 登记的本机控制面 socket")
	}
	var backend *worker.RuntimeBackendConfig
	for i := range cfg.RuntimeBackendConfig {
		if cfg.RuntimeBackendConfig[i].AdapterID == "codex-app-server" {
			backend = &cfg.RuntimeBackendConfig[i]
			break
		}
	}
	if backend == nil {
		return errors.New("此 Agent 未配置 Codex；请先使用 agent add --runtime codex")
	}
	stateDir := codexStateDir(o.WorkerConfig, o.AgentID, *backend)
	statePath := filepath.Join(stateDir, "state.json")
	state, err := readState(statePath)
	if err != nil || state.Endpoint == "" {
		return fmt.Errorf("Codex 后台尚未就绪；先运行 openagentx agent resume %s --no-open", o.AgentID)
	}
	lock, err := os.OpenFile(filepath.Join(stateDir, "terminal.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	fi, err := lock.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("无效的原生终端锁")
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("此 Agent 已打开受管原生终端；请返回已有终端或先退出它")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	client, err := consoleclient.NewUnixClient(o.Socket)
	if err != nil {
		return err
	}
	var identity api.CLISessionResponse
	if o.LocalPeer {
		if identity, err = consoleclient.LocalSession(ctx, client); err != nil {
			return err
		}
	} else {
		store, err := credentialstore.New(o.Credentials, credentialstore.Options{})
		if err != nil {
			return err
		}
		probe, err := client.ProbeInstallation(ctx)
		if err != nil {
			return err
		}
		cred, err := store.Load(o.Socket, probe.InstallationID, "")
		if err != nil {
			return fmt.Errorf("请先运行 openagentx console login：%w", err)
		}
		if err = client.UseCredential(ctx, cred.InstallationID, cred.Token); err != nil {
			return err
		}
		if identity, err = client.Session(ctx); err != nil {
			return err
		}
	}
	if !slices.Contains(identity.Principal.Roles, "owner") || !slices.Contains(identity.Principal.Scopes, string(domain.CLIScopeConsoleControl)) {
		return errors.New("原生直连需要本机 owner 和 console.control 权限")
	}
	agents, err := client.ListAgentOptions(ctx)
	if err != nil {
		return err
	}
	organization := ""
	for _, a := range agents {
		if a.AgentID == o.AgentID {
			if checkOnly && a.WorkerStatus != domain.WorkerStatusOnline {
				return errors.New("Worker 尚未在线，未创建原生终端")
			}
			organization = a.OrganizationID
			break
		}
	}
	if organization == "" {
		return errors.New("Agent 尚未在控制台登记")
	}
	if err := codex.GuardNativePublication(lock, true); err != nil {
		return fmt.Errorf("Agent 正在交接会话，请稍后重开原生终端：%w", err)
	}
	current, err := client.ReadAgentSession(ctx, o.AgentID, backend.BackendID)
	if err != nil {
		return err
	}
	if current == nil || current.AgentID != o.AgentID || current.BackendID != backend.BackendID {
		return errors.New("控制面返回了无效的 Agent 会话")
	}
	if current.PendingTaskID != "" {
		return fmt.Errorf("Agent 正在交接新会话（Task %s）；请等待初始化结果后重开终端", current.PendingTaskID)
	}
	return openDirect(ctx, o, *backend, stateDir, state, current.ThreadID, lock, checkOnly)
}
