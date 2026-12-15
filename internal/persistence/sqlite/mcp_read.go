package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"openagentx/internal/domain"
)

// mcpSelectTasks uses immutable creation order so active tasks cannot skip a
// page when a Worker publishes progress. All filters precede LIMIT.
func mcpSelectTasks(ctx context.Context, tx *sql.Tx, org string, q MCPTaskQuery) ([]MCPTaskSnapshot, error) {
	target, source, status, before, id, limit := q.Target, q.Source, q.Status, q.Before, q.BeforeID, q.Limit
	where := []string{"organization_id=?"}
	args := []any{org}
	if len(q.IDs) > 0 {
		where = append(where, "task_id IN ("+mcpPlaceholders(len(q.IDs))+")")
		for _, key := range q.IDs {
			args = append(args, key)
		}
	}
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
	rows, err := tx.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks WHERE "+strings.Join(where, " AND ")+" ORDER BY created_at DESC, task_id DESC LIMIT ?", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := make([]MCPTaskSnapshot, 0, limit)
	for rows.Next() {
		t, e := scanTask(rows)
		if e != nil {
			return nil, e
		}
		tasks = append(tasks, MCPTaskSnapshot{Task: *t})
	}
	return tasks, rows.Err()
}

// Continuations are independently bounded so a large number of ordinary
// children cannot push a real continuation out of the response.
type MCPContinuation struct {
	TaskID    string            `json:"task_id"`
	Target    string            `json:"target"`
	Status    domain.TaskStatus `json:"status"`
	Version   int64             `json:"version"`
	Source    string            `json:"source"`
	CreatedAt string            `json:"created_at"`
}

func (r *Repository) MCPTaskLinks(ctx context.Context, grant domain.MCPGrant, t MCPTaskSnapshot) ([]string, []MCPContinuation, error) {
	tx, err := r.beginRead(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if err := checkMCPGrant(ctx, tx, grant, true, r.now()); err != nil {
		return nil, nil, err
	}
	if t.OrganizationID != grant.OrganizationID {
		return nil, nil, domain.ErrTaskNotFound
	}
	rows, err := tx.QueryContext(ctx, `SELECT task_id FROM tasks
 WHERE organization_id=? AND parent_task_id=? ORDER BY created_at,task_id LIMIT 101`, grant.OrganizationID, t.ID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var children []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, nil, err
		}
		children = append(children, id)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	links := make([]MCPContinuation, 0)
	if len(children) > 0 && t.IsTerminal() {
		rows, err = tx.QueryContext(ctx, `SELECT t.task_id,t.target_agent_id,t.status,t.version,
 COALESCE(m.client_id,'local'),t.created_at FROM tasks t`+mcpOriginJoins+`
 WHERE t.organization_id=? AND t.parent_task_id=? AND `+mcpContinuation+`
 ORDER BY t.created_at,t.task_id LIMIT 101`, grant.OrganizationID, t.ID)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var c MCPContinuation
			if err := rows.Scan(&c.TaskID, &c.Target, &c.Status, &c.Version, &c.Source, &c.CreatedAt); err != nil {
				return nil, nil, err
			}
			links = append(links, c)
		}
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	return children, links, tx.Commit()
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
