package fleet

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	openapi "openagentx/internal/api"
	admincli "openagentx/internal/cli/admin"
	"openagentx/internal/domain"
	fleetmodel "openagentx/internal/fleet"
	"openagentx/internal/localprofile"
	"openagentx/internal/persistence/sqlite"
	"openagentx/internal/runtime/codex"
	"openagentx/internal/worker"
)

type agentStage struct {
	State          string         `json:"state"`
	Registered     bool           `json:"registered"`
	Ready          bool           `json:"ready"`
	CanStartNow    bool           `json:"can_start_now"`
	BlockingReason string         `json:"blocking_reason"`
	NextAction     string         `json:"next_action"`
	Handoff        *handoffReport `json:"handoff,omitempty"`
}

type handoffReport struct {
	codex.HandoffObservation
	Target     string `json:"worker_target"`
	CanHandoff bool   `json:"can_handoff"`
}

type handoffProof struct {
	Guard     sqlite.PreparedHandoff
	Receipt   joinReceipt
	Report    handoffReport
	WebInputs [32]byte
}

func liveStage(r openapi.AgentReadiness) agentStage {
	s := agentStage{State: "registered", Registered: true, Ready: r.Ready, CanStartNow: r.Ready && r.CanStartNow, NextAction: r.NextAction}
	if s.Ready {
		s.State = "ready"
	}
	if !s.CanStartNow {
		s.BlockingReason = r.Reason
	}
	return s
}

// Only disabled imports are candidates. An enabled Agent can have legitimately
// switched sessions since first onboarding. Its live identity remains authoritative.
func pendingJoin(o agentOptions) (*joinReceipt, error) {
	m, e := fleetmodel.LoadFile(o.paths.manifest)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	for _, entry := range m.Agents {
		if entry.AgentID == o.id && entry.Enabled {
			return nil, nil
		}
	}
	r, e := readJoin(o)
	if e != nil {
		return nil, e
	}
	cfg, e := worker.LoadProcessConfig(filepath.Join(o.paths.workerDir, o.id+".yaml"))
	if e == nil {
		for _, b := range cfg.RuntimeBackendConfig {
			if tid, _ := b.Options["thread_id"].(string); tid != "" && (r == nil || tid != r.ThreadID) {
				return nil, errHandoffInputs
			}
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, errHandoffInputs
	}
	return r, nil
}

func handoffCheck(ctx context.Context, o agentOptions, r joinReceipt, session openapi.CLISessionResponse, registered bool, deps Dependencies) (handoffProof, error) {
	var proof handoffProof
	proof.Receipt = r
	report := &proof.Report
	report.Host, report.Thread, report.Writer, report.Target = "unknown", "unknown", "unknown", "unknown"
	if !o.paths.localPeer || session.AuthKind != openapi.AuthKindLocalPeer || !roleAllowed(session.Principal.Roles, domain.WebRoleOwner) ||
		!contains(session.Principal.Scopes, string(domain.CLIScopeFleetLifecycle)) {
		return proof, errors.New("交接需要本机 owner 和 fleet.lifecycle 权限")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	digest, err := handoffInputs(o, r)
	if err != nil {
		return proof, err
	}
	proof.Guard = sqlite.PreparedHandoff{InstallationID: session.InstallationID, OwnerID: session.Principal.UserID, AgentID: o.id, ThreadID: r.ThreadID, InputDigest: digest}
	if a := o.webApproval; a != nil {
		if !a.matches(session) {
			return proof, domain.ErrUnauthorized
		}
		proof.Guard.WebSessionDigest, proof.Guard.WebCSRFDigest = a.owner.SessionDigest, a.owner.CSRFDigest
		if proof.WebInputs, err = webInputDigest(o, r); err != nil {
			return proof, errHandoffInputs
		}
	}
	repo, err := sqlite.OpenMaintenance(ctx, o.paths.database, true, sqlite.Options{Now: deps.Now})
	if err != nil {
		return proof, errors.New("无法核验本机安装和会话归属，请检查当前 profile")
	}
	defer repo.Close()
	if repo.AuthorizeAgentOwner(ctx, session.Principal.PrincipalID, session.Principal.UserID) != nil {
		return proof, domain.ErrUnauthorized
	}
	if err := repo.CheckPreparedHandoff(ctx, proof.Guard, registered); err != nil {
		var conflict *domain.DomainError
		if errors.As(err, &conflict) && conflict.Code == "CONFLICT" {
			return proof, errHandoffOwnership
		}
		return proof, errors.New("无法核验本机安装和会话归属，请检查当前 profile")
	}
	if saved, e := privateInput(joinReceiptPath(o) + ".registered"); e == nil {
		if !registered || string(saved) != digest+"\n" {
			return proof, errHandoffInputs
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return proof, errHandoffInputs
	}
	home, shared, err := handoffTarget(ctx, o, r, deps)
	if err != nil {
		return proof, err
	}
	report.Target = "dedicated"
	if shared {
		report.Target = "shared_daemon"
	}
	report.HandoffObservation, err = codex.InspectHandoff(ctx, home, r.ThreadID, r.Workspace)
	switch {
	case errors.Is(err, codex.ErrHandoffWorkspace):
		return proof, errHandoffWorkspace
	case err != nil:
		return proof, errors.New("原线程、宿主或写锁证据不足，核对 CODEX_HOME、原工作区及后台后重新检查")
	case report.Thread == "active":
		return proof, errors.New("原线程正在工作或等待输入，请在原窗口处理完本轮再检查")
	case report.Writer == "occupied":
		// A previous activation can fail after its own dedicated Worker joined.
		if !registered || shared || !workerOwnsThread(ctx, o, proof) {
			return proof, errors.New("其他进程持有原线程写锁，请结束本轮并从原客户端退出该会话后再检查")
		}
	case shared && report.Host != "managed_daemon":
		return proof, errors.New("未核实共享后台，请检查原 Codex daemon 及其本机连接后再检查")
	case shared && report.Thread == "idle" && report.Writer == "same_daemon":
		// Same verified process, same writer and idle thread. A human must
		// explicitly authorize the Worker to share the existing session.
	case report.Thread == "notLoaded" && report.Writer == "released":
	case report.Writer == "same_daemon":
		return proof, errors.New("共享后台仍持锁，目标为独立后台。请从所有原生窗口关闭该会话后再检查，仍加载时保留原状")
	default:
		return proof, errors.New("无法确认原线程已持久化或写锁已释放，请保留现状并核对原会话")
	}
	report.CanHandoff = true
	return proof, nil
}

func workerOwnsThread(ctx context.Context, o agentOptions, p handoffProof) bool {
	s, e := readWorkerState(o.paths.workerDir, o.id)
	if e != nil || s == nil || s.ThreadID != p.Receipt.ThreadID || s.JoinedThreadID != p.Receipt.ThreadID || s.PID <= 0 {
		return false
	}
	if p.Report.Target == "shared_daemon" && s.PID != p.Report.PeerPID {
		return false
	}
	dir := filepath.Join(o.paths.workerDir, "codex", o.id)
	return codex.VerifyHandoffWriter(ctx, dir, *s, p.Report.HandoffObservation) == nil
}

func independentTerminal(deps Dependencies) bool {
	in, ok := deps.In.(*os.File)
	return ok && deps.IsInteractive() && localprofile.IndependentTerminal(in)
}

func confirmHandoff(o agentOptions, p handoffProof, deps Dependencies) error {
	if !independentTerminal(deps) {
		return errors.New("请由 owner 在独立的本机交互终端执行，禁止当前对话、受管任务或管道代确认")
	}
	action := "在原写锁释放后接管"
	if p.Report.Target == "shared_daemon" {
		action = "与原生前台共用同一 Codex daemon，不释放或替换写锁"
	}
	expected := "handoff " + o.id + " " + p.Guard.InputDigest[:12]
	fmt.Fprintf(deps.Err, "仅交接 %s，工作区 %q，原线程 %s。\n%s。请确认原任务已结束，允许该后台在原会话接单。\n请输入 %s ：", o.id, p.Receipt.Workspace, p.Receipt.ThreadID, action, expected)
	line, err := bufio.NewReader(deps.In).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != expected {
		return errors.New("交接未确认，未启动后台")
	}
	return nil
}

// authorizeHandoff holds the same per-Agent lock as create until readiness
// and Fleet activation. Registration rechecks ownership inside its transaction.
func authorizeHandoff(ctx context.Context, o *agentOptions, r joinReceipt, deps Dependencies) (func(), error) {
	lock, err := lockAgentRemovalManifest(filepath.Join(o.paths.workerDir, ".create-"+o.id))
	if err != nil {
		return nil, errors.New("该负责人的接入操作正在进行，请先检查原操作")
	}
	done := false
	defer func() {
		if !done {
			lock()
		}
	}()
	client, session, err := authenticateFleetClient(ctx, o.paths, domain.WebRoleOwner, domain.CLIScopeFleetLifecycle, deps)
	if err != nil {
		return nil, errors.New("无法核验本机 owner，请先检查控制中枢和本机 profile")
	}
	options, err := client.ListAgentOptions(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := validateAgentOptions(options)
	if err != nil {
		return nil, err
	}
	_, registered := entries[o.id]
	proof, err := handoffCheck(ctx, *o, r, session, registered, deps)
	if err != nil {
		return nil, err
	}
	if registered {
		if ok, e := verifyRegisteredResume(ctx, *o, deps); e != nil || !ok {
			return nil, errHandoffInputs
		}
	}
	if a := o.webApproval; a != nil {
		if a.preview.proof != proof || a.preview.registered != registered || !deps.Now().Before(a.preview.expires) {
			return nil, errHandoffInputs
		}
	} else if err = confirmHandoff(*o, proof, deps); err != nil {
		return nil, err
	}
	recheck := func(registered bool) error {
		again, e := handoffCheck(ctx, *o, r, session, registered, deps)
		if e != nil {
			return e
		}
		if again != proof {
			return errors.New("确认期间交接状态已变，请重新检查")
		}
		return nil
	}
	if !registered && o.webApproval != nil {
		definition, e := admincli.LoadAgentDefinition(r.IdentityFile)
		if e != nil || recheck(false) != nil || !deps.Now().Before(o.webApproval.preview.expires) {
			return nil, errHandoffInputs
		}
		if err = admincli.ApplyWebHandoff(ctx, o.webApproval.repo, proof.Guard, definition); err != nil {
			return nil, err
		}
	} else if !registered {
		// Keep the existing owner password gate. A password file never stands
		// in for the independent foreground terminal confirmation above.
		admin := admincli.DefaultDependencies()
		admin.Out, admin.Err = deps.Err, deps.Err
		admin.PreparedHandoff = &proof.Guard
		read := admin.ReadPassword
		admin.ReadPassword = func(prompt string) (string, error) {
			var password string
			var e error
			if o.passwordFile != "" {
				path, err := filepath.Abs(o.passwordFile)
				if err != nil {
					return "", err
				}
				raw, err := fleetmodel.ReadSecureFile(path, fleetmodel.SecureFileOptions{MaximumBytes: 8192, RequirePrivate: true})
				if err != nil {
					return "", err
				}
				password = strings.TrimRight(string(raw), "\r\n")
			} else {
				password, e = read(prompt)
			}
			if e != nil {
				return "", e
			}
			return password, recheck(false)
		}
		if admincli.ExecuteAgent([]string{"apply", "--db", o.paths.database, "--file", r.IdentityFile, "--owner-username", o.username}, admin) != 0 {
			return nil, errors.New("未确认登记结果，请先核对 agent status，勿重放业务任务")
		}
	}
	if err = recheck(true); err != nil {
		return nil, err
	}
	if ok, e := verifyRegisteredResume(ctx, *o, deps); e != nil || !ok {
		return nil, errHandoffInputs
	}
	if _, err = fleetmodel.WriteExactFileAtomic(joinReceiptPath(*o)+".registered", []byte(proof.Guard.InputDigest+"\n"), fleetmodel.AtomicFileOptions{}); err != nil {
		return nil, err
	}
	o.registeredResume = true
	o.handoff = &proof
	o.beforeHandoffStart = func() error { return recheck(true) }
	done = true
	return lock, nil
}

func printStage(o agentOptions, s agentStage, deps Dependencies) error {
	if o.jsonOutput {
		return json.NewEncoder(deps.Out).Encode(struct {
			AgentID string `json:"agent_id"`
			agentStage
		}{o.id, s})
	}
	fmt.Fprintf(deps.Out, "%s · %s · 已登记=%t 就绪=%t 可立即开始=%t\n", o.id, s.State, s.Registered, s.Ready, s.CanStartNow)
	if h := s.Handoff; h != nil {
		fmt.Fprintf(deps.Out, "  宿主 %s · 目标 %s · 原线程 %s · 写锁 %s\n", h.Host, h.Target, h.Thread, h.Writer)
	}
	if s.BlockingReason != "" {
		fmt.Fprintln(deps.Out, "  "+s.BlockingReason)
	}
	if s.NextAction != "" {
		fmt.Fprintln(deps.Out, "  "+s.NextAction)
	}
	return nil
}
