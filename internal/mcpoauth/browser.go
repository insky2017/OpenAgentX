package mcpoauth

import (
	"crypto/subtle"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"openagentx/internal/auth/web"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
)

const loginCookie = "__Host-oax_oauth_login"

type page struct {
	Client                                        sqlite.MCPOAuthClient
	Username, Organization, CSRF, Redirect, Error string
	Grants                                        []sqlite.MCPAuthorization
	Manage                                        bool
}

func (p page) render(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = browserPage.Execute(w, p)
}

func (s *Server) authorization(w http.ResponseWriter, r *http.Request, q url.Values) (sqlite.MCPOAuthClient, bool) {
	// Only locally registered clients are supported. Future CIMD resolution
	// must explicitly verify an HTTPS client identifier before trusting it.
	c, err := s.repo.MCPOAuthClient(r.Context(), q.Get("client_id"))
	switch {
	case err != nil || !slices.Contains(c.Redirects, q.Get("redirect_uri")):
		reject(w, "invalid_request")
	case q.Get("response_type") != "code":
		reject(w, "unsupported_response_type")
	case q.Get("resource") != s.resource:
		reject(w, "invalid_target")
	case q.Has("scope") && q.Get("scope") != scope:
		reject(w, "invalid_scope")
	case q.Get("code_challenge_method") != "S256" || !opaque(q.Get("code_challenge")) ||
		q.Has("response_mode") && q.Get("response_mode") != "query" || len(q.Get("state")) > 4096 ||
		q.Has("client_secret") || q.Has("code_verifier") || q.Has("access_token") || q.Has("refresh_token"):
		reject(w, "invalid_request")
	default:
		return c, true
	}
	return c, false
}

func (s *Server) browser(w http.ResponseWriter, r *http.Request) {
	q, ok := parameters(r.URL.RawQuery)
	p := page{Manage: r.URL.Path == "/oauth/grants"}
	if !ok || p.Manage && len(q) != 0 || !strings.EqualFold("https://"+r.Host, s.issuer) {
		reject(w, "invalid_request")
		return
	}
	if !p.Manage {
		p.Client, ok = s.authorization(w, r, q)
		if !ok {
			return
		}
		p.Redirect = q.Get("redirect_uri")
	}
	var f url.Values
	if r.Method == http.MethodPost {
		f, ok = formBody(w, r)
		if !ok || len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != s.issuer || !opaque(f.Get("csrf")) {
			reject(w, "invalid_request")
			return
		}
		if f.Get("decision") == "login" {
			s.login(w, r, p, f)
			return
		}
	}
	session, err := s.manager.Authenticate(r)
	if err != nil {
		if f != nil {
			http.Error(w, "登录已过期，请重新打开授权页面。", http.StatusForbidden)
			return
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			// A cross-site navigation omits Strict Web cookies. Start a new,
			// same-origin navigation without weakening the existing cookie.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>OpenAgentX</title><meta http-equiv="refresh" content="0"><a href="">继续登录 OpenAgentX</a></html>`))
			return
		}
		s.loginPage(w, r, p, false)
		return
	}
	if web.RequireRole(session, web.RoleOperator) != nil {
		http.Error(w, "该账号没有完整任务指挥权限。", http.StatusForbidden)
		return
	}
	p.Username = session.User.Username
	form := sqlite.MCPOAuthForm{SessionDigest: session.IDDigest, UserID: session.User.WebUserID, PrincipalID: session.User.ID}
	if f == nil {
		p.CSRF, err = randomValue()
		if err != nil {
			reject(w, "server_error")
			return
		}
		p.Organization, err = s.repo.NewMCPOAuthForm(r.Context(), s.formDigest(r, session.IDDigest, p.CSRF))
		if err != nil {
			reject(w, "server_error")
			return
		}
		if p.Manage {
			p.Grants, err = s.repo.MCPAuthorizations(r.Context(), form.UserID, s.resource)
			if err != nil {
				reject(w, "server_error")
				return
			}
		}
		p.render(w, 200)
		return
	}
	form.Digest = s.formDigest(r, session.IDDigest, f.Get("csrf"))
	if p.Manage {
		if f.Get("decision") != "revoke" || f.Get("grant_id") == "" {
			reject(w, "invalid_request")
			return
		}
		if err = s.repo.RevokeMCPAuthorization(r.Context(), form, s.resource, f.Get("grant_id")); err != nil {
			formError(w, err)
			return
		}
		http.Redirect(w, r, "/oauth/grants", http.StatusSeeOther)
		return
	}
	s.decide(w, r, form, q, f.Get("decision"))
}

func (s *Server) formDigest(r *http.Request, binding, nonce string) string {
	return digest(binding + "\x00" + s.issuer + r.URL.RequestURI() + "\x00" + nonce)
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request, p page, failed bool) {
	seed, err := randomValue()
	if err != nil {
		reject(w, "server_error")
		return
	}
	if c, e := r.Cookie(loginCookie); e == nil && opaque(c.Value) {
		seed = c.Value
	}
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Value: seed, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 600})
	p.CSRF = s.formDigest(r, seed, "login")
	if failed {
		p.Error = "账号或密码不正确，请重新输入。"
		p.render(w, 401)
		return
	}
	p.render(w, 200)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, p page, f url.Values) {
	c, err := r.Cookie(loginCookie)
	if err != nil || !opaque(c.Value) || subtle.ConstantTimeCompare([]byte(f.Get("csrf")), []byte(s.formDigest(r, c.Value, "login"))) != 1 {
		http.Error(w, "登录页面已过期，请重新打开。", http.StatusForbidden)
		return
	}
	session, err := s.manager.Login(f.Get("username"), f.Get("password"))
	if err != nil {
		s.loginPage(w, r, p, true)
		return
	}
	web.SetSessionCookie(w, session)
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	http.Redirect(w, r, r.URL.RequestURI(), http.StatusSeeOther)
}

func formError(w http.ResponseWriter, err error) {
	if errors.Is(err, domain.ErrUnauthorized) {
		http.Error(w, "确认页面已过期，请重新打开。", http.StatusForbidden)
		return
	}
	reject(w, "server_error")
}

func (s *Server) decide(w http.ResponseWriter, r *http.Request, form sqlite.MCPOAuthForm, q url.Values, decision string) {
	c := sqlite.MCPOAuthConsent{Form: form, Resource: s.resource, ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"), Challenge: q.Get("code_challenge")}
	response := url.Values{"iss": {s.issuer}}
	if q.Has("state") {
		response.Set("state", q.Get("state"))
	}
	switch decision {
	case "allow":
		code, err := randomValue()
		if err != nil {
			reject(w, "server_error")
			return
		}
		c.CodeDigest = digest(code)
		response.Set("code", code)
	case "deny":
		response.Set("error", "access_denied")
	default:
		reject(w, "invalid_request")
		return
	}
	if err := s.repo.DecideMCPOAuth(r.Context(), c, decision == "allow"); err != nil {
		formError(w, err)
		return
	}
	separator := "?"
	if strings.Contains(c.RedirectURI, "?") {
		separator = "&"
	}
	http.Redirect(w, r, c.RedirectURI+separator+response.Encode(), http.StatusSeeOther)
}

var browserPage = template.Must(template.New("oauth").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{if .Manage}}应用授权管理{{else}}应用授权{{end}} · OpenAgentX</title>
<style>
*{box-sizing:border-box}body{margin:0;background:#f3f6fa;color:#17243a;font:16px/1.65 system-ui,sans-serif}
main{width:min(100%,42rem);margin:4vh auto;padding:clamp(1.2rem,5vw,2.4rem);background:white;border-radius:16px;box-shadow:0 6px 30px #25456a10;overflow-wrap:anywhere}
header{font-weight:750;letter-spacing:.025em;color:#16575b}h1{font-size:1.45rem;line-height:1.4;margin:1.2rem 0 .7rem}h2{font-size:1.1rem;margin:0}
small,dt,footer{color:#536479;font-size:.9rem}dt{margin-top:.5rem}dd{margin:0}
aside{background:#fff4df;padding:.85rem 1rem;border-radius:.5rem;color:#713700}
section{border-top:1px solid #dfe7ee;padding:1rem 0}footer{margin-top:1.5rem}
label,input{display:block;width:100%;margin:.4rem 0 1rem}
input,button{font:inherit;border-radius:8px;border:1px solid #a5b3c5;background:white;padding:.6rem .85rem;color:inherit}
button{cursor:pointer;min-height:46px;padding-inline:1.3rem}button:focus-visible,input:focus-visible{outline:3px solid #648cdf}
.primary{background:#125c60;color:white;border-color:#125c60}.revoke,[role=alert]{color:#ad2b18}
.actions{display:flex;gap:.75rem;flex-wrap:wrap;margin-top:1.4rem}a{color:#125c60}
@media(max-width:42rem){main{margin:0;min-height:100vh;border-radius:0}.actions button{flex-grow:1}}
</style></head><body><main><header>OpenAgentX</header>
{{if not .Username}}
<h1>登录 OpenAgentX</h1>
<p>{{if .Manage}}登录后可查看和撤销应用授权。{{else}}登录后，请核对 <bdi>{{.Client.Name}}</bdi> 的身份和申请权限，再决定是否允许访问。{{end}}</p>
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
<form method="post"><input type="hidden" name="csrf" value="{{.CSRF}}">
<label>账号<input name="username" autocomplete="username" required autofocus></label>
<label>密码<input name="password" type="password" autocomplete="current-password" required></label>
<button class="primary" type="submit" id="login" name="decision" value="login">登录</button></form>
{{else if .Manage}}
<h1>已授权的应用</h1>
<p>账号 <bdi>{{.Username}}</bdi> · 组织 {{.Organization}}（default）</p>
<p>每条授权都拥有完整任务指挥权限。撤销后，应用将无法继续使用这条授权或续期，已经受理的任务会保留。</p>
{{range .Grants}}<section data-client-id="{{.ClientID}}">
<h2><bdi>{{.Name}}</bdi></h2>
<small>{{.ClientID}}</small><p><bdi>{{.RedirectURI}}</bdi><br><small>授权于 {{.CreatedAt.Format "2006-01-02 15:04:05 UTC"}} · {{.ID}}</small></p>
<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="grant_id" value="{{.ID}}">
<button class="revoke" type="submit" name="decision" value="revoke">撤销授权</button></form></section>
{{else}}<p>当前没有已授权的应用。</p>{{end}}
<footer><a href="/">返回指挥台</a></footer>
{{else}}
<h1>允许 <bdi>{{.Client.Name}}</bdi> 指挥任务吗？</h1>
<dl><dt>当前账号和组织</dt><dd><bdi>{{.Username}}</bdi> · {{.Organization}}（default）</dd>
<dt>应用标识{{if not .Client.Registered}} · 名称由应用自行填写{{end}}</dt><dd><bdi>{{.Client.ID}}</bdi></dd>
<dt>回调地址</dt><dd><bdi>{{.Redirect}}</bdi></dd></dl>
<aside>请核对回调地址。只向你信任的应用授权，应用可以发起真实业务变更。</aside>
<h2 style="margin-top:1.25rem">完整任务指挥权限 · oax.full</h2>
<ul><li>查看其他入口和本应用提交的全部任务、进展和业务结果。</li>
<li>向任一领域负责人直接派单，发起查询或变更，补充、取消和验收任务。</li></ul>
<p>不包含账号管理、系统运维和高风险审批。{{if .Client.AllowRefresh}}授权后，应用可以在你离开时续期。{{end}}</p>
<form method="post" class="actions"><input type="hidden" name="csrf" value="{{.CSRF}}">
<button type="submit" id="deny" name="decision" value="deny">拒绝</button>
<button class="primary" type="submit" id="allow" name="decision" value="allow">允许授权</button></form>
<footer>你可以随时在<a href="/oauth/grants">应用授权管理</a>中撤销授权。</footer>
{{end}}</main></body></html>`))
