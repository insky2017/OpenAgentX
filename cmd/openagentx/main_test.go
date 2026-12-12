package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	openapi "openagentx/internal/api"
	webAuth "openagentx/internal/auth/web"
	admincli "openagentx/internal/cli/admin"
	"openagentx/internal/domain"
	"openagentx/internal/localprofile"
)

type staticWebUsers struct {
	webAuth.SessionStore
	users []domain.WebUserRecord
	err   error
}

func TestDaemonMuxesKeepCLIAuthUDSOnly(t *testing.T) {
	cliCalls := 0
	panelCalls := 0
	cliHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cliCalls++
		w.WriteHeader(http.StatusNoContent)
	})
	panelHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		panelCalls++
		w.WriteHeader(http.StatusNoContent)
	})
	notFound := http.NotFoundHandler()
	unixMux := newUnixMux(notFound, cliHandler, notFound, notFound, panelHandler)
	udsCLI := httptest.NewRecorder()
	unixMux.ServeHTTP(udsCLI, httptest.NewRequest(http.MethodGet, openapi.CLIInstallationProbePath, nil))
	if udsCLI.Code != http.StatusNoContent || cliCalls != 1 {
		t.Fatalf("UDS CLI auth route status=%d calls=%d", udsCLI.Code, cliCalls)
	}
	udsWeb := httptest.NewRecorder()
	unixMux.ServeHTTP(udsWeb, httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, nil))
	if udsWeb.Code != http.StatusNotFound {
		t.Fatalf("UDS exposed Web login status=%d", udsWeb.Code)
	}

	webMux := newWebMux(notFound, notFound, notFound, panelHandler, notFound)
	webCLI := httptest.NewRecorder()
	webMux.ServeHTTP(webCLI, httptest.NewRequest(http.MethodPost, openapi.CLIAuthLoginPath, nil))
	if webCLI.Code != http.StatusNotFound || cliCalls != 1 || panelCalls != 0 {
		t.Fatalf("Web CLI auth isolation status=%d cliCalls=%d panelCalls=%d", webCLI.Code, cliCalls, panelCalls)
	}
}

func TestServeAndSchemaUseProfilePathsWithExplicitPrecedence(t *testing.T) {
	root := t.TempDir()
	environmentDB := filepath.Join(root, "environment.db")
	environmentSocket := filepath.Join(root, "environment.sock")
	t.Setenv(localprofile.EnvDatabasePath, environmentDB)
	t.Setenv(localprofile.EnvSocketPath, environmentSocket)
	t.Setenv("OPENAGENTX_MCP_ISSUER", "https://agentx.example.org")

	options, err := parseServeOptions(nil, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if options.dbPath != environmentDB || options.socketPath != environmentSocket || options.mcpIssuer != "https://agentx.example.org" {
		t.Fatalf("serve defaults=%+v", options)
	}
	explicitDB := filepath.Join(root, "explicit.db")
	explicitSocket := filepath.Join(root, "explicit.sock")
	options, err = parseServeOptions([]string{"--db", explicitDB, "--socket", explicitSocket, "--mcp-issuer="}, &bytes.Buffer{})
	if err != nil || options.dbPath != explicitDB || options.socketPath != explicitSocket || options.mcpIssuer != "" {
		t.Fatalf("serve explicit=%+v err=%v", options, err)
	}
	database, err := parseSchemaDatabase([]string{"verify"}, &bytes.Buffer{})
	if err != nil || database != environmentDB {
		t.Fatalf("schema default=%q err=%v", database, err)
	}
	database, err = parseSchemaDatabase([]string{"verify", "--db", explicitDB}, &bytes.Buffer{})
	if err != nil || database != explicitDB {
		t.Fatalf("schema explicit=%q err=%v", database, err)
	}
}

func TestServeSchemaInvalidPathsAndHelpFailClosedWithoutLeaks(t *testing.T) {
	root := t.TempDir()
	secretPath := filepath.Join(root, "private", "credentials-like-value")
	t.Setenv(localprofile.EnvDatabasePath, secretPath)
	t.Setenv(localprofile.EnvSocketPath, filepath.Join(root, "openagentx.sock"))

	for _, args := range [][]string{{"--db="}, {"--socket", "relative/openagentx.sock"}} {
		if _, err := parseServeOptions(args, &bytes.Buffer{}); err == nil {
			t.Fatalf("serve accepted invalid paths %v", args)
		}
	}
	if _, err := parseSchemaDatabase([]string{"verify", "--db="}, &bytes.Buffer{}); err == nil {
		t.Fatal("schema accepted explicit empty database path")
	}
	var help bytes.Buffer
	if _, err := parseServeOptions([]string{"--help"}, &help); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("serve help error=%v", err)
	}
	if strings.Contains(help.String(), secretPath) {
		t.Fatalf("serve help leaked environment value: %s", help.String())
	}
}

func (s staticWebUsers) ListWebUsers(context.Context) ([]domain.WebUserRecord, error) {
	return s.users, s.err
}

func TestLoadAuthManagerUsesPersistentWebUsersAndFailsClosedWhenEmpty(t *testing.T) {
	store := webAuth.NewMemorySessionStore()
	if _, err := loadAuthManager(context.Background(), staticWebUsers{SessionStore: store}); err == nil {
		t.Fatal("daemon auth accepted an uninitialized user store")
	}
	digest, err := webAuth.HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	manager, err := loadAuthManager(context.Background(), staticWebUsers{SessionStore: store, users: []domain.WebUserRecord{{
		ID: "web-owner", PrincipalID: "human-owner", Username: "owner", PasswordDigest: digest,
		Roles: []domain.WebRole{domain.WebRoleOwner}, Status: domain.IdentityActive,
	}, {
		ID: "web-caller", PrincipalID: "human-caller", Username: "caller", PasswordDigest: digest,
		Roles: []domain.WebRole{domain.WebRoleCaller}, Status: domain.IdentityActive,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.Login("owner", "correct horse battery staple")
	if err != nil || session.User.ID != "human-owner" {
		t.Fatalf("persistent owner login session=%+v err=%v", session, err)
	}
	caller, err := manager.Login("caller", "correct horse battery staple")
	if err != nil || len(caller.User.Roles) != 1 || caller.User.Roles[0] != webAuth.RoleCaller {
		t.Fatalf("persistent caller role not loaded: %v", err)
	}
}

func TestServeDefaultsToLoopbackAndUntrustedProxyHeaders(t *testing.T) {
	root := t.TempDir()
	t.Setenv(localprofile.EnvDatabasePath, filepath.Join(root, "oax.db"))
	t.Setenv(localprofile.EnvSocketPath, filepath.Join(root, "oax.sock"))

	options, err := parseServeOptions(nil, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if options.httpAddr != "127.0.0.1:18100" {
		t.Fatalf("default --http-addr=%q, want 127.0.0.1:18100", options.httpAddr)
	}
	if options.trustProxyHeaders {
		t.Fatal("default --trust-proxy-headers must be false")
	}

	explicit, err := parseServeOptions([]string{"--http-addr", "10.0.0.5:18100", "--trust-proxy-headers"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if explicit.httpAddr != "10.0.0.5:18100" || !explicit.trustProxyHeaders {
		t.Fatalf("explicit serve options=%+v", explicit)
	}
}

func TestListenWebServerAndRunDaemonFailClosedWhenPortOccupied(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	if _, _, err := listenWebServer(occupied.Addr().String(), http.NotFoundHandler()); err == nil {
		t.Fatal("listenWebServer succeeded on occupied port")
	}

	root := t.TempDir()
	dbPath := filepath.Join(root, "openagentx.db")
	socketPath := filepath.Join(root, "openagentx.sock")
	webDir := filepath.Join(root, "web")
	if err := os.MkdirAll(webDir, 0o700); err != nil {
		t.Fatal(err)
	}
	deps := admincli.DefaultDependencies()
	deps.Out = io.Discard
	deps.Err = io.Discard
	deps.ReadPassword = func(string) (string, error) { return "occupied-port-test-pass", nil }
	if code := admincli.ExecuteInit([]string{"--db", dbPath}, deps); code != 0 {
		t.Fatalf("init failed with code %d", code)
	}

	code := runDaemon([]string{
		"--db", dbPath,
		"--socket", socketPath,
		"--web-dir", webDir,
		"--http-addr", occupied.Addr().String(),
	})
	if code == 0 {
		t.Fatal("runDaemon returned 0 when web HTTP port was already occupied")
	}
	if _, err := os.Stat(socketPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unix socket should not remain active after web bind failure, stat err=%v", err)
	}
}

func TestStaticHandlerServesSVGMIMEAndConditionalCache(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><title>OAX</title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "icon.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "icon-192.png"), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app.js"), []byte("console.log('oax')\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	handler := staticHandler(dir)

	for _, tc := range []struct {
		path        string
		contentType string
	}{
		{"/icon.svg", "image/svg+xml"},
		{"/icon-192.png", "image/png"},
		{"/assets/app.js", "text/javascript; charset=utf-8"},
		{"/assets", "text/html; charset=utf-8"},
		{"/missing/spa-route", "text/html; charset=utf-8"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("path=%s status=%d", tc.path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != tc.contentType {
			t.Fatalf("path=%s Content-Type=%q, want %q", tc.path, got, tc.contentType)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("path=%s Cache-Control=%q, want no-cache", tc.path, got)
		}
		if rec.Header().Get("Last-Modified") == "" {
			t.Fatalf("path=%s missing Last-Modified", tc.path)
		}
	}

	// Verify If-Modified-Since returns 304 Not Modified without adding immutable.
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	condReq := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	condReq.Header.Set("If-Modified-Since", first.Header().Get("Last-Modified"))
	condRec := httptest.NewRecorder()
	handler.ServeHTTP(condRec, condReq)
	if condRec.Code != http.StatusNotModified {
		t.Fatalf("conditional request status=%d, want 304", condRec.Code)
	}
}
