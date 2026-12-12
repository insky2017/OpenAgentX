package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"

	"openagentx/internal/domain"
)

// The route and the direct receipt reserve keys in the same public namespace.
// Child dispatch keys are private to a persisted plan. Only mcp_commands can
// prove delivery; there is no second write that could lose a child task ID.
func initMCPRoutes(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
 CREATE TABLE IF NOT EXISTS mcp_routes (
  route_id TEXT PRIMARY KEY, grant_id TEXT NOT NULL REFERENCES mcp_oauth_grants(grant_id),
  client_id TEXT NOT NULL, principal_id TEXT NOT NULL, organization_id TEXT NOT NULL,
  request_key TEXT NOT NULL, content TEXT NOT NULL, intent TEXT NOT NULL,
  state TEXT NOT NULL CHECK(state IN ('routing','delivering','dispatched','failed','clarification_required')),
  explanation TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
  UNIQUE(grant_id,request_key)
 );
 CREATE INDEX IF NOT EXISTS mcp_unfinished_routes ON mcp_routes(created_at) WHERE state IN ('routing','delivering');
 CREATE TABLE IF NOT EXISTS mcp_route_items (
  route_id TEXT NOT NULL REFERENCES mcp_routes(route_id), ordinal INTEGER NOT NULL,
  target TEXT NOT NULL, reason TEXT NOT NULL, assignment TEXT NOT NULL,
  agent_version INTEGER NOT NULL, profile_version INTEGER NOT NULL,
  item_key TEXT NOT NULL UNIQUE, failure TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(route_id,ordinal), UNIQUE(route_id,target)
 );`)
	return err
}

func mcpCheckDispatchKey(ctx context.Context, tx *sql.Tx, g domain.MCPGrant, w domain.MCPWrite) error {
	var present bool
	if w.RouteID == "" {
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mcp_routes WHERE grant_id=? AND request_key=?)`, g.ID, w.IdempotencyKey).Scan(&present)
		if err != nil {
			return err
		}
		if present {
			return domain.ErrIdempotencyConflict
		}
		return nil
	}
	// Authorization binds the exact immutable plan. A maintainer redefined
	// after model inference must be matched again, even if it is still online.
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mcp_routes r JOIN mcp_route_items i USING(route_id)
 WHERE r.route_id=? AND grant_id=? AND client_id=? AND principal_id=? AND organization_id=? AND state='delivering'
 AND intent=? AND target=? AND assignment=? AND item_key=? AND failure=''),
 EXISTS(SELECT 1 FROM mcp_route_items i JOIN agents a ON a.agent_id=i.target
 JOIN agent_profiles p USING(agent_id) WHERE i.item_key=? AND i.agent_version=a.version AND i.profile_version=p.profile_version)`,
		w.RouteID, g.ID, g.ClientID, g.PrincipalID, g.OrganizationID, w.Intent, w.Target, w.Content, w.IdempotencyKey, w.IdempotencyKey).Scan(&present, &current)
	if err != nil {
		return err
	}
	if !present {
		return domain.ErrUnauthorized
	}
	if !current {
		return domain.ErrStaleVersion
	}
	return nil
}

func (r *Repository) AcceptMCPRoute(ctx context.Context, g domain.MCPGrant, w domain.MCPWrite) (string, error) {
	if w.Operation != "oax_dispatch" || w.Target != "auto" || w.RouteID != "" || w.TaskID != "" || w.IdempotencyKey == "" || strings.TrimSpace(w.Content) == "" || !domain.TaskIntent(w.Intent).Valid() {
		return "", domain.ErrInvalidInput("invalid route")
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err = validateMCPGrantTx(ctx, tx, g); err != nil {
		return "", err
	}
	var id, content, intent string
	err = tx.QueryRowContext(ctx, `SELECT route_id,content,intent FROM mcp_routes WHERE grant_id=? AND request_key=?`, g.ID, w.IdempotencyKey).Scan(&id, &content, &intent)
	if err == nil {
		if content != w.Content || intent != w.Intent {
			return "", domain.ErrIdempotencyConflict
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var taken bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mcp_commands WHERE grant_id=? AND operation='oax_dispatch' AND route_id='' AND idempotency_key=?)`, g.ID, w.IdempotencyKey).Scan(&taken)
	if err != nil {
		return "", err
	}
	if taken {
		return "", domain.ErrIdempotencyConflict
	}
	id = "route-" + uuid.NewString()
	now := formatTime(r.now())
	_, err = tx.ExecContext(ctx, `INSERT INTO mcp_routes(route_id,grant_id,client_id,principal_id,organization_id,request_key,content,intent,state,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,'routing',?,?)`, id, g.ID, g.ClientID, g.PrincipalID, g.OrganizationID, w.IdempotencyKey, w.Content, w.Intent, now, now)
	if err != nil {
		return "", err
	}
	return id, commit(tx)
}
