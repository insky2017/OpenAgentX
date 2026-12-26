package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"openagentx/internal/api"
	"openagentx/internal/api/workerapi"
	workerclient "openagentx/internal/client/worker"
	"openagentx/internal/controlplane"
	"openagentx/internal/domain"
	"openagentx/internal/network/secretstore"
	"openagentx/internal/persistence/sqlite"
	openruntime "openagentx/internal/runtime"
	"openagentx/internal/runtime/fake"
)

// All requests pass through the production HTTP handler, WorkerService and
// SQLite transactions. The hook can interrupt the wire after a real commit.
type reconnectFixture struct {
	runner   *Runner
	db       *sqlite.Repository
	socket   string
	workflow *controlplane.NetworkWorkflowService
}

func newReconnectFixture(t *testing.T, transport string, ttl time.Duration, hook func(http.ResponseWriter, *http.Request, http.Handler)) *reconnectFixture {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "test.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	event := func(id, kind string) *domain.JournalEvent {
		return &domain.JournalEvent{ID: id, EventType: kind, ActorPrincipalID: "owner", Payload: json.RawMessage(`{}`)}
	}
	for _, p := range []domain.Principal{{ID: "owner", Kind: domain.PrincipalHuman}, {ID: "agent-quote", Kind: domain.PrincipalAgent}} {
		p.DisplayName, p.Status = p.ID, domain.IdentityActive
		if err := db.CreatePrincipal(ctx, &p, event("create-"+p.ID, "principal.created")); err != nil {
			t.Fatal(err)
		}
	}
	org := &domain.Organization{ID: "org", Name: "Org", Status: domain.IdentityActive}
	ev := event("create-org", "organization.created")
	ev.OrganizationID = org.ID
	if err := db.CreateOrganization(ctx, org, ev); err != nil {
		t.Fatal(err)
	}
	ev = event("create-agent", "agent.created")
	ev.OrganizationID = org.ID
	err = db.CreateAgent(ctx, &domain.AgentIdentity{ID: "quote", PrincipalID: "agent-quote", OrganizationID: org.ID, DisplayName: "Quote", Status: domain.AgentIdentityActive, Version: 1}, &domain.AgentProfileRecord{AgentID: "quote", Version: 1, InstructionsPath: "/roles/quote.md", WorkspaceRoot: "/workspace"}, ev)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := secretstore.Open(filepath.Join(t.TempDir(), "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := controlplane.NewNetworkWorkflowService(db, secrets, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	service, err := controlplane.NewWorkerService(db, nil, controlplane.WorkerServiceOptions{WorkerLease: ttl, NetworkWorkflow: workflow})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := workerapi.NewHandler(service, workerapi.StaticPrincipal("agent-quote"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "oax-reconnect-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "worker.sock")
	address := socket
	if transport == "tcp" {
		address = "127.0.0.1:0"
	}
	listener, err := net.Listen(transport, address)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		hook(w, r, handler)
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	var client *workerclient.UnixHTTPWorkerClient
	if transport == "tcp" {
		client, err = workerclient.NewHTTPWorkerClient("http://"+listener.Addr().String(), &http.Client{Timeout: 40 * time.Second})
	} else {
		client, err = workerclient.NewUnixHTTPWorkerClient(socket)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	runner, _, _ := newRunnerFixture(t, true)
	runner.client = client
	runner.config.HeartbeatInterval = 100 * time.Millisecond
	return &reconnectFixture{runner, db, socket, workflow}
}

func queueHealthCheck(ctx context.Context, db *sqlite.Repository) error {
	command := &domain.WorkerCommand{ID: "health", WorkerInstanceID: "worker-1", Generation: 1, Kind: domain.WorkerCommandHealthCheck,
		State: domain.WorkerCommandPending, RequestedBy: "owner", IdempotencyKey: "health"}
	event := &domain.JournalEvent{ID: "create-command", EventType: "worker_command.created", ActorPrincipalID: "owner", Payload: json.RawMessage(`{}`)}
	_, err := db.CreateWorkerCommand(ctx, command, event)
	return err
}

func TestWorkerReconnectRestoresAdmissionAfterVerifiedHeartbeat(t *testing.T) {
	detached, probing, resumed, allow := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var socket string
	var heartbeats, premature atomic.Int32
	var verified, commandAcknowledged atomic.Bool
	afterAck := make(chan struct{}, 1)
	f := newReconnectFixture(t, "unix", 4*time.Second, func(w http.ResponseWriter, r *http.Request, h http.Handler) {
		if commandAcknowledged.Load() && strings.HasSuffix(r.URL.Path, "/control/claim") {
			signal(afterAck)
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			switch heartbeats.Add(1) {
			case 1:
				if err := os.Rename(socket, socket+".away"); err != nil {
					t.Error(err)
				}
				close(detached)
			case 2:
				close(probing)
				select {
				case <-allow:
				case <-r.Context().Done():
					return
				}
				ack := httptest.NewRecorder()
				h.ServeHTTP(ack, r)
				if ack.Code != http.StatusNoContent {
					t.Errorf("recovery heartbeat status %d", ack.Code)
				}
				verified.Store(true)
				w.WriteHeader(ack.Code)
				return
			}
		} else if strings.HasSuffix(r.URL.Path, "/claim") || strings.HasSuffix(r.URL.Path, "/network-work/pull") {
			if !verified.Load() {
				premature.Add(1)
			} else {
				select {
				case resumed <- struct{}{}:
				default:
				}
			}
		}
		h.ServeHTTP(w, r)
		if strings.HasSuffix(r.URL.Path, "/health/ack") {
			commandAcknowledged.Store(true)
		}
	})
	socket = f.socket
	done := make(chan error, 1)
	go func() { done <- f.runner.Run(ctx) }()
	waitSignal(t, detached, "disconnected UDS")
	select {
	case err := <-done:
		t.Fatalf("registered idle Worker exited during short disconnect: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := os.Rename(socket+".away", socket); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, probing, "recovery heartbeat")
	if got := premature.Load(); got != 0 {
		t.Fatalf("claims before recovery heartbeat=%d", got)
	}
	beforeRenewal, err := f.db.GetWorkerInstance(ctx, "worker-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := queueHealthCheck(ctx, f.db); err != nil {
		t.Fatal(err)
	}
	close(allow)
	waitSignal(t, resumed, "post-verification claim")
	waitSignal(t, afterAck, "next control claim after command acknowledgement")
	afterRenewal, err := f.db.GetWorkerInstance(ctx, "worker-1")
	if err != nil {
		t.Fatal(err)
	}
	// Recovery is proven by the real committed projection and the subsequent
	// command acknowledgement. A pure renewal no longer creates a journal row.
	if !verified.Load() || heartbeats.Load() < 2 ||
		afterRenewal.ID != beforeRenewal.ID || afterRenewal.Generation != beforeRenewal.Generation ||
		afterRenewal.FencingToken != beforeRenewal.FencingToken || afterRenewal.Status != domain.WorkerStatusOnline ||
		!afterRenewal.LastHeartbeatAt.After(beforeRenewal.LastHeartbeatAt) || !afterRenewal.LeaseUntil.After(beforeRenewal.LeaseUntil) {
		t.Fatal("recovery heartbeat did not commit a renewed lease for the same online Worker")
	}
	cancel()
	if err := waitWorkerExit(t, done); err != nil {
		t.Fatal(err)
	}
	events, err := f.db.ListJournal(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var registered, confirmed, acknowledged int
	for _, e := range events {
		switch e.EventType {
		case "worker.registered":
			registered++
		case "worker_command.acknowledged":
			acknowledged++
		case "worker.heartbeat":
			confirmed++
		}
	}
	if registered != 1 || confirmed != 1 || premature.Load() != 0 || acknowledged != 1 {
		t.Fatalf("register=%d heartbeats=%d premature=%d", registered, confirmed, premature.Load())
	}
	t.Logf("registered=%d meaningful_heartbeat_events=%d committed_renewal_verified=true claims_before_verified=0 command_acknowledged=1 still_polling=true", registered, confirmed)
}

func TestWorkerReconnectExpiresWithoutRegistrationReplay(t *testing.T) {
	var registrations, heartbeats atomic.Int32
	var socket string
	f := newReconnectFixture(t, "unix", 700*time.Millisecond, func(w http.ResponseWriter, r *http.Request, h http.Handler) {
		if r.URL.Path == api.WorkerRegisterPath {
			registrations.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") && heartbeats.Add(1) == 1 {
			if err := os.Rename(socket, socket+".away"); err != nil {
				t.Error(err)
			}
		}
		h.ServeHTTP(w, r)
	})
	socket = f.socket
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := f.runner.Run(ctx)
	if !errors.Is(err, domain.ErrLeaseExpired) || registrations.Load() != 1 || time.Since(start) > 2*time.Second {
		t.Fatalf("error=%v registrations=%d elapsed=%s", err, registrations.Load(), time.Since(start))
	}
	t.Logf("registered=1 local_lease_expired=true elapsed=%s", time.Since(start))
}

func TestWorkerReconnectDoesNotReplayCommittedClaim(t *testing.T) {
	for _, mode := range []string{"EOF", "reset", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			var claims, acks atomic.Int32
			var db *sqlite.Repository
			f := newReconnectFixture(t, "tcp", 1500*time.Millisecond, func(w http.ResponseWriter, r *http.Request, h http.Handler) {
				// The receipt service is unreachable too: no positive evidence
				// authorizes the claimed action. Exercise the fail-closed branch.
				if strings.HasSuffix(r.URL.Path, "/operations/resolve") {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/ack") {
					acks.Add(1)
				}
				if !strings.HasSuffix(r.URL.Path, "/control/claim") {
					h.ServeHTTP(w, r)
					return
				}
				if claims.Add(1) == 1 {
					if err := queueHealthCheck(r.Context(), db); err != nil {
						t.Error(err)
					}
				}
				out := httptest.NewRecorder()
				h.ServeHTTP(out, r)
				var got api.ControlClaimResponse
				if err := json.Unmarshal(out.Body.Bytes(), &got); err != nil || got.Command == nil {
					t.Errorf("real claim failed status=%d", out.Code)
				}
				if mode == "timeout" {
					<-r.Context().Done()
					return
				}
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				if mode == "reset" {
					if err := conn.(*net.TCPConn).SetLinger(0); err != nil {
						t.Error(err)
					}
				}
				conn.Close()
			})
			db = f.db
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err := f.runner.Run(ctx)
			cause := map[string]error{"EOF": io.EOF, "reset": syscall.ECONNRESET, "timeout": context.DeadlineExceeded}[mode]
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), "uncertain") {
				t.Fatalf("expected uncertain %s: %v", mode, err)
			}
			events, eventErr := db.ListJournal(ctx, 0, 100)
			if eventErr != nil {
				t.Fatal(eventErr)
			}
			commits := 0
			for _, e := range events {
				if e.EventType == "worker_command.claimed" {
					commits++
				}
			}
			if claims.Load() != 1 || commits != 1 || acks.Load() != 0 {
				t.Fatalf("requests=%d committed_claims=%d acks=%d", claims.Load(), commits, acks.Load())
			}
			t.Log("claim_requests=1 committed_claims=1 acknowledgements=0")
		})
	}
}

func TestWorkerReconnectRejectsChangedCredential(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"generation", domain.ErrSessionGenerationConflict},
		{"fencing", domain.ErrFencingRejected},
		{"credential", domain.ErrUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var socket string
			var heartbeats, claims atomic.Int32
			detached := make(chan struct{})
			f := newReconnectFixture(t, "unix", 4*time.Second, func(w http.ResponseWriter, r *http.Request, h http.Handler) {
				if strings.HasSuffix(r.URL.Path, "/claim") {
					claims.Add(1)
				}
				if strings.HasSuffix(r.URL.Path, "/heartbeat") {
					switch heartbeats.Add(1) {
					case 1:
						if err := os.Rename(socket, socket+".away"); err != nil {
							t.Error(err)
						}
						close(detached)
					case 2:
						var req api.HeartbeatRequest
						if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
							t.Error(err)
						}
						switch tc.name {
						case "generation":
							req.Generation++
						case "fencing":
							req.FencingToken++
						case "credential":
							r.Header.Del("Authorization")
						}
						b, _ := json.Marshal(req)
						r.Body = io.NopCloser(bytes.NewReader(b))
					}
				}
				h.ServeHTTP(w, r)
			})
			socket = f.socket
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- f.runner.Run(ctx) }()
			waitSignal(t, detached, "UDS detach")
			select {
			case err := <-done:
				t.Fatalf("premature exit %v", err)
			case <-time.After(200 * time.Millisecond):
			}
			if err := os.Rename(socket+".away", socket); err != nil {
				t.Fatal(err)
			}
			if err := waitWorkerExit(t, done); !errors.Is(err, tc.want) {
				t.Fatalf("%s rejection=%v", tc.name, err)
			}
			if heartbeats.Load() != 2 || claims.Load() != 0 {
				t.Fatalf("heartbeats=%d claims=%d", heartbeats.Load(), claims.Load())
			}
			t.Log("recovery_heartbeat_rejected=true later_claims=0")
		})
	}
}

// Observe the actual client return before the fixture requests shutdown.
// A server write alone does not establish that the Worker received the result.
type observedBeginClient struct {
	*workerclient.UnixHTTPWorkerClient
	received chan error
	finished chan error
}

func (c observedBeginClient) BeginAttempt(ctx context.Context, id string, req api.BeginAttemptRequest) (*api.BeginAttemptResponse, error) {
	result, err := c.UnixHTTPWorkerClient.BeginAttempt(ctx, id, req)
	c.received <- err
	return result, err
}

func (c observedBeginClient) FinishRun(ctx context.Context, id string, req api.FinishRunRequest) error {
	err := c.UnixHTTPWorkerClient.FinishRun(ctx, id, req)
	c.finished <- err
	return err
}

func TestWorkerReconnectHoldsCommittedMailboxClaimThroughReadLoss(t *testing.T) {
	claimed, sendReceipt := make(chan struct{}), make(chan struct{})
	held, networkTested := make(chan struct{}, 1), make(chan struct{}, 1)
	var applied atomic.Bool
	recovering, allowRecovery := make(chan struct{}), make(chan struct{})
	receiptSent, begin := make(chan struct{}), make(chan struct{}, 1)
	var claims, reads, starts atomic.Int32
	var verified atomic.Bool
	var runner *Runner
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	f := newReconnectFixture(t, "unix", 5*time.Second, func(w http.ResponseWriter, r *http.Request, h http.Handler) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/network-work/") && strings.HasSuffix(r.URL.Path, "/ack"):
			h.ServeHTTP(w, r)
			if strings.Contains(r.URL.Path, "/network-mode-apply-") {
				applied.Store(true)
			} else {
				signal(networkTested)
			}
			return
		case strings.HasSuffix(r.URL.Path, "/mailbox/claim") && !applied.Load():
			data, err := io.ReadAll(r.Body)
			var request api.ClaimRequest
			if err != nil || json.Unmarshal(data, &request) != nil || request.WorkCapacity != 0 {
				t.Error("work requested before network application")
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			h.ServeHTTP(w, r)
			signal(held)
			return
		case strings.HasSuffix(r.URL.Path, "/mailbox/claim") && starts.Load() == 0 && claims.Add(1) == 1:
			out := httptest.NewRecorder()
			h.ServeHTTP(out, r)
			var got api.ClaimResponse
			if err := json.Unmarshal(out.Body.Bytes(), &got); err != nil || got.Item == nil || got.Item.ID != "mailbox-held" {
				t.Errorf("expected committed claim status=%d", out.Code)
			}
			close(claimed)
			select {
			case <-sendReceipt:
			case <-r.Context().Done():
				t.Error("capacity change cancelled committed claim")
				return
			}
			w.WriteHeader(out.Code)
			w.Write(out.Body.Bytes())
			close(receiptSent)
			return
		case strings.HasSuffix(r.URL.Path, "/network-bindings/pull") && applied.Load() && reads.Add(1) == 1:
			select {
			case <-claimed:
			case <-r.Context().Done():
				return
			}
			out := httptest.NewRecorder()
			h.ServeHTTP(out, r)
			if out.Code != 200 {
				t.Errorf("binding read status %d", out.Code)
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			_, paused, _ := runner.lease.snapshot()
			if paused != nil {
				close(recovering)
				select {
				case <-allowRecovery:
				case <-r.Context().Done():
					return
				}
				out := httptest.NewRecorder()
				h.ServeHTTP(out, r)
				if out.Code != http.StatusNoContent {
					t.Errorf("guarded recovery status %d", out.Code)
				}
				verified.Store(true)
				w.WriteHeader(out.Code)
				return
			}
		case strings.HasSuffix(r.URL.Path, "/begin-attempt"):
			if !verified.Load() {
				t.Error("attempt admitted before guarded recovery")
			}
			starts.Add(1)
			h.ServeHTTP(w, r)
			signal(begin)
			return
		}
		h.ServeHTTP(w, r)
	})
	runner = f.runner
	adapter, err := fake.NewAutoAdapter(runnerTestDescriptor([]string{"inherit"}), openruntime.TurnResult{Status: openruntime.TurnResultSucceeded, Result: "done", SideEffectsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	runner.backends, err = NewBackendPool([]RuntimeBackend{{ID: "local", Adapter: adapter}})
	if err != nil {
		t.Fatal(err)
	}
	seen, finished := make(chan error, 1), make(chan error, 1)
	runner.client = observedBeginClient{runner.client.(*workerclient.UnixHTTPWorkerClient), seen, finished}
	task := &domain.Task{ID: "task-held", SenderPrincipalID: "owner", TargetAgentID: "quote", OrganizationID: "org",
		DispatchMode: domain.DispatchModeDirect, IdempotencyKey: "held", Content: "held work"}
	_, err = f.db.CreateTask(ctx, task, &domain.Message{ID: "message-held", TaskID: task.ID, Content: task.Content}, &domain.MailboxItem{ID: "mailbox-held"},
		&domain.JournalEvent{ID: "create-held", OrganizationID: "org", EventType: "task.created", ActorPrincipalID: "owner", Payload: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	waitSignal(t, held, "control-only poll before owner approval")
	result, err := f.workflow.StartModeTest(ctx, "owner", api.TestNetworkModeRequest{
		Meta: api.CommandMeta{IdempotencyKey: "test-held"}, AgentID: "quote", BackendID: "local", Mode: domain.NetworkInherit, WorkerInstanceID: "worker-1", Generation: 1,
	})
	var test struct {
		TestID string `json:"test_id"`
	}
	if err != nil || json.Unmarshal(result, &test) != nil || test.TestID == "" {
		t.Fatalf("start network test: %v", err)
	}
	waitSignal(t, networkTested, "mode test acknowledgement")
	if _, err = f.workflow.PublishMode(ctx, "owner", api.PublishNetworkModeRequest{Meta: api.CommandMeta{IdempotencyKey: "publish-held"}, TestID: test.TestID, WorkerInstanceID: "worker-1", Generation: 1}); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, claimed, "committed mailbox item")
	signal(runner.backends.admissionChanged)
	waitSignal(t, recovering, "read-only EOF recovery")
	close(sendReceipt)
	waitSignal(t, receiptSent, "original claim receipt")
	select {
	case <-begin:
		t.Fatal("premature admission")
	case <-time.After(50 * time.Millisecond):
	}
	close(allowRecovery)
	waitSignal(t, begin, "attempt using original acknowledged claim")
	select {
	case err := <-seen:
		if err != nil {
			t.Fatalf("verified attempt rejected: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("client did not receive BeginAttempt result")
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("finish verified attempt: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("client did not receive FinishRun result")
	}
	cancel()
	if err := waitWorkerExit(t, done); err != nil {
		t.Fatal(err)
	}
	events, err := f.db.ListJournal(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	commits := 0
	for _, e := range events {
		if e.EventType == "mailbox.claimed" && e.AggregateID == "mailbox-held" {
			commits++
		}
	}
	if claims.Load() != 1 || starts.Load() != 1 || commits != 1 {
		t.Fatalf("mailbox_claims=%d begin_requests=%d commit_count=%d", claims.Load(), starts.Load(), commits)
	}
	t.Log("committed_mailbox_claims=1 claim_requests=1 premature_begins=0 verified_begin_requests=1")
}

// Hold only the response of the first real claim. The delay exceeds the
// Worker RPC budget in the last two cases, but remains within the lease.
// The next poll is a new ordinal and must not claim the same command again.
func TestWorkerRecoversDelayedClaimWhileRenewing(t *testing.T) {
	for _, seconds := range []int{1, 3, 5, 10} {
		delay := time.Duration(seconds) * time.Second
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			var db *sqlite.Repository
			var claims, acks, registrations, receipts, beats atomic.Int32
			firstDone, resumed := make(chan struct{}), make(chan struct{}, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			f := newReconnectFixture(t, "unix", 30*time.Second, func(w http.ResponseWriter, r *http.Request, h http.Handler) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/register"):
					registrations.Add(1)
				case strings.HasSuffix(r.URL.Path, "/heartbeat"):
					beats.Add(1)
				case strings.HasSuffix(r.URL.Path, "/operations/resolve"):
					receipts.Add(1)
				case strings.HasSuffix(r.URL.Path, "/control/claim"):
					if claims.Add(1) == 1 {
						defer close(firstDone)
						if err := queueHealthCheck(r.Context(), db); err != nil {
							t.Error(err)
							return
						}
						out := httptest.NewRecorder()
						h.ServeHTTP(out, r)
						var got api.ControlClaimResponse
						if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &got) != nil || got.Command == nil {
							t.Error("command did not commit")
							return
						}
						select {
						case <-time.After(delay):
						case <-ctx.Done():
							return
						}
						w.WriteHeader(out.Code)
						w.Write(out.Body.Bytes())
						return
					}
					if r.Header.Get(api.WorkerOperationHeader) == "1" {
						t.Error("repeated control claim")
					}
					if acks.Load() > 0 {
						signal(resumed)
					}
				case strings.HasSuffix(r.URL.Path, "/health/ack"):
					acks.Add(1)
				}
				h.ServeHTTP(w, r)
			})
			db = f.db
			f.runner.config.ControlWait = time.Second
			done := make(chan error, 1)
			go func() { done <- f.runner.Run(ctx) }()
			for _, gate := range []chan struct{}{firstDone, resumed} {
				select {
				case <-gate:
				case err := <-done:
					t.Fatalf("worker stopped: %v", err)
				case <-ctx.Done():
					t.Fatal("worker did not recover")
				}
			}
			cred, err := db.GetWorkerCredential(ctx, "worker-1")
			if err != nil || cred.Worker.Generation != 1 || cred.Worker.Status != domain.WorkerStatusOnline || !cred.Worker.LeaseUntil.After(time.Now()) {
				t.Fatalf("worker lease: %v", err)
			}
			cancel()
			if err := waitWorkerExit(t, done); err != nil {
				t.Fatal(err)
			}
			history, err := db.ListJournal(context.Background(), 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			counts := map[string]int{}
			for _, ev := range history {
				counts[ev.EventType]++
			}
			if counts["worker_command.claimed"] != 1 || counts["worker_command.acknowledged"] != 1 || acks.Load() != 1 || registrations.Load() != 1 || beats.Load() < 2 || (seconds >= 5 && receipts.Load() < 1) {
				t.Fatalf("commits=%v acks=%d registrations=%d renewals=%d receipts=%d", counts, acks.Load(), registrations.Load(), beats.Load(), receipts.Load())
			}
			t.Logf("delayed=%s registrations=1 G1 renewals=%d committed_claims=1 acks=1 receipts=%d", delay, beats.Load(), receipts.Load())
		})
	}
}
