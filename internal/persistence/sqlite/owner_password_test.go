package sqlite

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	cliauth "openagentx/internal/auth/cli"
	webauth "openagentx/internal/auth/web"
	"openagentx/internal/domain"
)

func TestLocalOwnerRecoveryRevokesOnlyOwnerAndRejectsStaleLogins(t *testing.T) {
	ctx := context.Background()
	r, owner := userAdministrationFixture(t)
	var path string
	if err := r.db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	viewer := createTestViewer(t, r, owner, "reader")
	now := repositoryTestTime
	r.now = func() time.Time { return now }
	web := webauth.NewManager(webauth.Config{Store: r, Now: r.now})
	cli, err := cliauth.NewService(r, cliauth.Config{Now: r.now})
	if err != nil {
		t.Fatal(err)
	}
	s, err := web.Login(owner.Username, "correct password")
	if err != nil {
		t.Fatal(err)
	}
	cookie := httptest.NewRecorder()
	webauth.SetSessionCookie(cookie, s)
	request := httptest.NewRequest("GET", "/", nil)
	request.AddCookie(cookie.Result().Cookies()[0])
	other, err := web.Login(viewer.Username, "correct password")
	if err != nil {
		t.Fatal(err)
	}
	issued, err := cli.Login(ctx, owner.Username, "correct password")
	if err != nil {
		t.Fatal(err)
	}
	const resource = "https://example.invalid/mcp"
	if err := r.InitMCPOAuth(ctx, resource); err != nil {
		t.Fatal(err)
	}
	if err := r.RegisterMCPOAuthClient(ctx, MCPOAuthClient{ID: "client", Name: "app", Redirects: []string{resource}, Registered: true, AllowRefresh: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.NewMCPOAuthForm(ctx, "form"); err != nil {
		t.Fatal(err)
	}
	if err := r.DecideMCPOAuth(ctx, MCPOAuthConsent{ClientID: "client", Resource: resource, RedirectURI: resource, Challenge: "challenge", CodeDigest: "code", Form: MCPOAuthForm{SessionDigest: s.IDDigest, UserID: owner.ID, PrincipalID: owner.PrincipalID, Digest: "form"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := r.ExchangeMCPOAuth(ctx, MCPOAuthExchange{ClientID: "client", Resource: resource, RedirectURI: resource, Challenge: "challenge", CodeDigest: "code", NextAccessDigest: "access", NextRefreshDigest: "refresh"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AuthenticateMCP(ctx, resource, "access"); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Microsecond)
	fail := true
	injected := errors.New("injected")
	recovery, err := OpenOwnerRecovery(ctx, path, Options{Now: r.now, FaultInjector: func(f FaultPoint) error {
		if f == FaultBeforeCommit && fail {
			return injected
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer recovery.Close()
	snapshot, err := recovery.Owner(ctx)
	if err != nil || snapshot.ID != owner.ID {
		t.Fatal("wrong initial identity")
	}
	digest, err := webauth.HashPassword("different password")
	if err != nil {
		t.Fatal(err)
	}
	before := userAdministrationState(t, r)
	if err := recovery.Reset(ctx, snapshot, digest); !errors.Is(err, injected) {
		t.Fatal("rollback not exercised", err)
	}
	if !reflect.DeepEqual(before, userAdministrationState(t, r)) {
		t.Fatal("partial credential change")
	}
	if _, err := r.AuthenticateMCP(ctx, resource, "access"); err != nil {
		t.Fatal("premature grant revocation")
	}
	fail = false
	if recovery.Reset(ctx, viewer, digest) == nil {
		t.Fatal("non-owner changed")
	}
	if err := recovery.Reset(ctx, snapshot, digest); err != nil {
		t.Fatal(err)
	}
	if recovery.Reset(ctx, snapshot, digest) == nil {
		t.Fatal("stale confirmation accepted")
	}
	if _, err := web.Authenticate(request); err == nil {
		t.Fatal("old Web cookie accepted")
	}
	if _, err := cli.Authenticate(ctx, issued.Token); err == nil {
		t.Fatal("old CLI token accepted")
	}
	if _, err := r.AuthenticateMCP(ctx, resource, "access"); err == nil {
		t.Fatal("old authorization still active")
	}
	if err := r.ExchangeMCPOAuth(ctx, MCPOAuthExchange{ClientID: "client", Resource: resource, RefreshDigest: "refresh", NextAccessDigest: "next", NextRefreshDigest: "next-refresh"}); err == nil {
		t.Fatal("old grant refreshed")
	}
	if otherSession, err := r.GetWebSession(ctx, other.IDDigest); err != nil || otherSession.RevokedAt != nil {
		t.Fatal("other user logged out")
	}
	if _, err := web.Login(owner.Username, "correct password"); err == nil {
		t.Fatal("old password accepted")
	}
	if _, err := web.Login(owner.Username, "different password"); err != nil {
		t.Fatal(err)
	}
	current, err := cli.Login(ctx, owner.Username, "different password")
	if err != nil {
		t.Fatal(err)
	}
	// Finish two in-flight password checks that took their owner snapshot before reset.
	stale := &domain.WebSessionRecord{ID: "stale", WebUserID: owner.ID, SessionDigest: "stale", CSRFDigest: "stale", CreatedAt: now, LastActivityAt: now, IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(time.Hour)}
	if err := r.CreateWebSession(ctx, stale, snapshot.PasswordSetAt); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("stale web login: %v", err)
	}
	record := &domain.CLITokenRecord{ID: "stale-cli", TokenDigest: "stale-cli", WebUserID: owner.ID, PrincipalID: owner.PrincipalID, Scopes: []domain.CLIScope{domain.CLIScopeConsoleRead}, InstallationID: current.Principal.InstallationID, CreatedAt: now, LastUsedAt: now, AbsoluteExpiresAt: now.Add(time.Hour)}
	if err := r.ReplaceCLIToken(ctx, record, snapshot.PasswordSetAt); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("stale CLI login: %v", err)
	}
	if _, err := cli.Authenticate(ctx, current.Token); err != nil {
		t.Fatal("new CLI login disturbed")
	}
	events, err := r.ListJournal(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.EventType == "web_user.password_reset" {
			n++
			if e.ActorPrincipalID != owner.PrincipalID || e.AggregateID != owner.ID || strings.Contains(string(e.Payload), "argon2id") || strings.Contains(string(e.Payload), "password") {
				t.Fatal("invalid audit event")
			}
		}
	}
	if n != 1 {
		t.Fatalf("reset events: %d", n)
	}
}

func TestOwnerRecoveryRefusesUnsafeOrMissingFiles(t *testing.T) {
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d, "absent.db")
	deny := func() {
		t.Helper()
		if _, err := recoveryFile(path); !errors.Is(err, errRecoveryPath) {
			t.Fatal("unsafe path accepted")
		}
	}
	deny()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created missing file")
	}
	source := filepath.Join(d, "other")
	if err := os.WriteFile(source, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, path); err != nil {
		t.Fatal(err)
	}
	deny()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(source, path); err != nil {
		t.Fatal(err)
	}
	deny()
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0770); err != nil {
		t.Fatal(err)
	}
	deny()
}
