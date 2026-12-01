//go:build linux

package cli_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	api "openagentx/internal/api"
	apiauth "openagentx/internal/api/auth"
	consoleapi "openagentx/internal/api/console"
	"openagentx/internal/api/panel"
	cliauth "openagentx/internal/auth/cli"
	"openagentx/internal/auth/localpeer"
	admincli "openagentx/internal/cli/admin"
	consoleclient "openagentx/internal/client/console"
	"openagentx/internal/controlplane"
	"openagentx/internal/persistence/sqlite"
)

type peerFixture struct {
	repository *sqlite.Repository
	database   *sql.DB
	auth       *cliauth.Service
	handler    http.Handler
}

func peerTestFixture(t *testing.T) peerFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	if code := admincli.ExecuteInit([]string{"--db", path}, admincli.Dependencies{Out: io.Discard, Err: io.Discard, ReadPassword: func(string) (string, error) { return "isolated test password", nil }}); code != 0 {
		t.Fatalf("init exit=%d", code)
	}
	repo, err := sqlite.Open(context.Background(), path, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.Close() })
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	service, err := cliauth.NewService(repo, cliauth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = service.EnableLocalOwner(context.Background()); err != nil {
		t.Fatal(err)
	}
	authHandler, err := apiauth.NewCLIHandler(service)
	if err != nil {
		t.Fatal(err)
	}
	consoleHandler, err := consoleapi.NewCLIHandler(repo, service)
	if err != nil {
		t.Fatal(err)
	}
	commands, err := controlplane.NewCommandService(repo, controlplane.NewMemoryWakeupBroker(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	panelHandler, err := panel.NewCLIHandler(repo, commands, service)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/auth/v1/cli/", authHandler)
	mux.Handle("/api/console/", consoleHandler)
	mux.Handle("/api/control/", panelHandler)
	return peerFixture{repo, raw, service, mux}
}

func peerServer(t *testing.T, handler http.Handler, connectionContext func(context.Context, net.Conn) context.Context) (*http.Client, string) {
	t.Helper()
	root, err := os.MkdirTemp("", "oax-peer-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	path := filepath.Join(root, "control.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ConnContext: connectionContext}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	t.Cleanup(func() { transport.CloseIdleConnections(); server.Close(); <-done })
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}, path
}

func peerRequest(t *testing.T, client *http.Client, method, path string, headers http.Header) (int, []byte) {
	t.Helper()
	r, err := http.NewRequest(method, "http://unix"+path, bytes.NewBufferString("{}"))
	if err != nil {
		t.Fatal(err)
	}
	r.Header = headers
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body
}

func ledgerCounts(t *testing.T, f peerFixture) [3]int {
	t.Helper()
	var values [3]int
	for i, table := range []string{"tasks", "event_journal", "cli_tokens"} {
		if err := f.database.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&values[i]); err != nil {
			t.Fatal(err)
		}
	}
	return values
}

func TestLocalPeerRealHTTPAndExplicitIdentity(t *testing.T) {
	f := peerTestFixture(t)
	httpClient, path := peerServer(t, f.handler, localpeer.ConnContext)
	before := ledgerCounts(t, f)
	code, body := peerRequest(t, httpClient, "GET", api.CLIAuthSessionPath, nil)
	var session api.CLISessionResponse
	if err := json.Unmarshal(body, &session); err != nil {
		t.Fatal(err)
	}
	if code != 200 || session.AuthKind != api.AuthKindLocalPeer || strings.Contains(string(body), "absolute_expires_at") || strings.Contains(string(body), "token_id") {
		t.Fatalf("local session status=%d auth_kind=%s", code, session.AuthKind)
	}
	local, err := consoleclient.NewUnixClient(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = local.UseLocalPeer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = local.ListAgentOptions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = local.UseCredential(context.Background(), "wrong-installation", "invalid"); err == nil {
		t.Fatal("explicit invalid credential accepted")
	}
	if _, err = local.ListAgentOptions(context.Background()); err == nil {
		t.Fatal("failed explicit identity reused local owner")
	}
	if _, err = local.UseLocalPeer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = local.LoginCredential(context.Background(), "owner", "wrong password"); err == nil {
		t.Fatal("wrong password accepted")
	}
	if _, err = local.ListAgentOptions(context.Background()); err == nil {
		t.Fatal("failed explicit login reused local owner")
	}
	for name, headers := range map[string]http.Header{
		"empty authorization": {"Authorization": {""}}, "bad token": {"Authorization": {"Bearer invalid"}},
		"wrong scheme": {"Authorization": {"Basic fixture"}}, "duplicate authorization": {"Authorization": {"Bearer one", "Bearer two"}},
		"cookie": {"Cookie": {"openagentx_session=invalid"}}, "proxy identity": {"Proxy-Authorization": {"Bearer invalid"}},
		"wrong installation": {"X-Openagentx-Installation": {"wrong-installation"}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, route := range []struct{ method, path string }{{"GET", consoleapi.AgentsPath}, {"POST", "/api/control/v1/tasks"}} {
				code, _ := peerRequest(t, httpClient, route.method, route.path, headers)
				if code != 401 {
					t.Fatalf("%s %s status=%d", route.method, route.path, code)
				}
			}
		})
	}
	if after := ledgerCounts(t, f); after != before {
		t.Fatalf("read/rejected requests changed ledger: %v -> %v", before, after)
	}
	// Exercise wire serialization, token identity and revocation, not just Login().
	bearer, err := consoleclient.NewUnixClient(path)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := bearer.LoginCredential(context.Background(), "owner", "isolated test password")
	if err != nil {
		t.Fatal(err)
	}
	if len(issued.Token) < 32 || issued.AuthKind != api.AuthKindBearer || issued.Principal.TokenID == "" {
		t.Fatal("login wire response lost bearer token")
	}
	current, err := bearer.Session(context.Background())
	if err != nil || current.AuthKind != api.AuthKindBearer {
		t.Fatalf("bearer session error=%v", err)
	}
	if err = bearer.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	code, _ = peerRequest(t, httpClient, "GET", consoleapi.AgentsPath, http.Header{"Authorization": {"Bearer " + issued.Token}})
	if code != 401 {
		t.Fatalf("revoked explicit token upgraded status=%d", code)
	}
	// A deliberately low-privilege account is fixture setup, not a management bypass.
	if _, err = f.database.Exec(`INSERT INTO principals(principal_id,kind,display_name,status,created_at,updated_at) SELECT 'human-viewer','human','Viewer','active',created_at,updated_at FROM principals WHERE principal_id=?`, session.Principal.PrincipalID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.database.Exec(`INSERT INTO web_users(web_user_id,principal_id,username,password_hash,roles_json,status,password_changed_at,created_at,updated_at) SELECT 'web-viewer','human-viewer','viewer',password_hash,'["viewer"]','active',password_changed_at,created_at,updated_at FROM web_users WHERE username='owner'`); err != nil {
		t.Fatal(err)
	}
	issued, err = bearer.LoginCredential(context.Background(), "viewer", "isolated test password")
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Authorization": {"Bearer " + issued.Token}}
	code, _ = peerRequest(t, httpClient, "GET", consoleapi.AgentsPath, headers)
	if code != 200 {
		t.Fatalf("viewer read status=%d", code)
	}
	code, _ = peerRequest(t, httpClient, "POST", "/api/control/v1/tasks", headers)
	if code != 403 {
		t.Fatalf("viewer upgraded status=%d", code)
	}
}

func TestLocalPeerMissingAndFailedEvidenceRejectsRealRoutes(t *testing.T) {
	f := peerTestFixture(t)
	root, err := os.MkdirTemp("", "oax-closed-peer-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	listener, err := net.Listen("unix", filepath.Join(root, "closed.sock"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("unix", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	closed, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	listener.Close()
	closed.Close()
	nonUnix, other := net.Pipe()
	defer nonUnix.Close()
	defer other.Close()
	for name, fn := range map[string]func(context.Context, net.Conn) context.Context{
		"missing":   nil,
		"closed FD": func(ctx context.Context, _ net.Conn) context.Context { return localpeer.ConnContext(ctx, closed) },
		"non Unix":  func(ctx context.Context, _ net.Conn) context.Context { return localpeer.ConnContext(ctx, nonUnix) },
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := peerServer(t, f.handler, fn)
			before := ledgerCounts(t, f)
			for _, route := range []struct{ method, path string }{{"GET", consoleapi.AgentsPath}, {"POST", "/api/control/v1/tasks"}} {
				code, _ := peerRequest(t, client, route.method, route.path, nil)
				if code != 401 {
					t.Fatalf("status=%d", code)
				}
			}
			if ledgerCounts(t, f) != before {
				t.Fatal("rejected request changed ledger")
			}
		})
	}
}

func TestLocalPeerRevalidatesOwnerAndInstallation(t *testing.T) {
	for name, mutation := range map[string]string{
		"disabled user":            `UPDATE web_users SET status='disabled' WHERE username='owner'`,
		"disabled principal":       `UPDATE principals SET status='disabled' WHERE kind='human'`,
		"wrong principal kind":     `UPDATE principals SET kind='system' WHERE kind='human'`,
		"lost owner role":          `UPDATE web_users SET roles_json='["viewer"]' WHERE username='owner'`,
		"ambiguous initialization": `INSERT INTO event_journal(event_id,aggregate_type,aggregate_id,event_type,actor_principal_id,organization_id,payload_json,created_at) SELECT 'duplicate-initial-owner',aggregate_type,aggregate_id,event_type,actor_principal_id,organization_id,payload_json,created_at FROM event_journal WHERE event_type='web_user.created'`,
		"replacement installation": `UPDATE installation_metadata SET installation_id='replacement-installation'`,
	} {
		t.Run(name, func(t *testing.T) {
			f := peerTestFixture(t)
			client, _ := peerServer(t, f.handler, localpeer.ConnContext)
			// Controlled corruption of a disposable fixture to cover fail-closed paths.
			if _, err := f.database.Exec(mutation); err != nil {
				t.Fatal(err)
			}
			before := ledgerCounts(t, f)
			for _, route := range []struct{ method, path string }{{"GET", consoleapi.AgentsPath}, {"POST", "/api/control/v1/tasks"}} {
				code, _ := peerRequest(t, client, route.method, route.path, nil)
				if code != 401 {
					t.Fatalf("status=%d", code)
				}
			}
			if ledgerCounts(t, f) != before {
				t.Fatal("failed owner validation changed ledger")
			}
		})
	}
}

func TestLocalPeerAbsentInitializationDoesNotGrantOwner(t *testing.T) {
	repository, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "uninitialized.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	service, err := cliauth.NewService(repository, cliauth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = service.EnableLocalOwner(context.Background()); err == nil {
		t.Fatal("uninitialized installation acquired owner")
	}
	handler, err := apiauth.NewCLIHandler(service)
	if err != nil {
		t.Fatal(err)
	}
	client, _ := peerServer(t, handler, localpeer.ConnContext)
	code, _ := peerRequest(t, client, "GET", api.CLIAuthSessionPath, nil)
	if code != 401 {
		t.Fatalf("uninitialized session status=%d", code)
	}
}
