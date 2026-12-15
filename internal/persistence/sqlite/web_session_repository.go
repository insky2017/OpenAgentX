package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"time"

	"openagentx/internal/domain"
)

func (r *Repository) CreateWebSession(ctx context.Context, record *domain.WebSessionRecord, passwordSetAt time.Time) error {
	if record == nil {
		return domain.ErrInvalidInput("Web Session is required")
	}
	if err := record.Validate(); err != nil {
		return err
	}
	result, err := r.db.ExecContext(ctx, `INSERT INTO web_sessions (
		web_session_id, web_user_id, session_digest, csrf_digest, created_at,
		last_activity_at, idle_expires_at, absolute_expires_at, revoked_at
	) SELECT ?, ?, ?, ?, ?, ?, ?, ?, NULL WHERE EXISTS (
 SELECT 1 FROM web_users u JOIN principals p ON p.principal_id=u.principal_id
 WHERE u.web_user_id=? AND u.status='active' AND p.status='active' AND p.kind='human'
 AND openagentx_rfc3339nano_key(u.password_changed_at)=openagentx_rfc3339nano_key(?)
 AND openagentx_rfc3339nano_key(u.password_changed_at)<=openagentx_rfc3339nano_key(?))`, record.ID, record.WebUserID, record.SessionDigest,
		record.CSRFDigest, formatTime(record.CreatedAt), formatTime(record.LastActivityAt),
		formatTime(record.IdleExpiresAt), formatTime(record.AbsoluteExpiresAt), record.WebUserID, formatTime(passwordSetAt), formatTime(record.CreatedAt))
	if err != nil {
		return fmt.Errorf("create Web Session: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return domain.ErrUnauthorized
	}
	return nil
}

func (r *Repository) GetWebSession(ctx context.Context, sessionDigest string) (*domain.WebSessionRecord, error) {
	return getWebSession(ctx, r.readDB(), sessionDigest)
}

type webSessionQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func getWebSession(ctx context.Context, q webSessionQuerier, sessionDigest string) (*domain.WebSessionRecord, error) {
	var record domain.WebSessionRecord
	var createdAt, lastActivityAt, idleExpiresAt, absoluteExpiresAt string
	var revokedAt sql.NullString
	err := q.QueryRowContext(ctx, `SELECT web_session_id, web_user_id, session_digest, csrf_digest,
		created_at, last_activity_at, idle_expires_at, absolute_expires_at, revoked_at
		FROM web_sessions s WHERE session_digest=? AND EXISTS (
 SELECT 1 FROM web_users u JOIN principals p ON p.principal_id=u.principal_id
 WHERE u.web_user_id=s.web_user_id AND u.status='active' AND p.status='active' AND p.kind='human'
 AND julianday(u.password_changed_at)<=julianday(s.created_at))`, sessionDigest).Scan(&record.ID, &record.WebUserID,
		&record.SessionDigest, &record.CSRFDigest, &createdAt, &lastActivityAt, &idleExpiresAt,
		&absoluteExpiresAt, &revokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get Web Session: %w", err)
	}
	if record.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	if record.LastActivityAt, err = parseTime(lastActivityAt); err != nil {
		return nil, err
	}
	if record.IdleExpiresAt, err = parseTime(idleExpiresAt); err != nil {
		return nil, err
	}
	if record.AbsoluteExpiresAt, err = parseTime(absoluteExpiresAt); err != nil {
		return nil, err
	}
	if revokedAt.Valid {
		parsed, err := parseTime(revokedAt.String)
		if err != nil {
			return nil, err
		}
		record.RevokedAt = &parsed
	}
	return &record, nil
}

func (r *Repository) RotateWebSessionCSRF(ctx context.Context, sessionDigest, csrfDigest string, updatedAt time.Time) error {
	if csrfDigest == "" {
		return domain.ErrInvalidInput("CSRF digest is required")
	}
	result, err := r.db.ExecContext(ctx, `UPDATE web_sessions SET csrf_digest=?
 WHERE session_digest=? AND revoked_at IS NULL AND julianday(absolute_expires_at)>julianday(?)
 AND julianday(idle_expires_at)>julianday(?) AND EXISTS (
 SELECT 1 FROM web_users u JOIN principals p ON p.principal_id=u.principal_id
 WHERE u.web_user_id=web_sessions.web_user_id AND u.status='active' AND p.status='active'
 AND julianday(u.password_changed_at)<=julianday(web_sessions.created_at))`, csrfDigest,
		sessionDigest, formatTime(updatedAt), formatTime(updatedAt))
	if err != nil {
		return fmt.Errorf("rotate Web Session CSRF: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil || affected != 1 {
		return domain.ErrNotFound
	}
	return nil
}

func (r *Repository) RevokeWebSession(ctx context.Context, sessionDigest string, revokedAt time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE web_sessions SET revoked_at=COALESCE(revoked_at, ?)
		WHERE session_digest=?`, formatTime(revokedAt), sessionDigest)
	if err != nil {
		return fmt.Errorf("revoke Web Session: %w", err)
	}
	return nil
}

// RenewWebSession serializes with logout and other renewals in the same SQLite
// write transaction. Authentication/observation never call this operation.
func (r *Repository) RenewWebSession(ctx context.Context, digest, csrf string, now time.Time, ttl, threshold time.Duration) (*domain.WebSessionRecord, bool, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if current := r.now().UTC(); current.After(now) {
		now = current
	}
	record, err := getWebSession(ctx, tx, digest)
	if err != nil {
		return nil, false, err
	}
	if record.RevokedAt != nil || record.CSRFDigest != csrf || !now.Before(record.IdleExpiresAt) || !now.Before(record.AbsoluteExpiresAt) {
		return nil, false, domain.ErrUnauthorized
	}
	expiry := record.IdleExpiresAt
	if record.AbsoluteExpiresAt.Before(expiry) {
		expiry = record.AbsoluteExpiresAt
	}
	changed := expiry.Sub(now) < threshold
	if changed {
		next := now.Add(ttl)
		if next.After(record.IdleExpiresAt) {
			record.IdleExpiresAt = next
		}
		if next.After(record.AbsoluteExpiresAt) {
			record.AbsoluteExpiresAt = next
		}
		if now.After(record.LastActivityAt) {
			record.LastActivityAt = now
		}
		if _, err = tx.ExecContext(ctx, `UPDATE web_sessions SET idle_expires_at=?,absolute_expires_at=?,last_activity_at=? WHERE session_digest=?`, formatTime(record.IdleExpiresAt), formatTime(record.AbsoluteExpiresAt), formatTime(record.LastActivityAt), digest); err != nil {
			return nil, false, err
		}
		if err = r.inject(FaultBeforeCommit); err != nil {
			return nil, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, false, err
	}
	return record, changed, nil
}

// RevokeWebSessions is the audited rollback operation exposed only to the local
// owner. A count precondition prevents an unnoticed intervening login.
func (r *Repository) RevokeWebSessions(ctx context.Context, owner string, input domain.RevokeWebSessionsInput) (*domain.RevokeWebSessionsResult, error) {
	if input.InstallationID == "" || (input.Apply && (input.ExpectedCount == nil || *input.ExpectedCount < 0)) {
		return nil, domain.ErrInvalidInput("installation and apply count required")
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = externalOwner(ctx, tx, owner); err != nil {
		return nil, err
	}
	var installation string
	if err = tx.QueryRowContext(ctx, `SELECT installation_id FROM installation_metadata WHERE singleton=1`).Scan(&installation); err != nil {
		return nil, err
	}
	if installation != input.InstallationID {
		return nil, domain.ErrForbidden("installation mismatch")
	}
	result := &domain.RevokeWebSessionsResult{InstallationID: installation}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM web_sessions WHERE revoked_at IS NULL`).Scan(&result.EligibleCount); err != nil {
		return nil, err
	}
	if !input.Apply {
		return result, nil
	}
	if result.EligibleCount != *input.ExpectedCount {
		return nil, domain.ErrConflict("Web session count changed; preview again")
	}
	now := r.now().UTC()
	if _, err = tx.ExecContext(ctx, `UPDATE web_sessions SET revoked_at=? WHERE revoked_at IS NULL`, formatTime(now)); err != nil {
		return nil, err
	}
	result.Applied, result.RevokedCount = true, result.EligibleCount
	payload, _ := json.Marshal(result)
	event := &domain.JournalEvent{ID: "event-" + uuid.NewString(), AggregateType: "web_sessions", AggregateID: installation, EventType: "web_sessions.revoked", ActorPrincipalID: owner, Payload: payload, CreatedAt: now}
	if err = event.Validate(); err != nil {
		return nil, err
	}
	if err = insertJournal(ctx, tx, event); err != nil {
		return nil, err
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
