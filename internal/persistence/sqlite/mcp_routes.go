package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"

	"openagentx/internal/domain"
)

// The daemon consumes only unfinished routing work. Business execution and
// result review do not occupy a routing slot.
func (r *Repository) NextMCPRoute(ctx context.Context) (*domain.MCPRoute, error) {
	var org, id string
	err := r.readDB().QueryRowContext(ctx, `SELECT organization_id,route_id FROM mcp_routes
 WHERE state IN ('routing','delivering') ORDER BY created_at, rowid LIMIT 1`).Scan(&org, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return r.MCPRoute(ctx, org, id)
}

func (r *Repository) MCPRoute(ctx context.Context, org, id string) (*domain.MCPRoute, error) {
	p := &domain.MCPRoute{ID: id}
	g := &p.Grant
	// Read plan and receipts at one snapshot, without holding a transaction
	// across any call to the model or Task service.
	rows, err := r.readDB().QueryContext(ctx, `SELECT r.grant_id,r.client_id,r.principal_id,r.organization_id,r.content,r.intent,r.state,r.explanation,
 COALESCE(i.agent_version,0), COALESCE(i.profile_version,0), COALESCE(i.target,''),COALESCE(i.reason,''),COALESCE(i.assignment,''),COALESCE(i.item_key,''),COALESCE(i.failure,''),COALESCE(c.task_id,'')
 FROM mcp_routes r LEFT JOIN mcp_route_items i USING(route_id)
 LEFT JOIN mcp_commands c ON c.grant_id=r.grant_id AND c.operation='oax_dispatch' AND c.route_id=r.route_id AND c.idempotency_key=i.item_key
 WHERE r.organization_id=? AND r.route_id=? ORDER BY i.ordinal`, org, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var i domain.MCPRouteItem
		if err = rows.Scan(&g.ID, &g.ClientID, &g.PrincipalID, &g.OrganizationID, &p.Content, &p.Intent, &p.State, &p.Explanation, &i.AgentVersion, &i.ProfileVersion, &i.Target, &i.Reason, &i.Assignment, &i.Key, &i.Failure, &i.TaskID); err != nil {
			return nil, err
		}
		if i.Key != "" {
			p.Items = append(p.Items, i)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if g.ID == "" {
		return nil, domain.ErrTaskNotFound
	}
	return p, nil
}

// Freeze a complete decision and all delivery keys before any dispatch.
// If a second process evaluated the same pending route, only the persisted
// winner is eligible for delivery.
func (r *Repository) DecideMCPRoute(ctx context.Context, p *domain.MCPRoute, state, explanation string, items []domain.MCPRouteItem) error {
	if (state != "delivering" && state != "clarification_required" && state != "failed") || (state == "delivering") != (len(items) > 0) || len(items) > 4 {
		return domain.ErrInvalidState
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if state != "failed" {
		if err = validateMCPAuthorizationTx(ctx, tx, p.Grant); err != nil {
			if !errors.Is(err, domain.ErrUnauthorized) {
				return err
			}
			state, explanation, items = "failed", "授权已失效。", nil
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE mcp_routes SET state=?,explanation=?,updated_at=? WHERE route_id=? AND grant_id=? AND state='routing' AND content=? AND intent=?`, state, explanation, formatTime(r.now()), p.ID, p.Grant.ID, p.Content, p.Intent)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	for idx, item := range items {
		switch strings.ToLower(item.Target) {
		case "auto", "guardian", "oaxops", "orchestrator", "router":
			return domain.ErrInvalidState
		}
		if item.AgentVersion <= 0 || item.ProfileVersion <= 0 || domain.ValidateIdentifier("target", item.Target) != nil || strings.TrimSpace(item.Assignment) == "" {
			return domain.ErrInvalidState
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO mcp_route_items(route_id,ordinal,target,reason,assignment,agent_version,profile_version,item_key) VALUES(?,?,?,?,?,?,?,?)`, p.ID, idx, item.Target, item.Reason, item.Assignment, item.AgentVersion, item.ProfileVersion, "dispatch-"+uuid.NewString())
		if err != nil {
			return err
		}
	}
	return commit(tx)
}

// Serialize a rejection with the command receipt. A lost response after a
// successful commit must never overwrite or invalidate an accepted task.
func (r *Repository) RejectMCPItem(ctx context.Context, id, key, code string) error {
	if code == "" {
		return domain.ErrInvalidState
	}
	_, err := r.db.ExecContext(ctx, `UPDATE mcp_route_items SET failure=? WHERE route_id=? AND item_key=? AND failure=''
 AND NOT EXISTS(SELECT 1 FROM mcp_commands WHERE route_id=? AND idempotency_key=? AND operation='oax_dispatch')`, code, id, key, id, key)
	return err
}

func (r *Repository) FinishMCPDelivery(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE mcp_routes SET state='dispatched',updated_at=? WHERE route_id=? AND state='delivering'
 AND NOT EXISTS (SELECT 1 FROM mcp_route_items i WHERE i.route_id=mcp_routes.route_id AND i.failure=''
 AND NOT EXISTS(SELECT 1 FROM mcp_commands c WHERE c.route_id=i.route_id AND c.idempotency_key=i.item_key AND c.operation='oax_dispatch'))`, formatTime(r.now()), id)
	return err
}
