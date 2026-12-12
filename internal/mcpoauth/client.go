package mcpoauth

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"openagentx/internal/persistence/sqlite"
)

var (
	hostLabel = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	clientID  = regexp.MustCompile(`^[a-zA-Z0-9._~-]{1,128}$`)
	errClient = errors.New("invalid OAuth client metadata")
)

func parseEndpoint(raw string) (*url.URL, bool) {
	if len(raw) > 2048 || strings.ContainsAny(raw, "#*\\ \t\r\n") {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || u.String() != raw || strings.HasSuffix(u.Host, ":") {
		return nil, false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, false
		}
	}
	host := u.Hostname()
	ip, err := netip.ParseAddr(host)
	if err != nil {
		if len(host) > 253 || strings.HasPrefix(u.Host, "[") {
			return nil, false
		}
		for _, label := range strings.Split(host, ".") {
			if !hostLabel.MatchString(label) {
				return nil, false
			}
		}
	} else if ip.Zone() != "" {
		return nil, false
	}
	return u, u.Scheme == "https" || u.Scheme == "http" && (ip.IsLoopback() || host == "localhost")
}

func validRedirects(redirects []string) bool {
	if len(redirects) == 0 || len(redirects) > 16 {
		return false
	}
	for i, raw := range redirects {
		u, ok := parseEndpoint(raw)
		if !ok || slices.Contains(redirects[:i], raw) {
			return false
		}
		q, ok := parameters(u.RawQuery)
		if !ok {
			return false
		}
		for _, key := range []string{"code", "error", "state", "iss", "access_token", "refresh_token", "client_secret"} {
			if q.Has(key) {
				return false
			}
		}
	}
	return true
}

func validClient(c sqlite.MCPOAuthClient) bool {
	// These two values are the public task-source selectors.
	if c.ID == "local" || c.ID == "mcp" || !clientID.MatchString(c.ID) || !validRedirects(c.Redirects) || strings.TrimSpace(c.Name) == "" || len(c.Name) > 200 {
		return false
	}
	for _, r := range c.Name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	switch c.Method {
	case "none":
		return c.SecretDigest == ""
	case "client_secret_post", "client_secret_basic":
		return c.SecretDigest != ""
	}
	return false
}

// Preregister consumes operator-supplied metadata without exposing a secret
// on discovery or persisting its cleartext. Loading the same entry is safe.
func (s *Server) Preregister(ctx context.Context, id, name string, redirects []string, method, secret string) error {
	c := sqlite.MCPOAuthClient{ID: id, Name: name, Redirects: redirects, Method: method, Registered: true, AllowRefresh: true}
	if secret != "" {
		if len(secret) < 32 || len(secret) > 2048 || strings.TrimSpace(secret) != secret {
			return errClient
		}
		c.SecretDigest = digest(secret)
	}
	if !validClient(c) {
		return errClient
	}
	return s.repo.RegisterMCPOAuthClient(ctx, c)
}

type registration struct {
	Name                         string
	Redirects, Grants, Responses []string
	Method, Scope                string
}

// Ignore extension metadata without fetching URLs or trusting names/logos.
// Match registered parameter names exactly and reject duplicate parameters.
func decodeRegistration(body []byte) (registration, bool) {
	c := registration{Method: "client_secret_basic", Scope: scope, Grants: []string{"authorization_code", "refresh_token"}, Responses: []string{"code"}}
	fields := map[string]any{"client_name": &c.Name, "redirect_uris": &c.Redirects, "grant_types": &c.Grants,
		"response_types": &c.Responses, "token_endpoint_auth_method": &c.Method, "scope": &c.Scope}
	d := json.NewDecoder(bytes.NewReader(body))
	if token, err := d.Token(); err != nil || token != json.Delim('{') || !utf8.Valid(body) {
		return c, false
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || key == "client_secret" || key == "client_id" {
			return c, false
		}
		seen[key] = true
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return c, false
		}
		if dst, ok := fields[key]; ok && (string(raw) == "null" || json.Unmarshal(raw, dst) != nil) {
			return c, false
		}
	}
	if _, err := d.Token(); err != nil {
		return c, false
	}
	if _, err := d.Token(); err != io.EOF {
		return c, false
	}
	return c, c.Scope == scope && slices.Equal(c.Responses, []string{"code"}) && slices.Contains(c.Grants, "authorization_code") &&
		(len(c.Grants) == 1 || len(c.Grants) == 2 && slices.Contains(c.Grants, "refresh_token"))
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || !contentType(r, "application/json") {
		reject(w, "invalid_request")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	if err != nil {
		reject(w, "invalid_request")
		return
	}
	meta, ok := decodeRegistration(body)
	if !ok {
		reject(w, "invalid_client_metadata")
		return
	}
	if !validRedirects(meta.Redirects) {
		reject(w, "invalid_redirect_uri")
		return
	}
	id, err := randomValue()
	if err != nil {
		reject(w, "server_error")
		return
	}
	if meta.Name == "" {
		meta.Name = "MCP 客户端"
	}
	c := sqlite.MCPOAuthClient{ID: "mcp-" + id, Name: meta.Name, Redirects: meta.Redirects, Method: meta.Method, AllowRefresh: slices.Contains(meta.Grants, "refresh_token")}
	out := object{"client_id": c.ID, "client_name": c.Name, "client_id_issued_at": time.Now().Unix(), "token_endpoint_auth_method": c.Method,
		"scope": scope, "grant_types": meta.Grants, "response_types": meta.Responses, "redirect_uris": c.Redirects}
	if c.Method != "none" {
		secret, err := randomValue()
		if err != nil {
			reject(w, "server_error")
			return
		}
		c.SecretDigest = digest(secret)
		out["client_secret"] = secret
		out["client_secret_expires_at"] = 0
	}
	if !validClient(c) {
		reject(w, "invalid_client_metadata")
		return
	}
	err = s.repo.RegisterMCPOAuthClient(r.Context(), c)
	if errors.Is(err, sqlite.ErrMCPRegistrationLimit) {
		w.Header().Set("Retry-After", "60")
		reject(w, "temporarily_unavailable")
		return
	}
	if err != nil {
		reject(w, "server_error")
		return
	}
	reply(w, http.StatusCreated, out)
}

func (s *Server) authenticateClient(r *http.Request, f url.Values) (sqlite.MCPOAuthClient, bool) {
	id, secret, method := f.Get("client_id"), f.Get("client_secret"), "none"
	if h := r.Header.Values("Authorization"); len(h) > 0 {
		user, password, ok := r.BasicAuth()
		client, e1 := url.QueryUnescape(user)
		pass, e2 := url.QueryUnescape(password)
		if len(h) != 1 || !ok || e1 != nil || e2 != nil || f.Has("client_secret") || f.Has("client_id") && id != client {
			return sqlite.MCPOAuthClient{}, false
		}
		id, secret, method = client, pass, "client_secret_basic"
	} else if f.Has("client_secret") {
		method = "client_secret_post"
	}
	c, err := s.repo.MCPOAuthClient(r.Context(), id)
	if err != nil || method != c.Method {
		return c, false
	}
	return c, method == "none" && c.SecretDigest == "" || secret != "" && subtle.ConstantTimeCompare([]byte(c.SecretDigest), []byte(digest(secret))) == 1
}
