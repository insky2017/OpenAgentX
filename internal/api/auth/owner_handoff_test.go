package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	openapi "openagentx/internal/api"
	"openagentx/internal/auth/web"
)

type observedHandoffs struct{ confirms int }

func (*observedHandoffs) List(context.Context, openapi.HandoffOwner) ([]openapi.HandoffItem, error) {
	return nil, nil
}
func (*observedHandoffs) Preview(_ context.Context, _ openapi.HandoffOwner, id string) (openapi.HandoffPreview, error) {
	return openapi.HandoffPreview{HandoffItem: openapi.HandoffItem{AgentID: id}, CanHandoff: true, Revision: "fixture"}, nil
}
func (o *observedHandoffs) Confirm(_ context.Context, owner openapi.HandoffOwner, id, revision string) (openapi.HandoffResult, error) {
	if owner.UserID != "owner" || owner.PrincipalID != "human-owner" || owner.SessionDigest == "" || owner.CSRFDigest == "" || id != "research" || revision != "fixture" {
		panic("confirmation lost the authenticated user or preview")
	}
	o.confirms++
	return openapi.HandoffResult{Registered: true, Ready: true}, nil
}

func TestHandoffOwnerReauthenticationUsesLoginAgeAndSharedLimits(t *testing.T) {
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	m := web.NewManager(web.Config{Now: clock, VerifyPassword: func(_ string, password string) bool { return password == "correct" }})
	service := &observedHandoffs{}
	h := NewHandlerWithOptions(m, HandlerOptions{Now: clock, UsernameLimit: 2})
	mux := http.NewServeMux()
	h.MountOwnerHandoffs(mux, service)
	const preview = openapi.OwnerHandoffsPath + "/research"
	const confirm = preview + "/confirm"
	const request = `{"revision":"fixture"}`
	for _, role := range []web.Role{web.RoleOperator, web.RoleCaller, web.RoleViewer, web.RoleOwner} {
		name := string(role)
		if err := m.AddUser(web.User{ID: "human-" + name, WebUserID: name, Username: name, Roles: []web.Role{role}, PasswordDigest: "fixture"}); err != nil {
			t.Fatal(err)
		}
		s, err := m.Login(name, "correct")
		if err != nil {
			t.Fatal(err)
		}
		cookie := httptest.NewRecorder()
		web.SetSessionCookie(cookie, s)
		call := func(path, body string, expected int) *httptest.ResponseRecorder {
			t.Helper()
			method := "GET"
			if body != "" {
				method = "POST"
			}
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.AddCookie(cookie.Result().Cookies()[0])
			r.Header.Set("X-CSRF-Token", s.CSRFToken)
			out := httptest.NewRecorder()
			mux.ServeHTTP(out, r)
			if out.Code != expected || out.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("role %s path %s status %d", role, path, out.Code)
			}
			return out
		}
		if role != web.RoleOwner {
			call(openapi.OwnerHandoffsPath, "", 403)
			call(preview, "", 403)
			call(confirm, request, 403)
			continue
		}
		call(confirm, `{"revision":"fixture","password":"`+strings.Repeat("x", 8192)+`"}`, 413)
		var p openapi.HandoffPreview
		if json.Unmarshal(call(preview, "", 200).Body.Bytes(), &p) != nil || p.RequiresPassword {
			t.Fatal("fresh interactive login not recognized")
		}
		call(confirm, request, 200)
		now = now.Add(5 * time.Minute)
		if json.Unmarshal(call(preview, "", 200).Body.Bytes(), &p) != nil || !p.RequiresPassword {
			t.Fatal("stale login accepted")
		}
		call(confirm, request, 403)
		call(confirm, `{"revision":"fixture","password":"incorrect"}`, 403)
		call(confirm, `{"revision":"fixture","password":"correct"}`, 200)
		call(confirm, `{"revision":"fixture","password":"correct"}`, 429)
	}
	if service.confirms != 2 {
		t.Fatal("unexpected confirmation count", service.confirms)
	}
}
