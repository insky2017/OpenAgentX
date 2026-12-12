// Package mcp implements the stateless JSON response profile of MCP
// Streamable HTTP. It never accepts Web sessions or local peer credentials.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
)

const protocol = "2025-11-25"

type Authorizer interface {
	Authenticate(*http.Request) (domain.MCPGrant, error)
	Challenge(http.ResponseWriter)
}
type Server struct {
	issuer   string
	auth     Authorizer
	repo     *sqlite.Repository
	commands *controlplane.CommandService
	tools    map[string]tool
	router   *routeProcessor
}

func New(ctx context.Context, issuer string, auth Authorizer, repo *sqlite.Repository, commands *controlplane.CommandService) (*Server, error) {
	if err := repo.InitMCPCommands(ctx); err != nil {
		return nil, err
	}
	if err := repo.InitMCPAudit(ctx); err != nil {
		return nil, err
	}
	return &Server{issuer: issuer, auth: auth, repo: repo, commands: commands, tools: definitions()}, nil
}

type object = map[string]any

func respond(w http.ResponseWriter, id any, result any, code int, message string) {
	reply := object{"jsonrpc": "2.0", "id": id}
	if code == 0 {
		reply["result"] = result
	} else {
		reply["error"] = object{"code": code, "message": message}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

// Reject duplicate keys before any side effect, including inside arguments.
// Using numbers directly avoids rounding request IDs and CAS versions.
func parseObject(body []byte) (object, error) {
	if !utf8.Valid(body) {
		return nil, errors.New("invalid utf8")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	v, err := value(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, errors.New("trailing value")
	}
	o, _ := v.(object)
	return o, nil
}
func value(d *json.Decoder, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("excessive JSON depth")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		m := object{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, ok := k.(string)
			if !ok {
				return nil, errors.New("invalid object")
			}
			if _, dup := m[key]; dup {
				return nil, errors.New("duplicate key")
			}
			v, err := value(d, depth+1)
			if err != nil {
				return nil, err
			}
			m[key] = v
		}
		_, err = d.Token()
		return m, err
	case json.Delim('['):
		var a []any
		for d.More() {
			v, err := value(d, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err = d.Token()
		return a, err
	}
	return t, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if origin := r.Header.Values("Origin"); len(origin) > 1 || len(origin) == 1 && origin[0] != s.issuer {
		http.Error(w, "invalid origin", http.StatusForbidden)
		return
	}
	g, err := s.auth.Authenticate(r)
	if err != nil || len(r.Header.Values("Authorization")) != 1 || r.URL.RawQuery != "" {
		s.auth.Challenge(w)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if v := r.Header.Values("MCP-Protocol-Version"); len(v) > 1 || len(v) == 1 && !supported(v[0]) {
		http.Error(w, "unsupported MCP protocol", 400)
		return
	}
	if typ, _, e := mime.ParseMediaType(r.Header.Get("Content-Type")); e != nil || typ != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		w.WriteHeader(415)
		return
	}
	const maxBody = 512 << 10
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	msg, err := parseObject(body)
	if err != nil {
		respond(w, nil, nil, -32700, "Parse error")
		return
	}
	id, hasID := msg["id"]
	for k := range msg {
		switch k {
		case "id", "jsonrpc", "method", "params":
		default:
			respond(w, nil, nil, -32600, "Invalid request")
			return
		}
	}
	method, _ := msg["method"].(string)
	_, isString := id.(string)
	n, isNumber := id.(json.Number)
	_, numberErr := n.Int64()
	if msg["jsonrpc"] != "2.0" || method == "" || (hasID && !isString && !(isNumber && numberErr == nil)) {
		respond(w, nil, nil, -32600, "Invalid request")
		return
	}
	if !hasID {
		if strings.HasPrefix(method, "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		respond(w, nil, nil, -32600, "Request ID required")
		return
	}
	p, ok := msg["params"].(object)
	if _, present := msg["params"]; present && !ok {
		respond(w, id, nil, -32602, "Invalid params")
		return
	}
	var result any
	switch method {
	case "initialize":
		version, _ := p["protocolVersion"].(string)
		if version == "" {
			respond(w, id, nil, -32602, "protocolVersion required")
			return
		}
		if !supported(version) {
			version = protocol
		}
		result = object{"protocolVersion": version, "serverInfo": object{"name": "OpenAgentX", "version": "1.0.0"}, "capabilities": object{"tools": object{"listChanged": false}}, "instructions": "Only send user-authorized content. A dispatch creates real work. Keep the same idempotency key when retrying the same operation. High-risk approvals require the OpenAgentX command center."}
	case "ping":
		result = object{}
	case "tools/list":
		result = object{"tools": s.descriptions()}
	case "tools/call":
		for k := range p {
			if k != "name" && k != "arguments" && k != "_meta" {
				respond(w, id, nil, -32602, "Unsupported call parameters")
				return
			}
		}
		name, _ := p["name"].(string)
		def, found := s.tools[name]
		if !found {
			respond(w, id, nil, -32602, "Unknown tool")
			return
		}
		args, ok := p["arguments"].(object)
		if _, present := p["arguments"]; !present {
			args = object{}
			ok = true
		}
		if !ok || !def.valid(args) {
			respond(w, id, nil, -32602, "Invalid tool arguments")
			return
		}
		out, callErr := s.call(r.Context(), g, name, args)
		if r.Context().Err() != nil {
			return
		}
		if s.repo.ValidateMCPGrant(r.Context(), g) != nil {
			s.auth.Challenge(w)
			return
		}
		if callErr != nil {
			out = toolError(callErr)
		}
		payload, err := json.Marshal(out)
		if err != nil {
			respond(w, id, nil, -32603, "Internal error")
			return
		}
		result = object{"content": []object{{"type": "text", "text": string(payload)}}, "structuredContent": out, "isError": callErr != nil}
	default:
		respond(w, id, nil, -32601, "Method not found")
		return
	}
	respond(w, id, result, 0, "")
}

func supported(version string) bool {
	switch version {
	case protocol, "2025-06-18", "2025-03-26":
		return true
	}
	return false
}
