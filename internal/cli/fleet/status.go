package fleet

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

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
		state = "未知"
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
		credentialState := "无法检查本地文件"
		if _, statErr := os.Lstat(credentials.Path); os.IsNotExist(statErr) {
			credentialState = "本地文件缺失"
		} else if statErr == nil {
			credentialState = "本地文件存在，有效性未知"
		}
		fmt.Fprintf(deps.Out, "CLI 凭据  %s\nWorker  未知\n", credentialState)
		fmt.Fprintln(deps.Err, sessionError(err, socket.Path, credentials.Path))
		return 1
	}
	fmt.Fprintf(deps.Out, "控制面 socket  %q  已连接\n", socket.Path)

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
		fmt.Fprintln(deps.Out, "Worker  未知")
		fmt.Fprintln(deps.Err, "CLI 登录 ", sessionError(err, socket.Path, credentials.Path))
		return 1
	}
	fmt.Fprintf(deps.Out, "CLI 登录  有效至 %s\n", cred.AbsoluteExpires.Local().Format(time.RFC3339))
	agents, err := client.ListAgentOptions(ctx)
	if err != nil {
		fmt.Fprintln(deps.Out, "Worker  未知")
		fmt.Fprintln(deps.Err, sessionError(err, socket.Path, credentials.Path))
		return 1
	}
	counts := make(map[domain.WorkerStatus]int)
	for _, agent := range agents {
		counts[agent.WorkerStatus]++
	}
	fmt.Fprintf(deps.Out, "Worker  登记 Agent %d 个", len(agents))
	for _, status := range []domain.WorkerStatus{domain.WorkerStatusOnline, domain.WorkerStatusBootstrapping, domain.WorkerStatusDegraded, domain.WorkerStatusDraining, domain.WorkerStatusOffline} {
		if n := counts[status]; n > 0 {
			fmt.Fprintf(deps.Out, "  %s %d", status, n)
		}
	}
	fmt.Fprintln(deps.Out)
	return 0
}
