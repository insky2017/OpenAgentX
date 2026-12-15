package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	openapi "openagentx/internal/api"
	cliauth "openagentx/internal/auth/cli"
	"openagentx/internal/auth/web"
	"openagentx/internal/domain"
)

func TestSecurityHeaders(t *testing.T) {
	h := NewHandler(nil)
	req := httptest.NewRequest(http.MethodGet, "/unknown", nil)
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)

	expected := map[string]string{
		"Cache-Control":           "no-store",
		"Pragma":                  "no-cache",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"Permissions-Policy":      "camera=(), geolocation=(), microphone=()",
		"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'",
	}
	for header, value := range expected {
		if got := resp.Header().Get(header); got != value {
			t.Errorf("%s = %q, want %q", header, got, value)
		}
	}
}

func TestLoginSessionRotationAndLogoutLifecycle(t *testing.T) {
	digest, err := web.HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	manager := web.NewManager(web.Config{})
	if err := manager.AddUser(web.User{
		ID: "human-owner", WebUserID: "web-owner", Username: "owner", Roles: []web.Role{web.RoleOwner}, PasswordDigest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(manager)

	badLogin := httptest.NewRecorder()
	handler.ServeHTTP(badLogin, httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"owner","password":"wrong"}`)))
	if badLogin.Code != http.StatusUnauthorized || len(badLogin.Result().Cookies()) != 0 {
		t.Fatalf("bad login status=%d cookies=%d", badLogin.Code, len(badLogin.Result().Cookies()))
	}

	login := httptest.NewRecorder()
	handler.ServeHTTP(login, httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"owner","password":"correct horse battery staple"}`)))
	if login.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", login.Code, login.Body.String())
	}
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("insecure login cookie: %+v", cookies)
	}
	var initial openapi.WebSessionResponse
	if err := json.Unmarshal(login.Body.Bytes(), &initial); err != nil || initial.CSRFToken == "" {
		t.Fatalf("initial Session response=%s err=%v", login.Body.String(), err)
	}

	sessionRequest := httptest.NewRequest(http.MethodGet, openapi.AuthSessionPath, nil)
	sessionRequest.AddCookie(cookies[0])
	sessionResponse := httptest.NewRecorder()
	handler.ServeHTTP(sessionResponse, sessionRequest)
	var refreshed openapi.WebSessionResponse
	if err := json.Unmarshal(sessionResponse.Body.Bytes(), &refreshed); err != nil || refreshed.CSRFToken == "" || refreshed.CSRFToken == initial.CSRFToken {
		t.Fatalf("refreshed Session response=%s err=%v", sessionResponse.Body.String(), err)
	}

	staleLogoutRequest := httptest.NewRequest(http.MethodPost, openapi.AuthLogoutPath, nil)
	staleLogoutRequest.AddCookie(cookies[0])
	staleLogoutRequest.Header.Set("X-CSRF-Token", initial.CSRFToken)
	staleLogout := httptest.NewRecorder()
	handler.ServeHTTP(staleLogout, staleLogoutRequest)
	if staleLogout.Code != http.StatusForbidden {
		t.Fatalf("stale CSRF logout status=%d", staleLogout.Code)
	}

	logoutRequest := httptest.NewRequest(http.MethodPost, openapi.AuthLogoutPath, nil)
	logoutRequest.AddCookie(cookies[0])
	logoutRequest.Header.Set("X-CSRF-Token", refreshed.CSRFToken)
	logout := httptest.NewRecorder()
	handler.ServeHTTP(logout, logoutRequest)
	if logout.Code != http.StatusNoContent {
		t.Fatalf("logout status=%d body=%s", logout.Code, logout.Body.String())
	}

	revokedRequest := httptest.NewRequest(http.MethodGet, openapi.AuthSessionPath, nil)
	revokedRequest.AddCookie(cookies[0])
	revoked := httptest.NewRecorder()
	handler.ServeHTTP(revoked, revokedRequest)
	if revoked.Code != http.StatusUnauthorized {
		t.Fatalf("revoked Session status=%d", revoked.Code)
	}
}

func TestWebAuthRejectsCLIBearerWithoutCreatingCookie(t *testing.T) {
	manager := web.NewManager(web.Config{})
	handler := NewHandler(manager)
	request := httptest.NewRequest(http.MethodGet, openapi.AuthSessionPath, nil)
	request.Header.Set("Authorization", "Bearer opaque-cli-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || len(response.Result().Cookies()) != 0 {
		t.Fatalf("Web auth accepted CLI bearer status=%d cookies=%d", response.Code, len(response.Result().Cookies()))
	}
}

func TestExplicitRenewalThresholdCookieAndNoCSRFMutation(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	digest, err := web.HashPassword("renew-test-password")
	if err != nil {
		t.Fatal(err)
	}
	store := web.NewMemorySessionStore()
	manager := web.NewManager(web.Config{Store: store, Now: func() time.Time { return now }})
	if err = manager.AddUser(web.User{ID: "owner", Username: "owner", Roles: []web.Role{web.RoleOwner}, PasswordDigest: digest}); err != nil {
		t.Fatal(err)
	}
	created, err := manager.Login("owner", "renew-test-password")
	if err != nil {
		t.Fatal(err)
	}
	cookies := httptest.NewRecorder()
	web.SetSessionCookie(cookies, created)
	cookie := cookies.Result().Cookies()[0]
	handler := NewHandler(manager)
	renew := func(csrf string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("POST", openapi.AuthSessionPath, nil)
		request.AddCookie(cookie)
		request.Header.Set("X-CSRF-Token", csrf)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	now = now.Add(48 * time.Hour)
	boundary := renew(created.CSRFToken)
	var value openapi.WebSessionResponse
	if err = json.Unmarshal(boundary.Body.Bytes(), &value); err != nil || boundary.Code != 200 || len(boundary.Result().Cookies()) != 0 || !value.AbsoluteExpiresAt.Equal(created.AbsoluteExpiresAt) {
		t.Fatal("renewal at exact threshold", err)
	}
	now = now.Add(time.Second)
	bad := renew("incorrect")
	if bad.Code != 403 || len(bad.Result().Cookies()) != 0 {
		t.Fatal("bad CSRF refreshed Cookie")
	}
	changed := renew(created.CSRFToken)
	if err = json.Unmarshal(changed.Body.Bytes(), &value); err != nil || changed.Code != 200 || value.CSRFToken != created.CSRFToken || !value.AbsoluteExpiresAt.Equal(now.Add(web.SessionLifetime)) {
		t.Fatal("invalid explicit renewal", err)
	}
	refreshed := changed.Result().Cookies()[0]
	if refreshed.Value != cookie.Value || !refreshed.Expires.Equal(value.AbsoluteExpiresAt) || !refreshed.Secure || !refreshed.HttpOnly || refreshed.SameSite != http.SameSiteStrictMode {
		t.Fatal("Cookie identity/expiry/flags changed incorrectly")
	}
	row, _ := store.GetWebSession(context.Background(), created.IDDigest)
	lastSeen := row.LastActivityAt
	throttled := renew(created.CSRFToken)
	if len(throttled.Result().Cookies()) != 0 {
		t.Fatal("throttled request reissued Cookie")
	}
	row, _ = store.GetWebSession(context.Background(), created.IDDigest)
	if !lastSeen.Equal(row.LastActivityAt) {
		t.Fatal("throttled renewal wrote activity")
	}
	now = value.AbsoluteExpiresAt
	expired := renew(created.CSRFToken)
	if expired.Code != 401 || len(expired.Result().Cookies()) != 0 {
		t.Fatal("expired Cookie resurrected")
	}
}

func TestLoginBusyReturns429WithoutCookie(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	manager := web.NewManager(web.Config{
		MaxConcurrentLogins: 1,
		VerifyPassword: func(encoded, password string) bool {
			select {
			case <-entered:
			default:
				close(entered)
			}
			<-release
			return encoded == password
		},
	})
	if err := manager.AddUser(web.User{ID: "owner", Username: "owner", Roles: []web.Role{web.RoleOwner}, PasswordDigest: "secret"}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(manager)

	firstDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"owner","password":"secret"}`))
		req.RemoteAddr = "198.51.100.10:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		firstDone <- rec.Code
	}()
	<-entered

	secondReq := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"owner","password":"secret"}`))
	secondReq.RemoteAddr = "198.51.100.11:1234"
	secondRec := httptest.NewRecorder()
	handler.ServeHTTP(secondRec, secondReq)
	if secondRec.Code != http.StatusTooManyRequests || len(secondRec.Result().Cookies()) != 0 || secondRec.Header().Get("Retry-After") == "" {
		t.Fatalf("busy login status=%d cookies=%d retry-after=%q", secondRec.Code, len(secondRec.Result().Cookies()), secondRec.Header().Get("Retry-After"))
	}

	close(release)
	if code := <-firstDone; code != http.StatusOK {
		t.Fatalf("first login status=%d, want 200", code)
	}
}

func TestLoginRateLimitSourceUsernameExpiryAndCapacity(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	manager := web.NewManager(web.Config{
		Now:            func() time.Time { return now },
		VerifyPassword: func(encoded, password string) bool { return encoded == password },
	})
	if err := manager.AddUser(web.User{ID: "owner", Username: "owner", Roles: []web.Role{web.RoleOwner}, PasswordDigest: "secret"}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandlerWithOptions(manager, HandlerOptions{
		Now:            func() time.Time { return now },
		SourceLimit:    3,
		UsernameLimit:  2,
		Window:         time.Minute,
		MaxTrackedKeys: 2,
	})

	doLogin := func(remoteAddr, username, password string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"`+username+`","password":"`+password+`"}`))
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Username limit (2 attempts across distinct sources)
	if code := doLogin("198.51.100.1:1000", "owner", "wrong").Code; code != http.StatusUnauthorized {
		t.Fatalf("attempt 1 status=%d", code)
	}
	if code := doLogin("198.51.100.2:1000", "owner", "wrong").Code; code != http.StatusUnauthorized {
		t.Fatalf("attempt 2 status=%d", code)
	}
	third := doLogin("198.51.100.3:1000", "owner", "secret")
	if third.Code != http.StatusTooManyRequests || len(third.Result().Cookies()) != 0 || third.Header().Get("Retry-After") == "" {
		t.Fatalf("username rate-limited status=%d cookies=%d retry-after=%q", third.Code, len(third.Result().Cookies()), third.Header().Get("Retry-After"))
	}

	// Bounded capacity check: adding new sources never exceeds MaxTrackedKeys=2
	_ = doLogin("198.51.100.4:1000", "u1", "wrong")
	_ = doLogin("198.51.100.5:1000", "u2", "wrong")
	_ = doLogin("198.51.100.6:1000", "u3", "wrong")
	if got := len(handler.limiter.sources); got > 2 {
		t.Fatalf("tracked sources=%d exceeds MaxTrackedKeys=2", got)
	}
	if got := len(handler.limiter.usernames); got > 2 {
		t.Fatalf("tracked usernames=%d exceeds MaxTrackedKeys=2", got)
	}

	// Window expiry restores access
	now = now.Add(time.Minute + time.Second)
	if rec := doLogin("198.51.100.3:1000", "owner", "secret"); rec.Code != http.StatusOK {
		t.Fatalf("post-window login status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLoginProxyHeadersTrustedOnlyFromLoopbackWhenEnabled(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	manager := web.NewManager(web.Config{
		Now:            func() time.Time { return now },
		VerifyPassword: func(encoded, password string) bool { return false },
	})

	// 1. Default (TrustProxyHeaders=false): spoofed headers do NOT bypass source limit.
	untrusted := NewHandlerWithOptions(manager, HandlerOptions{
		Now:           func() time.Time { return now },
		SourceLimit:   1,
		UsernameLimit: 10,
	})
	req1 := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"a","password":"x"}`))
	req1.RemoteAddr = "127.0.0.1:5000"
	req1.Header.Set("CF-Connecting-IP", "203.0.113.1")
	rec1 := httptest.NewRecorder()
	untrusted.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusUnauthorized {
		t.Fatalf("untrusted req1 status=%d", rec1.Code)
	}
	req2 := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"b","password":"x"}`))
	req2.RemoteAddr = "127.0.0.1:5001"
	req2.Header.Set("CF-Connecting-IP", "203.0.113.2")
	rec2 := httptest.NewRecorder()
	untrusted.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("untrusted proxy header bypassed loopback source limit: status=%d", rec2.Code)
	}

	// 2. TrustProxyHeaders=true: loopback peer uses CF-Connecting-IP; non-loopback ignores spoofed headers.
	trusted := NewHandlerWithOptions(manager, HandlerOptions{
		Now:               func() time.Time { return now },
		TrustProxyHeaders: true,
		SourceLimit:       1,
		UsernameLimit:     10,
	})
	loop1 := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"a","password":"x"}`))
	loop1.RemoteAddr = "127.0.0.1:5000"
	loop1.Header.Set("CF-Connecting-IP", "203.0.113.10")
	recLoop1 := httptest.NewRecorder()
	trusted.ServeHTTP(recLoop1, loop1)
	if recLoop1.Code != http.StatusUnauthorized {
		t.Fatalf("trusted loop1 status=%d", recLoop1.Code)
	}
	loop2 := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"b","password":"x"}`))
	loop2.RemoteAddr = "127.0.0.1:5001"
	loop2.Header.Set("CF-Connecting-IP", "203.0.113.11")
	recLoop2 := httptest.NewRecorder()
	trusted.ServeHTTP(recLoop2, loop2)
	if recLoop2.Code != http.StatusUnauthorized {
		t.Fatalf("trusted distinct client IP was blocked: status=%d", recLoop2.Code)
	}
	loop3 := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"c","password":"x"}`))
	loop3.RemoteAddr = "127.0.0.1:5002"
	loop3.Header.Set("CF-Connecting-IP", "203.0.113.10")
	recLoop3 := httptest.NewRecorder()
	trusted.ServeHTTP(recLoop3, loop3)
	if recLoop3.Code != http.StatusTooManyRequests {
		t.Fatalf("trusted repeat client IP was not limited: status=%d", recLoop3.Code)
	}

	// Non-loopback peer cannot spoof CF-Connecting-IP even when TrustProxyHeaders=true.
	ext1 := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"d","password":"x"}`))
	ext1.RemoteAddr = "198.51.100.55:4444"
	ext1.Header.Set("CF-Connecting-IP", "203.0.113.99")
	recExt1 := httptest.NewRecorder()
	trusted.ServeHTTP(recExt1, ext1)
	if recExt1.Code != http.StatusUnauthorized {
		t.Fatalf("ext1 status=%d", recExt1.Code)
	}
	ext2 := httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, bytes.NewBufferString(`{"username":"e","password":"x"}`))
	ext2.RemoteAddr = "198.51.100.55:4445"
	ext2.Header.Set("CF-Connecting-IP", "203.0.113.100")
	recExt2 := httptest.NewRecorder()
	trusted.ServeHTTP(recExt2, ext2)
	if recExt2.Code != http.StatusTooManyRequests {
		t.Fatalf("non-loopback peer spoofed proxy header: status=%d", recExt2.Code)
	}
}

type stubCLIRepo struct{}

func (stubCLIRepo) InstallationID(context.Context) (string, error) { return "inst-1", nil }
func (stubCLIRepo) GetWebUserByUsername(context.Context, string) (*domain.WebUserRecord, error) {
	return nil, domain.ErrNotFound
}
func (stubCLIRepo) GetWebUserByID(context.Context, string) (*domain.WebUserRecord, error) {
	return nil, domain.ErrNotFound
}
func (stubCLIRepo) ReplaceCLIToken(context.Context, *domain.CLITokenRecord, time.Time) error {
	return nil
}
func (stubCLIRepo) GetCLITokenByDigest(context.Context, string) (*domain.CLITokenRecord, error) {
	return nil, domain.ErrNotFound
}
func (stubCLIRepo) TouchCLIToken(context.Context, string, time.Time) error          { return nil }
func (stubCLIRepo) RevokeCLIToken(context.Context, string, string, time.Time) error { return nil }
func (stubCLIRepo) RevokeCLITokensByWebUser(context.Context, string, time.Time) error {
	return nil
}

func TestLoginRejectsOversizedBodyWith413(t *testing.T) {
	oversized := `{"username":"owner","password":"` + strings.Repeat("a", int(openapi.MaxLoginBodyBytes)+128) + `"}`

	webHandler := NewHandler(web.NewManager(web.Config{}))
	webRec := httptest.NewRecorder()
	webHandler.ServeHTTP(webRec, httptest.NewRequest(http.MethodPost, openapi.AuthLoginPath, strings.NewReader(oversized)))
	if webRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("web oversized login status=%d, want 413", webRec.Code)
	}

	cliSvc, err := cliauth.NewService(stubCLIRepo{}, cliauth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	cliHandler, err := NewCLIHandler(cliSvc)
	if err != nil {
		t.Fatal(err)
	}
	cliRec := httptest.NewRecorder()
	cliHandler.ServeHTTP(cliRec, httptest.NewRequest(http.MethodPost, openapi.CLIAuthLoginPath, strings.NewReader(oversized)))
	if cliRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("cli oversized login status=%d, want 413", cliRec.Code)
	}
}
