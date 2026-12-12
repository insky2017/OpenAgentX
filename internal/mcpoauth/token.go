package mcpoauth

import (
	"errors"
	"net/http"
	"regexp"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
)

var verifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	f, ok := formBody(w, r)
	if !ok || r.URL.RawQuery != "" {
		reject(w, "invalid_request")
		return
	}
	client, ok := s.authenticateClient(r, f)
	if !ok {
		reject(w, "invalid_client")
		return
	}
	if f.Get("resource") != s.resource {
		reject(w, "invalid_target")
		return
	}
	if f.Has("scope") && f.Get("scope") != scope {
		reject(w, "invalid_scope")
		return
	}
	x := sqlite.MCPOAuthExchange{ClientID: client.ID, Resource: s.resource}
	switch f.Get("grant_type") {
	case "authorization_code":
		if f.Has("refresh_token") || !opaque(f.Get("code")) || !verifier.MatchString(f.Get("code_verifier")) || f.Get("redirect_uri") == "" {
			reject(w, "invalid_grant")
			return
		}
		x.CodeDigest = digest(f.Get("code"))
		x.Challenge = digest(f.Get("code_verifier"))
		x.RedirectURI = f.Get("redirect_uri")
	case "refresh_token":
		if !client.AllowRefresh || f.Has("code") || !opaque(f.Get("refresh_token")) {
			reject(w, "invalid_grant")
			return
		}
		x.RefreshDigest = digest(f.Get("refresh_token"))
	default:
		reject(w, "unsupported_grant_type")
		return
	}
	access, err := randomValue()
	if err != nil {
		reject(w, "server_error")
		return
	}
	x.NextAccessDigest = digest(access)
	out := object{"access_token": access, "token_type": "Bearer", "expires_in": int(sqlite.MCPAccessLifetime / time.Second), "scope": scope}
	if client.AllowRefresh {
		refresh, err := randomValue()
		if err != nil {
			reject(w, "server_error")
			return
		}
		x.NextRefreshDigest = digest(refresh)
		out["refresh_token"] = refresh
	}
	if err = s.repo.ExchangeMCPOAuth(r.Context(), x); err != nil {
		if errors.Is(err, domain.ErrUnauthorized) {
			reject(w, "invalid_grant")
		} else {
			reject(w, "server_error")
		}
		return
	}
	reply(w, http.StatusOK, out)
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	f, ok := formBody(w, r)
	if !ok || r.URL.RawQuery != "" || f.Get("token") == "" {
		reject(w, "invalid_request")
		return
	}
	client, ok := s.authenticateClient(r, f)
	if !ok {
		reject(w, "invalid_client")
		return
	}
	if f.Has("resource") && f.Get("resource") != s.resource {
		reject(w, "invalid_target")
		return
	}
	if err := s.repo.RevokeMCPOAuthToken(r.Context(), s.resource, client.ID, digest(f.Get("token"))); err != nil {
		reject(w, "server_error")
		return
	}
	w.WriteHeader(http.StatusOK)
}
