package fleet

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/credentialstore"
	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
)

// ExecuteStatus diagnoses the selected local control plane without requiring a
// Fleet manifest, a terminal, or changes to the credential store.
func ExecuteStatus(args []string, deps Dependencies) int {
	deps = withDefaults(deps)
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	flags.SetOutput(deps.Err)
	var socketFlag, credentialsFlag localprofile.PathFlag
	flags.Var(&socketFlag, "socket", localprofile.PathUsage(localprofile.SocketPath, "控制面 Unix socket"))
	flags.Var(&credentialsFlag, "credentials", localprofile.PathUsage(localprofile.CredentialsPath, "本地 CLI 凭据"))
	flags.Usage = func() {
		fmt.Fprintln(deps.Err, "用法  openagentx status [--socket PATH] [--credentials PATH]")
		fmt.Fprintln(deps.Err, "查看本机用户服务、所选控制面、CLI 登录及 Worker 状态。")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	resolver := localprofile.DefaultResolver()
	socket, err := resolver.Resolve(localprofile.SocketPath, socketFlag.Override())
	if err != nil {
		fmt.Fprintln(deps.Err, err)
		return 2
	}
	credentials, err := resolver.Resolve(localprofile.CredentialsPath, credentialsFlag.Override())
	if err == nil {
		err = localprofile.EnsureDistinct(map[string]string{"socket": socket.Path, "credentials": credentials.Path})
	}
	if err != nil {
		fmt.Fprintln(deps.Err, err)
		return 2
	}
	base := deps.Context
	if base == nil {
		base = context.Background()
	}
	unitCtx, cancelUnit := context.WithTimeout(base, 2*time.Second)
	state, err := deps.RunSystemctl(unitCtx, "--user", "show", "openagentx.service", "--property=ActiveState", "--value")
	cancelUnit()
	if err != nil || state == "" {
		state = "未知（无法读取服务状态）"
	}
	fmt.Fprintf(deps.Out, "本机用户服务 openagentx.service  %s\n", state)

	ctx, cancel := context.WithTimeout(base, 10*time.Second)
	defer cancel()
	client, err := deps.NewConsole(socket.Path)
	var installationID string
	if err == nil {
		probe, probeErr := client.ProbeInstallation(ctx)
		installationID, err = probe.InstallationID, probeErr
	}
	if err != nil {
		fmt.Fprintf(deps.Out, "控制面 socket  %q  未能确认连接\n", socket.Path)
		if !credentials.ExplicitCredentials() {
			fmt.Fprintln(deps.Err, "本机 owner 身份尚未验证；请检查所选控制面及 daemon 版本。")
			fmt.Fprintln(deps.Out, "Worker 未知")
			return 1
		}
		fmt.Fprintln(deps.Err, sessionError(err, socket.Path, credentials.Path))
		credentialState := "无法检查本地文件"
		if _, statErr := os.Lstat(credentials.Path); os.IsNotExist(statErr) {
			credentialState = "本地文件缺失"
		} else if statErr == nil {
			credentialState = "本地文件存在，有效性未知"
		}
		fmt.Fprintf(deps.Out, "CLI 登录  未知（%s）\nWorker  未知\n", credentialState)
		return 1
	}
	fmt.Fprintf(deps.Out, "控制面 socket  %q  已连接\n", socket.Path)

	if !credentials.ExplicitCredentials() {
		if _, err = consoleclient.LocalSession(ctx, client); err != nil {
			fmt.Fprintf(deps.Err, "本机 owner 验证失败：%v\n", err)
			fmt.Fprintln(deps.Out, "Worker 未知")
			return 1
		}
		fmt.Fprintln(deps.Out, "CLI 身份  本机 owner（同 UID）")
	} else {
		store, err := credentialstore.New(credentials.Path, credentialstore.Options{})
		var cred credentialstore.Credential
		if err == nil {
			cred, err = store.ReadCurrentSnapshot(socket.Path, installationID)
		}
		if err != nil {
			err = &credentialReadError{err: err}
		} else {
			_, err = verifyFleetSession(ctx, client, cred, domain.WebRoleViewer, domain.CLIScopeConsoleRead, deps.Now)
		}
		if err != nil {
			fmt.Fprintln(deps.Err, "CLI 登录 ", sessionError(err, socket.Path, credentials.Path))
			fmt.Fprintln(deps.Out, "Worker  未知")
			return 1
		}
		fmt.Fprintf(deps.Out, "CLI 登录  有效至 %s", cred.AbsoluteExpires.Local().Format(time.RFC3339))
		if remaining := cred.AbsoluteExpires.Sub(deps.Now()); remaining > 0 && remaining < 72*time.Hour {
			fmt.Fprintf(deps.Out, "（将在 72 小时内到期）。需要续登时运行\n%s\n", loginCommand(socket.Path, credentials.Path))
		} else {
			fmt.Fprintln(deps.Out)
		}
	}
	agents, err := client.ListAgentOptions(ctx)
	if err != nil {
		fmt.Fprintln(deps.Err, "Worker 查询失败。"+sessionError(err, socket.Path, credentials.Path))
		fmt.Fprintln(deps.Out, "Worker  未知")
		return 1
	}
	counts := make(map[domain.WorkerStatus]int)
	for _, agent := range agents {
		counts[agent.WorkerStatus]++
	}
	fmt.Fprintf(deps.Out, "Worker  登记 Agent %d 个", len(agents))
	for _, status := range []domain.WorkerStatus{domain.WorkerStatusOnline, domain.WorkerStatusBootstrapping, domain.WorkerStatusDegraded, domain.WorkerStatusDraining, domain.WorkerStatusOffline} {
		fmt.Fprintf(deps.Out, "  %s %d", workerStatusLabel(status), counts[status])
	}
	fmt.Fprintln(deps.Out)
	for _, agent := range agents {
		if agent.WorkerStatus == domain.WorkerStatusOnline {
			continue
		}
		next := "查看该 Agent 状态"
		command := "openagentx agent status " + quoteLoginPath(agent.AgentID)
		switch agent.WorkerStatus {
		case domain.WorkerStatusBootstrapping:
			next = "请等待启动完成，稍后复查"
		case domain.WorkerStatusDraining:
			next = "待当前工作结束后复查"
		case domain.WorkerStatusOffline:
			// Only recognize the control plane's known resume suggestion. Never
			// print arbitrary remote commands, or resume a transitional Worker.
			if agent.NextAction == "openagentx agent resume "+agent.AgentID {
				next = "如需运行，可显式恢复"
				command = "openagentx agent resume " + quoteLoginPath(agent.AgentID) + " --no-open"
			}
		}
		fmt.Fprintf(deps.Out, "  %s  %s  %s\n    %s\n", agent.AgentID, workerStatusLabel(agent.WorkerStatus), next, statusCommandWithProfile(command, socket, credentials))
	}
	fmt.Fprintf(deps.Out, "领域目录  %s [--json]\n", statusCommandWithProfile("openagentx agent list", socket, credentials))
	return 0
}

func workerStatusLabel(status domain.WorkerStatus) string {
	switch status {
	case domain.WorkerStatusOnline:
		return "在线"
	case domain.WorkerStatusBootstrapping:
		return "启动中"
	case domain.WorkerStatusDegraded:
		return "降级"
	case domain.WorkerStatusDraining:
		return "排空中"
	case domain.WorkerStatusOffline:
		return "离线"
	default:
		return "未知"
	}
}

func statusCommandWithProfile(command string, socket, credentials localprofile.ResolvedPath) string {
	if socket.Source != localprofile.SourceUserHome {
		command += " --socket " + quoteLoginPath(socket.Path)
	}
	if credentials.ExplicitCredentials() {
		// Selecting credentials also selects bearer authentication. Preserve that
		// choice even when the file path happens to match the default profile.
		command += " --credentials " + quoteLoginPath(credentials.Path)
	}
	return command
}
