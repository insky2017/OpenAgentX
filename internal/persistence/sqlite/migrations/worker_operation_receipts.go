package migrations

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"strings"
)

//go:embed 008_worker_operation_receipts.sql
var workerReceiptSchema string

// This is part of the same offline v8 upgrade. Never infer a previous
// generation's admission state from the last task's historical outcome.
const backendAdmissionColumn = "runtime_admission TEXT NOT NULL DEFAULT '' CHECK(runtime_admission IN ('','busy','unresolved'))"

const backendAdmissionDDL = "ALTER TABLE runtime_backend_registrations ADD COLUMN " + backendAdmissionColumn

func applyWorkerReceipts(ctx context.Context, tx *sql.Tx, options migrationOptions) error {
	if _, err := tx.ExecContext(ctx, workerReceiptSchema); err != nil {
		return fmt.Errorf("create Worker operation receipts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, backendAdmissionDDL); err != nil {
		return fmt.Errorf("add runtime admission projection: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE schema_meta SET version=8,
		applied_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE singleton=1 AND version=7`)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("%w: expected schema v7 before Worker operation receipts", ErrUnsupportedSchemaVersion)
	}
	if options.beforeV8Commit != nil {
		return options.beforeV8Commit()
	}
	return nil
}

func migrateV7ToV8(ctx context.Context, db *sql.DB, options migrationOptions) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "SELECT version FROM schema_meta WHERE singleton=1").Scan(&version); err != nil {
		return err
	}
	if version != 7 {
		return ErrUnsupportedSchemaVersion
	}
	if err = validateV7Objects(ctx, tx); err != nil {
		return err
	}
	if err = applyWorkerReceipts(ctx, tx, options); err != nil {
		return err
	}
	if err = validateWorkerReceipts(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func validateWorkerReceipts(ctx context.Context, q schemaQueryer) error {
	var actual string
	err := q.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='worker_operation_receipts'").Scan(&actual)
	// Preserve literal case in the state CHECK and the exact key and FK rules.
	if err != nil || actual != strings.TrimSuffix(strings.TrimSpace(workerReceiptSchema), ";") {
		return fmt.Errorf("%w: missing or invalid worker_operation_receipts", ErrIncompleteSchema)
	}
	err = q.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='runtime_backend_registrations'").Scan(&actual)
	if err != nil || !strings.Contains(actual, backendAdmissionColumn) {
		return fmt.Errorf("%w: missing or invalid runtime_admission", ErrIncompleteSchema)
	}
	return nil
}
