package sqlite

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"openagentx/internal/domain"
	openruntime "openagentx/internal/runtime"
)

func journalMaintenanceFixture(t *testing.T) (*Repository, string) {
	t.Helper()
	r, owner := userAdministrationFixture(t)
	var path string
	if err := r.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	principal := &domain.Principal{ID: "compact-principal", Kind: domain.PrincipalAgent, DisplayName: "Compact", Status: domain.IdentityActive}
	agent := &domain.AgentIdentity{ID: "compact", PrincipalID: principal.ID, OrganizationID: "default", DisplayName: "Compact", Status: domain.AgentIdentityActive, Version: 1}
	profile := &domain.AgentProfileRecord{AgentID: agent.ID, Version: 1, InstructionsPath: "/isolated/ROLE.md", WorkspaceRoot: "/isolated"}
	if _, err := r.ApplyAgent(context.Background(), principal, agent, profile, agentEvents("compact", owner.PrincipalID, "default", principal.ID, agent.ID)); err != nil {
		t.Fatal(err)
	}
	event := journalEvent("compact-register", "worker.registered", principal.ID, "")
	event.Payload = json.RawMessage(`{"agent_id":"compact","transport":"unix"}`)
	_, _, err := r.RegisterWorker(context.Background(), domain.WorkerRegistration{WorkerInstanceID: "compact-worker", AgentID: agent.ID, PrincipalID: principal.ID, Transport: domain.WorkerTransportUnix, SessionTokenDigest: "isolated-digest", TokenExpiresAt: repositoryTestTime.Add(time.Hour), LeaseUntil: repositoryTestTime.Add(time.Hour)}, []openruntime.BackendRegistration{{BackendID: "local", Descriptor: messageDescriptor(openruntime.SteerQueued), Health: openruntime.BackendHealthy}}, event)
	if err != nil {
		t.Fatal(err)
	}
	return r, path
}

func TestJournalCompactionPreviewRollbackAnchorsAndVacuum(t *testing.T) {
	ctx := context.Background()
	r, path := journalMaintenanceFixture(t)
	tx, err := r.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	payloads := []string{}
	for i := 0; i < 1000; i++ {
		payloads = append(payloads, `{"status":"online","backend_health":{"local":"healthy"}}`)
	}
	// Unknown/missing/duplicate fields, a state transition, and a newer format
	// must remain, and split the preceding/following legacy runs.
	payloads = append(payloads, `{"status":"online"}`, `{"status":"online","status":"online","backend_health":{"local":"healthy"}}`, `{"status":"degraded","backend_health":{"local":"healthy"}}`, `{"status":"degraded","backend_health":{"local":"healthy"},"heartbeat_format":2}`)
	for i, p := range payloads {
		e := journalEvent(fmt.Sprintf("compact-heartbeat-%d", i), "worker.heartbeat", "compact-principal", "")
		e.AggregateType = "worker_instance"
		e.AggregateID = "compact-worker"
		e.CreatedAt = repositoryTestTime.Add(time.Duration(i+1) * time.Second)
		e.Payload = json.RawMessage(p)
		if err = insertJournal(ctx, tx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	before := userAdministrationState(t, r)
	max, err := r.LatestJournalSequence(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = OpenJournalMaintenance(ctx, path, Options{}); err == nil {
		t.Fatal("live repository accepted")
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	maintenance, err := OpenJournalMaintenance(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer maintenance.Close()
	preview, err := maintenance.CompactJournal(ctx, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if preview.RemovableEvents != 998 || preview.DeletedEvents != 0 || preview.LatestSequence != max {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if !reflect.DeepEqual(before, userAdministrationState(t, maintenance)) {
		t.Fatal("preview changed durable rows")
	}
	injected := errors.New("rollback maintenance")
	maintenance.faultInjector = func(FaultPoint) error { return injected }
	if _, err = maintenance.CompactJournal(ctx, true, false); !errors.Is(err, injected) {
		t.Fatalf("rollback error: %v", err)
	}
	if !reflect.DeepEqual(before, userAdministrationState(t, maintenance)) {
		t.Fatal("rollback changed durable rows")
	}
	maintenance.faultInjector = nil
	result, err := maintenance.CompactJournal(ctx, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if result.DeletedEvents != 998 || !result.Vacuumed || result.NonHeartbeatSHA256 != preview.NonHeartbeatSHA256 {
		t.Fatalf("result: %+v", result)
	}
	if got, err := maintenance.LatestJournalSequence(ctx); err != nil || got != max {
		t.Fatalf("watermark changed %d %v", got, err)
	}
	after := userAdministrationState(t, maintenance)
	for table, values := range before {
		if table != "event_journal" && !reflect.DeepEqual(values, after[table]) {
			t.Fatalf("table %s changed", table)
		}
	}
	if _, err = maintenance.db.Exec(`DELETE FROM event_journal`); err == nil {
		t.Fatal("append-only trigger not restored")
	}
	if _, err = Open(ctx, path, Options{}); err == nil {
		t.Fatal("maintenance allowed a concurrent repository")
	}
	if _, err = OpenJournalMaintenance(ctx, path, Options{}); err == nil {
		t.Fatal("concurrent maintenance accepted")
	}
	again, err := maintenance.CompactJournal(ctx, false, false)
	if err != nil || again.RemovableEvents != 0 || again.NonHeartbeatSHA256 != preview.NonHeartbeatSHA256 {
		t.Fatalf("idempotence/nonheartbeat digest: %+v %v", again, err)
	}
}

// Real separate processes exercise SQLite's own locks. The legacy helper does
// not call Repository.Open and never acquires our lifecycle lock.
func TestJournalMaintenanceLegacyProcessHelper(t *testing.T) {
	path := os.Getenv("OAX_TEST_COMPACT_DB")
	if path == "" {
		return
	}
	db, err := sql.Open(openAgentXSQLiteDriver, "file:"+path+"?mode=rw&_busy_timeout=0")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	err = db.QueryRow(`SELECT count(*) FROM event_journal`).Scan(&count)
	if os.Getenv("OAX_TEST_COMPACT_EXPECT_REFUSED") == "1" {
		if err == nil {
			t.Fatal("legacy reader entered exclusive maintenance")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("LEGACY_IDLE_READY")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}
func TestJournalMaintenanceRejectsIdleLegacyWALConnectionAndBlocksNewReaders(t *testing.T) {
	r, path := journalMaintenanceFixture(t)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestJournalMaintenanceLegacyProcessHelper$")
	cmd.Env = append(os.Environ(), "OAX_TEST_COMPACT_DB="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stdin.Close(); cmd.Wait() }()
	ready, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || !strings.Contains(ready, "LEGACY_IDLE_READY") {
		t.Fatalf("helper readiness: %q %v", ready, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if repo, err := OpenJournalMaintenance(ctx, path, Options{}); err == nil {
		repo.Close()
		t.Fatal("idle legacy WAL connection accepted")
	} else if !strings.Contains(err.Error(), "exclusive SQLite lock denied") {
		t.Fatalf("not rejected by native SQLite lock: %v", err)
	}
	stdin.Close()
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	repo, err := OpenJournalMaintenance(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	for _, vacuum := range []bool{false, true} {
		if _, err = repo.CompactJournal(ctx, true, vacuum); err != nil {
			t.Fatal(err)
		}
		probe := exec.Command(os.Args[0], "-test.run=^TestJournalMaintenanceLegacyProcessHelper$")
		probe.Env = append(os.Environ(), "OAX_TEST_COMPACT_DB="+path, "OAX_TEST_COMPACT_EXPECT_REFUSED=1")
		if output, err := probe.CombinedOutput(); err != nil {
			t.Fatalf("maintenance lost exclusive lock across commit/vacuum: %v %s", err, output)
		}
	}
}

func TestJournalMaintenanceRejectsUnsafeFileAndSchema(t *testing.T) {
	ctx := context.Background()
	r, path := journalMaintenanceFixture(t)
	r.Close()
	if _, err := OpenJournalMaintenance(ctx, path+"-missing", Options{}); err == nil {
		t.Fatal("missing database accepted")
	}
	if _, err := os.Stat(path + "-missing"); !os.IsNotExist(err) {
		t.Fatal("maintenance created database")
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJournalMaintenance(ctx, path, Options{}); err == nil {
		t.Fatal("unsafe permissions accepted")
	}
	os.Chmod(path, 0600)
	if err := os.Symlink(path, path+"-link"); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJournalMaintenance(ctx, path+"-link", Options{}); err == nil {
		t.Fatal("symlink accepted")
	}
	r, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.db.Exec(`UPDATE schema_meta SET version=6`); err != nil {
		t.Fatal(err)
	}
	r.Close()
	if _, err = OpenJournalMaintenance(ctx, path, Options{}); err == nil {
		t.Fatal("schema 6 migrated/accepted")
	}
}
