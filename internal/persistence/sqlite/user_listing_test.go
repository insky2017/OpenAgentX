package sqlite

import (
	"context"
	"testing"
)

func TestLocalUserListDoesNotReadCredentialColumns(t *testing.T) {
	r, _ := userAdministrationFixture(t)
	var path string
	if err := r.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenMaintenance(context.Background(), path, true, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err = ro.db.Exec(`UPDATE web_users SET status='disabled'`); err == nil {
		t.Fatal("read-only opener allowed writes")
	}
	// A security regression to SELECT * or ListWebUsers must fail this fixture.
	if _, err := r.db.Exec(`ALTER TABLE web_users DROP COLUMN password_hash`); err != nil {
		t.Fatal(err)
	}
	users, err := listUserSummaries(context.Background(), r)
	if err != nil || len(users) != 1 || users[0].Username != "owner" {
		t.Fatalf("safe projection failed: %v", err)
	}
	if _, err = r.db.Exec(`UPDATE schema_meta SET version=6`); err != nil {
		t.Fatal(err)
	}
	if _, err = ListLocalUsers(context.Background(), path); err == nil {
		t.Fatal("incompatible schema accepted")
	}
	version, err := r.SchemaVersion(context.Background())
	if err != nil || version != 6 {
		t.Fatal("listing migrated schema")
	}
}
