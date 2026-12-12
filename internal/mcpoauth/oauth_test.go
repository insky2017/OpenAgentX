package mcpoauth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"openagentx/internal/auth/web"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
)

type testOAuth struct {
	*Server
	t              *testing.T
	http           *http.Client
	password, path string
	fail           atomic.Bool
	offset         atomic.Int64
}

func newTestOAuth(t *testing.T) *testOAuth {
	t.Helper()
	ctx := context.Background()
	x := &testOAuth{t: t, path: filepath.Join(t.TempDir(), "oauth.db")}
	clock := func() time.Time { return time.Now().Add(time.Duration(x.offset.Load())) }
	repo, err := sqlite.Open(ctx, x.path, sqlite.Options{Now: clock, FaultInjector: func(p sqlite.FaultPoint) error {
		if p == sqlite.FaultBeforeCommit && x.fail.Load() {
			return errors.New("test rollback")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.Close() })
	x.password, err = randomValue()
	if err != nil {
		t.Fatal(err)
	}
	hash, err := web.HashPassword(x.password)
	if err != nil {
		t.Fatal(err)
	}
	var events []*domain.JournalEvent
	for _, id := range []string{"owner", "system", "org", "user"} {
		events = append(events, &domain.JournalEvent{ID: "event-" + id, ActorPrincipalID: "human", EventType: "test.created", Payload: json.RawMessage("{}")})
	}
	ok, err := repo.Initialize(ctx,
		&domain.Principal{ID: "human", Kind: domain.PrincipalHuman, DisplayName: "Owner", Status: domain.IdentityActive},
		&domain.Principal{ID: "daemon", Kind: domain.PrincipalSystem, DisplayName: "Daemon", Status: domain.IdentityActive},
		&domain.Organization{ID: "default", Name: "Test Organization", Status: domain.IdentityActive},
		&domain.WebUserRecord{ID: "user", PrincipalID: "human", Username: "owner", PasswordDigest: hash, Roles: []domain.WebRole{domain.WebRoleOwner}, Status: domain.IdentityActive}, events)
	if err != nil || !ok {
		t.Fatalf("initialize: %v", err)
	}
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	x.Server, err = New(ctx, repo, web.NewManager(web.Config{Store: repo, Now: clock}), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	x.Mount(mux)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		if _, err := x.Authenticate(r); err != nil {
			x.Challenge(w)
			return
		}
		w.WriteHeader(204)
	})
	x.http = server.Client()
	x.http.Jar, _ = cookiejar.New(nil)
	x.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	x.http.Timeout = 10 * time.Second
	return x
}

type response struct {
	status   int
	body     string
	location *url.URL
}

func (x *testOAuth) send(path, contentType, body, auth string) response {
	method := "GET"
	if contentType != "" {
		method = "POST"
	}
	req, err := http.NewRequest(method, x.issuer+path, strings.NewReader(body))
	if err != nil {
		return response{}
	}
	if method == "POST" {
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Origin", x.issuer)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	res, err := x.http.Do(req)
	if err != nil {
		return response{}
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.Header.Get("Cache-Control") != "no-store" {
		return response{}
	}
	loc, _ := res.Location()
	return response{status: res.StatusCode, body: string(b), location: loc}
}

const formType = "application/x-www-form-urlencoded"

func (x *testOAuth) request(status int, path string, form url.Values) response {
	x.t.Helper()
	typ := ""
	if form != nil {
		typ = formType
	}
	resp := x.send(path, typ, form.Encode(), "")
	if resp.status != status {
		x.t.Fatalf("%s status %d, want %d", strings.Split(path, "?")[0], resp.status, status)
	}
	return resp
}

func (x *testOAuth) hidden(page response, name string) string {
	x.t.Helper()
	field := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(page.body)
	if len(field) != 2 {
		x.t.Fatalf("missing %s", name)
	}
	return field[1]
}

const testCallback = "https://app.example/cb?fixed=ok"

func (x *testOAuth) code(id string) url.Values {
	x.t.Helper()
	v, _ := randomValue()
	q := url.Values{"response_type": {"code"}, "redirect_uri": {testCallback}, "scope": {scope}, "state": {"return"},
		"client_id": {id}, "code_challenge_method": {"S256"}, "code_challenge": {digest(v)}, "resource": {x.resource}}
	path := "/oauth/authorize?" + q.Encode()
	page := x.request(200, path, nil)
	if strings.Contains(page.body, `id="login"`) {
		x.request(303, path, url.Values{"csrf": {x.hidden(page, "csrf")}, "decision": {"login"}, "username": {"owner"}, "password": {x.password}})
		page = x.request(200, path, nil)
	}
	if !strings.Contains(page.body, "Test Organization") || !strings.Contains(page.body, scope) || strings.Contains(page.body, "<script>") {
		x.t.Fatal("consent details or escaping")
	}
	form := url.Values{"csrf": {x.hidden(page, "csrf")}, "decision": {"allow"}}
	x.request(403, path+"&changed=1", form)
	redirect := x.request(303, path, form).location
	x.request(403, path, form)
	if redirect == nil || redirect.Host != "app.example" || redirect.Query().Get("iss") != x.issuer || redirect.Query().Get("state") != "return" ||
		redirect.Query().Get("fixed") != "ok" || !opaque(redirect.Query().Get("code")) {
		x.t.Fatal("invalid consent redirect")
	}
	return url.Values{"grant_type": {"authorization_code"}, "code": {redirect.Query().Get("code")}, "code_verifier": {v},
		"redirect_uri": {testCallback}, "client_id": {id}, "resource": {x.resource}}
}

type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
}

func (x *testOAuth) issued(r response) tokens {
	x.t.Helper()
	var pair tokens
	if r.status != 200 || json.Unmarshal([]byte(r.body), &pair) != nil || !opaque(pair.Access) || !opaque(pair.Refresh) {
		x.t.Fatalf("token issuance status %d", r.status)
	}
	return pair
}

func (x *testOAuth) race(f url.Values) tokens {
	x.t.Helper()
	ch := make(chan response, 2)
	for i := 0; i < 2; i++ {
		go func() { ch <- x.send("/oauth/token", formType, f.Encode(), "") }()
	}
	a, b := <-ch, <-ch
	if a.status != 200 {
		a, b = b, a
	}
	if b.status != 400 || !strings.Contains(b.body, "invalid_grant") {
		x.t.Fatalf("exchange race: %d, %d", a.status, b.status)
	}
	return x.issued(a)
}

func TestOAuthConsentAndTokenTransactions(t *testing.T) {
	x := newTestOAuth(t)
	ctx := context.Background()
	for _, metadata := range []string{
		`{"redirect_uris":["http://example.com/cb"]}`, `{"redirect_uris":["https://example.com/cb#fragment"]}`,
		`{"redirect_uris":["https://example.com/cb"],"redirect_uris":[]}`, `{"redirect_uris":["https://user@app.example/cb"]}`,
	} {
		if r := x.send("/oauth/register", "application/json", metadata, ""); r.status != 400 {
			t.Fatal("invalid metadata accepted")
		}
	}
	meta := `{"client_name":"<script>","redirect_uris":["` + testCallback + `"],"token_endpoint_auth_method":"none"}`
	r := x.send("/oauth/register", "application/json", meta, "")
	var client struct {
		ID string `json:"client_id"`
	}
	if r.status != 201 || json.Unmarshal([]byte(r.body), &client) != nil || client.ID == "" {
		t.Fatalf("register: %d", r.status)
	}
	form := x.code(client.ID)
	for key, value := range map[string]string{"code_verifier": strings.Repeat("v", 43), "redirect_uri": testCallback + "/", "resource": x.issuer, "scope": "other"} {
		old := form.Get(key)
		form.Set(key, value)
		x.request(400, "/oauth/token", form)
		if old == "" {
			form.Del(key)
		} else {
			form.Set(key, old)
		}
	}
	x.fail.Store(true)
	x.request(500, "/oauth/token", form)
	x.fail.Store(false)
	pair := x.race(form)
	if x.send("/mcp", "", "", "Bearer "+pair.Access).status != 204 {
		t.Fatal("access rejected")
	}
	g, err := x.repo.AuthenticateMCP(ctx, x.resource, digest(pair.Access))
	if err != nil || g.PrincipalID != "human" || g.OrganizationID != "default" || g.ClientID != client.ID {
		t.Fatal("grant identity")
	}
	x.offset.Store(int64(sqlite.MCPAccessLifetime))
	if x.repo.ValidateMCPGrant(ctx, g) == nil || x.repo.ValidateMCPAuthorization(ctx, g) != nil {
		t.Fatal("access expiry and existing route validity")
	}
	refresh := url.Values{"client_id": {client.ID}, "grant_type": {"refresh_token"}, "refresh_token": {pair.Refresh}, "resource": {x.resource}}
	x.fail.Store(true)
	x.request(500, "/oauth/token", refresh)
	x.fail.Store(false)
	next := x.race(refresh)
	refresh.Set("refresh_token", next.Refresh)
	x.request(400, "/oauth/token", refresh)
	if x.send("/mcp", "", "", "Bearer "+next.Access).status != 204 {
		t.Fatal("winning access invalid")
	}
	revoke := url.Values{"client_id": {client.ID}, "token": {pair.Refresh}}
	x.fail.Store(true)
	x.request(500, "/oauth/revoke", revoke)
	x.fail.Store(false)
	if x.send("/mcp", "", "", "Bearer "+next.Access).status != 204 {
		t.Fatal("failed revocation committed")
	}
	revoke.Set("token", next.Refresh)
	x.request(200, "/oauth/revoke", revoke)
	x.request(200, "/oauth/revoke", revoke)
	if x.send("/mcp", "", "", "Bearer "+next.Access).status != 401 || x.repo.ValidateMCPAuthorization(ctx, g) == nil {
		t.Fatal("rotation/revocation race")
	}
	events, err := x.repo.ListJournal(ctx, 0, 100)
	if err != nil || len(events) != 9 {
		t.Fatalf("unexpected journal rows %d: %v", len(events), err)
	}
	for _, path := range []string{x.path, x.path + "-wal"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{x.password, pair.Access, pair.Refresh, next.Access, next.Refresh, form.Get("code_verifier"), form.Get("code")} {
			if bytes.Contains(data, []byte(s)) {
				t.Fatal("cleartext credential persisted")
			}
		}
	}
}

func TestProvisionedClientsAndBrowserRevocation(t *testing.T) {
	x := newTestOAuth(t)
	ctx := context.Background()
	firstSecret, _ := randomValue()
	secondSecret, _ := randomValue()
	for _, c := range []struct{ id, method, secret string }{{"app-a", "client_secret_post", firstSecret}, {"app-b", "client_secret_basic", secondSecret}, {"public", "none", ""}} {
		for i := 0; i < 2; i++ {
			if err := x.Preregister(ctx, c.id, c.id, []string{testCallback}, c.method, c.secret); err != nil {
				t.Fatal(err)
			}
		}
		if err := x.Preregister(ctx, c.id, c.id, []string{"https://other.example/cb"}, c.method, c.secret); err == nil {
			t.Fatal("changed registration was accepted")
		}
	}
	a := x.code("app-a")
	x.request(401, "/oauth/token", a)
	a.Set("client_secret", secondSecret)
	x.request(401, "/oauth/token", a)
	a.Set("client_secret", firstSecret)
	first := x.issued(x.request(200, "/oauth/token", a))
	b := x.code("app-b")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("app-b:"+secondSecret))
	b.Set("client_secret", secondSecret)
	x.request(401, "/oauth/token", b)
	b.Del("client_secret")
	b.Del("client_id")
	second := x.issued(x.send("/oauth/token", formType, b.Encode(), basic))
	x.request(200, "/oauth/revoke", url.Values{"client_id": {"public"}, "token": {first.Access}})
	if x.send("/mcp", "", "", "Bearer "+first.Access).status != 204 {
		t.Fatal("another client revoked a grant")
	}
	page := x.request(200, "/oauth/grants", nil)
	if !strings.Contains(page.body, `data-client-id="app-b"`) || !strings.Contains(page.body, `data-client-id="app-a"`) {
		t.Fatal("missing independent grants")
	}
	form := url.Values{"csrf": {x.hidden(page, "csrf")}, "decision": {"revoke"}, "grant_id": {x.hidden(page, "grant_id")}}
	x.request(303, "/oauth/grants", form)
	x.request(403, "/oauth/grants", form)
	if x.send("/mcp", "", "", "Bearer "+first.Access).status != 204 || x.send("/mcp", "", "", "Bearer "+second.Access).status != 401 {
		t.Fatal("wrong grant revoked")
	}
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {second.Refresh}, "resource": {x.resource}}
	if x.send("/oauth/token", formType, refresh.Encode(), basic).status != 400 {
		t.Fatal("revoked refresh accepted")
	}
	// Regardless of which request gets SQLite's write lock first, a
	// completed revocation must also fence any racing refresh response.
	public := x.issued(x.request(200, "/oauth/token", x.code("public")))
	renew := url.Values{"client_id": {"public"}, "grant_type": {"refresh_token"}, "refresh_token": {public.Refresh}, "resource": {x.resource}}
	race := make(chan response, 1)
	go func() { race <- x.send("/oauth/token", formType, renew.Encode(), "") }()
	x.request(200, "/oauth/revoke", url.Values{"client_id": {"public"}, "token": {public.Access}})
	result := <-race
	if result.status == 200 {
		rotated := x.issued(result)
		if x.send("/mcp", "", "", "Bearer "+rotated.Access).status != 401 {
			t.Fatal("racing access survived revocation")
		}
		renew.Set("refresh_token", rotated.Refresh)
	} else if result.status != 400 {
		t.Fatalf("racing refresh status %d", result.status)
	}
	x.request(400, "/oauth/token", renew)
	if x.send("/mcp", "", "", "Bearer "+public.Access).status != 401 {
		t.Fatal("original access survived revocation")
	}
	expired := x.code("public")
	x.offset.Store(int64(2 * time.Minute))
	x.request(400, "/oauth/token", expired)
	x.offset.Store(int64(sqlite.MCPRefreshLifetime))
	refresh.Set("client_id", "app-a")
	refresh.Set("client_secret", firstSecret)
	refresh.Set("refresh_token", first.Refresh)
	x.request(400, "/oauth/token", refresh)
}

func TestOAuthRechecksCurrentAccountAndResource(t *testing.T) {
	x := newTestOAuth(t)
	ctx := context.Background()
	if err := x.Preregister(ctx, "public", "Public", []string{testCallback}, "none", ""); err != nil {
		t.Fatal(err)
	}
	pair := x.issued(x.request(200, "/oauth/token", x.code("public")))
	g, err := x.repo.AuthenticateMCP(ctx, x.resource, digest(pair.Access))
	if err != nil {
		t.Fatal(err)
	}
	// Isolated fixture only. The public user administration API intentionally
	// does not support role replacement, password reset or disabling an owner.
	fixture, err := sql.Open("sqlite3", x.path)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	change := func(query string) {
		t.Helper()
		if _, err := fixture.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	refresh := url.Values{"client_id": {"public"}, "grant_type": {"refresh_token"}, "refresh_token": {pair.Refresh}, "resource": {x.resource}}
	blocked := func() {
		t.Helper()
		if x.repo.ValidateMCPAuthorization(ctx, g) == nil || x.repo.ValidateMCPGrant(ctx, g) == nil || x.send("/mcp", "", "", "Bearer "+pair.Access).status != 401 {
			t.Fatal("inactive identity or resource retained access")
		}
		x.request(400, "/oauth/token", refresh)
	}
	for _, changeSet := range [][2]string{
		{`UPDATE web_users SET status='disabled'`, `UPDATE web_users SET status='active'`},
		{`UPDATE principals SET status='disabled'`, `UPDATE principals SET status='active'`},
		{`UPDATE principals SET kind='agent' WHERE principal_id='human'`, `UPDATE principals SET kind='human' WHERE principal_id='human'`},
		{`UPDATE organizations SET status='disabled'`, `UPDATE organizations SET status='active'`},
		{`UPDATE web_users SET roles_json='["caller"]'`, `UPDATE web_users SET roles_json='["operator"]'`},
		{`UPDATE web_users SET roles_json='["viewer"]'`, `UPDATE web_users SET roles_json='["owner"]'`},
	} {
		change(changeSet[0])
		blocked()
		change(changeSet[1])
		if x.repo.ValidateMCPGrant(ctx, g) != nil {
			t.Fatal("restored authorized identity did not validate")
		}
	}
	if err = x.repo.InitMCPOAuth(ctx, "https://changed.example/mcp"); err != nil {
		t.Fatal(err)
	}
	blocked()
	if err = x.repo.InitMCPOAuth(ctx, x.resource); err != nil {
		t.Fatal(err)
	}
	var ts string
	if err = fixture.QueryRow("SELECT created_at FROM mcp_oauth_grants WHERE grant_id=?", g.ID).Scan(&ts); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Exec("UPDATE web_users SET password_changed_at=?", at.Add(time.Nanosecond).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	blocked()
}
