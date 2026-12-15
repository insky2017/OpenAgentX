package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"openagentx/internal/domain"
)

type agentSummaryQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadAgentSummary(ctx context.Context, q agentSummaryQuery, id string) (string, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT payload_json FROM event_journal WHERE aggregate_type='agent' AND aggregate_id=? AND event_type IN ('agent.created','agent.updated') ORDER BY sequence DESC LIMIT 1`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var p struct {
		Summary string `json:"summary"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil || !domain.ValidAgentSummary(p.Summary) {
		return "", nil
	}
	return p.Summary, nil
}

// AuthorizeAgentOwner rejects an authenticated non-human before parsing a control
// command. The registration transaction repeats this check against current state.
func (r *Repository) AuthorizeAgentOwner(ctx context.Context, principalID, userID string) error {
	var count int
	err := r.readDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM web_users u JOIN principals p ON p.principal_id=u.principal_id WHERE u.web_user_id=? AND u.principal_id=? AND u.status='active' AND p.status='active' AND p.kind='human' AND EXISTS(SELECT 1 FROM json_each(u.roles_json) WHERE value='owner')`, userID, principalID).Scan(&count)
	if err != nil {
		return err
	}
	if count != 1 {
		return domain.ErrForbidden("active human owner identity required")
	}
	return nil
}
