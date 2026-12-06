package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"openagentx/internal/domain"
)

func seedObserveJournal(t *testing.T) (*Repository, string, int64) {
	t.Helper()
	repository, _ := openTestRepository(t, nil)
	fixture := seedRepository(t, repository)
	task := createTask(t, repository, fixture, "merged-history").Task
	other := createTask(t, repository, fixture, "other-history").Task
	now := formatTime(repositoryTestTime)
	_, err := repository.db.Exec(`INSERT INTO worker_instances (worker_instance_id,agent_id,generation,transport,authenticated_principal,capabilities_json,status,last_heartbeat_at,lease_until,fencing_token,started_at,updated_at) VALUES ('worker-merged',?,1,'unix',?,'[]','online',?,?,1,?,?)`, fixture.agentID, fixture.agentPrincipal, now, now, now, now)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		taskID := task.ID
		if i == 3 {
			taskID = other.ID
		}
		_, err = repository.db.Exec(`INSERT INTO run_attempts (run_id,task_id,agent_id,version,status,worker_instance_id,fencing_token,lease_until,execution_spec_version,requested_execution_json,resolved_execution_json,adapter_id,backend_id,model,reasoning_mode,reasoning_value,started_at,created_at,updated_at) VALUES (?,?,?,1,'succeeded','worker-merged',1,?,1,'{}','{}','agy','local','model','none','',?,?,?)`, fmt.Sprintf("run-merged-%d", i), taskID, fixture.agentID, now, now, now, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Interleave three runs, unrelated tasks/runs, and a same-ID wrong-type event.
	for i := 0; i < 80; i++ {
		aggregate, id := "runtime", fmt.Sprintf("run-merged-%d", i%4)
		if i%7 == 0 {
			aggregate = "run_attempt"
		}
		if i%9 == 0 {
			aggregate, id = "task", task.ID
		}
		if i%11 == 0 {
			aggregate, id = "worker_instance", task.ID
		}
		_, err = repository.db.Exec(`INSERT INTO event_journal (event_id,organization_id,aggregate_type,aggregate_id,event_type,actor_principal_id,payload_json,created_at) VALUES (?, ?, ?, ?, 'runtime.turn.output', ?, '{"payload":{"text":"safe"}}', ?)`, fmt.Sprintf("merged-event-%d", i), fixture.organizationID, aggregate, id, fixture.ownerPrincipal, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	latest, err := repository.LatestJournalSequence(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return repository, task.ID, latest
}

func TestObserveJournalMultiRunPaginationAndExistence(t *testing.T) {
	r, id, latest := seedObserveJournal(t)
	ctx := context.Background()
	all, err := r.ListTaskJournal(ctx, id, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, before := range []int64{1, latest / 2, latest, latest + 1, latest + 100} {
		for _, limit := range []int{1, 5, 499, 501} {
			want := make([]domain.JournalEvent, 0)
			for _, e := range all {
				if e.Sequence < before {
					want = append(want, e)
				}
			}
			if len(want) > limit {
				want = want[len(want)-limit:]
			}
			got, err := r.ListTaskJournalBefore(ctx, id, before, limit)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("history before=%d limit=%d got=%d want=%d", before, limit, len(got), len(want))
			}
		}
	}
	for _, after := range []int64{0, latest / 2, latest} {
		for _, through := range []int64{after, latest} {
			for _, limit := range []int{1, 5, 500} {
				want := make([]domain.JournalEvent, 0)
				for _, e := range all {
					if e.Sequence > after && e.Sequence <= through && len(want) < limit {
						want = append(want, e)
					}
				}
				got, err := r.ListTaskJournalRange(ctx, id, after, through, limit)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("range after=%d through=%d limit=%d got=%d want=%d", after, through, limit, len(got), len(want))
				}
			}
		}
	}
	for _, through := range []int64{0, all[0].Sequence - 1, all[0].Sequence, latest} {
		got, err := r.HasTaskJournalThrough(ctx, id, through)
		if err != nil {
			t.Fatal(err)
		}
		if got != (through >= all[0].Sequence) {
			t.Fatalf("exists through=%d got=%v", through, got)
		}
	}
	if got, err := r.HasTaskJournalThrough(ctx, "missing-task", latest); err != nil || got {
		t.Fatalf("missing exists=%v err=%v", got, err)
	}
}

func TestObserveJournalQueryPlansSeekTaskAndRunIndexes(t *testing.T) {
	r, id, latest := seedObserveJournal(t)
	for name, q := range map[string]struct {
		sql  string
		args []any
	}{
		"before": {taskJournalBeforeSQL, []any{id, latest + 1, id, latest + 1, 5}},
		"range":  {taskJournalRangeSQL, []any{id, 0, latest, id, 0, latest, 5}},
		"exists": {taskJournalExistsSQL, []any{id, latest, id, latest}},
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := r.db.Query("EXPLAIN QUERY PLAN "+q.sql, q.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan []string
			for rows.Next() {
				var a, b, c int
				var detail string
				if err := rows.Scan(&a, &b, &c, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
				t.Log(detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(plan, "\n")
			if strings.Contains(joined, "SCAN e") || strings.Contains(joined, "SCAN r") || strings.Contains(joined, "CORRELATED") {
				t.Fatalf("non-point journal plan:\n%s", joined)
			}
			if strings.Count(joined, "idx_event_journal_aggregate (aggregate_type=? AND aggregate_id=? AND sequence") != 2 || !strings.Contains(joined, "idx_run_attempts_task (task_id=?)") {
				t.Fatalf("missing indexed aggregate/run seeks:\n%s", joined)
			}
		})
	}
}

func TestObserveLatestWorkersAreNotTruncatedByHistory(t *testing.T) {
	r, _ := openTestRepository(t, nil)
	fixture := seedRepository(t, r)
	now := formatTime(repositoryTestTime)
	// An existing quiet Agent must survive another Agent's 150 newer instances.
	_, err := r.db.Exec(`INSERT INTO principals SELECT 'agent-history',kind,display_name,status,created_at,updated_at FROM principals WHERE principal_id=?`, fixture.agentPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.db.Exec(`INSERT INTO agents SELECT 'history','agent-history',organization_id,display_name,status,version,created_at,updated_at FROM agents WHERE agent_id=?`, fixture.agentID)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= 150; i++ {
		agent, generation, status, updated := "history", i, "offline", now
		if i == 0 {
			agent, generation, status, updated = fixture.agentID, 1, "online", "2020-01-01T00:00:00Z"
		}
		if i == 150 {
			status = "online"
		}
		_, err = r.db.Exec(`INSERT INTO worker_instances (worker_instance_id,agent_id,generation,transport,authenticated_principal,capabilities_json,status,last_heartbeat_at,lease_until,fencing_token,started_at,updated_at) VALUES (?,?,?,'unix',?,'[]',?,?,?,1,?,?)`, fmt.Sprintf("worker-%03d", i), agent, generation, fixture.agentPrincipal, status, now, now, now, updated)
		if err != nil {
			t.Fatal(err)
		}
	}
	historical, err := r.ListWorkers(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(historical) != 100 {
		t.Fatalf("legacy listing size=%d", len(historical))
	}
	for _, w := range historical {
		if w.AgentID == fixture.agentID {
			t.Fatal("fixture did not reproduce historical truncation")
		}
	}
	latest, err := r.ListLatestWorkers(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest) != 2 || latest[0].ID != "worker-150" || latest[1].ID != "worker-000" {
		t.Fatalf("latest workers=%+v", latest)
	}
}

// BenchmarkObserveJournalSnapshot uses only an explicitly supplied read-only
// snapshot, never Repository.Open (which can migrate a database). Example:
// OAX_OBSERVE_BENCH_DB=/private/backup.db go test ./internal/persistence/sqlite -run '^$' -bench BenchmarkObserveJournalSnapshot -benchtime=3x
// The caller must supply a private backup, not a running deployment database.
func BenchmarkObserveJournalSnapshot(b *testing.B) {
	path := os.Getenv("OAX_OBSERVE_BENCH_DB")
	if path == "" {
		b.Skip("set OAX_OBSERVE_BENCH_DB to an isolated read-only snapshot")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		b.Fatal(err)
	}
	query := url.Values{"mode": {"ro"}, "immutable": {"1"}}
	db, err := sql.Open(openAgentXSQLiteDriver, (&url.URL{Scheme: "file", Path: absolute, RawQuery: query.Encode()}).String())
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var taskID string
	// Choose a task with a RunAttempt without emitting task IDs or stored payload.
	if err := db.QueryRow(`SELECT task_id FROM run_attempts ORDER BY created_at DESC LIMIT 1`).Scan(&taskID); err != nil {
		b.Fatal(err)
	}
	r := &Repository{db: db}
	latest, err := r.LatestJournalSequence(context.Background())
	if err != nil {
		b.Fatal(err)
	}
	oldSQL := `SELECT ` + taskJournalColumns + ` FROM event_journal e WHERE e.sequence < ? AND ((e.aggregate_type='task' AND e.aggregate_id=?) OR (e.aggregate_type IN ('run_attempt','runtime') AND EXISTS (SELECT 1 FROM run_attempts r WHERE r.run_id=e.aggregate_id AND r.task_id=?))) ORDER BY e.sequence DESC LIMIT ?`
	oldRangeSQL := `SELECT ` + taskJournalColumns + ` FROM event_journal e WHERE e.sequence > ? AND e.sequence <= ? AND ((e.aggregate_type='task' AND e.aggregate_id=?) OR (e.aggregate_type IN ('run_attempt','runtime') AND EXISTS (SELECT 1 FROM run_attempts r WHERE r.run_id=e.aggregate_id AND r.task_id=?))) ORDER BY e.sequence ASC LIMIT ?`
	for _, q := range []struct {
		name string
		sql  string
		args []any
	}{
		{"old_or_history", oldSQL, []any{latest + 1, taskID, taskID, 6}},
		{"new_union_history", taskJournalBeforeSQL, []any{taskID, latest + 1, taskID, latest + 1, 6}},
		{"old_or_range", oldRangeSQL, []any{0, latest, taskID, taskID, 6}},
		{"new_union_range", taskJournalRangeSQL, []any{taskID, 0, latest, taskID, 0, latest, 6}},
		{"new_exists_snapshot", taskJournalExistsSQL, []any{taskID, latest, taskID, latest}},
	} {
		b.Run(q.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				rows, err := db.Query(q.sql, q.args...)
				if err != nil {
					b.Fatal(err)
				}
				for rows.Next() {
				}
				err = rows.Err()
				rows.Close()
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
