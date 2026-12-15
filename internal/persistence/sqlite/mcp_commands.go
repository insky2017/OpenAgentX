package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"openagentx/internal/controlplane/commandtx"
	"openagentx/internal/domain"
)

// The grant is stable across access token rotations. An empty route_id is the
// public key space. A route's internal delivery keys cannot reserve a public key.
func (r *Repository) InitMCPCommands(ctx context.Context) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
	CREATE TABLE IF NOT EXISTS mcp_commands (
	 grant_id TEXT NOT NULL, client_id TEXT NOT NULL, principal_id TEXT NOT NULL,
	 organization_id TEXT NOT NULL, operation TEXT NOT NULL, route_id TEXT NOT NULL,
	 idempotency_key TEXT NOT NULL, request_digest TEXT NOT NULL, result_json TEXT NOT NULL,
	 task_id TEXT NOT NULL, parent_task_id TEXT NOT NULL, is_creation INTEGER NOT NULL CHECK(is_creation IN (0,1)),
	 created_at TEXT NOT NULL,
	 PRIMARY KEY(grant_id,operation,route_id,idempotency_key)
	);
	CREATE INDEX IF NOT EXISTS mcp_task_children ON tasks(organization_id,parent_task_id,created_at,task_id)
	 WHERE parent_task_id IS NOT NULL;
	CREATE UNIQUE INDEX IF NOT EXISTS mcp_task_origin ON mcp_commands(task_id) WHERE is_creation=1;
	CREATE INDEX IF NOT EXISTS mcp_task_source ON mcp_commands(organization_id,client_id,task_id) WHERE is_creation=1;
	CREATE INDEX IF NOT EXISTS mcp_route_tasks ON mcp_commands(route_id,task_id) WHERE route_id<>'';`)
	if err != nil {
		return err
	}
	if err = initMCPRoutes(ctx, tx); err != nil {
		return err
	}
	return commit(tx)
}

// ExecuteMCPCommand checks the authority, immutable receipt and current target
// under the same BEGIN IMMEDIATE lock as Task, Message, Mailbox and Journal.
// No request content, credential, or access digest belongs in the receipt.
func (r *Repository) ExecuteMCPCommand(ctx context.Context, g domain.MCPGrant, w domain.MCPWrite, apply func(commandtx.MCPState) (*commandtx.Receipt, error)) (*commandtx.Receipt, bool, error) {
	c, err := r.beginTaskCommand(ctx)
	if err != nil {
		return nil, false, err
	}
	defer c.tx.Rollback()
	if w.RouteID != "" {
		if w.Operation != "oax_dispatch" {
			return nil, false, domain.ErrUnauthorized
		}
		err = validateMCPAuthorizationTx(ctx, c.tx, g)
	} else {
		err = validateMCPGrantTx(ctx, c.tx, g)
	}
	if err != nil {
		return nil, false, err
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return nil, false, err
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	var prior, body, id string
	err = c.tx.QueryRowContext(ctx, `SELECT request_digest,result_json,task_id FROM mcp_commands
	WHERE grant_id=? AND operation=? AND route_id=? AND idempotency_key=?
	AND client_id=? AND principal_id=? AND organization_id=?`, g.ID, w.Operation, w.RouteID, w.IdempotencyKey, g.ClientID, g.PrincipalID, g.OrganizationID).Scan(&prior, &body, &id)
	if err == nil {
		if prior != digest {
			return nil, false, domain.ErrIdempotencyConflict
		}
		var receipt commandtx.Receipt
		if err = json.Unmarshal([]byte(body), &receipt); err != nil {
			return nil, false, err
		}
		if receipt.TaskID != id || receipt.Target == "" || receipt.Version < 1 || !receipt.Status.Valid() {
			return nil, false, domain.ErrInvalidState
		}
		return &receipt, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if w.Operation == "oax_dispatch" {
		if err = mcpCheckDispatchKey(ctx, c.tx, g, w); err != nil {
			return nil, false, err
		}
	}
	result, err := apply(c)
	if err != nil {
		return nil, false, err
	}
	if err = c.recordMCPCommand(ctx, g, w, digest, result); err != nil {
		return nil, false, err
	}
	if err = c.commit(); err != nil {
		return nil, false, err
	}
	return result, false, nil
}

func (c *taskCommandTx) recordMCPCommand(ctx context.Context, g domain.MCPGrant, w domain.MCPWrite, digest string, result *commandtx.Receipt) error {
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	created := w.Operation == "oax_dispatch" || result.ParentTaskID != ""
	now := c.repo.now().UTC()
	_, err = c.tx.ExecContext(ctx, `INSERT INTO mcp_commands(grant_id,client_id,principal_id,organization_id,operation,
	route_id,idempotency_key,request_digest,result_json,task_id,parent_task_id,is_creation,created_at)
	VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`, g.ID, g.ClientID, g.PrincipalID, g.OrganizationID, w.Operation, w.RouteID, w.IdempotencyKey, digest, string(body), result.TaskID, result.ParentTaskID, created, formatTime(now))
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"client_id": g.ClientID, "grant_id": g.ID, "operation": w.Operation, "route_id": w.RouteID, "task_version": result.Version})
	if err != nil {
		return err
	}
	event := &domain.JournalEvent{ID: "event-" + uuid.NewString(), OrganizationID: g.OrganizationID, ActorPrincipalID: g.PrincipalID, AggregateType: "task", AggregateID: result.TaskID, EventType: "task.mcp_command", Payload: payload, CreatedAt: now}
	if err = event.Validate(); err != nil {
		return err
	}
	if err = insertJournal(ctx, c.tx, event); err != nil {
		return err
	}
	c.changed = true
	return nil
}
