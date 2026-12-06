package fleet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
	openapi "openagentx/internal/api"
	"openagentx/internal/cli/overview"
	"openagentx/internal/domain"
	fleetmodel "openagentx/internal/fleet"
	"openagentx/internal/nativeterminal"
	"openagentx/internal/worker"
)

// NativeOpenRequest identifies the local Worker and its interactive view.
type NativeOpenRequest = nativeterminal.Options

// A Fleet-created native terminal runs the CLI as the pane's root process.
// A CLI invoked at a shell prompt already has a shell to return to.
func returnNativePaneToShell(o agentOptions, deps Dependencies) {
	pane := os.Getenv("TMUX_PANE")
	if !strings.HasPrefix(pane, "%") || domain.ValidateIdentifier("agent_id", o.id) != nil {
		return
	}
	if _, err := strconv.ParseUint(pane[1:], 10, 64); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	const format = "#{session_name}\t#{window_name}\t#{@openagentx_managed}\t#{@openagentx_agent_id}\t#{pane_index}\t#{pane_pid}\t#{default-shell}"
	output, err := deps.Tmux.Run(ctx, "display-message", "-p", "-t", pane, format)
	prefix := fmt.Sprintf("%s\t%s\t1\t%s\t0\t%d\t", fleetmodel.SessionName, o.id, o.id, os.Getpid())
	shell, matched := strings.CutPrefix(strings.TrimSuffix(output, "\n"), prefix)
	if err != nil || !matched || !filepath.IsAbs(shell) {
		return
	}

	// The native client changes to the configured workspace in its child
	// process. Start the shell there too, retaining the pane cwd as fallback.
	cfg, err := worker.LoadProcessConfig(filepath.Join(o.paths.workerDir, o.id+".yaml"))
	if err == nil && cfg.AgentID == o.id {
		for _, backend := range cfg.RuntimeBackendConfig {
			if backend.AdapterID == "codex-app-server" {
				if dir, ok := backend.Options["working_dir"].(string); ok && dir != "" {
					if err := os.Chdir(dir); err != nil {
						fmt.Fprintf(deps.Err, "无法进入 Agent 工作目录：%v\n", err)
					}
				}
				break
			}
		}
	}
	// Match tmux's default login shell. Exec preserves the pane's PTY, PID
	// and foreground process group after all native locks have been released.
	if err := syscall.Exec(shell, []string{"-" + filepath.Base(shell)}, os.Environ()); err != nil {
		fmt.Fprintf(deps.Err, "无法启动 tmux 默认 shell：%v\n", err)
	}
}

func openAgentNative(ctx context.Context, o agentOptions, deps Dependencies) error {
	if !deps.IsInteractive() {
		return fmt.Errorf("--native requires an interactive TTY")
	}
	if deps.OpenNative == nil {
		return fmt.Errorf("受管原生终端尚未就绪。可运行 openagentx agent open %s --console 查看受管状态", o.id)
	}
	req := NativeOpenRequest{LocalPeer: o.paths.localPeer, AgentID: o.id, WorkerConfig: filepath.Join(o.paths.workerDir, o.id+".yaml"), Socket: o.paths.socket, Credentials: o.paths.credentials, In: deps.In, Out: deps.Out, Err: deps.Err}
	if os.Getenv("TMUX") != "" {
		pane := os.Getenv("TMUX_PANE")
		if !strings.HasPrefix(pane, "%") {
			return fmt.Errorf("cannot identify exact current tmux pane: TMUX_PANE is missing or invalid")
		}
		if _, err := strconv.ParseUint(strings.TrimPrefix(pane, "%"), 10, 64); err != nil {
			return fmt.Errorf("cannot identify exact current tmux pane: TMUX_PANE is invalid")
		}
		if in, ok := deps.In.(*os.File); ok {
			// TMUX_PANE can be inherited by another terminal or a background
			// command. Only the foreground process group on this very PTY
			// may adopt it or switch its attached client.
			path, err := deps.Tmux.Run(ctx, "display-message", "-p", "-t", pane, "#{pane_tty}")
			if err != nil {
				return err
			}
			tty, err := os.Stat(strings.TrimSpace(path))
			stdin, statErr := in.Stat()
			group, groupErr := unix.IoctlGetInt(int(in.Fd()), unix.TIOCGPGRP)
			if err != nil || statErr != nil || !os.SameFile(tty, stdin) || groupErr != nil || group != unix.Getpgrp() {
				return fmt.Errorf("调用终端与当前 tmux pane 的前台进程组不一致，未打开原生终端")
			}
		}
		workspace := fleetmodel.Workspace{Runner: deps.Tmux, CurrentTarget: pane,
			PaneLabel: fleetmodel.NativeTerminalLabel,
			Warn:      func(err error) { fmt.Fprintf(deps.Err, "终端标签告警: %v\n", err) },
		}
		// Only the target window's pane 0 may start in place. In particular,
		// a newly created CLI root must not create another window recursively.
		location, err := deps.Tmux.Run(ctx, "display-message", "-p", "-t", pane, "#{session_name}\t#{window_name}\t#{pane_index}")
		if err != nil {
			return err
		}
		if strings.TrimSpace(location) == fleetmodel.SessionName+"\t"+o.id+"\t0" {
			req.StartInPane, err = workspace.PrepareNativeStart(ctx, o.id)
			if err != nil {
				return err
			}
			return deps.OpenNative(ctx, req)
		}
		jumped, err := overview.JumpToExistingNative(ctx, deps.Tmux, pane, o.id, o.paths.socket, o.paths.credentials, o.paths.workerDir)
		if err != nil || jumped {
			return err
		}
		// Resolve the exact calling client before creating a window.
		if _, err := overview.NativeSourceClient(ctx, deps.Tmux, pane); err != nil {
			return err
		}
	}
	return createAgentNativeWindow(ctx, o, req, deps)
}

func defaultNativeMode(command string, o agentOptions, deps Dependencies, principal openapi.CLIPrincipal) bool {
	return command == "open" && !o.native && !o.web && !o.console && !o.noOpen && deps.IsInteractive() &&
		roleAllowed(principal.Roles, domain.WebRoleOwner) && contains(principal.Scopes, string(domain.CLIScopeConsoleControl)) && localNativeConfigured(o)
}

func localNativeConfigured(o agentOptions) bool {
	cfg, err := worker.LoadProcessConfig(filepath.Join(o.paths.workerDir, o.id+".yaml"))
	if err != nil || cfg.AgentID != o.id || cfg.Transport != domain.WorkerTransportUnix || filepath.Clean(cfg.UnixSocket) != filepath.Clean(o.paths.socket) {
		return false
	}
	for _, backend := range cfg.RuntimeBackendConfig {
		if backend.AdapterID == "codex-app-server" {
			return true
		}
	}
	return false
}

func createAgentNativeWindow(ctx context.Context, o agentOptions, req NativeOpenRequest, deps Dependencies) error {
	pane := ""
	if os.Getenv("TMUX") != "" {
		pane = os.Getenv("TMUX_PANE")
	}
	// Existing destinations are never respawned or overwritten. Outside tmux,
	// use the same native process/profile proof before attaching.
	if pane == "" {
		target, found, err := overview.ExistingNativeTarget(ctx, deps.Tmux, o.id, o.paths.socket, o.paths.credentials, o.paths.workerDir)
		if err != nil {
			return err
		}
		if found {
			return attachNativeTarget(ctx, target, deps)
		}
	}
	// Serialize cooperating creators for this profile without holding the native
	// publication lock while the child starts. Never delete or replace a lock.
	guard, err := os.OpenFile(req.WorkerConfig, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer guard.Close()
	if info, err := guard.Stat(); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("无效的 Worker 配置文件")
	}
	if err := syscall.Flock(int(guard.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("此 Agent 的原生窗口正在创建，请稍后重试")
	}
	if err := nativeterminal.Check(ctx, req); err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err = filepath.EvalSymlinks(binary)
	if err != nil {
		return err
	}
	if err = fleetmodel.ValidateExecutableFile(binary); err != nil {
		return err
	}
	workspace := fleetmodel.Workspace{Runner: deps.Tmux, PaneLabel: fleetmodel.NativeTerminalLabel,
		ConsoleCommand: func(id string) []string {
			return o.paths.authArgs([]string{binary, "agent", "open", id, "--native", "--socket", o.paths.socket,
				"--file", o.paths.manifest, "--worker-dir", o.paths.workerDir, "--db", o.paths.database})
		},
	}
	if _, err := workspace.CreateAgentWindow(ctx, o.id); err != nil {
		return err
	}
	if err := syscall.Flock(int(guard.Fd()), syscall.LOCK_UN); err != nil {
		return err
	}
	// The destination repeats native preflight and publishes its own lock.
	// Wait for verified foreground identity, never infer success from creation.
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var last error
	for {
		if pane != "" {
			jumped, err := overview.JumpToExistingNative(waitCtx, deps.Tmux, pane, o.id, o.paths.socket, o.paths.credentials, o.paths.workerDir)
			if jumped {
				return nil
			}
			last = err
		} else {
			target, found, err := overview.ExistingNativeTarget(waitCtx, deps.Tmux, o.id, o.paths.socket, o.paths.credentials, o.paths.workerDir)
			if err == nil && found {
				return attachNativeTarget(ctx, target, deps)
			}
			last = err
		}
		if err := deps.Wait(waitCtx, 100*time.Millisecond); err != nil {
			return fmt.Errorf("原生窗口已创建但未核实就绪，保留窗口供检查：%w", errors.Join(err, last))
		}
	}
}

func attachNativeTarget(ctx context.Context, target string, deps Dependencies) error {
	args := []string{"attach-session", "-t", target}
	if runner, ok := deps.Tmux.(fleetmodel.ExecRunner); ok && runner.SocketName != "" {
		args = append([]string{"-L", runner.SocketName}, args...)
	}
	cmd := exec.CommandContext(ctx, "tmux", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = deps.In, deps.Out, deps.Err
	return cmd.Run()
}

func prepareNativeTTY(o agentOptions, deps Dependencies) (func(), error) {
	restore := func() {}
	if in, ok := deps.In.(*os.File); ok && term.IsTerminal(int(in.Fd())) {
		fd := int(in.Fd())
		tty, err := term.GetState(fd)
		if err != nil {
			return nil, fmt.Errorf("无法保存调用终端状态：%w", err)
		}
		restore = func() {
			if err := term.Restore(fd, tty); err != nil {
				fmt.Fprintf(deps.Err, "无法恢复调用终端状态：%v\n", err)
			}
		}
	}
	return func() {
		restore()
		if os.Getenv("TMUX") != "" {
			returnNativePaneToShell(o, deps)
		}
	}, nil
}
