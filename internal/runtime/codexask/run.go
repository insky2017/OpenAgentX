// Package codexask runs a single read-only inquiry independently of a Worker's
// app-server, persistent sessions and task queue.
package codexask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"openagentx/internal/domain"
	"openagentx/internal/fleet"
)

type Options struct {
	Binary, Workspace, Role, Model, ReasoningEffort, EnvironmentFile string
	Network                                                          domain.NetworkPolicy
}

const profileName = "oax_ask"

// Run authenticates the model client outside the tool sandbox. Its tools see
// only the system runtime and the registered workspace through the named
// read-only policy. Neither the original nor the temporary auth file is mounted.
func Run(ctx context.Context, opt Options, question string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	job, err := os.MkdirTemp("/tmp", "oax-ask-")
	if err != nil {
		return "", fmt.Errorf("无法创建询问临时目录")
	}
	defer os.RemoveAll(job)
	binary, env, err := prepare(job, opt)
	if err != nil {
		return "", err
	}
	// Both phases select the same profile. The private canary outside the
	// workspace must be invisible, and an ordinary write in the workspace must
	// not be attempted by a production preflight.
	stdout, err := invoke(ctx, binary, env, opt.Workspace, "", []string{
		"sandbox", "--permission-profile", profileName, "-C", opt.Workspace,
		"--", "/bin/sh", "-c", `test -r . && test -x . && test ! -r "$1" && printf oax-read-ready`,
		"oax-read", filepath.Join(job, "canary"),
	})
	if err != nil || string(stdout) != "oax-read-ready" {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("Codex 只读沙箱未通过工作目录与私有文件隔离检查")
	}
	answerPath := filepath.Join(job, "answer")
	args := []string{"exec", "--strict-config", "--ignore-rules", "--ephemeral", "--skip-git-repo-check",
		"-C", opt.Workspace, "-m", opt.Model, "--json", "--color", "never", "-o", answerPath, "-"}
	stdout, err = invoke(ctx, binary, env, opt.Workspace, question, args)
	if err != nil {
		return "", err
	}
	final, err := fleet.ReadSecureFile(answerPath, fleet.SecureFileOptions{MaximumBytes: 256 << 10})
	if err != nil {
		return "", errors.New("Codex 未生成有效的最终答复文件")
	}
	return verifiedAnswer(stdout, final)
}

type limitedOutput struct {
	data bytes.Buffer
	max  int
}

func (out *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > out.max-out.data.Len() {
		return 0, errors.New("Codex 输出超过限制")
	}
	return out.data.Write(p)
}

func invoke(ctx context.Context, binary string, env []string, dir, input string, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env, cmd.Dir, cmd.Stdin = env, dir, strings.NewReader(input)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else {
			return err
		}
	}
	cmd.WaitDelay = 2 * time.Second
	out, diag := &limitedOutput{max: 8 << 20}, &limitedOutput{max: 1 << 20}
	cmd.Stdout, cmd.Stderr = out, diag
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if cmd.ProcessState != nil {
			return nil, fmt.Errorf("Codex 执行失败（退出码 %d），请检查目标模型、网络及只读沙箱", cmd.ProcessState.ExitCode())
		}
		return nil, errors.New("无法启动 Codex 只读执行器")
	}
	return out.data.Bytes(), nil
}

func verifiedAnswer(stream, final []byte) (string, error) {
	bad := errors.New("Codex 返回的事件或最终答复不完整")
	if !utf8.Valid(stream) || !utf8.Valid(final) || len(bytes.TrimSpace(final)) == 0 {
		return "", bad
	}
	// The exec protocol has one thread and one turn per ephemeral inquiry.
	started, active, ended := false, false, false
	var last string
	for _, line := range bytes.Split(bytes.TrimSpace(stream), []byte{'\n'}) {
		var event struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			Item     struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				Output string `json:"aggregated_output"`
				Exit   *int   `json:"exit_code"`
				Status string `json:"status"`
			} `json:"item"`
		}
		if ended || json.Unmarshal(line, &event) != nil {
			return "", bad
		}
		switch event.Type {
		case "thread.started":
			if started || event.ThreadID == "" {
				return "", bad
			}
			started = true
		case "turn.started":
			if !started || active {
				return "", bad
			}
			active = true
		case "item.started", "item.updated", "item.completed":
			if !active || event.Item.Type == "" {
				return "", bad
			}
			if event.Type != "item.completed" {
				continue
			}
			switch event.Item.Type {
			case "agent_message":
				last = strings.TrimSpace(event.Item.Text)
			case "error":
				return "", errors.New("Codex 工具执行失败")
			case "command_execution":
				if event.Item.Exit != nil && *event.Item.Exit != 0 && strings.Contains(event.Item.Output, "bwrap:") {
					return "", errors.New("Codex 的受限工具未能启动")
				}
			case "file_change":
				if event.Item.Status == "completed" {
					return "", errors.New("只读执行器报告了文件变更")
				}
			}
		case "turn.completed":
			if !active {
				return "", bad
			}
			ended = true
		case "turn.failed", "error":
			return "", errors.New("Codex 询问失败，请核对目标模型和网络")
		default:
			return "", bad
		}
	}
	answer := strings.TrimSpace(string(final))
	if !ended || last != answer {
		return "", bad
	}
	return answer, nil
}
