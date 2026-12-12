package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"

	"openagentx/internal/api"
	"openagentx/internal/auth/web"
	"openagentx/internal/controlplane"
	"openagentx/internal/fleet"
	"openagentx/internal/mcp"
	"openagentx/internal/mcpoauth"
	"openagentx/internal/persistence/sqlite"
	"openagentx/internal/routing"
)

func mountMCP(ctx context.Context, mux *http.ServeMux, opts serveOptions, repo *sqlite.Repository, manager *web.Manager, commands *controlplane.CommandService) (func(), error) {
	if opts.mcpIssuer == "" {
		return func() {}, nil
	}
	auth, err := mcpoauth.New(ctx, repo, manager, opts.mcpIssuer)
	if err != nil {
		return nil, err
	}
	if opts.mcpClients != "" {
		data, err := fleet.ReadSecureFile(opts.mcpClients, fleet.SecureFileOptions{MaximumBytes: 256 << 10, RequirePrivate: true})
		if err != nil {
			return nil, err
		}
		var clients []struct {
			ID           string   `json:"client_id"`
			Name         string   `json:"client_name"`
			RedirectURIs []string `json:"redirect_uris"`
			Method       string   `json:"token_endpoint_auth_method"`
			Secret       string   `json:"client_secret"`
		}
		if api.DecodeStrictJSON(bytes.NewReader(data), &clients) != nil || len(clients) == 0 {
			return nil, errors.New("invalid MCP client file")
		}
		for i, c := range clients {
			if err := auth.Preregister(ctx, c.ID, c.Name, c.RedirectURIs, c.Method, c.Secret); err != nil {
				return nil, fmt.Errorf("invalid or conflicting MCP client at index %d", i)
			}
		}
	}
	server, err := mcp.New(ctx, opts.mcpIssuer, auth, repo, commands)
	if err != nil {
		return nil, err
	}
	auth.Mount(mux)
	mux.Handle("/mcp", server)
	if opts.routerConfig != "" {
		model, err := routing.New(opts.routerConfig)
		if err != nil {
			return nil, err
		}
		return server.StartRouter(ctx, model), nil
	}
	return func() {}, nil
}
