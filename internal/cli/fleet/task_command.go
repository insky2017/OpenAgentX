package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	api "openagentx/internal/api"
	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
)

const taskUsage = `openagentx dispatch AGENT TEXT [--intent query|mutation] [--key KEY] [--parent TASK] [--socket PATH]
openagentx task show AGENT TASK [--socket PATH]
openagentx task wait AGENT TASK [--timeout 10m] [--socket PATH]
openagentx task cancel AGENT TASK --expected-version N [--socket PATH]
本机 owner 调用正式 API。TEXT 支持文本、- 或 @文件。结果以 JSON 输出。
dispatch 返回持久任务回执；相同请求重试须使用原 --key。wait 超时仅停止本次观察。`

func ExecuteTask(command string, args []string, deps Dependencies) int {
	deps = withDefaults(deps)
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(deps.Err, taskUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	if command == "task" {
		command, args = args[0], args[1:]
		if command != "show" && command != "wait" && command != "cancel" {
			fmt.Fprintln(deps.Err, taskUsage)
			return 2
		}
	}
	if len(args) < 2 {
		fmt.Fprintln(deps.Err, taskUsage)
		return 2
	}
	agent, input := args[0], args[1]
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.SetOutput(deps.Err)
	f.Usage = func() { fmt.Fprintln(deps.Err, taskUsage) }
	var socket localprofile.PathFlag
	f.Var(&socket, "socket", "daemon Unix socket")
	var intent, key, parent string
	var expected int64
	timeout := 30 * time.Second
	switch command {
	case "dispatch":
		f.StringVar(&intent, "intent", "query", "query 或 mutation")
		f.StringVar(&key, "key", "", "同一派单的稳定幂等键")
		f.StringVar(&parent, "parent", "", "总指挥父任务 ID")
	case "wait":
		f.DurationVar(&timeout, "timeout", 10*time.Minute, "等待终态的上限")
	case "cancel":
		f.Int64Var(&expected, "expected-version", 0, "task show 读到的任务版本")
	}
	if err := f.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if f.NArg() != 0 || timeout <= 0 || domain.ValidateIdentifier("agent_id", agent) != nil ||
		(command != "dispatch" && domain.ValidateOpaqueID("task_id", input) != nil) ||
		(command == "dispatch" && intent != "query" && intent != "mutation") || (command == "cancel" && expected <= 0) {
		fmt.Fprintln(deps.Err, taskUsage)
		return 2
	}
	paths, err := resolveFleetPaths(localprofile.PathFlag{}, localprofile.PathFlag{}, socket, localprofile.PathFlag{}, localprofile.PathFlag{})
	if err != nil || !paths.localPeer {
		fmt.Fprintln(deps.Err, "需要本机同 UID owner 与有效的本机路径；显式凭据不参与隐式身份切换")
		return 1
	}
	base := deps.Context
	if base == nil {
		base = context.Background()
	}
	ctx, stop := signal.NotifyContext(base, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client, err := consoleclient.NewUnixClient(paths.socket)
	if err == nil {
		var session api.CLISessionResponse
		session, err = client.UseLocalPeer(ctx)
		if err == nil {
			if command == "dispatch" {
				err = dispatchTask(ctx, client, session, agent, input, intent, key, parent, deps)
			} else {
				err = observeOrCancelTask(ctx, client, command, agent, input, expected, deps.Out)
			}
		}
	}
	if err != nil {
		fmt.Fprintln(deps.Err, command+":", err)
		return 1
	}
	return 0
}

func dispatchTask(ctx context.Context, client *consoleclient.Client, session api.CLISessionResponse, agent, input, intent, key, parent string, deps Dependencies) error {
	options, err := client.ListAgentOptions(ctx)
	if err != nil {
		return err
	}
	var organization string
	for _, o := range options {
		if o.AgentID == agent {
			organization = o.OrganizationID
			break
		}
	}
	if organization == "" {
		return fmt.Errorf("未登记的 Agent %q", agent)
	}
	content, err := readAskQuestion(ctx, input, deps.In)
	if err != nil {
		return err
	}
	if key == "" {
		key = consoleclient.IdempotencyKey("dispatch")
	}
	request := api.CreateTaskRequest{Meta: api.CommandMeta{IdempotencyKey: key}, SenderPrincipalID: session.Principal.PrincipalID, TargetAgentID: agent, OrganizationID: organization, DispatchMode: domain.DispatchModeCoordinated, Intent: domain.TaskIntent(intent), Content: content, ParentTaskID: parent}
	if err := request.Validate(); err != nil {
		return err
	}
	fmt.Fprintln(deps.Err, "dispatch --key", key)
	receipt, err := client.Dispatch(ctx, request)
	if err != nil {
		return err
	}
	if domain.ValidateOpaqueID("task_id", receipt.TaskID) != nil || receipt.TaskVersion <= 0 || !receipt.TaskStatus.Valid() {
		return errors.New("派单回执无效，请使用原幂等键核对")
	}
	return json.NewEncoder(deps.Out).Encode(receipt)
}

func observeOrCancelTask(ctx context.Context, client *consoleclient.Client, command, agent, id string, expected int64, out io.Writer) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		snapshot, err := client.TaskSnapshot(ctx, agent, id)
		if err != nil {
			return err
		}
		task := domain.Task{Status: snapshot.Task.Status}
		if !task.Status.Valid() || snapshot.Task.Version <= 0 {
			return errors.New("任务快照状态或版本无效")
		}
		if command == "cancel" {
			if snapshot.Task.Version != expected {
				return fmt.Errorf("取消版本冲突，当前版本 %d，期望 %d", snapshot.Task.Version, expected)
			}
			response, err := client.Cancel(ctx, id, api.CancelTaskRequest{Meta: api.CommandMeta{IdempotencyKey: consoleclient.IdempotencyKey("cancel"), ExpectedVersion: expected}})
			if err != nil {
				return err
			}
			if response.Task.ID != id || response.Task.TargetAgentID != agent || (response.Task.Status != domain.TaskStatusCanceled && response.Task.Status != domain.TaskStatusCancelRequested) {
				return errors.New("取消回执与目标或状态不符")
			}
			// Never emit the raw mutation response. Read the redacted observation.
			command = "show"
			continue
		}
		if command == "show" || task.IsTerminal() {
			if err := json.NewEncoder(out).Encode(snapshot); err != nil {
				return err
			}
			if command == "wait" && task.Status != domain.TaskStatusSucceeded {
				return fmt.Errorf("任务终态 %s", task.Status)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
