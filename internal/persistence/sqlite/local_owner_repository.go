package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"

	"openagentx/internal/domain"
)

// InitialLocalOwner identifies the self-attributed owner creation event from
// Initialize. It never selects an arbitrary current owner or creates identity.
// Repeating this query also rechecks the live human/user status on every request.
func (r *Repository) InitialLocalOwner(ctx context.Context) (*domain.WebUserRecord, error) {
	return initialLocalOwner(ctx, r.readDB())
}

// Recovery must repeat the exact bootstrap proof under its write transaction.
func initialLocalOwner(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (*domain.WebUserRecord, error) {
	rows, err := q.QueryContext(ctx, `SELECT u.web_user_id, e.payload_json, p.status, p.kind
		FROM web_users u JOIN principals p ON p.principal_id=u.principal_id
		JOIN event_journal e ON e.aggregate_id=u.web_user_id AND e.aggregate_type='web_user'
		AND e.event_type='web_user.created' AND e.actor_principal_id=u.principal_id`)
	if err != nil {
		return nil, err
	}
	var ids []string
	validPrincipal := true
	for rows.Next() {
		var id, payload, principalStatus, principalKind string
		if err = rows.Scan(&id, &payload, &principalStatus, &principalKind); err != nil {
			rows.Close()
			return nil, err
		}
		var event struct {
			Roles []domain.WebRole `json:"roles"`
		}
		if json.Unmarshal([]byte(payload), &event) != nil {
			rows.Close()
			return nil, domain.ErrUnauthorized
		}
		for _, role := range event.Roles {
			if role == domain.WebRoleOwner {
				ids = append(ids, id)
				validPrincipal = validPrincipal && principalStatus == "active" && principalKind == "human"
				break
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(ids) != 1 || !validPrincipal {
		return nil, domain.ErrUnauthorized
	}
	user, err := scanWebUser(q.QueryRowContext(ctx, `SELECT web_user_id, principal_id, username,
		password_hash, roles_json, status, password_changed_at, created_at, updated_at
		FROM web_users WHERE web_user_id=?`, ids[0]))
	if err != nil {
		return nil, err
	}
	if user.Validate() != nil || user.Status != domain.IdentityActive || !user.HasRole(domain.WebRoleOwner) {
		return nil, domain.ErrUnauthorized
	}
	return user, nil
}
