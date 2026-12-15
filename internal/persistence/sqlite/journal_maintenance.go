package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"openagentx/internal/persistence/sqlite/migrations"
)

// OpenJournalMaintenance requires the same OS identity as the local installation
// owner. It never creates/migrates the database. EXCLUSIVE locking mode is set
// before the first database read, then held until Close (including VACUUM).
// Unlike BEGIN IMMEDIATE in WAL, this acquires SQLite's database exclusive lock:
// old daemons that know nothing about lifecycle locks also block maintenance.
func OpenJournalMaintenance(ctx context.Context, path string, options Options) (*Repository, error) {
	return openExclusive(ctx, path, options, false)
}

// MigrateOffline is used on a verified private copy by the deployment tool.
// Both SQLite and the lifecycle lock must demonstrate exclusive access.
func MigrateOffline(ctx context.Context, path string) error {
	r, err := openExclusive(ctx, path, Options{}, true)
	if err != nil {
		return err
	}
	return r.Close()
}

func openExclusive(ctx context.Context, path string, options Options, migrate bool) (*Repository, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return nil, err
	}
	stat, ok := infoSysStat(info)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0022 != 0 {
		return nil, fmt.Errorf("journal maintenance requires an existing, singly linked regular database owned by the effective user and not writable by others")
	}
	parent, err := os.Stat(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	parentStat, ok := infoSysStat(parent)
	if !ok || int(parentStat.Uid) != os.Geteuid() || parent.Mode().Perm()&0022 != 0 {
		return nil, fmt.Errorf("journal maintenance requires an owner-controlled database directory")
	}
	lock, err := lockDatabaseLifecycle(abs, true)
	if err != nil {
		return nil, err
	}
	defer func() {
		if lock != nil {
			_ = lock.Close()
		}
	}()
	query := url.Values{"mode": {"rw"}, "_foreign_keys": {"ON"}, "_busy_timeout": {"0"}, "_locking_mode": {"EXCLUSIVE"}, "_txlock": {"exclusive"}}
	db, err := sql.Open(openAgentXSQLiteDriver, (&url.URL{Scheme: "file", Path: abs, RawQuery: query.Encode()}).String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	good := false
	defer func() {
		if !good {
			_ = db.Close()
		}
	}()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("数据库正在使用或无法证明离线，拒绝维护 (exclusive SQLite lock denied): %w", err)
	}
	// Force a schema read while the exclusive transaction is held, then keep the
	// exclusive-mode connection open. The lock is not released on COMMIT.
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&count); err != nil {
		tx.Rollback()
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	current, err := os.Lstat(abs)
	if err != nil || !os.SameFile(info, current) {
		return nil, fmt.Errorf("database identity changed while acquiring maintenance lock")
	}
	if migrate {
		version, checkErr := migrations.Version(ctx, db)
		if checkErr != nil {
			return nil, checkErr
		}
		if version != 7 && version != migrations.CurrentVersion {
			return nil, migrations.ErrUnsupportedSchemaVersion
		}
		if err = migrations.Apply(ctx, db); err != nil {
			return nil, err
		}
	}
	if err = migrations.ValidateCurrent(ctx, db); err != nil {
		return nil, err
	}
	repo := newRepository(db, options)
	if !migrate {
		if _, err = repo.InitialLocalOwner(ctx); err != nil {
			return nil, fmt.Errorf("journal maintenance requires the active initial local owner: %w", err)
		}
		repo.journalMaintenance = true
	}
	repo.lifecycleLock = lock
	lock = nil
	good = true
	return repo, nil
}
func infoSysStat(info os.FileInfo) (*syscall.Stat_t, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return stat, ok
}
