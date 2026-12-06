package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite/migrations"
)

// UserSummary is an explicit safe projection, never a WebUserRecord with secrets.
type UserSummary struct {
	Username    string                `json:"username"`
	DisplayName string                `json:"display_name"`
	Roles       []domain.WebRole      `json:"roles"`
	Status      domain.IdentityStatus `json:"status"`
	CreatedAt   time.Time             `json:"created_at"`
	UpdatedAt   time.Time             `json:"updated_at"`
}

// ListLocalUsers opens an existing database in SQLite read-only mode. It neither
// creates nor migrates the database, and does not select any credential column.
func ListLocalUsers(ctx context.Context, path string) ([]UserSummary, error) {
	r, err := OpenMaintenance(ctx, path, true, Options{})
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if err := migrations.ValidateCurrent(ctx, r.db); err != nil {
		return nil, err
	}
	return listUserSummaries(ctx, r)
}

func listUserSummaries(ctx context.Context, r *Repository) ([]UserSummary, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT u.username, p.display_name, u.roles_json,
		CASE WHEN u.status='active' AND p.status='active' THEN 'active' ELSE 'disabled' END,
		u.created_at,u.updated_at FROM web_users u JOIN principals p ON p.principal_id=u.principal_id
		ORDER BY u.username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []UserSummary{}
	for rows.Next() {
		var user UserSummary
		var roles, created, updated string
		if err := rows.Scan(&user.Username, &user.DisplayName, &roles, &user.Status, &created, &updated); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(roles), &user.Roles) != nil || len(user.Roles) == 0 {
			return nil, fmt.Errorf("invalid account roles")
		}
		for _, role := range user.Roles {
			if !role.Valid() {
				return nil, fmt.Errorf("invalid account role")
			}
		}
		user.CreatedAt, err = parseTime(created)
		if err != nil {
			return nil, fmt.Errorf("invalid account creation time")
		}
		user.UpdatedAt, err = parseTime(updated)
		if err != nil {
			return nil, fmt.Errorf("invalid account update time")
		}
		users = append(users, user)
	}
	return users, rows.Err()
}
