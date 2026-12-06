package nativeterminal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"openagentx/internal/runtime/codex"
	"openagentx/internal/worker"
)

func openDirect(ctx context.Context, o Options, backend worker.RuntimeBackendConfig, stateDir string, state engineState, threadID string, viewLock *os.File, checkOnly bool) error {
	if threadID == "" {
		return errors.New("此 Agent 尚无受管会话；首项任务建立 thread 后即可打开原生终端")
	}
	bound := state.JoinedThreadID
	if bound == "" {
		bound = state.ThreadID
	}
	if threadID != bound || state.State == "uncertain" {
		return fmt.Errorf("受管会话状态待核实；运行 openagentx agent recover %s 查看", o.AgentID)
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := codex.VerifyManagedSocket(check, stateDir, state.Endpoint, state.PID); err != nil {
		return fmt.Errorf("无法核实受管 app-server：%w", err)
	}
	rpc, err := codex.DialRPC(check, state.Endpoint)
	if err != nil {
		return err
	}
	if err = rpc.Initialize(check, "openagentx_native_preflight"); err == nil {
		var read struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		err = rpc.Call(check, "thread/read", map[string]any{"threadId": threadID, "includeTurns": false}, &read)
		if err == nil && read.Thread.ID != threadID {
			err = errors.New("app-server 返回了不同的 thread")
		}
	}
	rpc.Close()
	cancel()
	if err != nil {
		return fmt.Errorf("核实受管会话失败：%w", err)
	}
	binary, _ := backend.Options["binary"].(string)
	if binary == "" {
		binary = "codex"
	}
	if checkOnly {
		if _, err := exec.LookPath(binary); err != nil {
			return err
		}
		if dir, _ := backend.Options["working_dir"].(string); dir != "" {
			info, err := os.Stat(dir)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return errors.New("原生终端工作目录无效")
			}
		}
		return nil
	}
	cmd := exec.CommandContext(ctx, binary, "resume", "--remote", state.Endpoint, "--no-alt-screen", threadID)
	cmd.Dir, _ = backend.Options["working_dir"].(string)
	// Keep the publication lock alive if the launching CLI exits first.
	cmd.ExtraFiles = []*os.File{viewLock}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = o.In, o.Out, o.Err
	if o.StartInPane == nil {
		return cmd.Run()
	}
	if cmd.Err != nil {
		return cmd.Err
	}
	if err := o.StartInPane(cmd.Start); err != nil {
		return err
	}
	return cmd.Wait()
}
