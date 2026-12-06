package panel

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	openapi "openagentx/internal/api"
	authapi "openagentx/internal/api/auth"
	cliauth "openagentx/internal/auth/cli"
	"openagentx/internal/auth/localpeer"
	admincli "openagentx/internal/cli/admin"
	fleetcli "openagentx/internal/cli/fleet"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHotRegisterRealUDSCLIAndSSE(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db := filepath.Join(root, "db.sqlite")
	deps := admincli.DefaultDependencies()
	deps.Out = io.Discard
	deps.Err = io.Discard
	deps.ReadPassword = func(string) (string, error) { return "fixture-owner-password", nil }
	if code := admincli.ExecuteInit([]string{"--db", db}, deps); code != 0 {
		t.Fatal("init failed")
	}
	repo, err := sqlite.Open(ctx, db, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	auth, err := cliauth.NewService(repo, cliauth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = auth.EnableLocalOwner(ctx); err != nil {
		t.Fatal(err)
	}
	commands, _ := controlplane.NewCommandService(repo, nil, time.Now)
	h, err := NewCLIHandler(repo, commands, auth)
	if err != nil {
		t.Fatal(err)
	}
	ah, _ := authapi.NewCLIHandler(auth)
	mux := http.NewServeMux()
	mux.Handle("/api/auth/", ah)
	mux.Handle("/", h)
	socket := filepath.Join(root, "control.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(socket, 0600)
	server := &http.Server{Handler: mux, ConnContext: localpeer.ConnContext}
	go server.Serve(listener)
	defer server.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	post := func(token string, body any) int {
		data, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, "http://unix"+openapi.ControlRegisterAgentPath, bytes.NewReader(data))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode == 400 {
			t.Logf("bad request: %s", raw)
		}
		return res.StatusCode
	}
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	os.Chmod(workspace, 0775)
	role := filepath.Join(root, "ROLE.md")
	os.WriteFile(role, []byte("# Role\n\nlegacy safe summary\n"), 0600)
	definition := domain.AgentDefinition{Version: 1, AgentID: "first", PrincipalID: "agent-first", OrganizationID: "default", DisplayName: "First"}
	definition.Profile.InstructionsPath = role
	definition.Profile.WorkspaceRoot = workspace
	definition.Profile.Summary = "Explicit summary"
	definition.Profile.Capabilities = []string{"coding"}
	if _, e := controlplane.ReadAgentRole(role); e != nil {
		t.Fatalf("role validation: %v", e)
	}
	request := openapi.RegisterAgentRequest{Definition: definition}
	before, _ := repo.LatestJournalSequence(ctx)
	if status := post("", request); status != 200 {
		t.Fatalf("register=%d", status)
	}
	after, _ := repo.LatestJournalSequence(ctx)
	if after != before+2 {
		t.Fatalf("expected atomic principal+agent events: %d/%d", before, after)
	}
	if status := post("", request); status != 200 {
		t.Fatalf("replay=%d", status)
	}
	replayed, _ := repo.LatestJournalSequence(ctx)
	if replayed != after {
		t.Fatal("replay appended event")
	}
	request.Definition.Profile.Summary = "conflict"
	if status := post("", request); status != 409 {
		t.Fatalf("conflict=%d", status)
	}
	request.Definition.Profile.Summary = definition.Profile.Summary
	if status := post("bad-credential", request); status != 401 {
		t.Fatalf("invalid explicit credential fell back: %d", status)
	}
	owner, _ := repo.GetWebUserByUsername(ctx, "owner")
	fixtureDB, e := sql.Open("sqlite3", db)
	if e != nil {
		t.Fatal(e)
	}
	defer fixtureDB.Close()
	for _, role := range []domain.WebRole{domain.WebRoleOperator, domain.WebRoleCaller, domain.WebRoleViewer} {
		u, e := repo.CreateWebUser(ctx, owner, string(role), string(role), owner.PasswordDigest, domain.WebRoleViewer)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = fixtureDB.Exec(`UPDATE web_users SET roles_json=? WHERE web_user_id=?`, fmt.Sprintf(`["%s"]`, role), u.ID); e != nil {
			t.Fatal(e)
		}
		issued, e := auth.Login(ctx, u.Username, "fixture-owner-password")
		if e != nil {
			t.Fatal(e)
		}
		if status := post(issued.Token, map[string]any{"malformed": true}); status != 403 {
			t.Fatalf("role %s malformed body precedence=%d", role, status)
		}
	}
	agentUser, e := repo.CreateWebUser(ctx, owner, "agentactor", "Agent actor", owner.PasswordDigest, domain.WebRoleViewer)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = fixtureDB.Exec(`UPDATE web_users SET roles_json='["owner"]' WHERE web_user_id=?`, agentUser.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = fixtureDB.Exec(`UPDATE principals SET kind='agent' WHERE principal_id=?`, agentUser.PrincipalID); e != nil {
		t.Fatal(e)
	}
	agentToken, e := auth.Login(ctx, "agentactor", "fixture-owner-password")
	if e != nil {
		t.Fatal(e)
	}
	if status := post(agentToken.Token, map[string]any{"malformed": true}); status != 403 {
		t.Fatalf("agent principal owner credential=%d", status)
	}
	issued, _ := auth.Login(ctx, "owner", "fixture-owner-password")
	tcp := httptest.NewServer(mux)
	defer tcp.Close()
	data, _ := json.Marshal(request)
	req, _ := http.NewRequest(http.MethodPost, tcp.URL+openapi.ControlRegisterAgentPath, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+issued.Token)
	res, err := tcp.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("TCP owner=%d", res.StatusCode)
	}
	// CLI is a real UDS consumer; no daemon restart, offline DB apply or model call.
	var out, stderr bytes.Buffer
	cliDeps := fleetcli.DefaultDependencies()
	cliDeps.Out = &out
	cliDeps.Err = &stderr
	cliDeps.UserHomeDir = func() (string, error) { return root, nil }
	cliDeps.IsInteractive = func() bool { return false }
	common := []string{"--socket", socket, "--db", db, "--file", filepath.Join(root, "fleet.yaml"), "--worker-dir", filepath.Join(root, "workers")}
	args := append([]string{"create", "--id", "second", "--workspace", workspace, "--role", "Own the isolated fixture.", "--summary", "Dynamic owner", "--runtime", "codex", "--model", "test-model", "--json"}, common...)
	// Manifest parent must be private even under permissive process umask.
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if code := fleetcli.ExecuteAgent(args, cliDeps); code != 0 {
		t.Fatalf("CLI create=%d %s", code, stderr.String())
	}
	out.Reset()
	if code := fleetcli.ExecuteAgent(args, cliDeps); code != 0 {
		t.Fatalf("CLI replay=%d %s", code, stderr.String())
	}
	out.Reset()
	if code := fleetcli.ExecuteAgent(append([]string{"list", "--json"}, common...), cliDeps); code != 0 {
		t.Fatalf("CLI list=%d %s", code, stderr.String())
	}
	var listed struct {
		Agents []readyAgent `json:"agents"`
	}
	if err = json.Unmarshal(out.Bytes(), &listed); err != nil || len(listed.Agents) != 2 || listed.Agents[1].Summary != "Dynamic owner" || listed.Agents[1].DisplayName != "second" {
		t.Fatalf("directory=%s err=%v", out.String(), err)
	}
	res, err = client.Get("http://unix/api/observe/v1/agents?limit=1")
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Next string `json:"next_cursor"`
		More bool   `json:"has_more"`
	}
	json.NewDecoder(res.Body).Decode(&page)
	res.Body.Close()
	if !page.More || page.Next != "first" {
		t.Fatalf("page=%+v", page)
	}
	// SSE projects only safe metadata and the explicit summary, never ROLE content.
	streamCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ = http.NewRequestWithContext(streamCtx, http.MethodGet, fmt.Sprintf("http://unix/api/observe/v1/events/stream?mode=normal&after_sequence=%d", before), nil)
	res, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	scan := bufio.NewScanner(res.Body)
	found := false
	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		if strings.Contains(line, "legacy safe summary") || strings.Contains(line, "instructions_path") {
			t.Fatal("ROLE leaked into SSE")
		}
		var ev openapi.JournalEventReadModel
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil && ev.EventType == "agent.created" && ev.AggregateID == "second" {
			found = ev.Agent != nil && ev.Agent.Summary == "Dynamic owner"
			break
		}
	}
	if !found {
		t.Fatal("dynamic creation was absent from normal SSE")
	}
	// Exercise the actual default hidden profile layout, without path overrides.
	defaultHome := filepath.Join(root, "default-home")
	os.Mkdir(defaultHome, 0700)
	t.Setenv("HOME", defaultHome)
	t.Setenv("OPENAGENTX_HOME", "")
	os.Unsetenv("OPENAGENTX_HOME")
	t.Setenv("OPENAGENTX_WORKER_DIR", "")
	os.Unsetenv("OPENAGENTX_WORKER_DIR")
	t.Setenv("OPENAGENTX_FLEET_FILE", "")
	os.Unsetenv("OPENAGENTX_FLEET_FILE")
	cliDeps.UserHomeDir = func() (string, error) { return defaultHome, nil }
	if code := fleetcli.ExecuteAgent([]string{"create", "--id", "default-agent", "--workspace", workspace, "--role", "Default layout role.", "--model", "test-model", "--socket", socket, "--db", db}, cliDeps); code != 0 {
		t.Fatalf("default layout create=%d %s", code, stderr.String())
	}
	defaultRole := filepath.Join(defaultHome, ".openagentx", "workers", "identities", "default-agent.role.md")
	if _, e := os.Stat(defaultRole); e != nil {
		t.Fatal(e)
	}
	if roleSummary(defaultRole) != "Default layout role." {
		t.Fatal("default layout ROLE fallback missing")
	}
	reopened, err := sqlite.Open(ctx, db, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	_, profile, err := reopened.GetAgent(ctx, "second")
	if err != nil || profile.Summary != "Dynamic owner" {
		t.Fatal("summary not durable")
	}
}
func TestRoleSummaryRejectsPrivateSymlinkAndSecretText(t *testing.T) {
	root, err := os.MkdirTemp("", "oax-role-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	role := filepath.Join(root, "ROLE.md")
	os.WriteFile(role, []byte("# Role\n\nSafe first paragraph.\n\nSecond paragraph."), 0600)
	if _, e := controlplane.ReadAgentRole(role); e != nil {
		t.Logf("role validation diagnostic: %v", e)
	}
	if got := roleSummary(role); got != "Safe first paragraph." {
		t.Fatalf("summary=%q", got)
	}
	os.WriteFile(role, []byte("API_KEY=fixture-secret"), 0600)
	if roleSummary(role) != "" {
		t.Fatal("secret leaked")
	}
	other := filepath.Join(root, "elsewhere.md")
	os.WriteFile(other, []byte("credential content without labels"), 0600)
	os.Remove(role)
	os.Symlink(other, role)
	if roleSummary(role) != "" {
		t.Fatal("symlink leaked")
	}
	if roleSummary(other) != "" {
		t.Fatal("non-ROLE Markdown leaked")
	}
}
