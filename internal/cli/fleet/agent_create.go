package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
	"net/http"
	"net/url"
	openapi "openagentx/internal/api"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	fleetmodel "openagentx/internal/fleet"
	"openagentx/internal/localprofile"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/worker"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func executeAgentList(args []string, deps Dependencies) int {
	o, err := parseAgentOptions("list", args, deps)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(deps.Err, err)
		return 2
	}
	ctx := deps.Context
	if ctx == nil {
		ctx = context.Background()
	}
	_, session, err := authenticateFleetClient(ctx, o.paths, domain.WebRoleViewer, domain.CLIScopeConsoleRead, deps)
	if err != nil {
		fmt.Fprintln(deps.Err, sessionError(err, o.paths.socket, o.paths.credentials))
		return 1
	}
	if o.includePending && (!o.paths.localPeer || session.AuthKind != openapi.AuthKindLocalPeer || !roleAllowed(session.Principal.Roles, domain.WebRoleOwner)) {
		fmt.Fprintln(deps.Err, "待接入项仅限本机 owner 查阅")
		return 1
	}
	api, err := newAgentAPI(o.paths, session, deps)
	if err != nil {
		fmt.Fprintln(deps.Err, err)
		return 1
	}
	defer api.http.CloseIdleConnections()
	result := struct {
		Agents []directoryEntry `json:"agents"`
	}{Agents: []directoryEntry{}}
	cursor := ""
	for {
		var page struct {
			Agents     []directoryEntry `json:"agents"`
			NextCursor string           `json:"next_cursor"`
			HasMore    bool             `json:"has_more"`
		}
		if err = api.call(ctx, http.MethodGet, openapi.ObserveAgentsPath+"?limit=500&cursor="+url.QueryEscape(cursor), nil, &page); err != nil {
			fmt.Fprintln(deps.Err, err)
			return 1
		}
		if page.Agents == nil || len(page.Agents) > 500 {
			fmt.Fprintln(deps.Err, "invalid Agent directory response")
			return 1
		}
		last := cursor
		for _, a := range page.Agents {
			if domain.ValidateIdentifier("agent_id", a.ID) != nil || a.ID <= last {
				fmt.Fprintln(deps.Err, "Agent directory cursor did not advance")
				return 1
			}
			last = a.ID
		}
		result.Agents = append(result.Agents, page.Agents...)
		if !page.HasMore {
			if page.NextCursor != "" {
				fmt.Fprintln(deps.Err, "inconsistent final Agent directory cursor")
				return 1
			}
			break
		}
		if len(page.Agents) == 0 || page.NextCursor != last || last <= cursor {
			fmt.Fprintln(deps.Err, "invalid next Agent directory cursor")
			return 1
		}
		cursor = last
		if len(result.Agents) > 1000000 {
			fmt.Fprintln(deps.Err, "Agent directory exceeded safety limit")
			return 1
		}
	}
	if o.includePending {
		result.Agents, err = withPending(ctx, o, session, result.Agents, deps)
		if err != nil {
			fmt.Fprintln(deps.Err, err)
			return 1
		}
	}
	if o.jsonOutput {
		if json.NewEncoder(deps.Out).Encode(result) != nil {
			return 1
		}
		return 0
	}
	for _, a := range result.Agents {
		if o.includePending {
			fmt.Fprintf(deps.Out, "%s\t%s\t%s\t%s\t%s\n", a.ID, a.DisplayName, a.State, a.BlockingReason, a.NextAction)
			continue
		}
		fmt.Fprintf(deps.Out, "%s\t%s\t%s\t%s\n", a.ID, a.DisplayName, a.Readiness.Reason, a.Summary)
	}
	return 0
}

func executeAgentCreate(args []string, deps Dependencies) int {
	var o agentOptions
	var summary, caps, roleFile string
	var mkdir, start, open bool
	f := flag.NewFlagSet("agent create", flag.ContinueOnError)
	f.SetOutput(deps.Err)
	var manifest, database, socket, workers, credentials localprofile.PathFlag
	f.Var(&manifest, "file", "Fleet manifest")
	f.Var(&database, "db", "Database path (not opened for registration)")
	f.Var(&socket, "socket", "Daemon socket")
	f.Var(&workers, "worker-dir", "Private Worker config directory")
	f.Var(&credentials, "credentials", "Credential store")
	f.StringVar(&o.id, "id", "", "Stable Agent ID")
	f.StringVar(&o.name, "name", "", "Display name")
	f.StringVar(&o.workspace, "workspace", "", "Owned workspace directory")
	f.StringVar(&o.roleText, "role", "", "Role text")
	f.StringVar(&roleFile, "role-file", "", "Role Markdown to snapshot privately")
	f.StringVar(&summary, "summary", "", "Public single-line summary (240 characters maximum)")
	f.StringVar(&o.runtime, "runtime", "codex", "codex, agy or agy-acp")
	f.StringVar(&o.model, "model", "", "Runtime model")
	f.StringVar(&o.binary, "runtime-binary", "", "Runtime executable")
	f.StringVar(&caps, "capabilities", "", "Comma-separated capabilities")
	f.StringVar(&o.organization, "organization-id", "default", "Organization ID")
	f.BoolVar(&mkdir, "mkdir", false, "Create missing workspace directories")
	f.BoolVar(&start, "start", false, "Start only this Worker and wait until ready")
	f.BoolVar(&open, "open", false, "Start and open the official native terminal (initializes the first thread without a model turn)")
	f.BoolVar(&o.jsonOutput, "json", false, "JSON receipt")
	f.DurationVar(&o.wait, "wait", 3*time.Minute, "Worker readiness deadline")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(deps.Err, err); return 1 }
	if f.NArg() != 0 || o.id == "" || o.workspace == "" || ((o.roleText == "") == (roleFile == "")) {
		return fail(errors.New("--id --workspace and exactly one of --role/--role-file are required"))
	}
	if o.name == "" {
		o.name = o.id
	}
	if o.id == fleetmodel.OverviewWindow {
		return fail(errors.New("Agent ID overview is reserved"))
	}
	if err := domain.ValidateIdentifier("agent_id", o.id); err != nil {
		return fail(err)
	}
	if o.runtime != "codex" && o.runtime != "agy" && o.runtime != openruntime.AGYACP {
		return fail(errors.New("runtime must be codex, agy or agy-acp"))
	}
	if o.wait <= 0 {
		return fail(errors.New("wait must be positive"))
	}
	if open && o.runtime != "codex" {
		return fail(errors.New("--open requires the Codex native runtime"))
	}
	if open && !deps.IsInteractive() {
		return fail(errors.New("--open requires an interactive TTY"))
	}
	if !domain.ValidAgentSummary(summary) {
		return fail(errors.New("summary must be one line of at most 240 Unicode characters"))
	}
	var err error
	o.paths, err = resolveFleetPaths(manifest, database, socket, workers, credentials)
	if err != nil {
		return fail(err)
	}
	o.workspace, err = filepath.Abs(o.workspace)
	if err != nil {
		return fail(err)
	}
	if err = controlplane.ValidateAgentWorkspace(o.workspace, mkdir); err != nil {
		return fail(err)
	}
	role := []byte(o.roleText + "\n")
	if roleFile != "" {
		source, e := filepath.Abs(roleFile)
		if e != nil {
			return fail(e)
		}
		role, err = controlplane.ReadAgentRole(source)
		if err != nil {
			return fail(err)
		}
	}
	if len(strings.TrimSpace(string(role))) == 0 || len(role) > 64<<10 {
		return fail(errors.New("role must contain 1..65536 bytes"))
	}
	o.role = filepath.Join(o.paths.workerDir, "identities", o.id+".role.md")
	o.identity = filepath.Join(o.paths.workerDir, "identities", o.id+".yaml")
	d := domain.AgentDefinition{Version: 1, AgentID: o.id, PrincipalID: "agent-" + o.id, OrganizationID: o.organization, DisplayName: o.name}
	d.Profile.InstructionsPath = o.role
	d.Profile.WorkspaceRoot = o.workspace
	d.Profile.Summary = summary
	d.Profile.Capabilities = []string{}
	if caps != "" {
		for _, c := range strings.Split(caps, ",") {
			d.Profile.Capabilities = append(d.Profile.Capabilities, strings.TrimSpace(c))
		}
	}
	profile := domain.AgentProfileRecord{AgentID: o.id, Version: 1, InstructionsPath: o.role, WorkspaceRoot: o.workspace, Summary: summary, Capabilities: d.Profile.Capabilities}
	if err = profile.Validate(); err != nil {
		return fail(err)
	}
	ctx := deps.Context
	if ctx == nil {
		ctx = context.Background()
	}
	client, session, err := authenticateFleetClient(ctx, o.paths, domain.WebRoleOwner, domain.CLIScopeConsoleControl, deps)
	if err != nil {
		return fail(fmt.Errorf("%s", sessionError(err, o.paths.socket, o.paths.credentials)))
	}
	if (start || open) && !contains(session.Principal.Scopes, string(domain.CLIScopeFleetLifecycle)) {
		return fail(errors.New("--start/--open requires fleet.lifecycle scope"))
	}
	api, err := newAgentAPI(o.paths, session, deps)
	if err != nil {
		return fail(err)
	}
	defer api.http.CloseIdleConnections()
	if o.binary == "" {
		o.binary = "codex"
		if o.runtime == "agy" || o.runtime == openruntime.AGYACP {
			o.binary = "agy-graft"
		}
	}
	if o.runtime == "agy" || o.runtime == openruntime.AGYACP {
		o.timeout = 30 * time.Minute
	}
	config, err := agentRuntimeConfig(o)
	if err != nil {
		return fail(err)
	}
	if _, err = validateWorkerConfig(config, o.id, o.paths.socket); err != nil {
		return fail(err)
	}
	identity, err := yaml.Marshal(d)
	if err != nil {
		return fail(err)
	}
	workerPath := filepath.Join(o.paths.workerDir, o.id+".yaml")
	files := []struct {
		path string
		data []byte
	}{{o.role, role}, {o.identity, identity}, {workerPath, config}}
	// A per-agent lock protects staged inputs and retry markers; Fleet has its own
	// aggregate lock. Never remove files after an uncertain API response.
	if err = ensureCreateDirectory(o.paths.workerDir); err != nil {
		return fail(err)
	}
	lock, err := unix.Open(filepath.Join(o.paths.workerDir, ".create-"+o.id+".lock"), unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return fail(err)
	}
	defer unix.Close(lock)
	if err = unix.Flock(lock, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fail(errors.New("Agent create already in progress"))
	}
	defer unix.Flock(lock, unix.LOCK_UN)
	for _, file := range files {
		if _, err = fleetmodel.CheckExactFile(file.path, file.data); err != nil {
			return fail(err)
		}
	}
	if m, e := fleetmodel.LoadFile(o.paths.manifest); e == nil {
		for _, a := range m.Agents {
			if a.AgentID == o.id && (a.IdentityFile != o.identity || a.WorkerConfig != workerPath) {
				return fail(errors.New("existing Fleet identity/configuration conflicts"))
			}
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return fail(e)
	}
	marker := filepath.Join(o.paths.workerDir, "identities", o.id+".create-pending.json")
	pending, _ := json.Marshal(openapi.RegisterAgentRequest{Definition: d})
	if err = ensureCreateDirectory(filepath.Dir(marker)); err != nil {
		return fail(err)
	}
	if _, err = fleetmodel.WriteExactFileAtomic(marker, pending, fleetmodel.AtomicFileOptions{}); err != nil {
		return fail(err)
	}
	if mkdir {
		if err = controlplane.CreateAgentWorkspace(o.workspace); err != nil {
			return fail(err)
		}
	}
	if err = controlplane.ValidateAgentWorkspace(o.workspace, false); err != nil {
		return fail(err)
	}
	for _, file := range files {
		if _, err = fleetmodel.WriteExactFileAtomic(file.path, file.data, fleetmodel.AtomicFileOptions{}); err != nil {
			return fail(err)
		}
	}
	if err = persistAgentEnvironment(o, workerPath, deps); err != nil {
		return fail(err)
	}
	if err = fleetmodel.AddAgent(o.paths.manifest, fleetmodel.Agent{AgentID: o.id, IdentityFile: o.identity, WorkerConfig: workerPath, Enabled: false}); err != nil {
		return fail(err)
	}
	var result openapi.RegisterAgentResponse
	if err = api.call(ctx, http.MethodPost, openapi.ControlRegisterAgentPath, openapi.RegisterAgentRequest{Definition: d}, &result); err != nil {
		return fail(fmt.Errorf("registration unconfirmed; retained private inputs and recovery marker %s; retry identical create: %w", marker, err))
	}
	if result.AgentID != o.id || result.Created == result.Replayed {
		return fail(errors.New("registration response invalid; recovery marker retained"))
	}
	o.registeredResume = true // the live registration receipt is the activation authority
	if err = os.Remove(marker); err != nil {
		return fail(err)
	}
	if start || open {
		quiet := deps
		quiet.Out = deps.Err
		readyCtx, cancel := context.WithTimeout(ctx, o.wait)
		defer cancel()
		if err = startAgent(readyCtx, client, api, o, quiet); err != nil {
			return fail(fmt.Errorf("Agent registered; Worker readiness unconfirmed: %w", err))
		}
	}
	if open {
		attached, e := client.Attach(ctx, o.id, "normal")
		if e != nil {
			return fail(e)
		}
		if _, e = worker.RequestInitialSession(ctx, o.paths.socket, worker.RecoveryIdentity{AgentID: o.id, WorkerID: attached.WorkerInstanceID, Generation: attached.Generation}); e != nil {
			return fail(e)
		}
	}
	if o.jsonOutput {
		if err = json.NewEncoder(deps.Out).Encode(struct {
			openapi.RegisterAgentResponse
			Ready bool `json:"ready"`
		}{result, start || open}); err != nil {
			return fail(err)
		}
	} else {
		fmt.Fprintf(deps.Out, "领域负责人 %s 已登记，工作目录 %s\n", o.id, o.workspace)
	}
	if open {
		o.native = true
		cleanup, e := prepareNativeTTY(o, deps)
		if e != nil {
			return fail(e)
		}
		defer cleanup()
		if err = openAgentNative(ctx, o, deps); err != nil {
			return fail(err)
		}
	}
	return 0
}

func ensureCreateDirectory(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("private directory must be absolute")
	}
	current := "/"
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Clean(path), "/"), "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err = os.Mkdir(current, 0700); err != nil {
				return err
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("private scaffold must not traverse symlinks")
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	var stat unix.Stat_t
	if err = unix.Stat(path, &stat); err != nil {
		return err
	}
	if int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0077 != 0 {
		return errors.New("private scaffold directory must be owned by current user with mode 0700")
	}
	return nil
}
