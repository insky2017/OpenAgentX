// Package mcpoauth provides the embedded OAuth endpoints for the one MCP
// resource configured by the operator. It never derives an issuer from HTTP
// headers, and never authenticates an MCP request with a Web session.
package mcpoauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"openagentx/internal/auth/web"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
)

type Server struct {
	repo             *sqlite.Repository
	manager          *web.Manager
	issuer, resource string
}

const (
	scope            = "oax.full"
	metadataPath     = "/.well-known/oauth-protected-resource"
	authMetadataPath = "/.well-known/oauth-authorization-server"
)

func New(ctx context.Context, repo *sqlite.Repository, manager *web.Manager, issuer string) (*Server, error) {
	u, ok := parseEndpoint(issuer)
	if repo == nil || manager == nil || !ok || u.Scheme != "https" || issuer != "https://"+u.Host || strings.ToLower(issuer) != issuer {
		return nil, errors.New("MCP OAuth requires a Web login store and a canonical HTTPS origin")
	}
	s := &Server{repo: repo, manager: manager, issuer: issuer, resource: issuer + "/mcp"}
	if err := repo.InitMCPOAuth(ctx, s.resource); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) Mount(mux *http.ServeMux) {
	mount := func(pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			noStore(w)
			handler(w, r)
		})
	}
	mount("GET "+metadataPath, s.metadata)
	mount("GET "+metadataPath+"/mcp", s.metadata)
	mount("GET "+authMetadataPath, s.discovery)
	mount("POST /oauth/register", s.register)
	mount("POST /oauth/token", s.token)
	mount("POST /oauth/revoke", s.revoke)
	for _, path := range []string{"/oauth/authorize", "/oauth/grants"} {
		mount("GET "+path, s.browser)
		mount("POST "+path, s.browser)
	}
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; style-src 'unsafe-inline'")
}

type object = map[string]any

func reply(w http.ResponseWriter, status int, v object) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func reject(w http.ResponseWriter, code string) {
	status := http.StatusBadRequest
	switch code {
	case "invalid_client":
		status = http.StatusUnauthorized
		w.Header().Set("WWW-Authenticate", `Basic realm="OpenAgentX"`)
	case "server_error":
		status = http.StatusInternalServerError
	case "temporarily_unavailable":
		status = http.StatusTooManyRequests
	}
	reply(w, status, object{"error": code})
}

func (s *Server) metadata(w http.ResponseWriter, _ *http.Request) {
	reply(w, 200, object{"resource": s.resource, "resource_name": "OpenAgentX",
		"authorization_servers": []string{s.issuer}, "scopes_supported": []string{scope}, "bearer_methods_supported": []string{"header"}})
}

func (s *Server) discovery(w http.ResponseWriter, _ *http.Request) {
	methods := []string{"none", "client_secret_basic", "client_secret_post"}
	reply(w, 200, object{
		"issuer": s.issuer, "authorization_endpoint": s.issuer + "/oauth/authorize",
		"token_endpoint": s.issuer + "/oauth/token", "revocation_endpoint": s.issuer + "/oauth/revoke",
		"registration_endpoint":                 s.issuer + "/oauth/register",
		"token_endpoint_auth_methods_supported": methods, "revocation_endpoint_auth_methods_supported": methods,
		"response_types_supported": []string{"code"}, "response_modes_supported": []string{"query"},
		"scopes_supported": []string{scope}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"authorization_response_iss_parameter_supported": true,
		"client_id_metadata_document_supported":          false,
	})
}

func (s *Server) Authenticate(r *http.Request) (domain.MCPGrant, error) {
	auth := r.Header.Values("Authorization")
	if len(auth) != 1 || r.URL.RawQuery != "" {
		return domain.MCPGrant{}, domain.ErrUnauthorized
	}
	scheme, bearer, ok := strings.Cut(auth[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !opaque(bearer) {
		return domain.MCPGrant{}, domain.ErrUnauthorized
	}
	return s.repo.AuthenticateMCP(r.Context(), s.resource, digest(bearer))
}

func (s *Server) Challenge(w http.ResponseWriter) {
	noStore(w)
	w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.issuer+metadataPath+`/mcp", scope="`+scope+`"`)
	reply(w, http.StatusUnauthorized, object{"error": "invalid_token"})
}

func randomValue() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func opaque(value string) bool {
	if len(value) != 43 || strings.ContainsAny(value, "\r\n") {
		return false
	}
	_, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil
}

func contentType(r *http.Request, expected string) bool {
	t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && t == expected && len(r.Header.Values("Content-Type")) == 1
}

// Parse the body and authorization query independently. ParseForm merges
// them, which could accept credentials in URLs or ambiguous duplicate fields.
func parameters(raw string) (url.Values, bool) {
	if len(raw) > 32<<10 {
		return nil, false
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	for k, v := range values {
		if k == "" || len(v) != 1 {
			return nil, false
		}
	}
	return values, true
}

func formBody(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	if !contentType(r, "application/x-www-form-urlencoded") {
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	if err != nil {
		return nil, false
	}
	return parameters(string(body))
}
