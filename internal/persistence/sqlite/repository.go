package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite/migrations"
)

const sqliteTimeLayout = time.RFC3339Nano

type FaultPoint string

const (
	FaultAfterStateWrite FaultPoint = "after_state_write"
	FaultAfterDelivery   FaultPoint = "after_delivery_write"
	FaultBeforeCommit    FaultPoint = "before_commit"
)

type Options struct {
	Now           func() time.Time
	FaultInjector func(FaultPoint) error
	MaxOpenConns  int // Reader pool size. SQLite permits one WAL writer at a time.
}

type Repository struct {
	db                 *sql.DB
	readers            *sql.DB
	lifecycleLock      *os.File
	journalMaintenance bool
	now                func() time.Time
	faultInjector      func(FaultPoint) error
}

func Open(ctx context.Context, databasePath string, options Options) (*Repository, error) {
	if strings.TrimSpace(databasePath) == "" {
		return nil, fmt.Errorf("database path cannot be empty")
	}
	absPath, err := filepath.Abs(databasePath)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}

	lifecycleLock, err := lockDatabaseLifecycle(absPath, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		if lifecycleLock != nil {
			_ = lifecycleLock.Close()
		}
	}()

	// Serialize local writers in database/sql, where waiting respects context
	// cancellation. BEGIN IMMEDIATE still protects CAS against other processes.
	db, err := openPool(ctx, absPath, false, 1)
	if err != nil {
		return nil, err
	}
	if err := migrations.InitializeOrValidate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	maxReaders := options.MaxOpenConns
	if maxReaders <= 0 {
		maxReaders = 8
	}
	readers, err := openPool(ctx, absPath, true, maxReaders)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	repository := newRepository(db, options)
	repository.readers = readers
	repository.lifecycleLock = lifecycleLock
	lifecycleLock = nil
	return repository, nil
}

func openPool(ctx context.Context, path string, readOnly bool, size int) (*sql.DB, error) {
	query := url.Values{"_busy_timeout": {"5000"}, "_foreign_keys": {"ON"}}
	if readOnly {
		// go-sqlite3 ignores sql.TxOptions.ReadOnly. Enforce the mode for
		// every connection and never request a journal mode change here.
		query.Set("mode", "ro")
		query.Set("_query_only", "ON")
		query.Set("_txlock", "deferred")
	} else {
		query.Set("_journal_mode", "WAL")
		query.Set("_txlock", "immediate")
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String()
	db, err := sql.Open(openAgentXSQLiteDriver, dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(size)
	db.SetMaxIdleConns(size)
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("read sqlite journal mode: %w", err)
	}
	if mode != "wal" {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite requires WAL journal mode")
	}
	return db, nil
}

// Maintenance, isolated in-memory handles and fault-injection fixtures keep
// their original single database and locking semantics.
func (r *Repository) readDB() *sql.DB {
	if r.readers != nil {
		return r.readers
	}
	return r.db
}

func (r *Repository) PoolStats() (writer, reader sql.DBStats) {
	writer = r.db.Stats()
	if r.readers != nil {
		reader = r.readers.Stats()
	}
	return writer, reader
}

func newRepository(db *sql.DB, options Options) *Repository {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &Repository{db: db, now: now, faultInjector: options.FaultInjector}
}

func (r *Repository) Close() error {
	if r == nil || r.db == nil {
		return nil
	}
	var err error
	if r.readers != nil {
		err = r.readers.Close()
	}
	err = errors.Join(err, r.db.Close())
	if r.lifecycleLock != nil {
		err = errors.Join(err, r.lifecycleLock.Close())
		r.lifecycleLock = nil
	}
	return err
}

func (r *Repository) SchemaVersion(ctx context.Context) (int, error) {
	return migrations.Version(ctx, r.readDB())
}

func (r *Repository) inject(point FaultPoint) error {
	if r.faultInjector == nil {
		return nil
	}
	if err := r.faultInjector(point); err != nil {
		return fmt.Errorf("fault injected at %s: %w", point, err)
	}
	return nil
}

func (r *Repository) beginRead(ctx context.Context) (*sql.Tx, error) {
	return beginMeasured(ctx, r.readDB(), true)
}

func (r *Repository) begin(ctx context.Context) (*sql.Tx, error) {
	tx, err := beginMeasured(ctx, r.db, false)
	if err != nil {
		return nil, fmt.Errorf("begin sqlite transaction: %w", err)
	}
	return tx, nil
}

func commit(tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit sqlite transaction: %w", err)
	}
	return nil
}

func formatTime(value time.Time) string {
	return value.UTC().Format(sqliteTimeLayout)
}

func parseTime(value string) (time.Time, error) {
	parsed, err := time.Parse(sqliteTimeLayout, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse sqlite timestamp %q: %w", value, err)
	}
	return parsed, nil
}

func normalizeTime(value time.Time, fallback time.Time) time.Time {
	if value.IsZero() {
		return fallback.UTC()
	}
	return value.UTC()
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func isUniqueConstraint(err error, name string) bool {
	if err == nil {
		return false
	}
	message := err.Error()
	return strings.Contains(message, "UNIQUE constraint failed") || (name != "" && strings.Contains(message, name))
}

func validateJournalForAggregate(event *domain.JournalEvent, aggregateType string, aggregateID string, now time.Time) error {
	if event == nil {
		return domain.ErrInvalidInput("journal event is required")
	}
	event.Sequence = 0
	if event.AggregateType == "" {
		event.AggregateType = aggregateType
	}
	if event.AggregateID == "" {
		event.AggregateID = aggregateID
	}
	if event.AggregateType != aggregateType || event.AggregateID != aggregateID {
		return domain.ErrInvalidInput("journal aggregate does not match transaction target")
	}
	event.CreatedAt = normalizeTime(event.CreatedAt, now)
	return event.Validate()
}
