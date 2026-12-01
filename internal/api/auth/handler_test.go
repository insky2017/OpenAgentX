package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	openapi "openagentx/internal/api"
	"openagentx/internal/auth/web"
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
