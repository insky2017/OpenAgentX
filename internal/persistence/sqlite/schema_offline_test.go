package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"openagentx/internal/persistence/sqlite/migrations"
)

func TestSchemaUpgradeIsOfflineAndExplicit(t *testing.T) {
	ctx := context.Background()
	r, path := openTestRepository(t, nil)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec("DROP TABLE worker_operation_receipts; ALTER TABLE runtime_backend_registrations DROP COLUMN runtime_admission; UPDATE schema_meta SET version=7"); err != nil {
		t.Fatal(err)
	}
	if err := MigrateOffline(ctx, path); err == nil {
		t.Fatal("upgraded occupied database")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if repo, err := Open(ctx, path, Options{}); repo != nil || !errors.Is(err, migrations.ErrUnsupportedSchemaVersion) {
		t.Fatalf("ordinary open migrated prior schema: %v", err)
	}
	if err := MigrateOffline(ctx, path); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if v, e := upgraded.SchemaVersion(ctx); e != nil || v != migrations.CurrentVersion {
		t.Fatalf("schema after migration %d: %v", v, e)
	}
}
