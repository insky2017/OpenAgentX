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
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	api "openagentx/internal/api"
	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/domain"
	"openagentx/internal/fleet"
	"openagentx/internal/localprofile"
	"openagentx/internal/runtime/codex"
)

const askQuestionLimit = 64 << 10

type askOptions struct {
	paths                  fleetPaths
	target, question, from string
	timeout                time.Duration
	json                   bool
}

// ExecuteAsk delivers a query Task to the resident Worker and waits for its
// confirmed final answer. No temporary Runtime or bypass service is started.
func ExecuteAsk(args []string, deps Dependencies) int {
	deps = withDefaults(deps)
	o, err := parseAsk(args, deps.Err)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(deps.Err, "ask:", err)
		return 2
	}
	switch os.Getenv("OPENAGENTX_ASK_TRANSPORT") {
	case "", "orchestrator-service":
		// Older Worker environments select this name. It now uses the same
		// control plane path; the old socket is never contacted.
		err = runAsk(o, deps)
	default:
		err = errors.New("未知的只读询问传输")
	}
	if err != nil {
		fmt.Fprintln(deps.Err, "ask:", err)
		return 1
	}
	return 0
}

func parseAsk(args []string, out io.Writer) (askOptions, error) {
	var o askOptions
	f := flag.NewFlagSet("ask", flag.ContinueOnError)
	f.SetOutput(out)
	var manifest, database, socket, workers, credentials localprofile.PathFlag
	f.Var(&manifest, "file", "Fleet manifest")
	f.Var(&database, "db", "SQLite database")
	f.Var(&socket, "socket", "Daemon Unix socket")
	f.Var(&workers, "worker-dir", "Worker config directory")
	f.Var(&credentials, "credentials", "Explicit credentials are not supported by local-only ask")
	f.StringVar(&o.from, "from", "", "已登记的同组织来源标注；不授予身份")
	f.DurationVar(&o.timeout, "timeout", 3*time.Minute, "本次同步等待时长；仅撤销仍排队的超时任务")
	f.BoolVar(&o.json, "json", false, "输出 request_id、target 和 answer")
	f.Usage = func() {
		fmt.Fprintln(out, "用法: openagentx ask AGENT QUESTION [--from AGENT] [--timeout 3m] [--json]\nQUESTION 支持文本、-（stdin）、@文件；参数可放在目标和问题前后。\n常驻会话 query 任务；只读为提示词软约束。仅本机 local_peer owner。成功 stdout 为答复，失败 stdout 为空。")
	}
	// The standard FlagSet stops at the first positional argument. Collect known
	// flags separately so the documented trailing options are honored as well.
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "help" || name == "h" {
			f.Usage()
			return o, flag.ErrHelp
		}
		v := f.Lookup(name)
		if v == nil {
			return o, errors.New("unknown ask option")
		}
		flags = append(flags, arg)
		if name != "json" && !hasValue {
			i++
			if i == len(args) {
				return o, fmt.Errorf("--%s requires a value", name)
			}
			flags = append(flags, args[i])
		}
	}
	if err := f.Parse(flags); err != nil {
		return o, err
	}
	if len(positional) != 2 {
		return o, errors.New("ask requires exactly one target and one question")
	}
	o.target, o.question = positional[0], positional[1]
	if domain.ValidateIdentifier("target", o.target) != nil {
		return o, errors.New("invalid target Agent ID")
	}
	if o.from != "" && domain.ValidateIdentifier("from", o.from) != nil {
		return o, errors.New("invalid source Agent ID")
	}
	if o.timeout <= 0 {
		return o, errors.New("--timeout 必须是正时长")
	}
	var err error
	o.paths, err = resolveFleetPaths(manifest, database, socket, workers, credentials)
	if err != nil {
		return o, err
	}
	if !o.paths.localPeer {
		return o, errors.New("ask requires local_peer owner; explicit or environment credentials cannot fall back to owner")
	}
	return o, nil
}

type inquiryClient interface {
	Dispatch(context.Context, api.CreateTaskRequest) (api.CreateTaskResponse, error)
	TaskSnapshot(context.Context, string, string) (api.ConsoleTaskSnapshot, error)
	Cancel(context.Context, string, api.CancelTaskRequest) (api.CancelTaskResponse, error)
}

func runAsk(o askOptions, deps Dependencies) error {
	base := deps.Context
	if base == nil {
		base = context.Background()
	}
	ctx, stop := signal.NotifyContext(base, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	client, err := deps.NewConsole(o.paths.socket)
	if err != nil {
		return err
	}
	session, err := consoleclient.LocalSession(ctx, client)
	if err != nil {
		return err
	}
	if err = consoleclient.ValidateLocalSession(session, session.InstallationID); err != nil {
		return err
	}
	targetClient, ok := client.(inquiryClient)
	if !ok {
		return errors.New("控制面客户端不支持常驻询问")
	}
	options, err := client.ListAgentOptions(ctx)
	if err != nil {
		return err
	}
	var organization string
	for _, agent := range options {
		if agent.AgentID == o.target {
			organization = agent.OrganizationID
		}
	}
	if organization == "" {
		return fmt.Errorf("未登记的目标 Agent %q", o.target)
	}
	source, parent, run, err := workerInquirySource(o, options)
	if err != nil {
		return err
	}
	if source == o.target {
		return errors.New("不能向自身询问：调用链会形成自环")
	}
	question, err := readAskQuestion(ctx, o.question, deps.In)
	if err != nil {
		return err
	}
	key := consoleclient.IdempotencyKey("ask")
	req := api.CreateTaskRequest{Meta: api.CommandMeta{IdempotencyKey: key}, SenderPrincipalID: session.Principal.PrincipalID, TargetAgentID: o.target, OrganizationID: organization, DispatchMode: domain.DispatchModeCoordinated, Intent: domain.TaskIntentQuery, ParentTaskID: parent, Content: question, Inquiry: &domain.InquiryContext{FromAgentID: source, RunID: run}}
	if err = req.Validate(); err != nil {
		return err
	}
	fmt.Fprintln(deps.Err, "ask request_id:", key)
	receipt, err := targetClient.Dispatch(ctx, req)
	if err != nil {
		return fmt.Errorf("询问未取得接收回执（request_id=%s；请核对账本，勿自动重发）: %w", key, err)
	}
	if domain.ValidateOpaqueID("task_id", receipt.TaskID) != nil || receipt.TaskVersion <= 0 || !receipt.TaskStatus.Valid() {
		return errors.New("询问接收回执无效，请核对账本，勿自动重发")
	}
	fmt.Fprintln(deps.Err, "ask task_id:", receipt.TaskID)
	if receipt.TargetBusy {
		fmt.Fprintln(deps.Err, "目标正忙，排队等待中")
	}
	busyReported := receipt.TargetBusy
	answer, err := waitInquiry(ctx, targetClient, o.target, receipt.TaskID, func() {
		if !busyReported {
			fmt.Fprintln(deps.Err, "目标正忙，排队等待中")
			busyReported = true
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			return settleInquiryWait(targetClient, o.target, receipt.TaskID, ctx.Err())
		}
		return fmt.Errorf("task_id=%s: %w", receipt.TaskID, err)
	}
	if o.json {
		return json.NewEncoder(deps.Out).Encode(map[string]string{"request_id": key, "task_id": receipt.TaskID, "target": o.target, "answer": answer})
	}
	_, err = fmt.Fprintln(deps.Out, strings.TrimRight(answer, "\r\n"))
	return err
}

func waitInquiry(ctx context.Context, client inquiryClient, agent, taskID string, queued ...func()) (string, error) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	initial := true
	for {
		snapshot, err := client.TaskSnapshot(ctx, agent, taskID)
		if err != nil {
			return "", err
		}
		t := snapshot.Task
		if t.TaskID != taskID || t.AgentID != agent || t.Version <= 0 || !t.Status.Valid() {
			return "", errors.New("询问快照身份或状态无效")
		}
		task := domain.Task{Status: t.Status}
		if task.IsTerminal() {
			if t.Status != domain.TaskStatusSucceeded {
				return "", fmt.Errorf("询问终态为 %s", t.Status)
			}
			if t.Result == nil || t.ResultTruncated || strings.TrimSpace(*t.Result) == "" || !utf8.ValidString(*t.Result) || len(*t.Result) > 1<<20 {
				return "", errors.New("询问没有完整有效的最终答复")
			}
			return *t.Result, nil
		}
		if !initial && t.Status == domain.TaskStatusQueued {
			for _, notify := range queued {
				notify()
			}
		}
		initial = false
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func settleInquiryWait(client inquiryClient, agent, taskID string, cause error) error {
	// The observation deadline must not preclude the bounded compare-and-cancel.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snapshot, err := client.TaskSnapshot(ctx, agent, taskID)
	if err == nil && snapshot.Task.TaskID == taskID && snapshot.Task.AgentID == agent && snapshot.Task.Status == domain.TaskStatusQueued && snapshot.Task.Version > 0 {
		_, err = client.Cancel(ctx, taskID, api.CancelTaskRequest{Meta: api.CommandMeta{IdempotencyKey: consoleclient.IdempotencyKey("ask-timeout"), ExpectedVersion: snapshot.Task.Version}, OnlyQueued: true})
		if err == nil {
			return fmt.Errorf("等待结束，已撤销仍排队的任务 task_id=%s: %w", taskID, cause)
		}
	}
	return fmt.Errorf("已停止等待 task_id=%s；未中断执行，未重发，请查看任务状态: %w", taskID, cause)
}

// The managed daemon also hosts unrelated personal threads. Only bind an
// exact, unique Worker thread, using one atomic snapshot for identity and Run.
func workerInquirySource(o askOptions, agents []domain.ConsoleAgentOption) (string, string, string, error) {
	tid := os.Getenv("CODEX_THREAD_ID")
	if tid == "" || os.Getenv("OPENAGENTX_TASK_CONTEXT") != "" || os.Getenv("OPENAGENTX_AGENT_ID") != "" {
		return inquirySource(o.from)
	}
	endpoint, err := codex.DaemonEndpoint()
	if err != nil {
		return "", "", "", err
	}
	var match []byte
	for _, agent := range agents {
		if domain.ValidateIdentifier("agent_id", agent.AgentID) != nil || filepath.Base(agent.AgentID) != agent.AgentID {
			continue
		}
		path := filepath.Join(o.paths.workerDir, "codex", agent.AgentID, "state.json")
		raw, err := fleet.ReadSecureFile(path, fleet.SecureFileOptions{MaximumBytes: askQuestionLimit, RequirePrivate: true})
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var s codex.SessionState
		if err != nil || json.Unmarshal(raw, &s) != nil {
			return "", "", "", errors.New("无法核实本机 Codex 会话归属")
		}
		if s.Endpoint != endpoint || (s.ThreadID != tid && s.JoinedThreadID != tid) {
			continue
		}
		if s.State == "idle" && s.JoinedThreadID != tid {
			continue
		}
		if match != nil || s.AgentID != agent.AgentID || (s.ThreadID != tid && s.State != "idle") {
			return "", "", "", errors.New("当前 Codex 会话的 Worker 归属不明确")
		}
		match = raw
	}
	if match == nil {
		return inquirySource(o.from)
	}
	return resolveInquirySource(o.from, match)
}

// A long-lived app-server inherits a stable path, never a frozen Task ID.
// Read the Worker-owned atomically replaced context at every invocation; the
// server independently resolves and checks its active Run inside admission.
func inquirySource(from string) (string, string, string, error) {
	var raw []byte
	if path := os.Getenv("OPENAGENTX_TASK_CONTEXT"); path != "" {
		var err error
		raw, err = readAskQuestionFile(path)
		if err != nil {
			return "", "", "", errors.New("无法读取当前 Worker 任务上下文")
		}
	}
	return resolveInquirySource(from, raw)
}

func resolveInquirySource(from string, raw []byte) (string, string, string, error) {
	source := os.Getenv("OPENAGENTX_AGENT_ID")
	parent, run := os.Getenv("OPENAGENTX_ACTIVE_TASK_ID"), ""
	if source != "" && from != "" && source != from {
		return "", "", "", errors.New("--from 与当前 Worker 身份不符")
	}
	if source == "" {
		source = from
	}
	if raw != nil {
		var state struct {
			AgentID string `json:"agent_id"`
			TaskID  string `json:"task_id"`
			RunID   string `json:"run_id"`
			State   string `json:"state"`
		}
		if json.Unmarshal(raw, &state) != nil || state.AgentID == "" || (source != "" && source != state.AgentID) {
			return "", "", "", errors.New("当前 Worker 任务上下文身份无效")
		}
		source = state.AgentID
		if state.State == "starting" || state.State == "running" {
			if domain.ValidateOpaqueID("task_id", state.TaskID) != nil || domain.ValidateOpaqueID("run_id", state.RunID) != nil {
				return "", "", "", errors.New("当前 Worker 活跃任务信息不完整")
			}
			if parent != "" && parent != state.TaskID {
				return "", "", "", errors.New("继承的 Task ID 已过期")
			}
			parent, run = state.TaskID, state.RunID
		} else if state.State != "idle" {
			return "", "", "", errors.New("Worker 会话状态不明确，拒绝发起询问")
		} else if parent != "" {
			return "", "", "", errors.New("Worker 已无活跃任务，继承的 Task ID 已过期")
		}
	}
	return source, parent, run, nil
}

func readAskQuestion(ctx context.Context, source string, stdin io.Reader) (string, error) {
	var data []byte
	if strings.HasPrefix(source, "@") {
		path, err := filepath.Abs(strings.TrimPrefix(source, "@"))
		if err != nil {
			return "", err
		}
		data, err = readAskQuestionFile(path)
		if err != nil {
			return "", errors.New("cannot read question file: require a safe owned regular UTF-8 file within 64 KiB")
		}
	} else if source == "-" {
		type result struct {
			data []byte
			err  error
		}
		done := make(chan result, 1)
		go func() { b, e := io.ReadAll(io.LimitReader(stdin, askQuestionLimit+1)); done <- result{b, e} }()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case r := <-done:
			if r.err != nil {
				return "", errors.New("cannot read question from stdin")
			}
			data = r.data
		}
	} else {
		data = []byte(source)
	}
	if len(data) > askQuestionLimit || strings.TrimSpace(string(data)) == "" || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", errors.New("question must contain non-empty UTF-8 text within 64 KiB without NUL")
	}
	return string(data), nil
}

// O_NONBLOCK prevents a malicious FIFO from blocking before fstat can reject it.
func readAskQuestionFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || !info.Mode().IsRegular() || info.Size() > askQuestionLimit {
		return nil, errors.New("unsafe question file")
	}
	data, err := io.ReadAll(io.LimitReader(file, askQuestionLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > askQuestionLimit {
		return nil, errors.New("question file exceeds limit")
	}
	return data, nil
}
