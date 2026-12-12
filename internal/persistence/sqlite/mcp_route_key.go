package sqlite

import (
	"context"
	"database/sql"
	"openagentx/internal/domain"
)

// Only direct dispatch is available until automatic routing is configured.
func initMCPRoutes(context.Context, *sql.Tx) error { return nil }

func mcpCheckDispatchKey(_ context.Context, _ *sql.Tx, _ domain.MCPGrant, w domain.MCPWrite) error {
	if w.RouteID != "" {
		return domain.ErrUnauthorized
	}
	return nil
}
