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
)

func executeAgentAdoptSession(args []string, deps Dependencies) int {
	if err := agentAdoptSession(args, deps); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(deps.Err, "接管 AGY 会话失败，请先预览核对当前会话再决定是否重试。", err)
		return 1
	}
	return 0
}

func agentAdoptSession(args []string, deps Dependencies) error {
	var agent string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		agent, args = args[0], args[1:]
	}
	var req domain.AGYSessionAdoption
	var socket, empty localprofile.PathFlag
	f := flag.NewFlagSet("agent adopt-session", flag.ContinueOnError)
	f.SetOutput(deps.Err)
	f.Usage = func() {
		fmt.Fprintln(deps.Err, "Usage: openagentx agent adopt-session AGENT --conversation UUID [--apply --expected-thread ID --expected-version N --source-workspace DIR --workspace DIR] [--json]")
		f.PrintDefaults()
	}
	f.StringVar(&req.BackendID, "backend", "agy", "AGY ACP backend ID")
	f.StringVar(&req.ConversationID, "conversation", "", "已有 AGY 会话 UUID")
	f.BoolVar(&req.Apply, "apply", false, "确认原宿主已退出，核实历史后切换后续任务")
	f.StringVar(&req.ExpectedThreadID, "expected-thread", "", "预览中的当前会话（原来没有会话时传空字符串）")
	f.Int64Var(&req.ExpectedVersion, "expected-version", -1, "预览中的当前会话版本")
	f.StringVar(&req.SourceWorkspace, "source-workspace", "", "确认原 AGY 会话工作区")
	f.StringVar(&req.WorkspaceRoot, "workspace", "", "确认继续使用已登记的工作区")
	f.Var(&socket, "socket", "本机控制中枢 UDS")
	asJSON := f.Bool("json", false, "输出结构化预览或回执")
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
	var expected bool
	f.Visit(func(v *flag.Flag) {
		if v.Name == "expected-thread" {
			expected = true
		}
	})
	if req.ConversationID == "" || req.Apply && (!expected || req.ExpectedVersion < 0 || req.WorkspaceRoot == "" || req.SourceWorkspace == "") {
		f.Usage()
		return errors.New("请补全会话及工作区确认参数")
	}
	paths, err := resolveFleetPaths(empty, empty, socket, empty, empty)
	if err != nil {
		return err
	}
	if !paths.localPeer {
		return errors.New("仅支持同 UID 本机 owner 通道")
	}
	ctx := deps.Context
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	client, _, err := authenticateFleetClient(ctx, paths, domain.WebRoleOwner, domain.CLIScopeConsoleControl, deps)
	if err != nil {
		return err
	}
	a, err := client.Attach(ctx, agent, "normal")
	if err != nil {
		return err
	}
	if a.AgentID != agent || a.WorkerStatus != domain.WorkerStatusOnline || !a.LeaseUntil.After(deps.Now()) {
		return errors.New("需要在线且租约有效的 Worker")
	}
	req.WorkerID, req.Generation = a.WorkerInstanceID, a.Generation
	if err = req.Validate(); err != nil {
		return err
	}
	c, ok := client.(interface {
		AdoptAGYSession(context.Context, string, domain.AGYSessionAdoption) (*domain.AGYSessionResult, error)
	})
	if !ok {
		return errors.New("当前客户端不支持 AGY 会话接管")
	}
	out, err := c.AdoptAGYSession(ctx, agent, req)
	if err != nil {
		return err
	}
	if out == nil || out.Session == nil || out.Session.AgentID != agent || out.Session.BackendID != req.BackendID ||
		out.Proof.ConversationID != req.ConversationID || out.Proof.WorkspaceRoot == "" || out.Proof.SourceWorkspace == "" ||
		req.Apply && (!out.Proof.HistoryVerified || out.Session.ThreadID != req.ConversationID || out.Proof.WorkspaceRoot != req.WorkspaceRoot || out.Proof.SourceWorkspace != req.SourceWorkspace) {
		return errors.New("返回的会话身份或历史验证结果不符")
	}
	if *asJSON {
		return json.NewEncoder(deps.Out).Encode(out)
	}
	fmt.Fprintf(deps.Out, "%s  当前会话 %q  版本 %d\nAGY 会话 %s  原工作区 %q  登记工作区 %q\n", agent, out.Session.ThreadID, out.Session.Version, out.Proof.ConversationID, out.Proof.SourceWorkspace, out.Proof.WorkspaceRoot)
	if req.Apply {
		fmt.Fprintln(deps.Out, "已核实历史问答，后续任务沿用以上会话和登记工作区。")
	} else {
		fmt.Fprintln(deps.Out, "仅预览。请确认原会话空闲、原宿主已释放，再用 --apply 接管。")
	}
	return nil
}
