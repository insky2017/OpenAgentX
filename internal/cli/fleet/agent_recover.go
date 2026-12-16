package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
	"openagentx/internal/worker"
)

func executeAgentRecover(args []string, deps Dependencies) int {
	err := agentRecover(args, deps)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(deps.Err, err)
		return 1
	}
	return 0
}

func agentRecover(args []string, deps Dependencies) error {
	var agent string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		agent, args = args[0], args[1:]
	}
	f := flag.NewFlagSet("agent recover", flag.ContinueOnError)
	f.SetOutput(deps.Err)
	confirm := f.Bool("confirm", false, "复核旧 turn 已结束，确认恢复后续接单")
	asJSON := f.Bool("json", false, "输出结构化预览或回执")
	var socket localprofile.PathFlag
	f.Var(&socket, "socket", "本机控制面 UDS")
	f.Usage = func() {
		fmt.Fprintln(deps.Err, "Usage: openagentx agent recover AGENT [--confirm] [--json] [--socket PATH]")
		f.PrintDefaults()
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if agent == "" && f.NArg() == 1 {
		agent = f.Arg(0)
	} else if f.NArg() != 0 {
		return errors.New("多余的 Agent 参数")
	}
	if err := domain.ValidateIdentifier("agent", agent); err != nil {
		return err
	}
	var empty localprofile.PathFlag
	paths, err := resolveFleetPaths(empty, empty, socket, empty, empty)
	if err != nil {
		return err
	}
	if !paths.localPeer {
		return errors.New("恢复仅支持本机同 UID owner 通道")
	}
	ctx := deps.Context
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	client, _, err := authenticateFleetClient(ctx, paths, domain.WebRoleOwner, domain.CLIScopeFleetLifecycle, deps)
	if err != nil {
		return err
	}
	a, err := client.Attach(ctx, agent, "normal")
	if err != nil {
		return err
	}
	if a.AgentID != agent || a.WorkerInstanceID == "" || a.Generation <= 0 || !a.LeaseUntil.After(deps.Now()) {
		return errors.New("当前没有可核验身份和租约的 Worker")
	}
	id := worker.RecoveryIdentity{AgentID: agent, WorkerID: a.WorkerInstanceID, Generation: a.Generation}
	report, err := worker.RequestRecovery(ctx, paths.socket, id, nil)
	if err != nil {
		return err
	}
	if *confirm && report.Busy {
		return fmt.Errorf("暂不能恢复：%s", report.Reason)
	}
	if *confirm && report.Unresolved {
		if !report.Eligible {
			return fmt.Errorf("暂不能恢复：%s", report.Reason)
		}
		report, err = worker.RequestRecovery(ctx, paths.socket, id, &report.RecoveryTarget)
		if err != nil {
			return err
		}
	}
	if *asJSON {
		return json.NewEncoder(deps.Out).Encode(report)
	}
	fmt.Fprintf(deps.Out, "%s  Worker %s  代际 %d\n", agent, id.WorkerID, id.Generation)
	if report.Unresolved {
		fmt.Fprintf(deps.Out, "旧 Task %s  Run %s\nThread %s  Turn %s\n上次原因：%s\n进程 %d %s；thread %s\n", report.TaskID, report.RunID, report.ThreadID, report.TurnID, report.UncertainReason, report.PID, report.Process, report.Thread)
		if report.Eligible {
			if report.ReplySHA256 != "" {
				fmt.Fprintln(deps.Out, "已核实原轮次的最终答复。确认后补回原任务，保留原异常与执行状态，不会重新派单。")
			}
			fmt.Fprintf(deps.Out, "旧执行已停止，可运行 openagentx agent recover %s --confirm 恢复后续接单。\n", agent)
		} else {
			fmt.Fprintln(deps.Out, report.Reason)
		}
	} else if last := report.LastRecovery; last != nil {
		if last.ReplySHA256 != "" {
			fmt.Fprintf(deps.Out, "已找回任务 %s 的答复，未重放任务，原执行状态与异常记录保留。\n", last.TaskID)
		}
		fmt.Fprintf(deps.Out, "已解除接单限制，上次恢复 Run %s，确认人 %s，时间 %s。\n", last.RunID, last.PrincipalID, last.ConfirmedAt.Format(time.RFC3339))
	} else {
		fmt.Fprintln(deps.Out, report.Reason)
	}
	return nil
}
