package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	openapi "openagentx/internal/api"
	adminapi "openagentx/internal/api/admin"
	apiauth "openagentx/internal/api/auth"
	consoleapi "openagentx/internal/api/console"
	externalapi "openagentx/internal/api/external"
	"openagentx/internal/api/panel"
	"openagentx/internal/api/workerapi"
	cliAuth "openagentx/internal/auth/cli"
	webAuth "openagentx/internal/auth/web"
	admincli "openagentx/internal/cli/admin"
	consolecli "openagentx/internal/cli/console"
	externalcli "openagentx/internal/cli/external"
	fleetcli "openagentx/internal/cli/fleet"
	overviewcli "openagentx/internal/cli/overview"
	workercli "openagentx/internal/cli/worker"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"openagentx/internal/fleet"
	"openagentx/internal/localprofile"
	"openagentx/internal/network/secretstore"
	openagentsqlite "openagentx/internal/persistence/sqlite"
	"openagentx/internal/persistence/sqlite/migrations"
	"openagentx/internal/transport/remotehttps"
	"openagentx/internal/transport/unixhttp"
)

func main() {
	os.Exit(execute(os.Args[1:]))
}

func execute(args []string) int {
	if len(args) == 0 {
		printUsage(os.Stderr)
		return 0
	}
	switch args[0] {
	case "tmux-spinner":
		fmt.Print(fleet.SpinnerFrame(time.Now()))
		return 0
	case "admin":
		return admincli.ExecuteAdmin(args[1:], admincli.DefaultDependencies())
	case "init":
		return admincli.ExecuteInit(args[1:], admincli.DefaultDependencies())
	case "user":
		return admincli.ExecuteUser(args[1:], admincli.DefaultDependencies())
	case "agent":
		if len(args) > 1 {
			switch args[1] {
			case "apply":
				return admincli.ExecuteAgent(args[1:], admincli.DefaultDependencies())
			case "logs":
				return runAgentLogs(args[2:])
			}
		}
		return fleetcli.ExecuteAgent(args[1:], fleetcli.DefaultDependencies())
	case "worker":
		return workercli.ExecuteOpenAgentX(args, workercli.RunWorkerProcess)
	case "dispatch", "task":
		return fleetcli.ExecuteTask(args[0], args[1:], fleetcli.DefaultDependencies())
	case "ask":
		return fleetcli.ExecuteAsk(args[1:], fleetcli.DefaultDependencies())
	case "status":
		return fleetcli.ExecuteStatus(args[1:], fleetcli.DefaultDependencies())
	case "overview":
		return overviewcli.Execute(args[1:], overviewcli.DefaultDependencies())
	case "console":
		return consolecli.Execute(args[1:], consolecli.DefaultDependencies())
	case "external":
		return externalcli.Execute(args[1:], os.Stdout, os.Stderr)
	case "collaborate":
		return externalcli.ExecuteCollaboration(args[1:], os.Stdout, os.Stderr)
	case "fleet":
		return fleetcli.Execute(args[1:], fleetcli.DefaultDependencies())
	case "serve":
		return runDaemon(args[1:])
	case "schema":
		return runSchema(args[1:])
	case "help", "--help", "-h":
		printUsage(os.Stderr)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %q\n", args[0])
		if suggested := suggestCommand(args[0]); suggested != "" {
			fmt.Fprintf(os.Stderr, "你可能想用 openagentx %s。\n", suggested)
		}
		fmt.Fprintln(os.Stderr, "运行 openagentx --help 查看命令。")
		return 1
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `OpenAgentX - Agent Organization Control Plane
openagentx 用于本机控制，oaxctl 是远程零依赖脚本（Python 3 标准库），oaxops 用于独立旁路运维。

日常使用
  openagentx ask AGENT QUESTION [--from AGENT] [--timeout 3m] [--json]  向常驻 Agent 同步询问
  openagentx dispatch AGENT TEXT                                      派发持久任务
  openagentx agent open AGENT --native                                打开 Agent 原生终端
  openagentx agent logs AGENT [-f] [-n 100]                           查看或跟踪 Worker 日志

编排与状态
  openagentx status                            检查本机服务、登录与 Worker
  openagentx overview                          交互查看各 Agent 的任务与阻塞原因
  openagentx task <show|wait> AGENT TASK       查询或等待任务
  openagentx task cancel AGENT TASK --expected-version N
  openagentx agent list [--json]               实时查看已登记领域负责人
  openagentx agent create --help               热注册领域负责人，可选启动与打开
  openagentx agent --help                      查看单个 Agent 的管理命令
  openagentx fleet <init|workspace|up|status|down|force-stop>
  openagentx collaborate --help                 咨询领域 Agent，管理协作消息
  openagentx external --help                    管理外部宿主绑定与消息

服务与底层
  openagentx user <list|create|disable|reset-password> --help  本机管理账号和恢复初始管理员密码
  openagentx console [login|logout|attach]
  openagentx init [--db PATH]
  openagentx agent apply --file IDENTITY.yaml
  openagentx serve [--db PATH] [--socket PATH] [--http-addr 127.0.0.1:18100] [--web-dir web/dist] [--trust-proxy-headers] [--recover-inherit AGENT/BACKEND] [--mcp-issuer HTTPS_ORIGIN]
  openagentx worker run --config AGENT.yaml
  openagentx schema verify [--db PATH] | schema migrate --db PATH  (仅离线备份副本)
  openagentx admin compact-journal [--db PATH] [--confirm] [--vacuum] [--json]  离线预览或压缩心跳日志

本机路径优先级为显式参数、对应环境变量、OPENAGENTX_HOME、~/.openagentx。`)
}

// Suggest a public command only when a single common typo identifies it uniquely.
func suggestCommand(input string) string {
	if len(input) < 3 {
		return ""
	}
	var suggested string
	for _, name := range strings.Fields("admin agent ask collaborate console dispatch external fleet help init overview schema serve status task user worker") {
		if isCommandTypo(input, name) {
			if suggested != "" {
				return ""
			}
			suggested = name
		}
	}
	return suggested
}

func isCommandTypo(input, name string) bool {
	for len(input) > 0 && len(name) > 0 && input[0] == name[0] {
		input, name = input[1:], name[1:]
	}
	switch len(input) - len(name) {
	case -1:
		return input == name[1:]
	case 1:
		return input[1:] == name
	case 0:
		return len(input) > 0 && input[1:] == name[1:] ||
			len(input) >= 2 && input[0] == name[1] && input[1] == name[0] && input[2:] == name[2:]
	}
	return false
}

func runDaemon(args []string) int {
	options, err := parseServeOptions(args, os.Stderr)
	if err == flag.ErrHelp {
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "serve configuration: %v\n", err)
		serveUsage(os.Stderr)
		return 2
	}
	dbPath := &options.dbPath
	networkSecretDir := &options.networkSecretDir
	socketPath := &options.socketPath
	httpAddr := &options.httpAddr
	webDir := &options.webDir
	workerHTTPSAddr := &options.workerHTTPSAddr
	workerMTLSCA := &options.workerMTLSCA
	workerMTLSCert := &options.workerMTLSCert
	workerMTLSKey := &options.workerMTLSKey
	workerBindings := options.workerBindings

	if *workerHTTPSAddr == "" && (*workerMTLSCA != "" || *workerMTLSCert != "" || *workerMTLSKey != "" || len(workerBindings) != 0) {
		fmt.Fprintln(os.Stderr, "remote Worker mTLS options require --worker-https-addr")
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	absoluteDBPath, err := filepath.Abs(*dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve database path: %v\n", err)
		return 1
	}
	repository, err := openagentsqlite.Open(ctx, absoluteDBPath, openagentsqlite.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "open database: %v\n", err)
		return 1
	}
	defer repository.Close()
	broker := controlplane.NewMemoryWakeupBroker()
	secretDirectory := strings.TrimSpace(*networkSecretDir)
	if secretDirectory == "" {
		secretDirectory = absoluteDBPath + ".network-secrets"
	}
	secrets, err := secretstore.Open(secretDirectory)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open network secret store: %v\n", err)
		return 1
	}
	networkWorkflow, err := controlplane.NewNetworkWorkflowService(repository, secrets, broker, time.Now)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create network workflow service: %v\n", err)
		return 1
	}
	service, err := controlplane.NewWorkerService(repository, broker, controlplane.WorkerServiceOptions{RecoverInherit: options.recoverInherit, NetworkWorkflow: networkWorkflow, StopClaims: ctx.Done()})
	if err != nil {
		fmt.Fprintf(os.Stderr, "create Worker service: %v\n", err)
		return 1
	}
	if err := service.Reconcile(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "reconcile database: %v\n", err)
		return 1
	}
	// Lease expiry also happens while the daemon remains alive. Reuse the
	// same conservative transaction and stop it before closing the repository.
	recoveryContext, stopRecovery := context.WithCancel(ctx)
	recoveryDone := make(chan struct{})
	go func() {
		defer close(recoveryDone)
		reconcilePeriodically(recoveryContext, 10*time.Second, service.Reconcile, slog.Default())
	}()
	defer func() {
		stopRecovery()
		<-recoveryDone
	}()
	handler, err := workerapi.NewHandler(service, workerapi.StaticPrincipal("daemon"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "create Worker API: %v\n", err)
		return 1
	}
	if *workerHTTPSAddr != "" {
		if *workerMTLSCA == "" || *workerMTLSCert == "" || *workerMTLSKey == "" || len(workerBindings) == 0 {
			fmt.Fprintln(os.Stderr, "remote Worker HTTPS requires mTLS files and at least one --worker-mtls-binding")
			return 2
		}
		principalResolver, err := remotehttps.NewCertificatePrincipalResolver(workerBindings)
		if err != nil {
			fmt.Fprintf(os.Stderr, "configure remote Worker mTLS bindings: %v\n", err)
			return 1
		}
		remoteHandler, err := workerapi.NewHandler(service, principalResolver)
		if err != nil {
			fmt.Fprintf(os.Stderr, "create remote Worker API: %v\n", err)
			return 1
		}
		remoteServer, err := remotehttps.NewConfiguredServer(remotehttps.ServerConfig{
			ListenAddr: *workerHTTPSAddr, CAFile: *workerMTLSCA, CertFile: *workerMTLSCert, KeyFile: *workerMTLSKey,
		}, remoteHandler, slog.Default())
		if err != nil {
			fmt.Fprintf(os.Stderr, "configure remote Worker HTTPS: %v\n", err)
			return 1
		}
		go func() {
			if err := remoteServer.Start(ctx); err != nil {
				slog.Error("remote Worker HTTPS stopped", "error", err)
			}
		}()
		if err := remoteServer.WaitReady(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "start remote Worker HTTPS: %v\n", err)
			return 1
		}
	}
	authManager, err := loadAuthManager(ctx, repository)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configure web users: %v\n", err)
		return 1
	}
	cliAuthService, err := cliAuth.NewService(repository, cliAuth.Config{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "configure CLI authentication: %v\n", err)
		return 1
	}
	if err := cliAuthService.EnableLocalOwner(ctx); err != nil {
		slog.Warn("local owner authentication unavailable; verify initialization identity")
	}
	commands, err := controlplane.NewCommandService(repository, broker, time.Now)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create command service: %v\n", err)
		return 1
	}
	webPanelHandler, err := panel.NewHandler(repository, commands, authManager, networkWorkflow)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create panel handler: %v\n", err)
		return 1
	}
	workerAdminService, err := controlplane.NewWorkerAdminService(repository, broker, time.Now, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create Worker admin service: %v\n", err)
		return 1
	}
	webAdminHandler, err := adminapi.NewHandler(workerAdminService, authManager)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create Worker admin handler: %v\n", err)
		return 1
	}
	webConsoleHandler, err := consoleapi.NewHandler(repository, authManager)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create Console attach handler: %v\n", err)
		return 1
	}
	cliPanelHandler, err := panel.NewCLIHandler(repository, commands, cliAuthService, networkWorkflow)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create CLI panel handler: %v\n", err)
		return 1
	}
	cliAdminHandler, err := adminapi.NewCLIHandler(workerAdminService, cliAuthService)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create CLI Worker admin handler: %v\n", err)
		return 1
	}
	cliConsoleHandler, err := consoleapi.NewCLIHandler(repository, cliAuthService)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create CLI Console attach handler: %v\n", err)
		return 1
	}
	webAuthHandler := apiauth.NewHandlerWithOptions(authManager, apiauth.HandlerOptions{
		TrustProxyHeaders: options.trustProxyHeaders,
	})
	cliAuthHandler, err := apiauth.NewCLIHandler(cliAuthService)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create CLI auth handler: %v\n", err)
		return 1
	}
	unixMux := newUnixMux(handler, cliAuthHandler, cliConsoleHandler, cliAdminHandler, cliPanelHandler)
	externalService, err := controlplane.NewExternalSessionService(repository, broker, time.Now)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create external session service: %v\n", err)
		return 1
	}
	externalHandler, err := externalapi.NewHandler(externalService, cliAuthService)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create external session handler: %v\n", err)
		return 1
	}
	// Agent communication is local UDS only; no additional public listener.
	unixMux.Handle(externalapi.Prefix, externalHandler)
	server, err := unixhttp.NewServer(*socketPath, openapi.LimitRequestBody(openapi.DefaultMaxRequestBodyBytes, unixMux), slog.Default())
	if err != nil {
		fmt.Fprintf(os.Stderr, "create Unix server: %v\n", err)
		return 1
	}
	cleanWebDir := filepath.Clean(*webDir)
	webDirInfo, err := os.Stat(cleanWebDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open web directory: %v\n", err)
		return 1
	}
	if !webDirInfo.IsDir() {
		fmt.Fprintf(os.Stderr, "open web directory: %s is not a directory\n", cleanWebDir)
		return 1
	}
	webMux := newWebMux(webAuthHandler, webAdminHandler, webConsoleHandler, webPanelHandler, staticHandler(cleanWebDir))
	webAuthHandler.MountOwnerHandoffs(webMux, fleetcli.NewWebHandoffs(repository, absoluteDBPath, *socketPath))
	stopMCP, err := mountMCP(ctx, webMux, options, repository, authManager, commands)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configure MCP: %v\n", err)
		return 1
	}
	defer stopMCP()
	httpServer, webListener, err := listenWebServer(*httpAddr, openapi.LimitRequestBody(openapi.DefaultMaxRequestBodyBytes, webMux))
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen web panel %s: %v\n", *httpAddr, err)
		return 1
	}
	webErrors := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(webListener); err != nil && err != http.ErrServerClosed {
			slog.Error("web panel stopped", "error", err)
			webErrors <- err
			cancel()
		}
	}()
	startErr := server.Start(ctx)
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	_ = httpServer.Shutdown(shutdownCtx)
	select {
	case webErr := <-webErrors:
		fmt.Fprintf(os.Stderr, "web panel stopped: %v\n", webErr)
		return 1
	default:
	}
	if startErr != nil {
		fmt.Fprintf(os.Stderr, "daemon stopped: %v\n", startErr)
		return 1
	}
	return 0
}

func listenWebServer(addr string, handler http.Handler) (*http.Server, net.Listener, error) {
	if strings.TrimSpace(addr) == "" {
		return nil, nil, fmt.Errorf("web listen address cannot be empty")
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       40 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	return httpServer, listener, nil
}

func newUnixMux(worker, cliAuthentication, console, admin, panelHandler http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", worker)
	mux.Handle("/api/auth/v1/cli/", cliAuthentication)
	mux.Handle("/api/console/", console)
	mux.Handle("/api/admin/", admin)
	mux.Handle("/api/observe/", panelHandler)
	mux.Handle("/api/control/", panelHandler)
	return mux
}

func newWebMux(authentication, admin, console, panelHandler, static http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/api/auth/v1/cli/", http.NotFoundHandler())
	mux.Handle(openapi.AuthLoginPath, authentication)
	mux.Handle(openapi.AuthLogoutPath, authentication)
	mux.Handle(openapi.AuthSessionPath, authentication)
	mux.Handle("/api/admin/", admin)
	mux.Handle("/api/console/", console)
	mux.Handle("/api/", panelHandler)
	mux.Handle("/", static)
	return mux
}

type serveOptions struct {
	recoverInherit                                               map[string]bool
	mcpIssuer, mcpClients, routerConfig                          string
	dbPath, networkSecretDir, socketPath, httpAddr, webDir       string
	trustProxyHeaders                                            bool
	workerHTTPSAddr, workerMTLSCA, workerMTLSCert, workerMTLSKey string
	workerBindings                                               bindingFlags
}

func parseServeOptions(args []string, output io.Writer) (serveOptions, error) {
	var options serveOptions
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(output)
	var databaseFlag localprofile.PathFlag
	var socketFlag localprofile.PathFlag
	flags.Var(&databaseFlag, "db", localprofile.PathUsage(localprofile.DatabasePath, "Target SQLite database path"))
	flags.StringVar(&options.networkSecretDir, "network-secret-dir", "", "Network secret directory (default: <absolute-db-path>.network-secrets)")
	flags.Var(&socketFlag, "socket", localprofile.PathUsage(localprofile.SocketPath, "Unix Socket path"))
	flags.StringVar(&options.httpAddr, "http-addr", "127.0.0.1:18100", "Private HTTP listen address for Web Panel")
	flags.StringVar(&options.webDir, "web-dir", "web/dist", "Built Web Panel directory")
	flags.StringVar(&options.mcpIssuer, "mcp-issuer", os.Getenv("OPENAGENTX_MCP_ISSUER"), "Enable embedded OAuth and MCP with this canonical HTTPS origin (default: OPENAGENTX_MCP_ISSUER)")
	flags.StringVar(&options.mcpClients, "mcp-clients", "", "Absolute path to private preregistered OAuth client configuration")
	flags.StringVar(&options.routerConfig, "router-config", "", "Private Router model configuration for MCP consultation and automatic dispatch")
	flags.BoolVar(&options.trustProxyHeaders, "trust-proxy-headers", false, "Trust CF-Connecting-IP / X-Forwarded-For headers from loopback reverse proxy for login rate limiting")
	flags.StringVar(&options.workerHTTPSAddr, "worker-https-addr", "", "Optional HTTPS listen address for remote Workers")
	flags.StringVar(&options.workerMTLSCA, "worker-mtls-ca", "", "Remote Worker mTLS client CA PEM")
	flags.StringVar(&options.workerMTLSCert, "worker-mtls-cert", "", "Remote Worker mTLS server certificate PEM")
	flags.StringVar(&options.workerMTLSKey, "worker-mtls-key", "", "Remote Worker mTLS server private key")
	flags.Func("recover-inherit", "Allow verified same-host lease-loss recovery for one agent/backend (repeatable)", func(value string) error {
		agent, backend, ok := strings.Cut(value, "/")
		if !ok || domain.ValidateIdentifier("agent_id", agent) != nil || domain.ValidateIdentifier("backend_id", backend) != nil || strings.ContainsAny(value, "*") {
			return fmt.Errorf("expected an explicit agent/backend pair")
		}
		if options.recoverInherit == nil {
			options.recoverInherit = make(map[string]bool)
		}
		options.recoverInherit[value] = true
		return nil
	})
	flags.Var(&options.workerBindings, "worker-mtls-binding", "mTLS principal to Agent binding (principal=agent[,agent...]); repeatable")
	if err := flags.Parse(args); err != nil {
		return serveOptions{}, err
	}
	if flags.NArg() != 0 {
		return serveOptions{}, fmt.Errorf("serve does not accept positional arguments")
	}
	if options.mcpIssuer == "" && (options.mcpClients != "" || options.routerConfig != "") {
		return serveOptions{}, fmt.Errorf("--mcp-clients and --router-config require --mcp-issuer")
	}
	resolver := localprofile.DefaultResolver()
	databasePath, err := resolver.Resolve(localprofile.DatabasePath, databaseFlag.Override())
	if err != nil {
		return serveOptions{}, fmt.Errorf("resolve database: %w", err)
	}
	socketPath, err := resolver.Resolve(localprofile.SocketPath, socketFlag.Override())
	if err != nil {
		return serveOptions{}, fmt.Errorf("resolve socket: %w", err)
	}
	if err := localprofile.EnsureDistinct(map[string]string{"database": databasePath.Path, "socket": socketPath.Path}); err != nil {
		return serveOptions{}, err
	}
	options.dbPath = databasePath.Path
	options.socketPath = socketPath.Path
	return options, nil
}

func serveUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: openagentx serve [--db <path>] [--socket <path>] [--http-addr 127.0.0.1:18100] [--web-dir web/dist] [--trust-proxy-headers] [--recover-inherit AGENT/BACKEND]")
	fmt.Fprintln(writer, "Optional remote commands: --mcp-issuer https://HOST [--mcp-clients /private/clients.json] [--router-config /private/router.json]")
	fmt.Fprintf(writer, "Default database source: $%s > $%s > ~/.openagentx/data/openagentx.db\n", localprofile.EnvDatabasePath, localprofile.EnvHome)
	fmt.Fprintf(writer, "Default socket source: $%s > $%s > ~/.openagentx/run/openagentx.sock\n", localprofile.EnvSocketPath, localprofile.EnvHome)
}

type bindingFlags map[string][]string

func (f *bindingFlags) String() string { return fmt.Sprint(map[string][]string(*f)) }

func (f *bindingFlags) Set(value string) error {
	parts := strings.SplitN(value, "=", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return fmt.Errorf("binding must be principal=agent[,agent...]")
	}
	if *f == nil {
		*f = make(bindingFlags)
	}
	principal := strings.TrimSpace(parts[0])
	for _, rawAgent := range strings.Split(parts[1], ",") {
		agent := strings.TrimSpace(rawAgent)
		if agent == "" {
			return fmt.Errorf("binding contains empty Agent")
		}
		(*f)[principal] = append((*f)[principal], agent)
	}
	return nil
}

type webUserSource interface {
	ListWebUsers(context.Context) ([]domain.WebUserRecord, error)
}

func loadAuthManager(ctx context.Context, source webUserSource) (*webAuth.Manager, error) {
	users, err := source.ListWebUsers(ctx)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, fmt.Errorf("OpenAgentX is not initialized; run openagentx init --db <path>")
	}
	store, ok := source.(webAuth.SessionStore)
	if !ok {
		return nil, fmt.Errorf("web user source does not provide persistent Web Sessions")
	}
	manager := webAuth.NewManager(webAuth.Config{Store: store})
	for _, record := range users {
		roles := make([]webAuth.Role, 0, len(record.Roles))
		for _, role := range record.Roles {
			switch role {
			case domain.WebRoleOwner:
				roles = append(roles, webAuth.RoleOwner)
			case domain.WebRoleOperator:
				roles = append(roles, webAuth.RoleOperator)
			case domain.WebRoleViewer:
				roles = append(roles, webAuth.RoleViewer)
			case domain.WebRoleCaller:
				roles = append(roles, webAuth.RoleCaller)
			default:
				return nil, fmt.Errorf("web user %q has unsupported role %q", record.Username, role)
			}
		}
		if err := manager.AddUser(webAuth.User{ID: record.PrincipalID, WebUserID: record.ID, Username: record.Username, Roles: roles, PasswordDigest: record.PasswordDigest}); err != nil {
			return nil, fmt.Errorf("load web user %q: %w", record.Username, err)
		}
	}
	return manager, nil
}

func staticHandler(directory string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqPath := filepath.Clean("/" + r.URL.Path)
		if reqPath == "." || reqPath == "/" {
			reqPath = "/index.html"
		}
		target := filepath.Join(directory, filepath.FromSlash(reqPath))
		if info, err := os.Stat(target); err != nil || info.IsDir() {
			reqPath = "/index.html"
			target = filepath.Join(directory, filepath.FromSlash(reqPath))
		}
		file, err := os.Open(target)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self'; manifest-src 'self'; object-src 'none'; script-src 'self'; style-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		if contentType := staticContentType(reqPath); contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), file)
	})
}

func staticContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	case ".json":
		return "application/json"
	default:
		return mime.TypeByExtension(filepath.Ext(path))
	}
}

func runSchema(args []string) int {
	dbPath, err := parseSchemaDatabase(args, os.Stderr)
	if err == flag.ErrHelp {
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "schema configuration: %v\n", err)
		schemaUsage(os.Stderr)
		return 2
	}
	if args[0] == "migrate" {
		if err = openagentsqlite.MigrateOffline(context.Background(), dbPath); err != nil {
			fmt.Fprintf(os.Stderr, "offline schema migration failed: %v\n", err)
			return 1
		}
		fmt.Printf("OpenAgentX schema v%d verified\n", migrations.CurrentVersion)
		return 0
	}
	db, err := openagentsqlite.Open(context.Background(), dbPath, openagentsqlite.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "schema verification failed: %v\n", err)
		return 1
	}
	defer db.Close()
	fmt.Printf("OpenAgentX schema v%d verified\n", migrations.CurrentVersion)
	return 0
}

func parseSchemaDatabase(args []string, output io.Writer) (string, error) {
	flags := flag.NewFlagSet("schema verify", flag.ContinueOnError)
	flags.SetOutput(output)
	var databaseFlag localprofile.PathFlag
	flags.Var(&databaseFlag, "db", localprofile.PathUsage(localprofile.DatabasePath, "Target SQLite database path"))
	if len(args) == 0 || (args[0] != "verify" && args[0] != "migrate") {
		return "", fmt.Errorf("schema subcommand must be verify or migrate")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return "", err
	}
	if flags.NArg() != 0 {
		return "", fmt.Errorf("schema does not accept positional arguments")
	}
	if args[0] == "migrate" && !databaseFlag.Override().Set {
		return "", fmt.Errorf("schema migrate requires --db pointing to an offline copy")
	}
	resolved, err := localprofile.DefaultResolver().Resolve(localprofile.DatabasePath, databaseFlag.Override())
	if err != nil {
		return "", fmt.Errorf("resolve database: %w", err)
	}
	return resolved.Path, nil
}

func schemaUsage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: openagentx schema verify [--db <path>]\n       openagentx schema migrate --db <offline-copy>")
	fmt.Fprintf(writer, "Default database source: $%s > $%s > ~/.openagentx/data/openagentx.db\n", localprofile.EnvDatabasePath, localprofile.EnvHome)
}
