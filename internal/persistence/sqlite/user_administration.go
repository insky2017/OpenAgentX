package sqlite

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite/migrations"
)

// OpenUserAdministration never initializes or migrates a database. Account
// administration must not implicitly change the running daemon's schema.
func OpenUserAdministration(ctx context.Context, path string, options Options) (*Repository, error) {
	r, err := OpenMaintenance(ctx, path, false, options)
	if err != nil {
		return nil, err
	}
	if err = migrations.ValidateCurrent(ctx, r.db); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

type userAdministrationQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readAdministrationUser(ctx context.Context, q userAdministrationQuery, username string) (*domain.WebUserRecord, error) {
	return scanWebUser(q.QueryRowContext(ctx, `SELECT web_user_id, principal_id, username,
		password_hash, roles_json, status, password_changed_at, created_at, updated_at
		FROM web_users WHERE username=?`, username))
}

// UserAdministrationOwner is a preflight only. The CLI must verify its password
// and supply this snapshot to the mutation, which checks it again under the lock.
func (r *Repository) UserAdministrationOwner(ctx context.Context, username string) (*domain.WebUserRecord, error) {
	return readHumanOwner(ctx, r.db, username)
}

func readHumanOwner(ctx context.Context, q userAdministrationQuery, username string) (*domain.WebUserRecord, error) {
	owner, err := readAdministrationUser(ctx, q, username)
	if err != nil || owner.Validate() != nil || owner.Status != domain.IdentityActive || !owner.HasRole(domain.WebRoleOwner) || !validAdministrationDigest(owner.PasswordDigest) {
		return nil, domain.ErrUnauthorized
	}
	var kind domain.PrincipalKind
	var status domain.IdentityStatus
	err = q.QueryRowContext(ctx, `SELECT kind,status FROM principals WHERE principal_id=?`, owner.PrincipalID).Scan(&kind, &status)
	if err != nil || kind != domain.PrincipalHuman || status != domain.IdentityActive {
		return nil, domain.ErrUnauthorized
	}
	return owner, nil
}

func verifyAdministrationOwner(ctx context.Context, tx *sql.Tx, authenticated *domain.WebUserRecord) error {
	if authenticated == nil {
		return domain.ErrUnauthorized
	}
	owner, err := readHumanOwner(ctx, tx, authenticated.Username)
	if err != nil {
		return err
	}
	if owner.ID != authenticated.ID || owner.PrincipalID != authenticated.PrincipalID ||
		owner.PasswordDigest != authenticated.PasswordDigest || !owner.PasswordSetAt.Equal(authenticated.PasswordSetAt) {
		return domain.ErrUnauthorized
	}
	return nil
}

func validAdministrationDigest(digest string) bool {
	parts := strings.Split(digest, "$")
	if len(parts) != 3 || parts[0] != "argon2id" {
		return false
	}
	salt, saltErr := base64.RawStdEncoding.DecodeString(parts[1])
	sum, sumErr := base64.RawStdEncoding.DecodeString(parts[2])
	return saltErr == nil && sumErr == nil && len(salt) == 16 && len(sum) == 32
}

func (r *Repository) CreateWebUser(ctx context.Context, authenticatedOwner *domain.WebUserRecord, username, displayName, digest string, role domain.WebRole) (*domain.WebUserRecord, error) {
	if (role != domain.WebRoleViewer && role != domain.WebRoleCaller) || username == "" || username != strings.TrimSpace(username) || !utf8.ValidString(username) || strings.IndexFunc(username, unicode.IsControl) >= 0 ||
		!utf8.ValidString(displayName) || strings.IndexFunc(displayName, unicode.IsControl) >= 0 || !validAdministrationDigest(digest) {
		return nil, domain.ErrInvalidInput("账号角色、用户名、显示名称或 Argon2id 哈希无效")
	}
	now := r.now().UTC()
	principal := domain.Principal{ID: "human-" + uuid.NewString(), Kind: domain.PrincipalHuman, DisplayName: displayName,
		Status: domain.IdentityActive, CreatedAt: now, UpdatedAt: now}
	user := domain.WebUserRecord{ID: "web-user-" + uuid.NewString(), PrincipalID: principal.ID, Username: username,
		PasswordDigest: digest, Roles: []domain.WebRole{role}, Status: domain.IdentityActive,
		PasswordSetAt: now, CreatedAt: now, UpdatedAt: now}
	if err := principal.Validate(); err != nil {
		return nil, err
	}
	if err := user.Validate(); err != nil {
		return nil, err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = verifyAdministrationOwner(ctx, tx, authenticatedOwner); err != nil {
		return nil, err
	}
	if _, err = readAdministrationUser(ctx, tx, username); err == nil {
		return nil, domain.ErrConflict("用户名已存在，不覆盖现有账号")
	} else if !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO principals(principal_id,kind,display_name,status,created_at,updated_at)
		VALUES(?, 'human', ?, 'active', ?, ?)`, principal.ID, principal.DisplayName, formatTime(now), formatTime(now)); err != nil {
		return nil, err
	}
	rolesJSON, _ := json.Marshal(user.Roles)
	if _, err = tx.ExecContext(ctx, `INSERT INTO web_users(web_user_id,principal_id,username,password_hash,roles_json,status,password_changed_at,created_at,updated_at)
		VALUES(?,?,?,?,?, 'active', ?,?,?)`, user.ID, user.PrincipalID, user.Username, user.PasswordDigest, string(rolesJSON),
		formatTime(now), formatTime(now), formatTime(now)); err != nil {
		return nil, err
	}
	if err = r.inject(FaultAfterStateWrite); err != nil {
		return nil, err
	}
	if err = appendUserAdministrationEvent(ctx, tx, authenticatedOwner.PrincipalID, "principal", principal.ID, "principal.created",
		map[string]any{"kind": domain.PrincipalHuman}, now); err != nil {
		return nil, err
	}
	if err = appendUserAdministrationEvent(ctx, tx, authenticatedOwner.PrincipalID, "web_user", user.ID, "web_user.created",
		map[string]any{"username": user.Username, "roles": user.Roles}, now); err != nil {
		return nil, err
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return nil, err
	}
	if err = commit(tx); err != nil {
		return nil, err
	}
	return &user, nil
}

// DisableWebUser accepts a human with only viewer or caller, including existing
// users. Owner protection and current state are checked before the idempotent no-op.
func (r *Repository) DisableWebUser(ctx context.Context, authenticatedOwner *domain.WebUserRecord, username string) (bool, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err = verifyAdministrationOwner(ctx, tx, authenticatedOwner); err != nil {
		return false, err
	}
	user, err := readAdministrationUser(ctx, tx, username)
	if err != nil {
		return false, err
	}
	if user.Validate() != nil || len(user.Roles) != 1 || (user.Roles[0] != domain.WebRoleViewer && user.Roles[0] != domain.WebRoleCaller) {
		return false, domain.ErrForbidden("仅能禁用单一 viewer/caller 角色的 human 账号；所有 owner 及其他角色均受保护")
	}
	var kind domain.PrincipalKind
	var status domain.IdentityStatus
	if err = tx.QueryRowContext(ctx, `SELECT kind,status FROM principals WHERE principal_id=?`, user.PrincipalID).Scan(&kind, &status); err != nil {
		return false, err
	}
	if kind != domain.PrincipalHuman || status != user.Status {
		return false, domain.ErrConflict("目标账号与 human 主体状态不一致")
	}
	if user.Status == domain.IdentityDisabled {
		return false, nil
	}
	now := r.now().UTC()
	if _, err = tx.ExecContext(ctx, `UPDATE web_users SET status='disabled',updated_at=? WHERE web_user_id=?`, formatTime(now), user.ID); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE principals SET status='disabled',updated_at=? WHERE principal_id=?`, formatTime(now), user.PrincipalID); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE web_sessions SET revoked_at=? WHERE web_user_id=? AND revoked_at IS NULL
		AND julianday(idle_expires_at)>julianday(?) AND julianday(absolute_expires_at)>julianday(?)`,
		formatTime(now), user.ID, formatTime(now), formatTime(now)); err != nil {
		return false, err
	}
	if err = r.inject(FaultAfterStateWrite); err != nil {
		return false, err
	}
	if err = appendUserAdministrationEvent(ctx, tx, authenticatedOwner.PrincipalID, "web_user", user.ID, "web_user.disabled",
		map[string]any{"username": user.Username}, now); err != nil {
		return false, err
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return false, err
	}
	if err = commit(tx); err != nil {
		return false, err
	}
	return true, nil
}

func appendUserAdministrationEvent(ctx context.Context, tx *sql.Tx, actor, aggregate, id, eventType string, payload any, now time.Time) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return insertJournal(ctx, tx, &domain.JournalEvent{ID: "event-" + uuid.NewString(), AggregateType: aggregate,
		AggregateID: id, EventType: eventType, ActorPrincipalID: actor, Payload: encoded, CreatedAt: now})
}
