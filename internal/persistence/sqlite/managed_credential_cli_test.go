package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	openapi "openagentx/internal/api"
	authapi "openagentx/internal/api/auth"
	externalapi "openagentx/internal/api/external"
	cliauth "openagentx/internal/auth/cli"
	externalcli "openagentx/internal/cli/external"
	"openagentx/internal/controlplane"
	"openagentx/internal/credentialstore"
	"openagentx/internal/domain"
)

// ExecuteCollaboration is the production CLI entrypoint. Its HTTP handlers,
// SQLite, owner authentication and credential files are real; native threads
// are explicit persisted fixtures rather than a provider execution claim.
func TestManagedLifetimeCLIEnablePersistAndAuthenticate(t *testing.T) {
	ctx := context.Background()
	r, _ := openTestRepository(t, nil)
	user := initializeCLITokenUser(t, r)
	var now = repositoryTestTime
	r.now = func() time.Time { return now }
	for _, agent := range []string{"rhythm", "oneaxe-pay"} {
		p := &domain.Principal{ID: "principal-" + agent, Kind: domain.PrincipalAgent, DisplayName: agent, Status: domain.IdentityActive}
		if err := r.CreatePrincipal(ctx, p, journalEvent("principal-"+agent, "principal.created", user.PrincipalID, "")); err != nil {
			t.Fatal(err)
		}
		a := &domain.AgentIdentity{ID: agent, PrincipalID: p.ID, OrganizationID: "default", DisplayName: agent, Status: domain.AgentIdentityActive, Version: 1}
		profile := &domain.AgentProfileRecord{AgentID: agent, Version: 1, InstructionsPath: "/isolated/" + agent + "/ROLE.md", WorkspaceRoot: "/isolated/" + agent}
		if err := r.CreateAgent(ctx, a, profile, journalEvent("agent-"+agent, "agent.created", user.PrincipalID, "default")); err != nil {
			t.Fatal(err)
		}
		f := repositoryFixture{ownerPrincipal: user.PrincipalID, agentPrincipal: p.ID, organizationID: "default", agentID: agent}
		task, msg, mail, event := newTaskDelivery(f, "cli-context-"+agent)
		binding := &domain.SessionBinding{ID: "native-" + agent, ContextID: task.ID, AgentID: agent, BackendID: "local", ProviderSessionID: "isolated-thread-" + agent, State: domain.SessionBindingActive, Version: 1, CreatedAt: now, UpdatedAt: now}
		if _, err := r.CreateTaskWithSession(ctx, task, msg, mail, event, binding); err != nil {
			t.Fatal(err)
		}
	}
	auth, err := cliauth.NewService(r, cliauth.Config{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	service, err := controlplane.NewExternalSessionService(r, nil, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	ah, err := authapi.NewCLIHandler(auth)
	if err != nil {
		t.Fatal(err)
	}
	eh, err := externalapi.NewHandler(service, auth)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/auth/", ah)
	mux.Handle(externalapi.Prefix, eh)
	dir, err := os.MkdirTemp("", "oax-managed-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	issued, err := auth.Login(ctx, "owner", "correct password")
	if err != nil {
		t.Fatal(err)
	}
	ownerPath := filepath.Join(dir, "owner", "credentials.json")
	ownerStore, err := credentialstore.New(ownerPath, credentialstore.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ownerCredential := credentialstore.Credential{SocketPath: socket, InstallationID: issued.Principal.InstallationID, Username: issued.Principal.Username, TokenID: issued.Principal.TokenID, Token: issued.Token, AbsoluteExpires: issued.Principal.ExpiresAt}
	if err = ownerStore.Save(ownerCredential); err != nil {
		t.Fatal(err)
	}
	var first domain.ExternalSessionBinding
	for _, agent := range []string{"oneaxe-pay", "rhythm"} {
		peer := "rhythm"
		if agent == "rhythm" {
			peer = "oneaxe-pay"
		}
		sessionPath := filepath.Join(dir, agent, "credentials.json")
		args := []string{"enable", "--agent", agent, "--peers", peer, "--context-task", "task-cli-context-" + agent, "--backend", "local", "--expected-generation", "0", "--socket", socket, "--credentials", ownerPath, "--session-file", sessionPath}
		// newTaskDelivery prefixes suffixes with task-.
		var out, errOut bytes.Buffer
		code := externalcli.ExecuteCollaboration(args, &out, &errOut)
		if code != 0 {
			t.Fatalf("enable exit=%d error=%s", code, errOut.String())
		}
		if bytes.Contains(out.Bytes(), []byte("oax_ext_")) || bytes.Contains(out.Bytes(), []byte(issued.Token)) {
			t.Fatal("CLI printed secret")
		}
		var receipt struct {
			Binding        domain.ExternalSessionBinding `json:"binding"`
			CredentialFile string                        `json:"credential_file"`
		}
		if err = json.Unmarshal(out.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.Binding.ExpiryPolicy != domain.ExternalCredentialUntilRevoked || receipt.Binding.TokenExpiresAt != nil || receipt.Binding.Generation != 1 || receipt.CredentialFile != sessionPath {
			t.Fatal("invalid CLI receipt")
		}
		if agent == "oneaxe-pay" {
			first = receipt.Binding
		}
		info, err := os.Stat(sessionPath)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("insecure credential file", err)
		}
		store, err := credentialstore.New(sessionPath, credentialstore.Options{AllowManagedSession: true})
		if err != nil {
			t.Fatal(err)
		}
		cred, err := store.Load(socket, issued.Principal.InstallationID, agent)
		if err != nil || cred.ExpiryPolicy != domain.ExternalCredentialUntilRevoked || !cred.AbsoluteExpires.IsZero() {
			t.Fatal("credential did not persist", err)
		}
		t.Logf("CLI collaborate enable --agent %s --peers %s --context-task task-cli-context-%s --backend local --expected-generation 0: generation=1 policy=until_revoked expires=null file_mode=0600", agent, peer, agent)
		out.Reset()
		errOut.Reset()
		if code = externalcli.ExecuteCollaboration(args, &out, &errOut); code == 0 {
			t.Fatal("same generation CLI retry duplicated rotation")
		}
	}
	now = now.Add(31 * 24 * time.Hour)
	for _, agent := range []string{"oneaxe-pay", "rhythm"} {
		var out, errOut bytes.Buffer
		code := externalcli.ExecuteCollaboration([]string{"status", "--agent", agent, "--socket", socket, "--credentials", ownerPath, "--session-file", filepath.Join(dir, agent, "credentials.json")}, &out, &errOut)
		if code != 0 {
			t.Fatalf("day31 participant status failed exit=%d error=%s", code, errOut.String())
		}
		var b domain.ExternalSessionBinding
		if err = json.Unmarshal(out.Bytes(), &b); err != nil || b.AgentID != agent || b.ExpiryPolicy != domain.ExternalCredentialUntilRevoked {
			t.Fatal("invalid day31 status", err)
		}
		t.Logf("CLI collaborate status --agent %s: day31 authenticated as bound Agent", agent)
	}
	// Ordinary CLI Bearer is still expired even though Agent credentials survive.
	req, _ := http.NewRequest("GET", "http://unix"+openapi.CLIAuthSessionPath, nil)
	req.Header.Set("Authorization", "Bearer "+issued.Token)
	if _, err = auth.AuthenticateRequest(req); err == nil {
		t.Fatal("ordinary CLI bearer became indefinite")
	}
	if err = service.Revoke(ctx, user.PrincipalID, "oneaxe-pay", first.Generation); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := externalcli.ExecuteCollaboration([]string{"status", "--agent", "oneaxe-pay", "--socket", socket, "--credentials", ownerPath, "--session-file", filepath.Join(dir, "oneaxe-pay", "credentials.json")}, &out, &errOut); code == 0 {
		t.Fatal("revoked dedicated credential still accepted")
	}
	t.Log("CLI revoked participant denied; ordinary owner bearer expired; stale enable CAS preserved original binding")
	preserveLifetimeEvidence(t, managedFixture{r: r})
}
