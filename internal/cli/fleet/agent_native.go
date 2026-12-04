package fleet

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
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
		session, err := workspace.CurrentSession(ctx)
		if err != nil {
			return err
		}
		jumped, err := overview.JumpToExistingNative(ctx, deps.Tmux, pane, o.id, o.paths.socket, o.paths.credentials, o.paths.workerDir)
		if err != nil || jumped {
			return err
		}
		if session == fleetmodel.SessionName {
			req.StartInPane, err = workspace.PrepareNativeStart(ctx, o.id)
			if err != nil {
				return err
			}
		}
	}
	return deps.OpenNative(ctx, req)
}
