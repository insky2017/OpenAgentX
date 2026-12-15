package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"openagentx/internal/domain"
)

// OwnerRecovery is a local capability, never exposed on a daemon repository.
// Only the effective OS owner of an existing, private installation can open it.
type OwnerRecovery struct {
	repo *Repository
	path string
	info os.FileInfo
}

var errRecoveryPath = errors.New("恢复密码要求使用本人拥有的现有数据库和安全目录，禁止链接或其他用户可写的路径")

func recoveryFile(path string) (os.FileInfo, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || real != path || os.Getuid() != os.Geteuid() {
		return nil, errRecoveryPath
	}
	check := func(name string, directory bool) (os.FileInfo, error) {
		info, err := os.Lstat(name)
		if err != nil {
			return nil, errRecoveryPath
		}
		st, ok := infoSysStat(info)
		if !ok || int(st.Uid) != os.Geteuid() || info.Mode().Perm()&0022 != 0 {
			return nil, errRecoveryPath
		}
		if directory && !info.IsDir() || !directory && (!info.Mode().IsRegular() || st.Nlink != 1) {
			return nil, errRecoveryPath
		}
		return info, nil
	}
	if _, err := check(filepath.Dir(path), true); err != nil {
		return nil, err
	}
	return check(path, false)
}

func OpenOwnerRecovery(ctx context.Context, path string, options Options) (*OwnerRecovery, error) {
	info, err := recoveryFile(path)
	if err != nil {
		return nil, err
	}
	r, err := OpenUserAdministration(ctx, path, options)
	if err != nil {
		return nil, err
	}
	return &OwnerRecovery{repo: r, path: path, info: info}, nil
}

func (c *OwnerRecovery) Close() error { return c.repo.Close() }

func (c *OwnerRecovery) Owner(ctx context.Context) (*domain.WebUserRecord, error) {
	return c.repo.InitialLocalOwner(ctx)
}

// Reset binds the interactive confirmation to one unchanged owner. All
// issued credentials of that user are revoked in the password transaction.
func (c *OwnerRecovery) Reset(ctx context.Context, expected *domain.WebUserRecord, digest string) error {
	if expected == nil || !validAdministrationDigest(digest) || expected.PasswordDigest == digest {
		return domain.ErrInvalidInput("invalid password reset")
	}
	info, err := recoveryFile(c.path)
	if err != nil || !os.SameFile(c.info, info) {
		return errRecoveryPath
	}
	r := c.repo
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	owner, err := initialLocalOwner(ctx, tx)
	if err != nil || owner.ID != expected.ID || owner.PrincipalID != expected.PrincipalID ||
		owner.Username != expected.Username || owner.PasswordDigest != expected.PasswordDigest || !owner.PasswordSetAt.Equal(expected.PasswordSetAt) {
		return domain.ErrConflict("管理员身份或密码已变，请重新确认")
	}
	now := r.now().UTC()
	if !now.After(owner.PasswordSetAt) {
		return domain.ErrConflict("本机时间未晚于上次密码更新")
	}
	at := formatTime(now)
	if _, err = tx.ExecContext(ctx, `UPDATE web_users SET password_hash=?,password_changed_at=?,updated_at=? WHERE web_user_id=?`, digest, at, at, owner.ID); err != nil {
		return err
	}
	if err = r.inject(FaultAfterStateWrite); err != nil {
		return err
	}
	var oauth bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='mcp_oauth_grants')`).Scan(&oauth); err != nil {
		return err
	}
	counts := map[string]int64{}
	revoke := func(kind, query string, stamp any) error {
		result, e := tx.ExecContext(ctx, query, stamp, owner.ID)
		if e != nil {
			return e
		}
		counts[kind], e = result.RowsAffected()
		return e
	}
	if err = revoke("web_sessions", `UPDATE web_sessions SET revoked_at=? WHERE web_user_id=? AND revoked_at IS NULL`, at); err != nil {
		return err
	}
	if err = revoke("cli_tokens", `UPDATE cli_tokens SET revoked_at=? WHERE web_user_id=? AND revoked_at IS NULL`, at); err != nil {
		return err
	}
	if oauth {
		if err = revoke("oauth_grants", `UPDATE mcp_oauth_grants SET revoked_at=?,code_digest=NULL,access_digest=NULL,refresh_digest=NULL
			WHERE web_user_id=? AND revoked_at IS NULL`, now.Unix()); err != nil {
			return err
		}
	}
	if err = appendUserAdministrationEvent(ctx, tx, owner.PrincipalID, "web_user", owner.ID, "web_user.password_reset",
		map[string]any{"via": "local_terminal", "revoked": counts}, now); err != nil {
		return err
	}
	if err = r.inject(FaultBeforeCommit); err != nil {
		return err
	}
	return commit(tx)
}
