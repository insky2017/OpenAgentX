//go:build cgo

package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"openagentx/internal/diagnostics"
	"openagentx/internal/domain"
)

func TestWALWriterCancellationAndTransactionDiagnostics(t *testing.T) {
	r, path := openTestRepository(t, nil)
	f := seedRepository(t, r)
	const requestID = "01234567-89ab-4cde-8123-456789abcdef"
	const private = "private-example-content"
	ctx, cancel := context.WithTimeout(diagnostics.WithRequestID(context.Background(), requestID), 5*time.Second)
	defer cancel()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)

	// Hold a dirty writer through a local queue timeout. Both snapshots and
	// single reads must still see the last committed state.
	tx, err := r.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE agents SET display_name=?", private); err != nil {
		t.Fatal(err)
	}
	snapshot, err := r.ConsoleSnapshot(ctx, f.agentID)
	if err != nil || snapshot.Agent.DisplayName != "Quote Service" {
		t.Fatalf("snapshot while writing: %v", err)
	}
	if n, err := r.LatestJournalSequence(ctx); err != nil || n != snapshot.SnapshotSequence {
		t.Fatalf("journal while writing: %v", err)
	}
	queued, stop := context.WithTimeout(ctx, slowTransaction+10*time.Millisecond)
	defer stop()
	task, message, item, event := newTaskDelivery(f, private)
	if _, err = r.CreateTask(queued, task, message, item, event); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queue deadline: %v", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	writer, _ := r.PoolStats()
	if writer.WaitCount < 1 || writer.WaitDuration <= 0 {
		t.Fatalf("missing queue wait: %+v", writer)
	}

	// An independent connection blocks SQLite BEGIN, not pool acquisition.
	other, err := openPool(ctx, path, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err = r.db.ExecContext(ctx, "PRAGMA busy_timeout=40"); err != nil {
		t.Fatal(err)
	}
	blocker, err := other.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var sqliteErr sqlite3.Error
	if _, err = r.begin(ctx); !errors.As(err, &sqliteErr) || sqliteErr.Code != sqlite3.ErrBusy {
		t.Fatalf("expected SQLITE_BUSY: %v", err)
	}
	if err = blocker.Rollback(); err != nil {
		t.Fatal(err)
	}

	// A deferred FK violation exercises the real COMMIT failure/rollback path.
	tx, err = r.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "PRAGMA defer_foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, "UPDATE agents SET principal_id=?", private); err != nil {
		t.Fatal(err)
	}
	if err = commit(tx); !errors.As(err, &sqliteErr) || sqliteErr.ExtendedCode != sqlite3.ErrConstraintForeignKey {
		t.Fatalf("commit error: %v", err)
	}
	if _, err = r.GetTask(ctx, task.ID); !errors.Is(err, domain.ErrTaskNotFound) {
		t.Fatalf("expected absent task after queue timeout: %v", err)
	}
	fresh, err := r.ConsoleSnapshot(ctx, f.agentID)
	if err != nil || fresh.Agent != snapshot.Agent || fresh.SnapshotSequence != snapshot.SnapshotSequence {
		t.Fatalf("rollback lost committed state: %v", err)
	}
	if result, err := r.CreateTask(ctx, task, message, item, event); err != nil || result.Replay {
		t.Fatalf("writer did not recover: %v", err)
	}

	if strings.Contains(logs.String(), private) || strings.Contains(logs.String(), "UPDATE") || strings.Contains(logs.String(), path) {
		t.Fatal("diagnostics leaked query, path or arguments")
	}
	want := map[string]string{"acquire": "deadline", "rollback": "ok", "begin": "sqlite_error", "commit": "sqlite_error"}
	t.Log(logs.String())
	decoder := json.NewDecoder(&logs)
	for decoder.More() {
		var row struct {
			RequestID            string `json:"request_id"`
			Pool, Phase, Outcome string
			Acquire              int64 `json:"pool_acquire_us"`
			Begin                int64 `json:"begin_us"`
			Hold                 int64 `json:"hold_us"`
		}
		if err := decoder.Decode(&row); err != nil {
			t.Fatal(err)
		}
		if row.RequestID != requestID {
			t.Fatal("missing request correlation")
		}
		if row.Pool != "writer" || row.Outcome != want[row.Phase] {
			continue
		}
		switch row.Phase {
		case "acquire":
			if row.Acquire <= 0 || row.Begin != 0 {
				t.Fatal("queue delay misattributed to BEGIN")
			}
		case "begin":
			if row.Begin < 20_000 {
				t.Fatal("missing SQLite busy wait")
			}
		case "rollback":
			if row.Hold < slowTransaction.Microseconds() {
				t.Fatal("missing long transaction hold")
			}
		}
		delete(want, row.Phase)
	}
	if len(want) > 0 {
		t.Fatalf("missing transaction samples: %v", want)
	}
}
