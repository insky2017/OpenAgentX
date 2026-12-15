package migrations

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestWorkerReceiptMigrationIsAtomicAndPreservesV7Journal(t *testing.T) {
	ctx := context.Background()
	db := openIntentMigrationDB(t)
	if _, err := db.Exec(targetSchema + externalSessionSchema + externalRolesSchema + managedCollaborationSchema + agentRemovalSchema + agentSessionSchema + `
		INSERT INTO installation_metadata VALUES(1,'preserved','2026-01-01T00:00:00Z');
		INSERT INTO principals VALUES('p','agent','Agent','active','t','t');
		INSERT INTO organizations VALUES('org','Org','active','t','t');
		INSERT INTO agents VALUES('a','p','org','Agent','active',1,'t','t');
		INSERT INTO worker_instances VALUES('w','a',1,'unix','p','[]','offline',NULL,NULL,'t','t',1,'t','t');
		INSERT INTO event_journal VALUES(42,'old','org','worker_instance','w','worker.registered','p','{"legacy":true}','t');`); err != nil {
		t.Fatal(err)
	}
	verify := func(want int) {
		t.Helper()
		if version, err := Version(ctx, db); err != nil || version != want {
			t.Fatalf("schema=%d want=%d err=%v", version, want, err)
		}
		var n int
		err := db.QueryRow(`SELECT count(*) FROM event_journal e JOIN worker_instances w ON e.aggregate_id=w.worker_instance_id
			JOIN installation_metadata i ON i.installation_id='preserved'
			WHERE e.sequence=42 AND e.event_id='old' AND e.payload_json='{"legacy":true}' AND w.generation=1`).Scan(&n)
		if err != nil || n != 1 {
			t.Fatalf("changed existing journal or identity: %v", err)
		}
	}
	verify(7)
	injected := errors.New("before v8 commit")
	if err := apply(ctx, db, migrationOptions{beforeV8Commit: func() error { return injected }}); !errors.Is(err, injected) {
		t.Fatal(err)
	}
	verify(7)
	if exists, err := tableExists(ctx, db, "worker_operation_receipts"); err != nil || exists {
		t.Fatal("DDL escaped rollback", err)
	}
	if err := Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	verify(8)
	if err := ValidateCurrent(ctx, db); err != nil {
		t.Fatal(err)
	}

	const insert = `INSERT INTO worker_operation_receipts(worker_instance_id,kind,ordinal,request_digest,state,recorded_at) VALUES('w','claim',?,?,?,'t')`
	digest := strings.Repeat("a", 64)
	for _, invalid := range [][]any{{0, digest, "committed"}, {1, "short", "committed"}, {1, digest, "unknown"}} {
		if _, err := db.Exec(insert, invalid...); err == nil {
			t.Fatal("invalid receipt accepted")
		}
	}
	if _, err := db.Exec(insert, 1, digest, "not_committed"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(insert, 2, digest, "committed"); err == nil {
		t.Fatal("second receipt for the same operation accepted")
	}
	if _, err := db.Exec("DELETE FROM worker_instances WHERE worker_instance_id='w'"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM worker_operation_receipts").Scan(&n); err != nil || n != 0 {
		t.Fatal("orphaned receipt", err)
	}
	if _, err := db.Exec("DROP TABLE worker_operation_receipts;" + strings.Replace(workerReceiptSchema, "not_committed", "NOT_COMMITTED", 1)); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, db); !errors.Is(err, ErrIncompleteSchema) {
		t.Fatal("wrong state constraint accepted", err)
	}
}
