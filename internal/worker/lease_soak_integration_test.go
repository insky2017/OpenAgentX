package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"openagentx/internal/api/workerapi"
	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"openagentx/internal/persistence/sqlite"
)

// Run with OAX_LEASE_SOAK=30m and -timeout=35m. All eight Runners share
// one production WorkerService and one SQLite database. Only the identity
// resolver (one private socket per principal) and idle adapters are fixtures.
func TestIsolatedWorkerLeaseSoak(t *testing.T) {
	length := os.Getenv("OAX_LEASE_SOAK")
	if length == "" {
		t.Skip("long-running lease observation is opt-in")
	}
	duration, err := time.ParseDuration(length)
	if err != nil || duration < 6*time.Second {
		t.Fatal("invalid soak duration")
	}
	const n = 8
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	dir, err := os.MkdirTemp("", "oax-lease-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	db, err := sqlite.Open(ctx, filepath.Join(dir, "test.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	event := func(id, kind string) *domain.JournalEvent {
		return &domain.JournalEvent{ID: id, EventType: kind, ActorPrincipalID: "owner", Payload: json.RawMessage(`{}`)}
	}
	add := func(id string, kind domain.PrincipalKind) {
		t.Helper()
		if err := db.CreatePrincipal(ctx, &domain.Principal{ID: id, Kind: kind, DisplayName: id, Status: domain.IdentityActive}, event("create-"+id, "principal.created")); err != nil {
			t.Fatal(err)
		}
	}
	add("owner", domain.PrincipalHuman)
	ev := event("org", "organization.created")
	ev.OrganizationID = "org"
	if err = db.CreateOrganization(ctx, &domain.Organization{ID: "org", Name: "Org", Status: domain.IdentityActive}, ev); err != nil {
		t.Fatal(err)
	}
	service, err := controlplane.NewWorkerService(db, nil, controlplane.WorkerServiceOptions{WorkerLease: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var beats, other, claims []time.Duration
	var runners []*Runner
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("lease-%d", i)
		add("agent-"+id, domain.PrincipalAgent)
		ev = event("join-"+id, "agent.created")
		ev.OrganizationID = "org"
		err = db.CreateAgent(ctx, &domain.AgentIdentity{ID: id, PrincipalID: "agent-" + id, OrganizationID: "org", DisplayName: id, Status: domain.AgentIdentityActive, Version: 1}, &domain.AgentProfileRecord{AgentID: id, Version: 1, InstructionsPath: filepath.Join(dir, id+".md"), WorkspaceRoot: dir}, ev)
		if err != nil {
			t.Fatal(err)
		}
		h, err := workerapi.NewHandler(service, workerapi.StaticPrincipal("agent-"+id))
		if err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(dir, id+".sock")
		l, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			h.ServeHTTP(w, r)
			elapsed := time.Since(start)
			mu.Lock()
			defer mu.Unlock()
			if strings.HasSuffix(r.URL.Path, "/heartbeat") {
				beats = append(beats, elapsed)
			} else if strings.HasSuffix(r.URL.Path, "/claim") {
				claims = append(claims, elapsed)
			} else {
				other = append(other, elapsed)
			}
		})}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })
		cl, err := workerclient.NewUnixHTTPWorkerClient(socket)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cl.Close() })
		r, _, _ := newRunnerFixture(t, true)
		r.client = cl
		r.config.AgentID = id
		r.config.WorkerInstanceID = "worker-" + id
		r.config.HeartbeatInterval = 2 * time.Second
		r.config.ControlWait = 10 * time.Second
		r.config.MailboxWait = 10 * time.Second
		runners = append(runners, r)
	}
	done := make(chan error, n)
	started := time.Now()
	for _, r := range runners {
		go func(r *Runner) { done <- r.Run(ctx) }(r)
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	tick := time.NewTicker(min(1*time.Minute, duration/2))
	defer tick.Stop()
	check := func() {
		t.Helper()
		for _, r := range runners {
			w, err := db.GetWorkerInstance(ctx, r.config.WorkerInstanceID)
			if err != nil || w.Status != domain.WorkerStatusOnline || w.Generation != 1 || !w.LeaseUntil.After(time.Now()) || time.Since(w.LastHeartbeatAt) > 5*time.Second || !w.LastHeartbeatAt.After(w.StartedAt) {
				t.Fatalf("stale lease %s err=%v", r.config.AgentID, err)
			}
		}
		mu.Lock()
		t.Logf("elapsed=%s online=%d generation=1 heartbeat_requests=%d", time.Since(started).Round(time.Millisecond), n, len(beats))
		mu.Unlock()
	}
	for {
		select {
		case e := <-done:
			t.Fatalf("premature Worker exit: %v", e)
		case <-tick.C:
			check()
		case <-timer.C:
			check()
			stop()
			for range runners {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			events, err := db.ListJournal(context.Background(), 0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) == 1000 {
				t.Fatal("unbounded journal growth")
			}
			count := 0
			for _, e := range events {
				if e.EventType == "worker.heartbeat" {
					count++
				}
			}
			if count != n {
				t.Fatalf("journal heartbeat rows %d, want %d", count, n)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(beats) < int(duration/(2*time.Second))*n*9/10 {
				t.Fatal("missing heartbeats")
			}
			for kind, samples := range map[string][]time.Duration{"heartbeat": beats, "other_non_claim": other, "long_poll": claims} {
				if len(samples) == 0 {
					t.Fatal("no samples")
				}
				slices.Sort(samples)
				t.Logf("%s count=%d p50=%s p99=%s max=%s journal_heartbeat_rows=%d", kind, len(samples), samples[len(samples)/2], samples[len(samples)*99/100], samples[len(samples)-1], count)
				if kind != "long_poll" && samples[len(samples)*99/100] >= 500*time.Millisecond {
					t.Errorf("%s exceeded the 500 ms p99 budget", kind)
				}
			}
			return
		}
	}
}
