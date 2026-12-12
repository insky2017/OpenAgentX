package sqlite

import (
	"context"
	"fmt"
	"strings"

	"openagentx/internal/domain"
)

// MCPTaskPage uses immutable creation order so active tasks cannot skip a
// page when a Worker publishes progress. All filters precede LIMIT.
func (r *Repository) MCPTaskPage(ctx context.Context, org, target, source, status, before, id string, limit int) ([]domain.Task, error) {
	if limit < 1 || limit > 101 {
		return nil, domain.ErrInvalidInput("invalid limit")
	}
	where := []string{"organization_id=?"}
	args := []any{org}
	if target != "" {
		where = append(where, "target_agent_id=?")
		args = append(args, target)
	}
	if status != "" {
		where = append(where, "status=?")
		args = append(args, status)
	}
	if source != "" {
		origin := "SELECT task_id FROM mcp_commands WHERE is_creation=1 AND organization_id=?"
		args = append(args, org)
		op := " IN "
		switch source {
		case "local":
			op = " NOT IN "
		case "mcp":
		default:
			origin += " AND client_id=?"
			args = append(args, source)
		}
		where = append(where, "task_id"+op+"("+origin+")")
	}
	if id != "" {
		where = append(where, "(created_at,task_id)<(?,?)")
		args = append(args, before, id)
	}
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks WHERE "+strings.Join(where, " AND ")+" ORDER BY created_at DESC, task_id DESC LIMIT ?", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := make([]domain.Task, 0, limit)
	for rows.Next() {
		t, e := scanTask(rows)
		if e != nil {
			return nil, e
		}
		tasks = append(tasks, *t)
	}
	return tasks, rows.Err()
}

// Keep grants and command keys private. A client ID is public OAuth metadata.
func (r *Repository) MCPTaskOrigin(ctx context.Context, org, id string) (string, string, error) {
	var source, route string
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(client_id),'local'),COALESCE(MAX(route_id),'')
 FROM mcp_commands WHERE is_creation=1 AND organization_id=? AND task_id=?`, org, id).Scan(&source, &route)
	return source, route, err
}

func (r *Repository) MCPChildTasks(ctx context.Context, org, id string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT task_id FROM tasks WHERE organization_id=? AND parent_task_id=? ORDER BY created_at,task_id LIMIT 101", org, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var child string
		if err := rows.Scan(&child); err != nil {
			return nil, err
		}
		ids = append(ids, child)
	}
	return ids, rows.Err()
}

// The read audit never stores access IDs, queries, tool arguments or answers.
func (r *Repository) InitMCPAudit(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS mcp_access_audit(
 sequence INTEGER PRIMARY KEY, grant_id TEXT NOT NULL, client_id TEXT NOT NULL, principal_id TEXT NOT NULL,
 organization_id TEXT NOT NULL,operation TEXT NOT NULL, task_id TEXT NOT NULL, outcome TEXT NOT NULL, created_at TEXT NOT NULL)`)
	return err
}
func (r *Repository) MCPAudit(ctx context.Context, g domain.MCPGrant, op, id, outcome string) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO mcp_access_audit(grant_id,client_id,principal_id,organization_id,operation,task_id,outcome,created_at)
 VALUES(?,?,?,?,?,?,?,?)`, g.ID, g.ClientID, g.PrincipalID, g.OrganizationID, op, id, outcome, formatTime(r.now()))
	if err != nil {
		return fmt.Errorf("audit MCP tool: %w", err)
	}
	return nil
}
